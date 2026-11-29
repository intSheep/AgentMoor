# Linux 集群的隔离执行提供方

本页描述 `kubernetes-gvisor.v1` 的部署契约。`19d0d5b` 已完成生产提供方的真实 Codex 文件、固定 Skill、取消及 guest 丢失集群验收；`4ce08cf` 另通过隔离文本三轮。两者使用私有 CA TLS 和脚本模型。[实际结果与范围](#2026-11-27-实际验收)；真实模型调用按用户安排后补。

## 部署方先准备的边界

控制面、可信 Worker 和不可信 Pod 分开。控制面持有 Kubernetes 身份、平台私钥和上游模型密钥；Worker 持有自己范围的 Execute token 和发布 journal；guest 只得到本次输入、输出、模型三种短期能力。guest 的原生命令、客户代码和第三方 Skill 都按不可信程序处理。

首版要求部署方管理 Linux Kubernetes 节点，安装已经验证的 gVisor `runsc`/systrap、官方 containerd **2.4.2** 和执行 NetworkPolicy 的 CNI。当前参考组合使用 Kubernetes 1.35、gVisor `release-20261123.1`、Calico 3.33；其他组合需独立复验，不能把某个 RuntimeClass 名称当作实际沙箱的证明。[gVisor 可行性](gvisor-feasibility.md) · [文件系统要求](native-guest.md)

旧 containerd 2.2 在 pause 先于 guest 删除时会漏发最后一次 Shutdown，已实际复现管理进程在 Pod/CRI 消失后残留。官方 2.4.2 包含[每次任务删除后发 Shutdown 的修复](https://github.com/containerd/containerd/commit/402eb3166e088938090c759965f2ea7a3bbf22d4)；参考探针在新节点上按 2.2→2.3.7→2.4.2 逐 minor 升级并保留元数据验证。它不是已有生产集群的自动升级器。生产部署须事先完成节点配置和验收，不使用额外的特权回收器弥补旧运行时。

- 节点的 runsc 配置必须有 `overlay2 = "all:memory,size=512m"`，并保留只读根、公开 CA 和只读能力挂载。512 MiB 是每个可写挂载的 overlay 上限，不是额外的内存预算；Sentry、匿名内存和文件写入仍需一起受实际 cgroup 限制。
- 首版禁用 guest 的 swap，节点按 `NoSwap` 配置，并检查真实 Sentry/Pod 的 cgroup 及父层，不能只看 Pod 的 `memory` YAML。使用嵌套 Docker 测试节点时，父容器 `--memory-swap` 与有限的 `--memory` 相同才禁用 swap。[Kubernetes swap 管理](https://kubernetes.io/docs/concepts/cluster-administration/swap-memory-management/) · [Docker 资源约束](https://docs.docker.com/engine/containers/resource_constraints/)
- 节点 kubelet 设置 `podPidsLimit: 256`；guest 启动器在任何原生版本探测、导入或执行前，另设不可提升的 **64** 个虚拟进程/线程硬上限。gVisor 的虚拟任务还需要 Sentry/sysmsg 等宿主任务，不能将两种计数一对一换算。实际 fork 负例须证明 guest 到限拒绝，且宿主 `pids.events` 和 OOM 计数未先增加；旧的宿主 128 额度会先耗尽，不是合格的 guest 64 验收。
- 先应用并实际验证 [sandbox-network.yaml](../deploy/kubernetes/sandbox-network.yaml)，再运行任务。只有专用模型/能力网关 TCP 7443 可达；主 API 7401、Kubernetes API、其他租户、metadata、外网和 DNS 不开放。NetworkPolicy 的执行依赖具体 CNI。[Kubernetes 说明](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
- 安装 [sandbox-rbac.yaml](../deploy/kubernetes/sandbox-rbac.yaml)，将受信控制面的 ServiceAccount 绑定到沙箱 namespace 的 `pods get/create/delete`。它不需要 guest 的 exec、日志、Secrets、TokenRequest 或 RBAC 权限；与可选追问 Job dispatcher 的权限分别配置。
- 按专用节点容量设置 [sandbox-quota.yaml](../deploy/kubernetes/sandbox-quota.yaml) 的 Pod 数、`count/pods` 对象数和 CPU/内存额度；网关的流并发限制不能代替 Pod 配额。`count/pods` 保留计算 PhaseFailed 但尚未确认停止的对象，不能据此承诺跨节点物理总额度或 HA。达到额度时 Kubernetes 拒绝创建，不重置原 attempt 或重新运行旧任务。另给容器运行时和 kubelet 配置有限日志轮换，生产关闭 runsc debug；探针的调试日志仅用于专属临时节点。

节点、CNI、镜像、证书与上述约束属于受信部署配置。新集群要复验实际允许/拒绝流量、运行时进程和资源耗尽，不能只检查 YAML 是否存在。运行前的两个固定连接探针仅能发现常见缺配；它们不能证明所有 IP、端口或未来策略变更都安全。

## 控制面配置

复制并填写 [sandbox-deployment.example.json](../deploy/kubernetes/sandbox-deployment.example.json)。占位符会被拒绝，必须替换成真实镜像 manifest SHA-256、网关 Service ClusterIP、固定模型及上游地址。镜像预装指定原生 CLI、AgentMoor、公开网关 CA；Codex 的模型 HTTPS 也必须信任该 CA，例如在构建镜像时安装到系统信任库。TLS 私钥和上游模型 key 不放进镜像。

每个 profile 的四维 `scope` 对应一个固定分配。执行镜像、RuntimeClass、可执行文件、模型、资源和网络 canary 都由部署配置决定；HTTP 请求不能覆盖。模型 profile 的 scope、模型 ID 和执行指纹由配置加载器从执行 profile 派生，预算或并发缺失时拒绝启动。

```sh
agentmoor serve --data /var/lib/agentmoor \
  --auth-policy /etc/agentmoor/auth-policy.json \
  --listen 0.0.0.0:7401 \
  --tls-cert /etc/agentmoor-tls/cert.pem \
  --tls-key /etc/agentmoor-tls/key.pem \
  --sandbox-config /etc/agentmoor/sandbox.json
```

沙箱模式强制 TLS 和两个不同的固定端口。两个 listener 必须都成功绑定后才开始提供服务；一个退出会一起关闭。主 API handler 不挂到 guest 网关端口。网关的 Service 同时发布 7401/7443，保留原端口并指向同一个控制面 Pod；NetworkPolicy 只允许 7443。guest 以固定 HostAlias 访问网关，不需要 DNS。

in-cluster Kubernetes 地址、公开 CA 和可轮换 SA token 默认来自标准 ServiceAccount 位置。集群外运行控制面时，配置明确的 Kubernetes HTTPS origin、CA、token 文件，以及 guest 看到的实际 Kubernetes Service `IP:port` canary。生产加载器总是为 guest 生成两个 canary，不能关闭；TCP 拒绝、错误路由、调用取消或 TLS 失败都不算隔离成功，只有有效网关 TLS 正例和两个实际超时拒绝才放行。

配置在启动时冻结；活跃执行及尚未发布的输出完成前，保留原 profile。重启只核对已有执行，不重置 create fence、预算、claim 或原 deadline。模型 key 文件可以在同一路径原子轮换，不重置已花预算。[持久围栏](sandbox-execution-intents.md) · [模型预算](sandbox-model-budget.md)

### Pi 1.7.0

Pi 适配器 0.2.0 复用同一 gVisor 提供方、固定输入和停止证明。部署 profile 的 `execution.scope.adapter` 设为 `pi`，镜像保留完整官方发行目录，`runtime_executable` 指向其中的绝对程序路径；需要文件任务时，`file_tool` 指向镜像内受信部署选择的 stdio MCP 程序。工作区或任务不能选择这个程序。

Pi 模型上游使用 `model.upstream_url: "https://<部署方模型服务>/v1/chat/completions"`。协议由已注册适配器的能力固定，不能由任务选择；错误协议路径在启动时拒绝。guest 仅拿到本轮 gateway capability、固定模型、公开 CA 和输出预算，原生 Pi 使用自己的私有 `models.json` 与 MCP/Skill 配置。共享模型 key 仍只在外部网关读取。

`execution.model_max_tokens` 可收紧模型输出上限，必须不大于 `model.max_output_tokens`；网关对所有协议执行这个较低上限。Pi 省略时使用 `model.max_output_tokens`，Codex 旧配置省略该字段保留原 profile 身份。改变部署 profile 应按新的固定分配处理，不修改已运行任务的期限或预算。

Pi 文件模式只开放原生 `read` 与固定 `report.render`，通过显式 pins 读取原始 Skill 并让工具执行包内脚本。文本模式继续关闭工具并拒绝 pins。原生事件、实际工具结果、新普通文件和最终 settled 都必须成功；模型只回答 done 不算交付。[Pi 配置与专项复验](pi-adapter.md)

### OpenCode 1.19.6

OpenCode 适配器 0.4.0 的 `execution.scope.adapter` 为 `opencode`，`runtime_executable` 指向固定 image 内的原生程序。image 还须预装校验过的 rg 15.1.0 和公开网关 CA；需要文件任务时，`file_tool` 指向部署选定的 stdio MCP。原生程序使用内置 compatible provider 和私有配置，模型上游固定为 `https://<部署方模型服务>/v1/chat/completions`；token 上限按同一 Chat 协议规则收紧。不能直接套用受信文本入口的内置 OpenAI/Responses 配置。

文件模式只启用固定 `report_render` 和显式 pin 的原生 `skill`；项目配置、外部 Skill 与外部插件关闭，npm 安装使用离线模式，受信网络策略禁止访问外网补依赖。原始 export JSON 不转换格式；导入前拒绝重复或异属记录，导入后立即导出并逐值核对原始消息，再执行新回合。单条原生导入/接续 JSON 最大 32 MiB，超限明确拒绝。文本模式不启用工具并拒绝 pins。[OpenCode 详细配置、升级与复验](opencode-adapter.md)

### Claude Code 2.1.330

Claude 适配器 0.4.0 的 `execution.scope.adapter` 为 `claude-code`，image 内固定官方 CLI、公开网关 CA 及部署者选择的 `file_tool`。上游固定为 `https://<部署方模型服务>/v1/messages` 或精确 `?beta=true`，协议为 `messages.v1`。guest BaseURL 使用网关 origin，原生程序自行添加 `/v1/messages?beta=true`；共享 key 只在可信网关以 `X-Api-Key` 使用，guest 仅持本轮 Bearer capability。

文件模式只开放 `mcp__report__render`，一个显式 pin 通过私有 plugin slash command 原生展开；多个 pins 明确拒绝。文本关闭工具和 pins，typed 分配不继承宿主模型凭据。原始 JSONL 在执行前验证并冻结，恢复后必须保留完整原字节前缀；实际工具错误、外来 parent、额外 assistant 分支或未完成结果均拒绝。单条 transcript 最大 32 MiB。[Claude 配置与复验](claude-adapter.md)

## 可信 Worker 配置

参考 [sandbox-worker.example.json](../deploy/kubernetes/sandbox-worker.example.json)。配置必须同时指定 `execution_policy: "untrusted-isolated.v1"` 和 `isolated_provider: "kubernetes-gvisor.v1"`，使用 HTTPS，省略 `runtime_cli`、`sessions`、`native_sessions` 和 `artifact_session`。版本约束可选，但必须与内置适配器验证过的固定版本一致。凭据文件和 StateDir 留在可信 Worker 的挂载中。

Worker 按原私有 attempt 领取并交接任务，经专用 API 等待封存结果、受信运行时报告同一 guest 正常停止，并按 UID 确认 API 对象已删除后，下载和校验整包。它不探测、启动、导入或导出宿主原生 CLI；仅在新目录恢复数据，验证产物后复用原冻结发布 journal。成功发布以后仍通过原 `finish` 协议提交 checkpoint，服务端也独立检查 guest 停止证明。

取消或失败先撤销本次能力并请求删除原 Pod。平台 finalizer 保留对象，直到得到原 guest 的有效停止证明，再确认 API 删除；从未调度的 Pending 有单独的精确 CAS 路径。GET 404、PhaseFailed 或 NodeReady 本身都不代表程序停止；缺少证明时保持未知，不发送成功的取消 ACK，任务可继续显示 `cancelling`。控制面后台继续核对，不改写旧 checkpoint 或延长原 deadline，也不自动换节点重跑。证明与对象删除是两个事实，不由此推导所有宿主 PID/资源均已释放。[实际节点失联反例、修复与旧记录迁移边界](node-loss-cleanup.md)

空策略及 `trusted-local.v1` 仍用于受信开发；普通原生导入/导出是独立的受信维护操作。本提供方不自动扩展到其他 CLI，不宣称生产 HA、硬件虚拟机边界或任意系统调用兼容。

## 复验命令

先按本页准备 Linux/Docker、Go、Python 3.12+、kind、kubectl、curl 和 OpenSSL。输出路径必须尚不存在，父目录必须已存在：

```sh
PROVIDER_OUTPUT=/absolute/new/file-skill.json make test-k8s-sandbox-provider
PROVIDER_OUTPUT=/absolute/new/text.json PROVIDER_SCENARIO=text make test-k8s-sandbox-provider
QUOTA_OUTPUT=/absolute/new/quota.json make test-k8s-sandbox-quota
```

`GVISOR_SECURITY_BUNDLE`、`GVISOR_SECURITY_CALICO_MANIFEST` 和 `GVISOR_SECURITY_CONTAINERD_CACHE` 可复用已下载的固定依赖；每次仍核对固定摘要。`make check` 另执行模型、Skill 证明和配额夹具的离线正反例，不启动供应商 CLI 或集群。

## 2026-11-27 实际验收

干净源码 `19d0d5b40a48226402768f49d49228f9845901a3` 的 [production SaaS 探针](../tests/kubernetes/sandbox_provider_smoke.py) 退出 0。它实际启动 `serve --sandbox-config`、独立 TLS 能力/模型网关、固定 Pod controller、data-only Worker 和 Linux Codex `0.171.0-alpha.13`；SaaS 只用公开 HTTP 提交、下载、验算和写入独立业务数据库。模型服务使用随机合成共享 key，仅挂给可信控制面/模型服务，guest 镜像只带公开 CA。此次存储是 SQLite/本地对象，不将此前的 PostgreSQL/S3 组件结果当作同一组合通过。

| 实际检查 | 结果 |
| --- | --- |
| 文件与固定 Skill | 各三轮、每轮新 gVisor Pod；同一原生 Session ID 接续，旧固定字节可读，业务金额独立验算。Skill 来源 head 升为 v2 后仍实际执行原 v1 的脚本/参考文件，包成员原 SHA 保持。 |
| 原生执行与运行时 | 共 10 个不同 Pod UID、10 个独立 nonce，每 Pod 真正 `exec` 计数为 1；实际 CRI sandbox 和同归属 Sentry 关联。官方 containerd 2.4.2、runsc/systrap、Calico 3.33；guest RLIMIT_NPROC 软硬均 64，kubelet PodPidsLimit 256，专属父节点内存 4 GiB、实际 `memory.swap.max=0`。 |
| 不可信 Skill | 三轮均在原生 Skill 脚本中生成独立 proof。九个私有路径不可读，包括实际控制面 `/tls/key.pem`、`/signing/signing.key` 与模型 `/model-tls/key.pem`、`/model-auth/key`；平台/Worker/AWS/PG/Kubernetes 凭据环境缺失。API 7401 和 Kubernetes 443 实际连接超时，镜像中 mode 0666 文件写入返回 EROFS。MCP 子进程的模型 key 环境实际为空；未保存能力值。 |
| 执行中取消 | 活跃工具已写入同步标志后取消，1.247 秒确认；删除完成后才结束，旧 checkpoint/字节不变，新 UUID 从旧会话恢复且未带回未发布草稿。 |
| 精确 guest 丢失 | 对实际活跃 Pod UID `d54c4351-2f7b-4235-8062-1106b32df5fa` 发带 UID 前置条件的 DELETE；回合失败，无成功资产/新 checkpoint，原 deadline 不延长。原 UUID 重投两次仍失败且没有新 guest；新 UUID 从旧会话恢复，脏文件不在恢复内容中。 |
| 每个 workflow 的物理删除 | API 中原 UID 已不存在，并独立等待没有同归属 Sentry/gofer/shim 和 Ready CRI。Stopped CRI 历史另列，没有强删运行进程来制造通过。最终专属节点和镜像标签已删除。 |

[原始 JSON](evidence/sandbox-provider-2026-11-27.json) 保留 812,490 原字节，SHA-256 为 `b38e107336a7b0ca88949cdb0859474279cd9ab2b0e00660762c9045850b84dc`，含 Pod/CRI/进程归属、十次原生计数、三份九路径 proof 和各轮固定引用。实际私有挂载的存在由独立[只读可信 Pod/Service 观察](evidence/sandbox-provider-trusted-mounts-2026-11-27.json)佐证：未读取 Secret 内容，保存前删除所有 annotations/managedFields。全部已提交证据扫描无 `sbx1.` 能力值和私钥 PEM。[证据索引、原日志摘要与限制](evidence/sandbox-provider-index-2026-11-27.json)

独立的[合成 Pod 配额探针](../tests/kubernetes/sandbox_provider_quota.py)也在同一源码的新专属集群通过：restricted namespace 配 `pods=1`，首个固定 sleep Pod 创建返回 201，并实际关联 gVisor/Sentry；第二个同请求返回 403，查询 404，无 UID、无 CRI。删除首个后 quota used 回到 0，真实进程自然消失；仅之后清理 stopped CRI 历史。这是 Kubernetes admission 并发配额证明，未声称两个 SaaS 原生任务并行成功。[原始配额证据](evidence/sandbox-pod-quota-2026-11-27.json)

同一干净 `19d0d5b` 的 `make fmt/check/demo` 与完整四 CLI `make test-k8s` 均退出 0；四 CLI 原生取消约 3.7/3.0/3.0/3.8 秒，两次自动新 Pod 追问及首轮/追问取消通过，专属集群已删除。该四 CLI 矩阵仍是默认受信文本路径，不能代替隔离文本或其他 CLI 隔离验收。[命令、日志 SHA 与退出码](evidence/sandbox-provider-regressions-2026-11-27.json)

### 隔离文本回合补充

干净源码 `4ce08cf815581dfc5d31820aed3756e8ee5975ed` 的同一探针以 `--scenario text` 独立退出 0。专属 `text-job` 分配不配置 FileTool 或 Skill pins，data-only Worker 通过生产交接 API 执行。SaaS 首轮给随机 CSV，第二轮只给确认码，第三轮只给新校验码；三个新 gVisor Pod 沿同一个原生 Session，独立验算原金额、前次确认码和本次校验码。每 Pod 原生计数为 1、RLIMIT 为 64，原生 Session 首条 ID 保持；11 份固定资产在后续轮次后重读，原字节未变。每轮独立观察原 UID 消失、无同归属 Sentry/gofer/shim 和 Ready CRI，专属节点与本次镜像标签已清理。[原始文本证据](evidence/sandbox-provider-text-2026-11-27.json)

可信观察者只读收集了三次实际上游请求的有界结构日志：`text.format` 与 `verbosity` 均未出现，也没有 MCP 报告工具；模型返回合法 named Responses SSE。没有改写原生请求、绕过生产网关或放宽校验，不能据此宣称支持任意 `json_schema`。[实际请求摘要](evidence/sandbox-provider-text-wire-2026-11-27.json)

前次 `24cf983` 的真实运行完成首轮和第一次追问后，夹具误选旧 `report.json`，本地验算失败；文本追问的主文件实际为 `row.spec.output` 指向的 `reply.txt`。该[原始夹具失败](evidence/sandbox-provider-text-fixture-failed-2026-11-27.json)保留，没有写成生产失败或通过。修正选择后才运行上述新节点复验。为避免每次重下 CLI，保留明确的 `agentmoor-validation-cache:provider-codex-0.171-alpha.13` 依赖缓存：位于加入本次公开 CA 前，不含本轮 CA/私钥/运行密钥；`docker build --cache-from` 仍按当前 Dockerfile/COPY 构建 AgentMoor，再生成新 CA child。清理声明只覆盖专属节点及本轮标签，不包括这个公开依赖缓存。

上述验收使用真实原生 CLI、脚本模型和合成业务/Skill，不证明真实模型质量、任意恶意程序不会逃逸、生产 HA 或全部系统调用兼容。其他 CLI 隔离路径、真实模型及 PostgreSQL/S3 与完整隔离提供方的组合分别验收；早期组件页所写“未接线”描述该页当时的独立组件范围，当前接线状态以本页为准。

最终合入主分支后的 `f1ec8c8` 再次通过 `make fmt/check/demo`，包含模型、Skill 证明与配额离线检查。已逐项确认 `cmd`、`internal`、`go.mod` 和 `go.sum` 与两份实际集群来源完全相同；没有把原集群测试改写成新的提交来源。[最终整合检查](evidence/sandbox-provider-integration-2026-11-27.json)

### PostgreSQL/S3 与 API 重建组合

`1afa1ea` 的真实隔离文本三轮已组合 PostgreSQL 18.7/S3，通过两次 API Pod 重建、检查点与旧字节保持、73 条运维审计链及原 UUID 重放。数据库凭据只进入可信 API；未回退 SQLite 或本地对象。API 正常重建、Worker SIGKILL 和节点失联分别保留各自证据，复验入口为 `make test-k8s-sandbox-persistent`。[命令、实际来源与边界](sandbox-persistent-acceptance.md)

## 2026-11-29：Pi 与 Codex 全场景

源码 `d20468ae9cd72f5ea4ea7e1747be10de91068200` 分别以 `PROVIDER_AGENT=codex`、`PROVIDER_AGENT=pi` 和 `PROVIDER_SCENARIO=all` 运行通过。每个 Agent 验证文件、固定 Skill、无工具文本各三轮：均以原生会话 ID 在三个不同 gVisor Pod 接续；连同执行中取消、guest 丢失/恢复和缺 pin 负例，各观察到 14 个真实 guest。Codex/Pi 的取消确认约为 1.264/0.946 秒。三轮 Skill 均实际运行包内脚本，核对旧 pin 字节、九个私有路径不可读、模型环境仅限权 capability 或为空、镜像写入 EROFS 和两条控制面网络超时拒绝。

运行仍为已固定的 Linux ARM64/containerd 2.4.2/runsc release-20261123.1/Calico 3.33 组合。停止和清理证据逐项关联原 Pod UID、CRI 与 Sentry；主动删除 guest 后保持原 deadline，未实等十五分钟自然到期。有限 canary 不代表任意逃逸证明，脚本模型也不代表真实模型质量。

本轮模型网关增加部署固定的 Chat Completions 协议；Worker、guest 与控制面只为明确声明隔离能力的适配器分配执行，其他现有 CLI 继续逐项验收。原生参数和 Skill 布局留在各自 adapter，可信 Worker 不运行 CLI。模型共享密钥留在网关外侧，guest 只接收本轮限权访问。

原生 Codex 的额外 CA 环境变量会切换 TLS 后端；独立普通 Docker 正反例重现了旧 CA-as-leaf 证书的兼容问题。本轮保留 Codex 原有系统信任路径，夹具另修正为真正 Root CA 和 CA:FALSE 叶证书，补齐 SKI/AKI，并在创建节点前执行严格链校验。`make check` 的真实回环 TLS 用正确 CA 成功、错误 CA 拒绝，未关闭证书验证。初始构建与证书失败均保留，不当作新的隔离通过。[完整证据及原始归档](evidence/pi-gvisor-execution-2026-11-29.json)

## 2026-11-29：OpenCode 全场景

固定源码 `7d0cb519fb527b20634404eaf73d6877420cab48` 的 `PROVIDER_AGENT=opencode PROVIDER_SCENARIO=all` 首轮通过，使用 OpenCode 1.19.6、rg 15.1.0 和脚本 Chat 模型。文件、固定 Skill、文本各三轮新 gVisor Pod，原生 ID、旧消息与固定版本保持；另验证执行中取消（约 1.261 秒）、精确 UID guest 丢失及恢复、原 UUID 重投不新建 guest、缺 pin 真实工具失败且无成功资产/checkpoint。三份 Skill proof 覆盖私有文件、凭据环境、只读根及两个控制面端口超时拒绝；文本另复读 11 份旧资产。

共 14 个真实 guest，各有实际 Pod/CRI/Sentry 及删除检查。最终专属节点、外部 fixture 和三个临时 image tag 经独立核实已清理，保留不含本轮 CA/密钥的 `agentmoor-validation-cache:provider-opencode-1.19.6` 公开依赖缓存；原有三个集群及节点身份保持。参考 Linux ARM64/containerd 2.4.2/runsc release-20261123.1/Calico 3.33 组合与有限 canary 的边界不变，未扩展为真实模型质量、任意逃逸、生产 HA 或自然到期验收。[适配器与本机反例](opencode-adapter.md)

同源码另完成完整六 CLI 的普通受信文本回归，24 组检查与 12 次新 Pod 追问均通过；不将该矩阵写成六个 CLI 均完成强隔离。[源码、原始日志、清理和范围索引](evidence/opencode-gvisor-execution-2026-11-29.json)

## 2026-11-29：Claude Code 全场景

固定源码 `15becb10f7e3f9512b6ec783e1571b902b48d56d` 的 Claude Code 2.1.330 `PROVIDER_SCENARIO=all` 通过。14 个实际 gVisor guest 完成文件、固定 Skill、文本各三轮，同原生 UUID 接续，取消约 1.591 秒；精确 UID 丢失后从旧 checkpoint 恢复，原 UUID 重投不创建新 guest，缺 pin 真实工具失败且无成功资产/checkpoint。三次 Skill proof 检查九个私有路径、限权凭据环境、EROFS 和 API/Kubernetes 超时拒绝；固定 v1 包不跟随来源 head 更新。

各 guest 的实际 Pod/CRI/Sentry、资源限制和物理停止清理均有记录；自有节点、外部 fixture 和临时镜像标签独立确认已删除，原有三个节点身份保持。仍使用同一 Linux ARM64 参考运行时、SQLite/本地对象、私有 CA 和脚本模型，不将本轮结论扩大为真实模型质量、生产 HA、任意逃逸或自然到期。[原生接线、拒绝反例与范围](claude-adapter.md)

同源码的 Codex、OpenCode 隔离 ALL 各另通过 14 个实际 guest，合计 42 个；完整六 CLI 受信文本矩阵另通过 24 组检查、12 次新 Pod 追问及全部取消。失败的依赖获取与构建缓存重试保留原来源；成功重跑使用原固定版本且不放宽 TLS 或断言。[完整来源、结果与原始/派生归档](evidence/claude-gvisor-execution-2026-11-29.json)

## 2026-11-29：Gemini 全场景

源码 `fc062b9` 的固定 Gemini CLI 0.70.0 / adapter 0.4.0 已完成 14 个真实 gVisor guest 全场景：文件、固定 Skill、文本各三轮同 UUID，取消（约 0.943 秒）、精确 guest 丢失恢复、原 UUID 重投和缺 pin 拒绝。新增 `generate-content.v1` 使用唯一原生 X-Goog-Api-Key 限权 capability，模型固定在受信 profile；共享 key 留在网关。

首次 Skill 空凭据环境覆盖失败及修复后完整重跑分别保留；原始会话/Skill 不改写，工具错误与成功摘要并存时拒绝结果。三份脚本 proof、CRI/Sentry 与停止清理、Codex/OpenCode/Claude 三协议回归及六 CLI 普通文本矩阵各有独立来源。[Gemini 配置、版本和范围](gemini-adapter.md) · [证据](evidence/gemini-gvisor-execution-2026-11-29.json)

## 2026-11-29：Kimi 全场景

源码 `7104f8e` 的 Kimi Code 2.8.1 / adapter 0.2.0 完成 14 个真实 gVisor guest：文件、原生单 pin Skill、typed 文本各三轮同 ID，取消约 0.938 秒，精确 guest 丢失恢复和缺 pin 拒绝。受信 guest 分配全新 ControlDir，保持逻辑 cwd；不从资产推导目录，也不回写原始会话。

原生 MCP 只接收运行级模型 capability；平台共享密钥留在网关。工具错误不能被 done / exit 0 掩盖。首次缺 pin fixture 必填参数遗漏的失败与实际 CLI 对照、修复后完整重跑分开记录；同提交另完成 Codex/Pi/OpenCode ALL 与六 CLI 普通文本矩阵。[来源、实际结果和原件/派生说明](evidence/kimi-gvisor-execution-2026-11-29.json) · [Kimi 范围](kimi-adapter.md)

## 2026-11-29：Gemini 0.4.1 Skill 完整性复验

源码 `3c339c7` 修复 Skill 摘要资源边界，真实 Linux ARM64/gVisor Skill 三轮同 ID 与缺 pin 拒绝通过（4 个 guest）；完整六 CLI 普通文本回归另通过 24 组检查、12 次新 Pod 追问。原 0.4.0 的 14-guest ALL 结果保留历史来源，本次不冒充另一次 ALL。固定 adapter_version 的部署更新为 0.4.1；CLI0.70.0、原生 Session 格式、限权模型与隔离配置保持。[源码、实际允许/拒绝与原件/派生说明](evidence/gemini-skill-integrity-2026-11-29.json)。


## 2026-11-29：Copilot 全场景与七 CLI 普通文本矩阵

`bbcaa1c` 的 Copilot0.1.0 / 官方npm固定CLI1.0.117首次完成14guest ALL：文件、原生单pin Skill和typed文本各三轮新Pod原UUID接续，取消0.627秒，精确guest丢失恢复、原UUID幂等和缺pin真实工具失败均通过。原生仅得到本run模型cap，MCP子环境验证Copilot/GH模型与账号变量不存在，原包执行前后长度分帧摘要保持。CLI0/done不能覆盖工具错误；实际CRI/Sentry、Skill允许/拒绝proof和每场物理清理独立核对。普通Worker直接执行仅文本，文件/Skill需要此隔离路径。

同一实现的OpenCode重试ALL14guest通过，取消1.269秒；其首次公开依赖构建900秒超时在应用guest启动前失败，原记录保留。r2流水线只重跑OpenCode，前两项普通Copilot/CopilotALL是明确复用已完成通过。

完整七CLI普通受信文本在独立 `b5c7f31` 通过28检查/14次新Pod追问及全部取消；source仅run.sh默认末尾加Copilot，其余739tracked输入相同。矩阵专属节点、七tag、五个legacy构建ID另核清理。它不宣称七种CLI在同一新source重跑ALL，也不是生产HA/任意逃逸/真实模型质量或Linux x64执行保证。[配置与准确范围](copilot-adapter.md) · [源码、清理及原始/派生索引](evidence/copilot-gvisor-execution-2026-11-29.json)。
