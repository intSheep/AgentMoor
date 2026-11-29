# 起步指南的维护者合成验收

这份说明对应[公开起步指南](first-task.md)，使用真实固定 Codex、平台、Worker、Kubernetes/gVisor 和一个**合成模型**。2026-11-29，第六轮在冻结源码 `944bd45eaa23c4172901c882f4262bbbccfab84e` 完整通过，见[证据索引](evidence/first-task-guide-2026-11-29.json)和[原始归档](evidence/first-task-guide-raw-2026-11-29.tar.gz)。之后的文档发布与 rebase 不代表重新执行了集群验收；真实模型质量没有结论。

验收驱动为 `tests/kubernetes/first_task_smoke.py`。它直接执行公开 `configure.py` 和 `client.py`，原样应用生成的 Deployment/PVC/RBAC 与首轮 Job；不调用旧 ProviderSmoke 的应用配置。它自己的 CA 字段与 SecurityProbe 的基础设施 CA 字段属于不同对象。`--check` 和以下局部目标仍只做离线拼接/证据验证，不能单独视为集群通过：

```sh
make test-first-task-smoke-local
```

再次实际执行前，从最新主分支 rebase、固定源码并取得独占测试时段。必须显式指定新建 owned 集群、两个审核过的构建基础镜像摘要和一个新的证据文件：

```sh
python3.13 tests/kubernetes/first_task_smoke.py --run-owned-cluster \
  --go-image "$FIRST_TASK_GO_IMAGE" --runtime-image "$FIRST_TASK_RUNTIME_IMAGE" \
  --bundle /absolute/verified/gvisor-bundle.tar.bz2 \
  --calico-manifest /absolute/verified/calico.yaml \
  --containerd-cache /absolute/verified/containerd-cache \
  --output /absolute/new/first-task-evidence.json
```

本机 kind 以 containerd 实际 manifest digest 装载公开 Dockerfile 的镜像，替代指南中的仓库 push/pull；这个差异会记入证据，不能据此声称验证过生产镜像仓库。原生命令仍是 `/usr/local/bin/codex`，没有计数 wrapper。可信观察者只执行无业务数据的网络与 `/proc` 诊断，确认实际镜像、一个有界 Codex 进程、可信侧相同目标可达，以及 guest 对控制 API/Kubernetes/模型端点均 TCP 超时。已观察到的边界违反会永久使本轮失败，不能被稍后的正常样本覆盖。

驱动把原始构建 stdout/stderr 保存在与 `--output` 同名的 `.artifacts/build.log`，构建失败时也保留；证据 JSON 记录路径、大小和 SHA-256。其他永久文件只从公开配置、证书和客户端结果的明确清单复制，不复制 scratch 的私有 key/token/kubeconfig；保全失败本身会使验收失败，但不会跳过 owned 集群清理。

客户端从启动就分别写入 `.artifacts/client-stdout.txt` 与 `client-stderr.txt`，超时也保留已收到的部分。日志读写或摘要计算出错时，次级错误单独记录，原命令退出码或超时仍作为主要失败原因。

可信侧网络基线也先保存原始两路日志和 `network-control.json`，然后才校验。测量包含实际容器读到的公开 CA 摘要、目标 IP/端口/SNI 与受限错误信息；它必须与本轮公开 CA 一致。guest 已完成的失败测量同样保留，不能只记录最后一次成功值。

Deployment Ready 与 Service 路由可达是分开的启动条件。首次提交前，驱动最多等待 60 秒，逐次保存 Service、EndpointSlice、平台 Pod 快照与原始网络测量；只对 TCP 连接阶段的拒绝或超时等待。完整的四目标正例通过后才创建首轮 Job；TLS 握手、CA、证书、目标不匹配及任何 guest 边界失败都立即终止。每次先前失败仍留在证据中。

## 已实现的专用模型

`tests/kubernetes/first_task_model.py` 是独立 HTTPS Responses 模型，不复用 ProviderSmoke 的业务分流。旧分流只把 `Group region,amount_cents CSV...` 识别为文本；公开指南的 `Total amount_cents...` 会进入文件模型。单独使用旧 `ReportModel` 也只会重复 totals，无法证明解释和合计这两个业务追问正确。

专用模型逐次读取**当前** `body.input` 中的原生消息，依次验证：

1. 首轮用户 JSON 的 `instruction` 与指南原样一致，`input` 是本次请求里的 CSV。模型重新求和，不读宿主工作区。
2. 第一条原样追问前，当前请求必须包含首轮 JSON 和与该 CSV 计算一致的旧 assistant 答复。
3. 第二条原样追问前，当前请求必须同时包含前两轮用户问题和正确旧答复。

只有结构正确的 Codex `environment_context` 作为原生环境信息跳过；未知业务问题、错误顺序、缺历史、重复 totals 冒充解释、工具调用/输出记录和隐式 `previous_response_id` 都拒绝。系统/developer 文本不能替代原始用户 CSV。模型不保存跨请求业务状态；短延迟和模型 ID、上游 synthetic key 是部署者固定的服务配置。

指南的三个业务答复精确为：

```text
east=98; west=31. east: 105 + (-7) = 98; west: 31 = 31.
east: 105 + (-7) = 98.
east + west: 98 + 31 = 129.
```

每次响应仅包含原生 Responses SSE 文本事件与 `response.completed`，不请求工具。固定诊断只记录轮次、CSV/答复摘要和已验证旧答复数，不输出凭据、请求正文或原生路径。

本地复验命令：

```sh
make test-first-task-model
```

它启动回环 HTTP 服务，检查实际状态码、SSE 终态、三轮业务答案及拒绝路径；另改动 CSV 数字验证从当前请求重算。它没有调用真实 CLI、Worker、模型账户或集群。Python 3.13 严格 TLS 的正确/错误 CA 验证是另一项独立本地检查，不能代替集群链路。

## 驱动实际执行链

驱动直接执行公开指南的配置链，不能调用 ProviderSmoke 的部署/业务方法来替代它：

1. 在新建且标记 owned 的 kind 集群复用 `SecurityProbe.prepare()` / `setup()` 安装固定 containerd、runsc、Calico 和参考节点约束。基础设施辅助夹具的通过不是本指南通过。应用部署仍用指南自己的 `agentmoor`、`agentmoor-sandboxes` 命名空间和实际 manifests。
2. 用指南更新后的原始 OpenSSL 命令生成短期 CA 和平台 leaf，并执行 `openssl verify -x509_strict -purpose sslserver`。另签发 SAN 为 `first-task-model.agentmoor.svc` 的模型 leaf；保留 SKI/AKI、CA:FALSE、serverAuth 等字段。模型 leaf 的私钥只挂可信模型 Pod；CA 私钥留驱动私有临时目录。先用 Python 3.13 strict 验证两份 leaf 的正确 CA 允许/错误 CA 拒绝。
3. 从固定源码按指南 `examples/first-task/Dockerfile` 构建真实镜像，只放公开 CA 和固定官方 CLI。不得加入模型 key、TLS 私钥、平台 signing key 或用于伪造原生执行的 wrapper。可以复用已校验的公开依赖缓存；实际应用镜像必须有可拉取或在 owned 节点正确导入的 manifest digest，并记录镜像摘要和 CLI 版本。
4. 将专用模型脚本作为可信模型 Pod 的只读 ConfigMap；使用包含 Python 3.13 的固定镜像，启动命令如下。这个 Pod 不运行客户代码。上游 synthetic key 用另一个 Secret，同时给模型 Pod 和可信平台；guest 不挂它。

   ```sh
   python3 /fixture/first_task_model.py --host 0.0.0.0 --port 8443 \
     --model synthetic-first-task --key-file /model-auth/key \
     --tls-cert /tls/tls.crt --tls-key /tls/tls.key --response-delay 8
   ```

   Service 为 `first-task-model.agentmoor.svc:8443`，模型 Pod 使用 `app: first-task-model`，不能使用网关的 `app: agentmoor`。guest 的 gateway-only NetworkPolicy 因此不会放行模型 Pod。夹具立即发送响应头和原生 `response.created`，再按 `--response-delay 8` 等待后续正文，给外部观察者时间抓取实际 CRI/Sentry；不改变业务答案或原生命令，也不超过网关等待响应头的上限。

   可信模型夹具显式处理 SIGTERM 并关闭 listener，Pod 宽限期为 5 秒；正常删除仍等待 API 确认对象消失，不使用强制删除。这个夹具的退出设置不改变 guest 的终止或物理清理要求。
5. 设置 `FIRST_TASK_MODEL=synthetic-first-task`，`FIRST_TASK_UPSTREAM=https://first-task-model.agentmoor.svc:8443/v1/responses`，模型 key 文件使用本轮随机 synthetic key。平台镜像的系统 CA 已含本轮公开 CA，因此原 `model.ca_file` 路径可验证该模型 leaf。按指南创建 Service，实际调用 `configure.py`，创建原有 Secret/ConfigMap，并应用渲染的 `platform.json`；不得重写 Deployment、PVC、RBAC 或 Worker Pod spec 绕过问题。
6. 等平台 rollout，检查 PVC Bound 且非 root 进程可写、同一个 SA 实际具有 guest Pod 与追问 Job 权限、API/网关端口及 NetworkPolicy 选择器正确。然后实际 `kubectl create -f "$FIRST_TASK_DIR/config/initial-job.json"`。这个首轮 Job 必须来自生成器，不能假定已有 `produce` Job。
7. 在执行客户端之前启动只读 guest 观察线程。观察应用命名空间的新 guest UID，在仍运行时通过 `SecurityProbe.runtime(namespace, name)` 获取实际 CRI sandbox 和 systrap Sentry，保留真实 `--overlay2=all:memory,size=512m`、进程与网络探针证据，并记录资源和只读根目录配置。不能仅保存 RuntimeClass 字段。观察者不得修改 Pod、再次调用 Agent CLI 或提供业务数据。
8. TLS 转发公开 API，原样运行 `examples/first-task/client.py`，使用仅 Read/Submit 的凭据，下载三个回复和收据。客户端不访问模型、Kubernetes、claim/finish。驱动额外精确比对上面的三个业务答复；只看 HTTP 成功、相同 session 或摘要不够。
9. 核对一个实际首轮 Job 和两个不同的 `turn-*` Job，各自有不同 Worker Pod UID；恰好三个实际 gVisor guest UID。三个收据沿用同一原生 session，后两轮 parent checkpoint 及新固定引用正确；模型记录轮次 1/2/3 和 `prior_answers_verified` 0/1/2，业务答案与原始 CSV 一致。重复 UUID 不得再执行工具或 native；本例没有工具调用，模型输出也不得包含工具事件。
10. 下载第一轮固定版本在后两轮完成后仍逐字相同。等待 guest 停止与实际清理，不删除 finalizer 伪造成功；执行指南清理并验证 owned 节点无遗留 guest Sentry/CRI，再清理 owned 集群、镜像标签和私有临时目录。

最终证据应同时保存源码提交、模板/渲染配置摘要、真实 Job/Pod UID、CRI/Sentry/网络证明、三个下载收据与业务校验、模型固定诊断和清理结果。原始 Secret、Pod capability annotations、TLS 私钥、模型 key 和签名密钥不能写入公开证据。若失败，保留失败阶段与实际拒绝，不把本地 HTTP 检查或旧 ProviderSmoke 的结果代填成此次指南通过。

## 本次结果与历史失败

第六轮有三个不同的 Job、Worker Pod 和实际 gVisor guest；三个原生模型请求分别恢复 0/1/2 份旧答复，保持同一原生会话和原始 CSV。三个下载逐字匹配上述答案。每个 guest 都有匹配 Pod UID 的实际 CRI/Sentry、systrap、内存 overlay、镜像摘要、原生进程限制及网关允许/控制面拒绝探针。guest 停止后确认 Pod、活动 Sentry/gofer/shim 和 Ready CRI 都消失；可信模型的 PID 1 实际安装 SIGTERM 处理器，正常删除成功。独立清理核对确认 owned 节点、集群、镜像标签和辅助容器消失，原有三个集群的节点 ID 不变。

前五轮仍记为失败，不以最后成功覆盖：

| 轮次 | 保留的事实与边界 |
| --- | --- |
| r1 | 镜像构建失败，原构建 stdout/stderr 未保全，原因未知。之后独立诊断发现 legacy Docker 不支持 `COPY --chmod`，不能追认为 r1 原因。 |
| r2 | 可信网络校验失败，原始测量行未保全，具体原因未知。 |
| r3 | 原始测量显示网关/API 在 TLS 前连接拒绝；实际公开 CA 摘要正确，Kubernetes/模型正例可达。 |
| r4 | 测试夹具先等 8 秒才发响应头，冻结网关只等 5 秒；实际 Responses 502 用时 5.008540766 秒。重复首轮请求/BrokenPipe 不是成功交付。修复为先发原生 headers/created，再等正文，本地真实 HTTP 验证了 8 秒/5 秒条件。 |
| r5 | 三轮业务、历史、三个 guest 及 guest 物理清理通过；可信模型 Pod 的默认 30 秒宽限期撞上 30 秒删除等待，整轮仍失败。加入正常 SIGTERM 退出和有限宽限期后才跑 r6。 |

公开归档保留每轮结果和现存原始日志、公开构建/配置/证书/客户端文件、独立清理记录和测试源码快照。原生会话与工作区 tar 由冻结驱动通过公开 HTTP 下载、校验并检查内容；归档仅保留其摘要与检查结果，没有复制临时目录中的 tar、私钥或凭据。仓库 push/pull、多节点/高可用和真实模型质量不在此次结论内。
