# 上传代码、修改并运行测试

固定版本的代码工作流已完成 Linux ARM64/gVisor 合成模型验收。下面给出独立部署步骤；实际执行源码和适用范围见文末。

这条路径使用 Codex `0.171.0-alpha.13`、adapter `0.6.0` 和固定 `gpt-5.5` Responses 工具格式。SaaS 上传一个固定版本的项目，下载实际修改、测试收据和原生会话，再用同一会话追问两次。每轮由新的受信 Worker Job 接手，项目和原生 CLI 只在已验证的外层 gVisor guest 执行。

## 1. 准备专用部署和同一份固定源码

先满足[节点与网络边界](sandbox-provider.md)：已有并实际验证的 Linux/runsc、执行 NetworkPolicy 的 CNI、非 root 可写的默认 StorageClass，以及镜像仓库访问权限。RuntimeClass 名字不代替真实隔离证明。节点组合和验证方法可参考[起步文档第一节](first-task.md#1-先准备已有集群和固定版本)，但**不要先创建该文档的 report-job、reports 凭据或配置**。

以下所有部署者命令都在**包含 Code 功能的同一固定仓库 checkout 根目录**执行。需要 Go1.27.4/C编译器/Make、Python3、OpenSSL、Docker 和指向专用集群的 kubectl。`examples/code-task/configure.py` 会读取同 checkout 下的 `examples/first-task/configure.py` 与 `deploy/kubernetes/`；不能只复制这一个脚本执行。

本例独占 `agentmoor` 控制面、`agentmoor-sandboxes` guest 命名空间和固定的 Service/Secret/ConfigMap/PVC 名称。不要覆盖已有业务部署。代码作用域固定如下，所有配置、凭据和 URL 必须一致：

| tenant | project | runtime / task ID | adapter |
|---|---|---|---|
| `example` | `code` | `code-job` | `codex` |

```sh
umask 077
make build
git rev-parse HEAD
export CODE_TASK_DIR="$(mktemp -d /tmp/agentmoor-code-task.XXXXXX)"
mkdir -m 700 "$CODE_TASK_DIR/private" "$CODE_TASK_DIR/public"
./bin/agentmoor init --data "$CODE_TASK_DIR/private/issuer"
```

保存该源码提交号。签名密钥只初始化一次，不在已有 issuer 上重建。所有后续命令只使用 `CODE_TASK_*`；不需要任何 `FIRST_TASK_*` 变量。

## 2. 准备 TLS 和固定摘要镜像


下面为这次专用起步生成一个短期私有 CA。已有组织 PKI 时，可改为组织签发的证书；服务证书必须覆盖 `agentmoor.agentmoor.svc` 和 SaaS 实际访问的主机名。示例用本地 TLS 端口转发，所以也包含 `localhost`。CA 私钥和服务私钥留在部署者目录。

```sh
umask 077
openssl req -x509 -newkey rsa:2048 -nodes -days 7 -sha256 \
  -subj /CN=agentmoor-code-task-ca \
  -addext basicConstraints=critical,CA:TRUE \
  -addext keyUsage=critical,keyCertSign,cRLSign \
  -addext subjectKeyIdentifier=hash \
  -keyout "$CODE_TASK_DIR/private/ca.key" -out "$CODE_TASK_DIR/public/ca.crt"
openssl req -new -newkey rsa:2048 -nodes -sha256 \
  -subj /CN=agentmoor.agentmoor.svc \
  -keyout "$CODE_TASK_DIR/private/tls.key" -out "$CODE_TASK_DIR/private/tls.csr"
cat > "$CODE_TASK_DIR/private/tls.ext" <<'EOF'
basicConstraints=critical,CA:FALSE
keyUsage=critical,digitalSignature,keyEncipherment
extendedKeyUsage=serverAuth
subjectKeyIdentifier=hash
authorityKeyIdentifier=keyid,issuer
subjectAltName=DNS:agentmoor.agentmoor.svc,DNS:localhost,IP:127.0.0.1
EOF
openssl x509 -req -days 7 -sha256 \
  -in "$CODE_TASK_DIR/private/tls.csr" \
  -CA "$CODE_TASK_DIR/public/ca.crt" -CAkey "$CODE_TASK_DIR/private/ca.key" -CAcreateserial \
  -extfile "$CODE_TASK_DIR/private/tls.ext" -out "$CODE_TASK_DIR/public/tls.crt"
openssl verify -x509_strict -purpose sslserver \
  -CAfile "$CODE_TASK_DIR/public/ca.crt" "$CODE_TASK_DIR/public/tls.crt"
```

最后一条命令应输出 `tls.crt: OK`。它使用严格证书链校验，覆盖 Python 3.13 默认严格客户端要求的 CA 和服务证书标识字段。

平台、Worker 和 guest 可以使用同一份固定镜像。本例提供[小型 Dockerfile](../examples/first-task/Dockerfile)，只构建平台二进制、安装仓库校验和固定的官方 Codex 包，并加入公开 CA。构建上下文列出允许复制的文件，不包含上一步的私有目录，也不包含合成模型程序。

先把下面四个值替换为部署者审核过的基础镜像摘要、可推送的仓库标签和节点架构。基础镜像需要对应 `golang:1.27.4-bookworm`、`python:3.13-slim-bookworm`。所有可调度节点须与镜像架构一致；混合架构集群应提供包含对应架构的固定 manifest digest。

下面的构建块使用 Bash 或 Zsh，实时显示并保存下载进度；构建失败会停止后续命令。下载、校验和路径碰撞的处理见[固定 CLI 安装](cli-installation.md)。

```bash
set -e -o pipefail
export CODE_TASK_GO_IMAGE='golang:1.27.4-bookworm@sha256:REPLACE_WITH_VERIFIED_DIGEST'
export CODE_TASK_RUNTIME_IMAGE='python:3.13-slim-bookworm@sha256:REPLACE_WITH_VERIFIED_DIGEST'
export CODE_TASK_IMAGE_TAG='registry.example/agentmoor-code-task:YOUR_FIXED_SOURCE_REVISION'
export CODE_TASK_PLATFORM='linux/arm64'  # 按自己的已验证节点改为 linux/amd64
mkdir "$CODE_TASK_DIR/image"
tar -cf - go.mod go.sum cmd internal tests/kubernetes/install_native.py tests/kubernetes/install_assets.py | \
  tar -xf - -C "$CODE_TASK_DIR/image"
cp examples/first-task/Dockerfile "$CODE_TASK_DIR/image/Dockerfile"
cp "$CODE_TASK_DIR/public/ca.crt" "$CODE_TASK_DIR/image/ca.crt"
docker build --platform "$CODE_TASK_PLATFORM" \
  --build-arg GO_IMAGE="$CODE_TASK_GO_IMAGE" \
  --build-arg RUNTIME_IMAGE="$CODE_TASK_RUNTIME_IMAGE" \
  -t "$CODE_TASK_IMAGE_TAG" "$CODE_TASK_DIR/image" 2>&1 | tee "$CODE_TASK_DIR/build.log"
docker run --rm --platform "$CODE_TASK_PLATFORM" "$CODE_TASK_IMAGE_TAG" codex --version
docker push "$CODE_TASK_IMAGE_TAG"
export CODE_TASK_IMAGE="$(docker image inspect --format '{{index .RepoDigests 0}}' "$CODE_TASK_IMAGE_TAG")"
printf '%s\n' "$CODE_TASK_IMAGE"
```

确认版本输出为 `codex-cli 0.171.0-alpha.13`，镜像值为 `仓库@sha256:64位摘要`。最终 Pod 使用摘要，不使用上面的可变标签。启动前须完成私有仓库的节点拉取授权；本例不自动管理仓库凭据。更换 CA 也需要重新构建 guest 镜像和更新部署，不能只换平台证书。

若 `docker build` 返回非零，先停止后续命令，用 `cat "$CODE_TASK_DIR/build.log"` 查看本次完整 stdout/stderr。按日志区分下载、校验、编译和 Dockerfile 错误，不要把所有失败都当网络问题，也不要跳过固定版本或摘要校验。

## 3. 创建 Service，并生成代码专用配置

先应用部署方拥有的前置模板，创建 Service 后获取它的真实 ClusterIP。RuntimeClass 模板不会安装 runsc；前置隔离验证必须已经完成。不要删除重建这个 Service 后继续使用旧地址。

```sh
kubectl apply -f deploy/kubernetes/first-task-service.yaml
kubectl apply -f deploy/kubernetes/sandbox-rbac.yaml
kubectl apply -f deploy/kubernetes/sandbox-network.yaml
kubectl apply -f deploy/kubernetes/sandbox-quota.yaml
export CODE_TASK_SERVICE_IP="$(kubectl -n agentmoor get service agentmoor -o jsonpath='{.spec.clusterIP}')"
export CODE_TASK_UPSTREAM='https://REPLACE_WITH_TRUSTED_PROVIDER/v1/responses'
export CODE_TASK_MODEL_KEY_FILE='/secure/operator/model-api-key'
python3 examples/code-task/configure.py \
  --image "$CODE_TASK_IMAGE" \
  --upstream "$CODE_TASK_UPSTREAM" \
  --service-ip "$CODE_TASK_SERVICE_IP" \
  --output-dir "$CODE_TASK_DIR/config"
```

上游密钥文件只含 key，不带 `Bearer `。上游需支持固定 `gpt-5.5`、流式 Responses 和本适配器已验证的工具格式；本例不把 Chat Completions 地址当 Responses 使用。共享上游 key 只交给 guest 外的限权网关。

审阅新生成的五个文件；**不运行 `examples/first-task/configure.py`，不混用其它 config 目录**：

- `sandbox.json` 的 execution scope 是 `example/code/code-job/codex`，镜像是 `CODE_TASK_IMAGE`，模型固定 `gpt-5.5`，gateway_ip 是刚取得的 Service IP。
- `worker.json` 和 `turns.json` 同一作用域；Worker 只做授权和数据交接，配置没有 native CLI、Skill、上游 key 或本地执行策略。
- `platform.json` 包含单副本平台、PVC 与同一个 ServiceAccount 的追问 RBAC。
- `initial-job.json` 名称为 `first-code-task`，与追问使用同一份数据 Worker Pod spec。

代码 profile 有部署方固定的最终检查：

```json
"code": {
  "check_argv": ["/usr/local/bin/python3", "-I", "-m", "unittest", "discover", "-s", "tests", "-v"],
  "max_output_bytes": 65536
}
```

该路径来自选定 `python:3.13-slim-bookworm` 镜像；检查在分配的项目根执行。示例测试自己将 `src/` 加入 Python 路径，所以 `-I` 仍可导入示例模块。原生 CLI 完成修改后，适配器在同一 guest 独立实际运行这条固定命令，使用净空环境、原期限和 stdout/stderr 共用上限。SaaS 不能选 argv、模型、环境、工具、权限、网络或镜像。

## 4. 签发三份相同作用域凭据并部署

凭据两小时有效，部署耗时超过有效期时由部署者重新签发并更新对应 Secret。`issue` 不会自动创建 signing.key，所以第一节的 `init` 不能省略。

```sh
./bin/agentmoor issue --data "$CODE_TASK_DIR/private/issuer" \
  --tenant example --project code --runtime code-job --adapter codex \
  --submit --ttl 2h > "$CODE_TASK_DIR/private/submit-token"
./bin/agentmoor issue --data "$CODE_TASK_DIR/private/issuer" \
  --tenant example --project code --runtime code-job --adapter codex \
  --write --ttl 2h > "$CODE_TASK_DIR/private/upload-token"
./bin/agentmoor issue --data "$CODE_TASK_DIR/private/issuer" \
  --tenant example --project code --runtime code-job --adapter codex \
  --execute --ttl 2h > "$CODE_TASK_DIR/private/execute-token"
kubectl -n agentmoor create secret generic agentmoor-signing \
  --from-file=signing.key="$CODE_TASK_DIR/private/issuer/signing.key"
kubectl -n agentmoor create secret tls agentmoor-tls \
  --cert="$CODE_TASK_DIR/public/tls.crt" --key="$CODE_TASK_DIR/private/tls.key"
kubectl -n agentmoor create secret generic agentmoor-model \
  --from-file=api-key="$CODE_TASK_MODEL_KEY_FILE"
kubectl -n agentmoor create secret generic agentmoor-worker-token \
  --from-file=token="$CODE_TASK_DIR/private/execute-token"
kubectl -n agentmoor create configmap agentmoor-public-ca \
  --from-file=ca.crt="$CODE_TASK_DIR/public/ca.crt"
kubectl -n agentmoor create configmap agentmoor-worker \
  --from-file=worker.json="$CODE_TASK_DIR/config/worker.json"
kubectl -n agentmoor create configmap agentmoor-platform \
  --from-file=sandbox.json="$CODE_TASK_DIR/config/sandbox.json" \
  --from-file=turns.json="$CODE_TASK_DIR/config/turns.json"
kubectl apply -f "$CODE_TASK_DIR/config/platform.json"
kubectl -n agentmoor rollout status deployment/agentmoor --timeout=120s
```

`--submit` 给 Read/Submit；`--write` 给 Read/Write；`--execute` 给 Worker Read/Write/Execute。SaaS 只拿前两份 token 和公开 CA，Execute/签名私钥/上游 key 不交给 SaaS 或 guest。平台与模型密钥留在受信 Deployment；guest 只拿本次 run 限权能力。默认单副本 SQLite 数据在 `agentmoor-data` PVC，不能改成无持久卷的临时平台。

若 PVC Pending，修复 StorageClass；若平台失败，查看 Deployment 日志和生成配置。Service 路由可能晚于 rollout Ready；连接拒绝先检查 EndpointSlice，证书错误修复 CA/证书。不要关闭 TLS、隔离或换成本地/runc 回退。

## 5. 启动首轮 Job，再由 SaaS 上传并连续修改

首轮没有自动调度器，必须创建这个 Job。它最多等待十分钟接收首轮提交，追问再由平台自动创建独立 Job。

```sh
kubectl create -f "$CODE_TASK_DIR/config/initial-job.json"
kubectl -n agentmoor get job first-code-task
```

在另一个部署者终端保持端口转发；TLS 仍在平台端验证：

```sh
kubectl -n agentmoor port-forward service/agentmoor 7401:7401 --address 127.0.0.1
```

本例的源码 tar、SaaS 脚本和配置生成器在本地固定 checkout 中。**第二节镜像构建上下文只包含 go.mod/go.sum、cmd、internal、install_native.py、install_assets.py 和公开 CA，不包含 examples/code-task、deploy 模板或 SaaS 客户端。** 不要尝试从运行镜像调用示例脚本。独立 SaaS 可以取得公开 `client.py`、同版本 `examples/client_state.py`（放在脚本旁）和示例项目，并单独保存两份作用域 token 和公开 CA；不能复制整个 CODE_TASK_DIR。

下面仍在该 checkout 根运行。tar 是未压缩格式，根只包含 `src/` 和 `tests/`；不含 `.git`、`.codex`、`.env` 或平台文件。输出目录必须不存在。

```sh
tar -C examples/code-task/project -cf "$CODE_TASK_DIR/public/project.tar" src tests
python3 examples/code-task/client.py \
  --endpoint https://localhost:7401 --ca "$CODE_TASK_DIR/public/ca.crt" \
  --token-file "$CODE_TASK_DIR/private/submit-token" \
  --upload-token-file "$CODE_TASK_DIR/private/upload-token" \
  --task code-job --source-tar "$CODE_TASK_DIR/public/project.tar" \
  --instruction 'Fix total_cents so both existing tests pass. Preserve the original tests.' \
  --follow-up 'Treat None as an empty input. Add a new test and preserve earlier behavior.' \
  --follow-up 'Accept integer strings including negative refunds. Add a new test.' \
  --output-dir "$CODE_TASK_DIR/downloads"
```

客户端只使用公开 HTTPS：用 Write 凭据 POST `/v1/changes`、PUT bytes、POST commit 得到固定 workspace 引用；用 Submit 凭据 PUT `/v1/tasks/code-job`（`code-turn.v1` + `initial_workspace`），GET 轮询和固定版本下载；使用上一轮固定收据中的完整 checkpoint，并在提交前核当前版本，以同一 `session_id`、预先保存的 UUID 和 `expected_parent` PUT 两条 `/turns/<UUID>`。SaaS 不调用 claim/finish、模型或 Kubernetes，不传 native 命令。

成功有 `round-0`、`round-1`、`round-2`。每轮保存 record、`delivery.tar`、`workspace.tar`、`session.tar`，并只解开四槽 `changes.patch`、`tests.json`、`tests.stdout`、`tests.stderr`。客户端核下载 SHA 和封包，不执行下载项目。请检查修复、原测试保留、新增测试以及 tests.json 的实际原生账本和独立最终 check exit0；模型说“通过”不等于真实 check 结果。

一个 scope 只有一个不可变首轮任务；不要重新运行本例来替换原任务。需重复演练时，部署者须为新 runtime 在 sandbox/worker/turns、所有凭据和 client --task 中一致替换，不能只改客户端 URL。

## 6. 失败、取消和支持范围

- `queued/running` 继续等；`succeeded` 才读成功 checkpoint。409 不能笼统当“继续等待”，先查任务状态/immutable request/资产或父 checkpoint 冲突。
- 完整失败会下载独立 `diagnostics.tar` 五槽：receipt.json/check.stdout/check.stderr/native.stdout/native.stderr，不成为成功工作区或 checkpoint。预检 phase/reason 帮助区分模型、项目和历史拒绝；中断未完整封包时明确 unavailable。
- 断网或客户端超时后，用 `--resume "$CODE_TASK_DIR/downloads"` 及原作用域 token/CA 沿原 UUID 补齐结果；初始上传未完成才需要 upload token。不会重跑已接受的请求，冲突也不会覆盖。见[完整恢复用法](client-resume.md)。网络中断不自动取消服务端执行；取消用 Submit 的公开 POST task/turn `/cancel` 并等待终态，停止证明由部署者确认。
- 首轮失败修好配置后分配新 scope；追问失败从最近成功 checkpoint 发新 UUID。失败草稿不参与恢复，旧固定版本仍可下载。

首版支持最多256 regular文件、单文件8MiB、合计32MiB，UTF-8文本修改、patch最多8MiB。原 tests 文件 bytes/mode 不能删改，允许新增；拒绝符号链接、`.git`、`.codex`、`.env` / `.env.*` 及不支持的路径字符。`AGENTS.md` 原字节可保留，但自动读取项目规则关闭。patch/清单排除 out 和测试缓存，不代表整个 tar 每个字节可由 patch 重建。

仅支持分配项目根内的同步 exec/patch；未知工具、未完成动作、错误父历史和预算越界拒绝。异步 write_stdin、交互及子目录 cwd 属 INT119 后续。固定内层 danger-full-access 不是隔离证明；唯一生产路径是已验证外层 gVisor。固定 check 是同 guest 的实际观察，不是任意客户代码正确性的证明；独立 gVisor oracle 是另外的合成验收。

## 7. 清理本例专用资源

先确认所有回合终止，活动任务先公开取消并核真实停止；失联按停止证明流程处理，不能强拆 finalizer。保存下载与验收证据后停止端口转发。以下只用于本例专用部署，不清理共用业务资源：

```sh
kubectl -n agentmoor delete job first-code-task --ignore-not-found
kubectl -n agentmoor delete jobs -l agentmoor.io/turn
kubectl -n agentmoor delete deployment agentmoor
kubectl -n agentmoor-sandboxes get pods
```

确认 guest 安全清理后，按是否保留数据决定删除 PVC；删除会触发 StorageClass 回收，先备份会话、签名密钥和配置。没有通过公开资产 DELETE 清空数据的步骤。

```sh
kubectl -n agentmoor delete service agentmoor
kubectl -n agentmoor delete configmap agentmoor-platform agentmoor-worker agentmoor-public-ca
kubectl -n agentmoor delete secret agentmoor-signing agentmoor-tls agentmoor-model agentmoor-worker-token
kubectl -n agentmoor delete rolebinding agentmoor-turn-jobs
kubectl -n agentmoor delete role agentmoor-turn-jobs
kubectl -n agentmoor delete pvc agentmoor-data
```

集群 runsc、RuntimeClass、PriorityClass、NetworkPolicy、前置 RBAC 和命名空间由部署者决定保留。本例不自动删除它们。私有 CODE_TASK_DIR 包含密钥/token，按部署方规则安全处理；不要推送到仓库/镜像或交给模型。

## 实际验收与源码

`471a979` 已通过 `make fmt`、`make check`、`make demo`、固定 Codex 原生会话往返和真实代码三轮往返。独立 Linux ARM64/gVisor 代码验收完成 7 个 native guest 和 4 个独立 oracle guest：

- 三轮修复后，再从取消前的成功版本完成一轮恢复；每次使用新的 Pod/HOME/工作卷，原 Session 和旧字节前缀保持。
- 四份下载 patch 在独立的新 gVisor Pod 应用，核源码字节、文件模式、原测试和额外断言；oracle 实际拒绝访问网关、平台 API 和 Kubernetes API。
- 最终测试失败、删除原测试均不推进成功 checkpoint，完整诊断可按原作用域下载；执行中取消耗时 1.646 秒，原 checkpoint 不变，取消诊断未形成完整包，明确缺省。
- 7 个 native guest 与 4 个 oracle 均核 Pod 删除、CRI 非 Ready 和无存活 runsc/Sentry/Gofer/shim。另有 26 个实际网关上游请求；上游捕获是网关规范化后的 body，SSE 的 server-write 记录不能单独代替原生消费证明。

同一执行源码的旧 Codex 报告/Skill/文本 ALL 14 guest 通过；八 Agent 普通受信文本矩阵通过 32 检查、16 次新 Pod 追问及八个活跃取消。普通文本矩阵不替代强隔离或其他 Agent 的代码编辑验收；当前 `code-turn.v1` 只注册 Codex。

[公开源码、结果和清理索引](evidence/codex-code-workflow-2026-11-29.json)保留两次历史失败：`884df759` 首轮上传字段缺失，0 native；`3afe834` 首个 gVisor 原生账本被拒，1 native / 0 oracle，当时未保留完整原件。后续独立可信 Linux 探针实际证明 `/usr/bin/bash` 规范化差异，修复后重新验收；不把普通容器探针重标为 gVisor，也不补造旧失败现场。

本地初始化、严格 TLS 证书校验、三类凭据签发和五份公开配置生成另有数据路径演练；生产仓库 push/pull、实际供应商模型和 Linux x64 执行未验证。SDK 仍为 0.x；新接口暂属源码预览，旧发行标签不改写。现有 first-task 的 `944bd45` 文本演练不代替本项，文档提交也不替换实际执行源码。
