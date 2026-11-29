# 不可信代码的执行边界

2026-11-27，产品决定：允许客户提交自己的代码和第三方 Skill，统一按不可信代码处理。它们可以读写分配给自己的工作区，不能因此得到平台身份、可信 Worker 状态、其他租户数据或宿主权限。

`trusted-local.v1` 开发路径会在 Worker 容器里直接启动原生 CLI。环境变量白名单、独立 HOME、`os.Root` 和非 root 用户各自有用，但这条路径仍共用 Worker 的进程权限和挂载，不能承载上述不可信执行承诺。`untrusted-isolated.v1` 已有独立的 `kubernetes-gvisor.v1` 提供方：生产接线、真实 Codex 文本/文件/Skill、新 Pod 接续、取消和 guest 丢失已通过限定集群验收；不可信 Skill 另实际检查九个私有路径、凭据环境、网络拒绝和只读根。它不是任意程序逃逸证明。[当前实际结果与限制](sandbox-provider.md#2026-11-27-实际验收)

## 必须分开的两侧

| 位置 | 持有内容与职责 | 不交给另一侧的内容 |
| --- | --- | --- |
| 可信控制面与 Worker | 授权、固定输入版本、恢复/校验、发布资产、维护操作身份与成功 checkpoint | 平台签名密钥、Write/Execute token、PG/S3 凭据、Worker journal/游标及其他分配状态 |
| 不可信执行区 | 本次原生 CLI、客户代码、第三方 Skill、自己的工作区和原生会话文件 | 不授予控制面身份、宿主挂载、其他租户目录或共享平台模型密钥 |
| 执行区外的模型网关 | 按租户/attempt 限权的模型访问、时限和取消 | 平台共享的上游模型密钥不放入 guest |

分离后，输入和输出必须有大小、路径、类型和摘要限制；guest 返回的数据再次校验，不能用它改写可信状态或选择任意宿主路径。Session 和 Skill 继续保留原生内容与格式。原生命令、会话识别及导入/导出规则仍由各适配器负责，不能在共用执行层拼装某一家 CLI 的参数。

执行策略属于受信部署配置。任务文本、模型回复或 Skill 不能把自己标成受信、选择可执行文件、改变 RuntimeClass 或扩大网络/挂载范围。本地直接执行保留给受信开发与批准工具；它不是不可信任务的退路。没有可用的隔离提供方、运行时或网络策略时必须拒绝运行。

## 首个参考运行时

2026-11-27 用户进一步确定：首版生产目标是可自行配置的 Linux Kubernetes 集群，部署方可以安装和配置 gVisor。先以 gVisor systrap 接入可复验后端；后续如果部署需要硬件虚拟机边界，再按节点条件接入相应提供方。gVisor 的系统调用隔离仍允许程序访问主动分配的文件和网络，因此不能把 Worker token 挂进沙箱后就认为它已被保护。资源上限与网络访问也需要各自的实际验证。[gVisor 安全模型](https://gvisor.dev/docs/architecture_guide/security/) · [平台条件](https://gvisor.dev/docs/architecture_guide/platforms/)

Kubernetes 的 RuntimeClass、Pod 限制、RBAC、网络策略与资源额度共同组成部署约束。普通容器限制或只有一份 YAML 不构成强隔离实证；须确认实际使用指定沙箱，并运行允许/拒绝流量与恶意程序探针。[Kubernetes 多租户说明](https://kubernetes.io/docs/concepts/security/multi-tenancy/)

## 需要逐项取得的证据

- 缺失或错误的隔离配置不能启动原生命令、领取任务、改写 checkpoint 或发布成功资产；禁止静默回退。
- guest 不能读取平台 token、可信 Worker 状态、其他租户数据或宿主文件；上游共享模型密钥不出现在 guest。
- 自己的必要代理可达；控制面、其他租户与 metadata 地址按策略拒绝。检查实际流量，而非仅检查标签或规则对象。
- CPU、内存、磁盘、并发与执行时间超限可判定；取消和实例丢失不会被误报为成功。
- 真实 Codex 文件与 Skill 工作流在沙箱运行，两个新 Pod 继续同一原生会话，旧版本、原 UUID 幂等、失败后的成功 checkpoint 保持原语义。其余 CLI 按同一矩阵逐个扩展。

凭据轮换和单凭据撤销属于独立防线。撤销阻止之后的鉴权请求，不会自动终止已接收的请求，也不撤销外部副作用。

2026-11-29，Pi 适配器 0.2.0 已在同一参考提供方完成文件、Skill 与文本强隔离；Codex 也在同一最终源码重新验收。两个 Agent 各 14 个实际 guest 的允许、拒绝、取消与清理来源见[多运行时验收](sandbox-provider.md#2026-11-29pi-与-codex-全场景)。其他 CLI 仍按固定版本逐个推进，未匹配隔离能力时继续拒绝。

同日，OpenCode 适配器 0.4.0 / CLI 1.19.6 在源码 `7d0cb51` 完成同一全场景验收：14 个实际 gVisor guest，文件、固定 Skill、文本各三轮原 ID 接续，取消、精确 guest 丢失后恢复及缺 pin 拒绝。原生导入前后直接核对原始历史，避免去重丢消息后仍报告成功。[OpenCode 部署与实际范围](opencode-adapter.md)

同日，Claude Code 适配器 0.4.0 / CLI 2.1.330 在源码 `15becb1` 完成 14 个真实 gVisor guest 全场景，文件、固定 Skill 与文本各三轮、取消、精确 guest 丢失恢复和缺 pin 拒绝均通过。新增原生 Messages 协议仍共用同一限权、预算及停止证明；真实工具错误不能被 CLI 的成功摘要掩盖。[Claude 配置与实际范围](claude-adapter.md)

同日，Gemini CLI 适配器 0.4.0 / CLI 0.70.0 在源码 `fc062b9` 完成 14 个真实 gVisor guest 全场景。原生 GenerateContent 模型限权、文件与固定 Skill、同 UUID 接续、取消/丢失恢复和缺 pin 拒绝均通过。首次空凭据变量导致的 Skill 拒绝及修复后重跑单独保留；没有放宽环境探针。[Gemini 实际范围](gemini-adapter.md)

同日，Kimi Code 适配器 0.2.0 / CLI 2.8.1 在源码 `7104f8e` 完成 14 个真实 gVisor guest 全场景。受信启动器显式分配全新控制目录，原 Session cwd 和历史不改写；文件、固定 Skill、文本接续、取消/丢失恢复与缺 pin 真实工具失败均通过。普通受信 Worker 的直接路径仍只支持文本。首轮测试触发缺口与修复后完整重跑各自保留；共享 Chat usage 上限和 Skill 摘要拆分反例一并验证。[Kimi 实际范围](kimi-adapter.md)

Gemini adapter 0.4.1 / 源码 `3c339c7` 进一步修复 Skill 资源树摘要的文件边界歧义。真实原生成功后发生资源拆分的对照，现在由执行后完整性检查拒绝；实际 gVisor Skill 三轮/缺 pin 与普通 full6 已分别复验。CLI、原生资产格式与隔离配置不变；这不是新的沙箱逃逸或通用执行内容证明。[修复范围与证据](gemini-adapter.md#2026-11-29041-skill-资源完整性修复)

Copilot adapter0.1.0 / CLI1.0.117 在 `bbcaa1c` 完成14个真实Linux ARM64/gVisor guest全场景；原生report/Skill工具、三轮原ID接续、取消、精确guest丢失恢复和缺pin真实失败通过，MCP子环境按变量presence验证无Copilot/GitHub模型与账号凭据。共享Chat的OpenCode另有14guest回归。独立 `b5c7f31` 的七CLI普通文本28/14不替代这些强隔离证据；Copilot普通Worker路径仍只支持文本，未匹配隔离能力时拒绝运行。[Copilot范围与来源](copilot-adapter.md)

Qwen adapter 0.1.0 / CLI 0.29.0、Node 24.22.3 在 `da3bb9b` 完成 14 个真实 Linux ARM64/gVisor guest：文件、固定 Skill、文本各三轮，取消、精确 guest 丢失恢复、原 UUID 重投和缺 pin 失败通过。原会话绑定相同逻辑 ControlDir，物理目录、HOME 和 Workspace 每轮重新分配，不能靠改写旧 cwd 绕过。Mac 原生 MCP 入口的 17 个敏感变量缺失与 Linux Skill 的 7 类模型变量检查分别记录；平台共享模型密钥只在可信网关。当前八 CLI 普通文本矩阵为 `f351c01` 的 32/16，它不替代强隔离证明；x64 仅静态来源核验，真实模型仍后补。[Qwen 范围与历史失败](qwen-adapter.md) · [公开证据](evidence/qwen-gvisor-execution-2026-11-29.json)

## Roadmap 进度

组件行保留各自交付时的验收范围；完整接线后的当前能力以 INT-81 的提供方验收为准。

下表保留各组件独立交付时的范围；其“尚未连接”不代表当前全局门禁仍关闭。生产 Worker/`serve` 的接线与 `19d0d5b` 整链路结果见[隔离提供方](sandbox-provider.md#2026-11-27-实际验收)。仅显式配置且通过部署检查的分配可运行，不可静默回退；`4ce08cf` 另通过 Codex 隔离文本三轮，其他 CLI 隔离路径另验。

| 工作 | 当前范围 |
| --- | --- |
| [INT-68](https://linear.app/intsheep/issue/INT-68) | 已合并：原有 22 条 HTTP 路由的角色及四维作用域矩阵。没有由此宣称代码隔离。 |
| [INT-69](https://linear.app/intsheep/issue/INT-69) | 已实现：可信控制面的密钥轮换、单凭据撤销与受信管理入口；[实际验证](authentication-policy.md#2026-11-27-实际验证)。 |
| [INT-70](https://linear.app/intsheep/issue/INT-70) | 已实现任务首轮/追问的显式策略与拒绝门禁；[运行手册](operations.md#任务执行的信任策略)。普通原生维护入口和真正 provider 仍待后续，门禁不是沙箱。 |
| [INT-71](https://linear.app/intsheep/issue/INT-71) | 已通过[网络/资源与官方运行时回收验证](gvisor-network-resources.md)，并取得[生产提供方的真实 Codex 文件/Skill、取消、精确 guest 丢失证据](sandbox-provider.md#2026-11-27-实际验收)；无模型密钥、限定 Linux/gVisor 组合。Codex 隔离文本三轮也已独立通过；其他 CLI 隔离路径另验，未宣称整个 P2 或生产 HA 完成。 |
| [INT-73](https://linear.app/intsheep/issue/INT-73) | 已实现[私有输入/输出与执行围栏的持久存储](sandbox-execution-intents.md)，真实 PostgreSQL/S3 故障测试通过；尚未连接控制器或开放不可信执行。 |
| [INT-72](https://linear.app/intsheep/issue/INT-72) | 已实现[有界原生 Guest 核心](native-guest.md)，真实 Codex 在三个新 gVisor Pod 中沿同会话完成文件生成、修改与核验；仍未接入生产控制器/网关或开放不可信任务。 |
| [INT-76](https://linear.app/intsheep/issue/INT-76) | 已实现[模型调用前的持久次数/字节预留](sandbox-model-budget.md)，并发、重启与真实 PostgreSQL 租约丢失测试通过；模型代理及计费/并发流控制另验。 |
| [INT-75](https://linear.app/intsheep/issue/INT-75) | 已实现[Guest 的单回合能力 TLS 传输](guest-capability-transport.md)，真实 TLS/子进程/丢应答测试通过；模型网关与整条沙箱应用链路仍待接入。 |
| [INT-74](https://linear.app/intsheep/issue/INT-74) | 已实现[固定模板 Pod 控制器](sandbox-pod-controller.md)，真实 gVisor 集群中的正常/取消/缺运行时及最小权限验证通过；使用明确合成 guest，未接入真实模型网关或 SaaS 执行入口。 |
| [INT-77](https://linear.app/intsheep/issue/INT-77) | 已实现[专用能力/模型 TLS 网关](sandbox-capability-gateway.md)，真实 TLS 完整性、预算、撤销和故障回归通过；尚未连接完整生产执行链路。 |
| [INT-78](https://linear.app/intsheep/issue/INT-78) | 已实现[任务与沙箱的 typed API、原字节输入准备及完整外包校验 SDK](sandbox-task-handoff.md)，八条执行方路由与真实 PostgreSQL/S3 输入准备通过；Worker/`serve` 未接线，不可信任务门禁继续关闭，未由此宣称真实隔离 SaaS 已通过。 |
| [INT-79](https://linear.app/intsheep/issue/INT-79) | 已实现[隔离结果的可信发布组件](isolated-result-publication.md)：整包与交付预检、原始 Session/Workspace、冻结重试及失败清理均通过；新增 host 解码入口同时限制 JSON 深度/节点与归档隐式目录。仅数据发布，未接 `serve`/Worker 执行入口，门禁继续关闭。 |
| [INT-80](https://linear.app/intsheep/issue/INT-80) | [参考集群网络/资源组件](gvisor-network-resources.md)已通过真实 Calico/gVisor 正反例、guest 64/host 256 两层任务数与三次额外 OOM 回收；并发 Pod 配额与整链路另由 INT-81 验证，不据此开放门禁。 |
| [INT-82](https://linear.app/intsheep/issue/INT-82) | OOM 后 idle shim 残留已保留旧失败、真实 Delete/Shutdown 时序与栈；固定含官方修复的 containerd 2.4.2 后完整组件和三次额外 OOM 通过，无自建 shim 或生产特权回收器。 |
| [INT-90](https://linear.app/intsheep/issue/INT-90) | [节点失联停止证明与 finalizer](node-loss-cleanup.md)：旧实现 API404 后真实 child 仍运行的反例已保留；修复后真实终态或从未调度精确 CAS 才释放对象，PhaseFailed/NodeReady 不造证明。故障窗口 direct TCP 与 count/pods 正反例通过，旧无证明记录保护操作拒绝；不等于硬件 fence、跨节点 HA 或所有宿主资源释放。 |

各项完成时更新对应实际源码、命令、镜像和结果。真实模型按用户安排后补；不以本机沙箱成功宣称生产 HA、所有系统调用兼容或硬件侧信道防护。

Codex 代码模式在 `471a979` 完成真实 gVisor 7 native + 4 独立 oracle 验收。客户项目的原生 exec/patch 与最终检查都在已验证 guest，Worker 只交接和发布数据；固定内层 `danger-full-access` 不替代外层隔离。失败诊断不推进成功 CP；取消后核 guest/CRI/runsc 停止再用最近成功版本恢复。独立 oracle 不挂模型/平台/I/O 凭据，实际拒绝三类控制面连接。原测试与额外合成断言不是任意客户代码正确性的通用证明。原生失败与普通容器定位各保来源，见[代码边界和结果](code-workflow.md)及[公开索引](evidence/codex-code-workflow-2026-11-29.json)。
