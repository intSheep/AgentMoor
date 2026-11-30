# 从 SaaS 提交第一个任务

这条路径会让 Codex 回答一个简单的汇总问题，把回复交给 SaaS 下载，再用原会话连续追问两次。每轮由新的可信 Worker Job 接手；真正的 Agent 在另一个 gVisor guest Pod 里执行。SaaS 只发 HTTPS 请求。

本文面向已有 Linux Kubernetes 集群的部署者，使用单副本平台、SQLite 和持久卷。先完成部署者步骤，再把公开 CA、Submit 凭据和 API 地址交给 SaaS。平台签名密钥、Execute 凭据、模型密钥都不交给 SaaS 或 guest。

这条路径已用**合成模型**完成真实 Codex/gVisor 三轮验收，直接使用本文的 Dockerfile、配置生成器、Deployment/PVC/RBAC、首轮 Job 和公开 HTTP 客户端，见[证据索引](evidence/first-task-guide-2026-11-29.json)。验收源码为 `944bd45`；本机 kind 直接装载固定摘要镜像，替代了仓库 push/pull。真实模型账户、答案质量和生产镜像仓库仍需部署者验证。节点约束见[隔离提供方](sandbox-provider.md)。本例选择 `text-turn.v1`；文件工具和第三方 Skill 的配置留在该文档，不需要 SaaS 指定原生命令。

## 1. 先准备已有集群和固定版本

在专用部署中执行本文。以下名称固定为 `agentmoor` 控制面命名空间、`agentmoor-sandboxes` guest 命名空间，以及 `agentmoor-gvisor` RuntimeClass；不要直接覆盖同名的现有业务部署。

部署者需要：

- 已安装并**实际验证** runsc 的 Linux 节点、执行 NetworkPolicy 的 CNI、支持 `fsGroup: 65532` 非 root 写卷的默认 StorageClass，以及镜像仓库访问权限。RuntimeClass YAML 不会安装 runsc。参考验收组合为 Kubernetes 1.35、containerd 2.4.2、gVisor `release-20261123.1` / systrap、Calico 3.33；更换组合要重新验证。
- 按[节点边界](sandbox-provider.md)配置 gVisor 内存 overlay、禁 swap、Pod PID 限制等约束，并保留实际 Sentry/CRI 证据。必须实际验证 guest 能连网关 7443，不能连平台 7401 或 Kubernetes API。仅 `kubectl get runtimeclass` 成功不算强隔离通过。
- 本地有 `kubectl`、Docker、OpenSSL、Go 1.27.4、C 编译器、Make 和 Python 3。当前 kubectl context 必须指向该专用集群。
- 固定的 Responses 模型 ID、支持流式 `/v1/responses` 的 HTTPS 上游，以及部署者提供的模型密钥文件。不能把 Chat Completions 地址填入 Responses 配置。

本例的固定作用域如下。Worker 配置、沙箱 profile、追问 profile 和两种凭据必须完全一致；`runtime` 同时是 URL 中的任务 ID。一个作用域只有一个不可变首轮任务。

| 字段 | 本例值 |
| --- | --- |
| tenant | `example` |
| project | `reports` |
| runtime / task ID | `report-job` |
| adapter | `codex` |

从要部署的固定仓库提交构建，记录 `git rev-parse HEAD`。本文对应的原生版本是 `codex-cli 0.171.0-alpha.13`；不要让镜像启动时自行升级。

```sh
make build
git rev-parse HEAD
export FIRST_TASK_DIR="$(mktemp -d /tmp/agentmoor-first-task.XXXXXX)"
mkdir -m 700 "$FIRST_TASK_DIR/private" "$FIRST_TASK_DIR/public"
```

## 2. 准备 TLS 和只含公开 CA 的镜像

下面为这次专用起步生成一个短期私有 CA。已有组织 PKI 时，可改为组织签发的证书；服务证书必须覆盖 `agentmoor.agentmoor.svc` 和 SaaS 实际访问的主机名。示例用本地 TLS 端口转发，所以也包含 `localhost`。CA 私钥和服务私钥留在部署者目录。

```sh
umask 077
openssl req -x509 -newkey rsa:2048 -nodes -days 7 -sha256 \
  -subj /CN=agentmoor-first-task-ca \
  -addext basicConstraints=critical,CA:TRUE \
  -addext keyUsage=critical,keyCertSign,cRLSign \
  -addext subjectKeyIdentifier=hash \
  -keyout "$FIRST_TASK_DIR/private/ca.key" -out "$FIRST_TASK_DIR/public/ca.crt"
openssl req -new -newkey rsa:2048 -nodes -sha256 \
  -subj /CN=agentmoor.agentmoor.svc \
  -keyout "$FIRST_TASK_DIR/private/tls.key" -out "$FIRST_TASK_DIR/private/tls.csr"
cat > "$FIRST_TASK_DIR/private/tls.ext" <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectKeyIdentifier=hash
authorityKeyIdentifier=keyid,issuer
subjectAltName=DNS:agentmoor.agentmoor.svc,DNS:localhost,IP:127.0.0.1
EOF
openssl x509 -req -days 7 -sha256 \
  -in "$FIRST_TASK_DIR/private/tls.csr" \
  -CA "$FIRST_TASK_DIR/public/ca.crt" -CAkey "$FIRST_TASK_DIR/private/ca.key" -CAcreateserial \
  -extfile "$FIRST_TASK_DIR/private/tls.ext" -out "$FIRST_TASK_DIR/public/tls.crt"
openssl verify -x509_strict -purpose sslserver \
  -CAfile "$FIRST_TASK_DIR/public/ca.crt" "$FIRST_TASK_DIR/public/tls.crt"
```

最后一条命令应输出 `tls.crt: OK`。它使用严格证书链校验，覆盖 Python 3.13 默认严格客户端要求的 CA 和服务证书标识字段。

平台、Worker 和 guest 可以使用同一份固定镜像。本例提供[小型 Dockerfile](../examples/first-task/Dockerfile)，只构建平台二进制、安装仓库校验和固定的官方 Codex 包，并加入公开 CA。构建上下文列出允许复制的文件，不包含上一步的私有目录，也不包含合成模型程序。

先把下面四个值替换为部署者审核过的基础镜像摘要、可推送的仓库标签和节点架构。基础镜像需要对应 `golang:1.27.4-bookworm`、`python:3.13-slim-bookworm`。所有可调度节点须与镜像架构一致；混合架构集群应提供包含对应架构的固定 manifest digest。

下面的构建块使用 Bash 或 Zsh，实时显示并保存下载进度；构建失败会停止后续命令。下载、校验和路径碰撞的处理见[固定 CLI 安装](cli-installation.md)。

```bash
set -e -o pipefail
export FIRST_TASK_GO_IMAGE='golang:1.27.4-bookworm@sha256:REPLACE_WITH_VERIFIED_DIGEST'
export FIRST_TASK_RUNTIME_IMAGE='python:3.13-slim-bookworm@sha256:REPLACE_WITH_VERIFIED_DIGEST'
export FIRST_TASK_IMAGE_TAG='registry.example/agentmoor-first-task:YOUR_FIXED_SOURCE_REVISION'
export FIRST_TASK_PLATFORM='linux/amd64'
mkdir "$FIRST_TASK_DIR/image"
tar -cf - go.mod go.sum cmd internal tests/kubernetes/install_native.py tests/kubernetes/install_assets.py | \
  tar -xf - -C "$FIRST_TASK_DIR/image"
cp examples/first-task/Dockerfile "$FIRST_TASK_DIR/image/Dockerfile"
cp "$FIRST_TASK_DIR/public/ca.crt" "$FIRST_TASK_DIR/image/ca.crt"
docker build --platform "$FIRST_TASK_PLATFORM" \
  --build-arg GO_IMAGE="$FIRST_TASK_GO_IMAGE" \
  --build-arg RUNTIME_IMAGE="$FIRST_TASK_RUNTIME_IMAGE" \
  -t "$FIRST_TASK_IMAGE_TAG" "$FIRST_TASK_DIR/image" 2>&1 | tee "$FIRST_TASK_DIR/build.log"
docker run --rm --platform "$FIRST_TASK_PLATFORM" "$FIRST_TASK_IMAGE_TAG" codex --version
docker push "$FIRST_TASK_IMAGE_TAG"
export FIRST_TASK_IMAGE="$(docker image inspect --format '{{index .RepoDigests 0}}' "$FIRST_TASK_IMAGE_TAG")"
printf '%s\n' "$FIRST_TASK_IMAGE"
```

确认版本输出为 `codex-cli 0.171.0-alpha.13`，镜像值为 `仓库@sha256:64位摘要`。最终 Pod 使用摘要，不使用上面的可变标签。启动前须完成私有仓库的节点拉取授权；本例不自动管理仓库凭据。更换 CA 也需要重新构建 guest 镜像和更新部署，不能只换平台证书。

若 `docker build` 返回非零，先停止后续命令，用 `cat "$FIRST_TASK_DIR/build.log"` 查看本次完整 stdout/stderr。按日志区分下载、校验、编译和 Dockerfile 错误，不要把所有失败都当网络问题，也不要跳过固定版本或摘要校验。

## 3. 创建服务、作用域凭据和模型配置

先创建 Service 取得固定 ClusterIP，再生成沙箱 profile。保留 Service；删除重建后若 IP 改变，需重新生成配置。

```sh
kubectl apply -f deploy/kubernetes/first-task-service.yaml
kubectl apply -f deploy/kubernetes/sandbox-rbac.yaml
kubectl apply -f deploy/kubernetes/sandbox-network.yaml
kubectl apply -f deploy/kubernetes/sandbox-quota.yaml
export FIRST_TASK_SERVICE_IP="$(kubectl -n agentmoor get service agentmoor -o jsonpath='{.spec.clusterIP}')"
```

签名密钥只创建一次。本例使用两小时凭据，覆盖部署及三轮任务；到期后重新签发并更新对应 Secret。不要把实际 token 写在命令行参数里或发给模型。长期部署的单独撤销和轮换见[凭据生命周期](authentication-policy.md)。

```sh
./bin/agentmoor init --data "$FIRST_TASK_DIR/private/issuer"
./bin/agentmoor issue --data "$FIRST_TASK_DIR/private/issuer" \
  --tenant example --project reports --runtime report-job --adapter codex \
  --submit --ttl 2h > "$FIRST_TASK_DIR/private/submit-token"
./bin/agentmoor issue --data "$FIRST_TASK_DIR/private/issuer" \
  --tenant example --project reports --runtime report-job --adapter codex \
  --execute --ttl 2h > "$FIRST_TASK_DIR/private/execute-token"
```

由部署者填入固定模型和已有密钥文件。文件只含上游模型 key，不包含 `Bearer ` 前缀。配置示例的限额是每次隔离执行最多 32 次请求、2048 输出 token/请求和有界字节预算，不是账户级费用承诺。网关会拒绝不符合固定字段、预算或已撤销执行的请求。

```sh
export FIRST_TASK_MODEL='REPLACE_WITH_FIXED_RESPONSES_MODEL_ID'
export FIRST_TASK_UPSTREAM='https://REPLACE_WITH_TRUSTED_PROVIDER/v1/responses'
export FIRST_TASK_MODEL_KEY_FILE='/secure/operator/model-api-key'
python3 examples/first-task/configure.py \
  --image "$FIRST_TASK_IMAGE" --model "$FIRST_TASK_MODEL" \
  --upstream "$FIRST_TASK_UPSTREAM" --service-ip "$FIRST_TASK_SERVICE_IP" \
  --output-dir "$FIRST_TASK_DIR/config"
```

`configure.py` 只在本地写五个 JSON 文件，不连接集群。检查生成的 `sandbox.json`、`worker.json`、`turns.json`、`platform.json` 和 `initial-job.json`。前两份复用仓库的[沙箱配置](../deploy/kubernetes/sandbox-deployment.example.json)与[数据 Worker 配置](../deploy/kubernetes/sandbox-worker.example.json)；首轮 Job 与追问 profile 复用[同一份 Pod spec](../deploy/kubernetes/sandbox-worker-pod.example.json)。

Worker 的 `/run/task` 是新 emptyDir，`/run/task/work` 最初不存在，`/run/task/state` 独立于工作区。没有 `runtime_cli`、原生会话目录或 Skill；Worker 只负责授权、资产传输和收据发布。guest 由控制器按固定 profile 创建，只接收任务专用能力，不挂入这些 ConfigMap 或 Secret。

```sh
kubectl -n agentmoor create secret generic agentmoor-signing \
  --from-file=signing.key="$FIRST_TASK_DIR/private/issuer/signing.key"
kubectl -n agentmoor create secret tls agentmoor-tls \
  --cert="$FIRST_TASK_DIR/public/tls.crt" --key="$FIRST_TASK_DIR/private/tls.key"
kubectl -n agentmoor create secret generic agentmoor-model \
  --from-file=api-key="$FIRST_TASK_MODEL_KEY_FILE"
kubectl -n agentmoor create secret generic agentmoor-worker-token \
  --from-file=token="$FIRST_TASK_DIR/private/execute-token"
kubectl -n agentmoor create configmap agentmoor-public-ca \
  --from-file=ca.crt="$FIRST_TASK_DIR/public/ca.crt"
kubectl -n agentmoor create configmap agentmoor-worker \
  --from-file=worker.json="$FIRST_TASK_DIR/config/worker.json"
kubectl -n agentmoor create configmap agentmoor-platform \
  --from-file=sandbox.json="$FIRST_TASK_DIR/config/sandbox.json" \
  --from-file=turns.json="$FIRST_TASK_DIR/config/turns.json"
kubectl apply -f "$FIRST_TASK_DIR/config/platform.json"
kubectl -n agentmoor rollout status deployment/agentmoor --timeout=120s
```

生成的 Deployment 启用 `serve --sandbox-config ... --turn-jobs ...`，把平台数据保存在 `agentmoor-data` PVC，固定单副本。平台 ServiceAccount 为 `agentmoor-sandbox-controller`；额外的同命名空间 RoleBinding 让**同一个账号**创建和读取追问 Job。不要再把 Pod 改成仅拥有追问权限的 `agentmoor-dispatch`。现有[追问 RBAC 模板](../deploy/kubernetes/turn-rbac.yaml)可供独立部署参考，本例已显式合并这两项权限。

如果 PVC 一直 Pending，先修复 StorageClass；如果平台启动失败，检查日志及生成配置。不要通过移除隔离策略或改用本地原生执行来绕过错误。

`rollout status` 成功后，Service 路由可能仍在更新。若首次访问出现连接拒绝，检查 `kubectl -n agentmoor get endpointslices -l kubernetes.io/service-name=agentmoor -o yaml`，确认后端地址与 Ready 状态，再排查 Service 和集群路由；证书错误应修复证书或 CA，不能关闭校验。

## 4. 启动实际首轮 Worker，再用公开 HTTP 提交

首轮没有自动调度器，部署者必须实际创建下列 Job。它最多等十分钟接收首轮提交；追问则由平台自动创建新的 Job。

```sh
kubectl create -f "$FIRST_TASK_DIR/config/initial-job.json"
kubectl -n agentmoor get job first-task
```

在另一个部署者终端维持端口转发。生产 SaaS 可以使用组织配置的 HTTPS ingress/API 地址；仍应保留网关端口只供受限 guest 使用。端口转发不降低平台自身 TLS 验证。

```sh
kubectl -n agentmoor port-forward service/agentmoor 7401:7401 --address 127.0.0.1
```

现在 SaaS 只需要 `https://localhost:7401`、公开 `ca.crt` 和仅 Read/Submit 的 `submit-token`。本机演练可直接运行下面命令；独立 SaaS 进程应将这两个文件复制到自己的私有凭据目录。不要复制整个部署目录。

```sh
python3 examples/first-task/client.py \
  --endpoint https://localhost:7401 \
  --ca "$FIRST_TASK_DIR/public/ca.crt" \
  --token-file "$FIRST_TASK_DIR/private/submit-token" \
  --task report-job --output-dir "$FIRST_TASK_DIR/downloads"
```

[客户端](../examples/first-task/client.py)仅使用这些公开接口：

| 顺序 | 请求 | 用途 |
| --- | --- | --- |
| 1 | `PUT /v1/tasks/report-job` | 提交固定的 `instruction`、`input`、`output` 和 `text-turn.v1` |
| 2 | `GET /v1/tasks/report-job` | 轮询首轮状态 |
| 3 | `GET /v1/tasks/report-job/checkpoint` | 成功后取得原生 `session_id` 和固定恢复引用 |
| 4 | `GET /v1/content?id=...&kind=artifact&version=...` | 下载成功收据中的固定版本，校验 SHA-256 |
| 5 | `PUT /v1/tasks/report-job/turns/<UUID>` | 使用同一个 `session_id` 提交第一条追问 |
| 6 | `GET /v1/tasks/report-job/turns/<UUID>` | 等新 Job 完成，下载本轮固定版本 |
| 7 | 用另一个 UUID 重复 5–6 | 再启动一轮新 Job，仍沿用原生会话 |

首轮输入为 `east,105`、`west,31`、`east,-7`，期望模型说明 east 为 98、west 为 31；两次追问分别要求解释原计算和合计 129。**客户端校验的是交付字节和会话身份，答案正确性仍需要业务检查。** 它不会运行下载内容，也不会调用 Worker 的 claim/finish、模型端点或 kubectl。

成功后有三个 `NN-reply.txt` 和 `receipts.json`。三条收据中的 `session_id` 应相同，后两轮 `turn_id` 不同。每轮回复的版本、SHA-256、下载路径和 checkpoint 都保留在收据里。`requests.json` 保留首轮内容和两条 UUID；新客户端还保存不可变 `intent.json` 与 `run.json`，支持显式 `--resume` 沿原请求补齐下载。独立复制脚本时把同版本 `examples/client_state.py` 放在客户端旁。见[断线恢复用法](client-resume.md)。

## 5. 确认新 Pod 与处理失败

部署者在 Job 的 TTL 清理前查看实际分配：

```sh
kubectl -n agentmoor get jobs,pods -o wide
kubectl -n agentmoor logs job/first-task -c worker
kubectl -n agentmoor logs deployment/agentmoor -c platform
kubectl -n agentmoor-sandboxes get pods -o wide
```

应看到首轮 `first-task` 以及两个不同的 `turn-*` Job，各有自己的 Worker Pod。guest 通常会在每轮收据接受后被删除，所以任务结束后的空列表不是“从未执行”或“沙箱已验证”的证据。若需正式验收，应在运行期间记录三个不同的 guest Pod UID、原生 CLI 版本、真实 Sentry/CRI 运行时与网关允许/控制面拒绝探针；不要只从 `runtimeClassName` 推断实际运行时。具体证据要求见[提供方验收](sandbox-provider.md)。

状态和错误按以下规则处理：

- `queued`、`running`：继续轮询任务记录。`cancelling`：等停止结果；状态本身不证明 guest 已停止。
- `succeeded`：才读取 checkpoint 和成功收据。首轮尚未成功时直接读 checkpoint 可能返回 409；先读任务状态，不能把任意 409 当作“继续等待”或“已有 checkpoint”。
- `failed`、`cancelled`、`interrupted`：读取任务记录中的错误，由部署者检查模型/TLS、镜像、权限、节点、资源和网络。首轮失败需修好部署后分配**新的 runtime / scope**；不是原请求自动重跑。
- HTTP 401/403：检查作用域、权限和有效期；422：检查对应执行或追问 profile；409：检查不可变请求、父 checkpoint、进行中的回合或资产冲突。不要给 SaaS 增加 Execute 权限来修错。
- 网络中断或客户端超时不会自动取消服务端任务。使用 `--resume "$FIRST_TASK_DIR/downloads"` 及原作用域 token/CA，先读取原 UUID 再补齐结果；不要重开新目录生成另一组追问。旧格式目录不能自动导入。需要取消时，用 Submit 凭据调用该任务或追问的 `POST .../cancel`，再等待终态。

若一轮失败，平台仍可保留先前成功 checkpoint。它表示可继续的旧成功状态，不能当作失败回合的新成果。追问失败后按[任务契约](task-contract.md)检查状态并显式分配新的追问 UUID。重复演练需要新 runtime，并在 profile、Worker 配置与凭据中一致替换。

## 6. 清理专用演练资源

先确认三轮均已终止。活动任务应先通过公开取消接口申请取消，并由部署者确认 guest 停止；节点失联时按[停止证明流程](node-loss-cleanup.md)处理，不要移除 finalizer 来制造清理成功。

停止端口转发。保留要交付的收据、输出和部署证据后，在**本文专用部署**清理：

```sh
kubectl -n agentmoor delete job first-task --ignore-not-found
kubectl -n agentmoor delete jobs -l agentmoor.io/turn
kubectl -n agentmoor delete deployment agentmoor
kubectl -n agentmoor-sandboxes get pods
```

确认 guest 已安全清理，再删除此专用部署的 Service、ConfigMap、Secret 和 PVC。PVC 删除会按 StorageClass 回收策略处理持久数据；本文没有资产远端 DELETE API。若要保留会话，先备份平台数据、签名密钥和部署配置，不删除 PVC。

```sh
kubectl -n agentmoor delete service agentmoor
kubectl -n agentmoor delete configmap agentmoor-platform agentmoor-worker agentmoor-public-ca
kubectl -n agentmoor delete secret agentmoor-signing agentmoor-tls agentmoor-model agentmoor-worker-token
kubectl -n agentmoor delete rolebinding agentmoor-turn-jobs
kubectl -n agentmoor delete role agentmoor-turn-jobs
kubectl -n agentmoor delete pvc agentmoor-data
```

集群的 runsc、RuntimeClass、PriorityClass、NetworkPolicy、RBAC 和命名空间由部署者按是否共用决定保留，本例不自动删除它们。收据保存好后再删除 `$FIRST_TASK_DIR`；它含私有凭据和 CA 私钥。

## 维护者局部检查

```sh
make test-first-task
make fmt
make check
make demo
```

`test-first-task` 使用真实平台 HTTP API 和存储目录，但由合成可信发布器提交三轮结果；不启动模型、原生 CLI、Worker 或 Kubernetes。它确认公开客户端提交/轮询/下载、固定摘要、同会话两次追问，以及 SaaS 没有访问执行接口。模板检查另确认首轮和追问复用同一份数据 Worker Pod。它不证明本文的 TLS 镜像、PVC、ServiceAccount 和真实模型整条路径已跑通。

维护者的完整合成复验使用 `tests/kubernetes/first_task_smoke.py`，直接消费本起步包并自行建删专属 kind 集群；固定依赖、命令、真实检查和历史失败见[合成验收说明](first-task-acceptance-plan.md)。它验证了三个实际 Worker Job、三个 gVisor guest、原会话及原始 CSV 历史、98/31/129 三份业务答复和正常清理。

部署者仍需在自己的已验证 Linux 集群，依次执行本文第 2–4 节，以自己的真实 Responses 模型运行客户端，记录三个 Worker Job、三个实际 gVisor guest 身份及相同原生会话，检查三个回答与固定版本下载，再执行第 6 节。合成复验不会读取你的模型密钥，也不证明真实模型的答案质量。
