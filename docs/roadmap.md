# AgentMoor 路线图

文档版本：0.2 · 状态：持续交付，以 Linear 和实际验收记录为准。本文的 V1 / V2 是验收阶段，不是发行版本或 API 版本。

**要解决的问题：** SaaS 能不能用同一套接口把任务交给原生 Agent，在计算实例销毁后，仍然可靠地取回交付物、继续同一段工作？当前推进更多 Agent 的不可信执行、SDK 0.x 预览和真实集成者的首次使用体验。

## 从哪里开始

- **现在可跑：** 检出已发布的 [`v0.1.0-alpha.3`](https://github.com/intSheep/AgentMoor/releases/tag/v0.1.0-alpha.3)，按 [README](../README.md#quick-start) 安装依赖，执行 `make demo`，看见四条 `v1` 记录和 `Workspace restored and verified.`。这只演示本机资产保存和恢复，不执行 Agent 任务。最新 Agent 能力按 `main` 的验收矩阵选择，旧标签保留各自历史范围。
- **现在可验证集群契约：** 按 [任务契约](task-contract.md#一条命令复验) 安装依赖，执行 `make test-k8s AGENT=codex`。它会启动一次性 kind 集群，走 SaaS HTTP 接口，用原生 CLI 和模拟模型验证交付、追问和取消。不是文件工具工作流，也不需要真实模型账户。主机需要 Go 1.27.4、C 编译器、Make、Docker、kind、kubectl、Python 3 和 OpenSSL；首次拉镜像或安装固定 CLI 版本仍需联网。
- **下一版 Quick Start 的目标：** 在一台满足依赖的干净机器上，面向 SaaS 集成者给出两条独立路径：不需要密钥的集群验收，以及凭自己模型凭据运行的真实文件示例。每条路径有前置依赖、可复制命令、可验算输出、失败时的第一条排查命令和清理步骤；文档不要求读测试源码才能跑通。先检查依赖、Docker 是否可用、以及各阶段失败点；分别记录冷启动（含拉取）和暖启动耗时，不承诺未经实测的启动时间。输出可分享的脱敏证明：三个不同 Pod UID、原生会话 ID 的稳定替代标识及适配器类型、产物 SHA-256。预构建二进制和镜像是后续优化，不是当前依赖。

## 里程碑与退出条件

| 优先级 | 阶段 | 完成标准 |
| --- | --- | --- |
| P0 | V1a：Codex 文件工具与交付 | 同一条外部 SaaS 路径，以真实 Codex CLI 读取独立的工作区输入并运行工具，产生实际文件；平台把该文件字节发布为资产而不是把最终回答改名。可验证的脚本端点测试与真实模型运行分别记录结果。[例 1](verification-matrix.md#例-1文件到文件codex) |
| P0 | V1b：跨 Pod 继续做事 | 两次 follow-up 均在新 Pod / 空工作卷运行。第一轮基于已恢复的文件修改结果，第二轮验证已修改的版本、上下文和新输入；以不可变旧版本、工作区变化和同一原生会话 ID 为证据。只记住 CSV 或随机码不算通过。[例 2](verification-matrix.md#例-2销毁计算后继续修改已有文件) |
| P0 | V1c：失败可解释且不会丢掉上次成功 | 对活跃工具回合分别做取消和进程丢失；终态、最近成功引用及旧版本下载都被外部客户端验证。公布可重试条件和未归档内容的丢失边界。[例 3](verification-matrix.md#例-3取消失联与重试) |
| P1 | V2：持久化组合下的完整 SaaS 契约 | 用 PostgreSQL + S3 兼容存储跑同一组端到端场景。验证 Job/Worker 和控制面重启、稳定调度标识、明确的重试与失败状态；报告写出确切后端版本和注入点。单独跑通过 `make test-services` 不能关闭本项。[矩阵](verification-matrix.md#v2-退出门槛) |
| P2 | 多租户隔离、凭据治理与审计 | [Linear INT-59](https://linear.app/intsheep/issue/INT-59) 已在首版自主管 Linux/gVisor 边界内完成：授权/轮换、独立不可信执行、网络资源、停止证明与仅运维审计；PR29 完成实际 PG/S3 隔离提供方与两次 API 重建组合。真实模型按用户安排后补，HA/任意逃逸/全部 CLI 隔离仍不属本次结论。[边界与分项](security-boundary.md) · [持久组合](sandbox-persistent-acceptance.md) |
| P3 | 适配器扩展契约 | [Linear INT-60](https://linear.app/intsheep/issue/INT-60) 进行中；INT94/95 已交付[共用契约工具](adapter-contract.md)与[Go SDK](adapter-sdk.md)，INT97 发布 `v0.1.0-alpha.2` 并通过真实远程验收，INT98 补起步包和反馈模板。按用户继续扩展 Agent 的要求，INT100/101 新增 [Pi 1.7.0](pi-adapter.md) 与 [Kimi Code 2.8.1](kimi-adapter.md)，逐项原生/集群验收后完成默认六 CLI 矩阵。INT99 继续收集真实独立接入反馈，之后评审 1.0；维护者或 agent 演练不替代该门槛。 |

**给贡献者的切入点：** 从[独立 SDK 起步包](../examples/sdk-adapter/README.md)接入自己的适配器，或用真实业务场景验证公开 HTTP、原生会话恢复和失败排查。Qwen Code、Copilot CLI 的固定版本验收与下一步代码编辑工作流见下方记录。每个 PR 说明影响的适配器/后端、可重放命令及未验证组合；无需模型密钥的合成验收保留，真实模型结果单独记录。

**暂不做：** 跨 CLI 原生会话迁移、实时迁移执行中的进程、取消后回滚外部副作用、通用 Agent 平台或调度器、免配置生产级多租户部署。保留当前首轮 Worker 由部署方配置的边界，除非出现明确的集成需求。功能未通过矩阵前不提升为支持承诺。

## 2026-11-26 UTC：P1/V2 无密钥工程门槛通过

`89c3c155` 的 `make test-k8s-v2` 在同一 kind 集群与 Codex 镜像下依次完成 PG/S3 文件、固定 Skill 和发布故障/真实失联；queued API 重启、执行中原 UUID 重投、八个发布前后故障与三次耗尽恢复、SIGKILL 137 后的生产 900 秒期限、新 Pod 恢复，以及三场景合法外租户对全部旧固定版本拒读均通过。`make fmt/check/demo` 和同源码四 CLI 默认文本矩阵也通过。失败的 `54cb556` 整套测试及已修复的转发日志背压单独保留来源。[完整证据与边界](verification-matrix.md#2026-11-26-utc完整-v2-套件通过)。

P1 的资产生命周期、冻结发布重试、历史引用保护和可选增量上传已有文档、故障与性能证据。下一阶段按 Linear 推进 P2 授权、凭据治理、资源/网络边界和审计；现有 HTTP 角色及四维作用域矩阵已完成。客户代码和第三方 Skill 按不可信代码做强隔离的产品边界已确定，真实模型继续按用户安排后补。

## 2026-11-29：Agent 隔离覆盖与真实使用

[INT-102](https://linear.app/intsheep/issue/INT-102) 的现有六 Agent 强隔离覆盖已完成。Pi、OpenCode、Claude Code、Gemini CLI、Kimi Code 均逐项验收、提 PR 并合并；[Kimi PR42](https://github.com/intSheep/AgentMoor/pull/42) 另完成共享 Chat 回归，[Gemini PR43](https://github.com/intSheep/AgentMoor/pull/43) 修复 Skill 资源摘要的内容边界问题并复验。各场景、固定源码及限制保留在对应[验收记录](mvp.md)；普通文本矩阵不能代替 gVisor 证据。

从实际集成者视角：[INT-105](https://linear.app/intsheep/issue/INT-105) 已合并清晰的 checkpoint 未就绪原因；[INT-104](https://linear.app/intsheep/issue/INT-104) 的[公开起步包](first-task.md)已合并并完成真实 Codex/gVisor 三轮部署演练；[INT-112](https://linear.app/intsheep/issue/INT-112) 接着验证上传代码项目、真实修改/测试、下载 patch/日志以及两个新 Pod 继续修复，不能用报告脚本替代。随后 [INT-113](https://linear.app/intsheep/issue/INT-113) 补起步客户端断网后原 UUID 恢复，避免重复执行。

这一阶段按先 [Copilot CLI](https://linear.app/intsheep/issue/INT-107)、后 [Qwen Code](https://linear.app/intsheep/issue/INT-106) 的顺序逐项验收；固定版本可信探针与正式支持分开。Copilot 1.0.117 / adapter0.1.0 的 `bbcaa1c` 已完成独立适配器、Mac原生九轮、单Copilot集群与Copilot/OpenCode各14guest的gVisor ALL；七CLI完整受信文本矩阵使用仅默认列表不同的 `b5c7f31`，已通过28检查/14新Pod追问和全部取消。源码与历史失败分别保留在[Copilot说明](copilot-adapter.md)及验收索引；Copilot普通Worker直接路径限文本。Qwen 的逻辑 cwd 绑定限制与后续完成的正式验收见下节，原 Session 不改写。

SDK 仍为 0.x；[下一次不可变预览发布](https://linear.app/intsheep/issue/INT-115) 会补齐新增接口、迁移说明与仓库外远程安装验证。[真实独立接入反馈](https://linear.app/intsheep/issue/INT-99)到位后才评审 1.0，维护者和 agent 演练不替代该门槛。真实模型测试按既定安排后补。

## 2026-11-29 UTC：Qwen 已验收，继续补实际使用流程

[Copilot PR44](https://github.com/intSheep/AgentMoor/pull/44) 已合并。[Qwen INT-106](https://linear.app/intsheep/issue/INT-106) 已完成固定 0.29.0 / Node 24.22.3 验收：`da3bb9b` 的原生与真实 gVisor ALL 14 guest 通过；普通单 Qwen 4/2 保留 `563ee0e` 原运行；仅追加默认列表后的 `f351c01` 完成八 CLI 32 检查/16 次新 Pod 追问。每轮 HOME、Workspace 和物理控制目录重新创建，逻辑 ControlDir 保持相同，原 Session 不改写。源码、两次实际失败和清理见 [Qwen 说明](qwen-adapter.md)与[公开证据](evidence/qwen-gvisor-execution-2026-11-29.json)。

接下来以集成者能否完成实际工作为准：先 [INT-112](https://linear.app/intsheep/issue/INT-112) 上传代码、修复、执行测试并下载可复验 patch；再 [INT-113](https://linear.app/intsheep/issue/INT-113) 让起步客户端断网后继续原请求。[INT-116](https://linear.app/intsheep/issue/INT-116) 记录首次安装固定 CLI 时长时间没有进度的实际问题，补下载进度和明确的失败阶段；不放宽归档摘要和安装检查。

更多 Agent 按入口、恢复和授权边界实际验证。[Goose INT-117](https://linear.app/intsheep/issue/INT-117) 已列为下一项固定版本可行性探针，Mistral Vibe、Cline CLI 为后续候选；它们尚未注册或通过原生/gVisor 验收。这是实施顺序，不是实时热度排行。原生工具、hooks、插件和 Skill 能否关闭、原始会话能否恢复，都须通过实际正反例后才声明支持。

[INT-118](https://linear.app/intsheep/issue/INT-118) 补模型配置错误及时报错，依据本次 `store:false` 漏接后连续 400、429 与等待超时的实际问题，提供可用诊断。

## 2026-11-29 UTC：代码工作流已验收

[INT-112](https://linear.app/intsheep/issue/INT-112) 在固定 `471a979` 完成真实代码修改/测试：7 个 native gVisor guest、4 个独立新 gVisor oracle，三轮同会话修改、两类失败诊断、取消与从旧成功 CP 恢复通过。同源码旧 Codex ALL 14 guest、八 Agent 普通文本 32 检查/16 次新 Pod 追问与全部取消通过；这些范围分别记录。公开客户端补齐真实 API 所需上传元数据，部署指南改为一套独立初始化与 scope，失败现场有界保留。见[使用指南](code-workflow.md)与[源码/历史失败/清理索引](evidence/codex-code-workflow-2026-11-29.json)。

合并后继续 [INT-113](https://linear.app/intsheep/issue/INT-113)：断网后沿原 UUID 补齐结果，完整父 checkpoint 条件在服务端原子校验，防止竞争导致重复或接错版本。之后按现有队列发布不可变 0.x 预览、补首次下载进度并接入 Goose。异步长命令的真实等待与结果绑定由 INT-119 单列，真实模型及独立 SDK 用户反馈仍按既定安排后补。

## 2026-11-29 UTC：起步客户端支持原请求恢复

[INT-113](https://linear.app/intsheep/issue/INT-113) 的 `0332a34` 已完成两公开客户端 `--resume`、准确请求/UUID/完整父版本持久化与冲突拒绝。已冻结终态只补下载，不因服务器随后 404 重新提交；合法长远端资产身份与严格本地文件路径分开验证。真实 HTTPS 故障、平台 HTTP 原子父版本竞争、PG/S3 及默认八 Agent 32/16 回归分别通过，范围见[恢复指南](client-resume.md)和[证据](evidence/client-resume-2026-11-29.json)。

合并后继续 INT-115：以根模块的新 0.x 标签发布代码接口和迁移说明，保留全部旧标签；再补固定 CLI 下载进度和 Goose 接入。真实模型与 INT-99 独立用户反馈继续保持各自验收门槛。

## 2026-11-29 UTC：SDK alpha3 已公开发布

[v0.1.0-alpha.3](https://github.com/intSheep/AgentMoor/releases/tag/v0.1.0-alpha.3) 固定根模块提交 `f76762b`，包含新的模型、控制目录、代码任务和有界双流接口。公共 Go proxy/sumdb、空缓存、无本地替换的仓库外消费者通过；42 份选定 SDK/core 源的路径集合、字节及实际 Origin.Hash 与发行提交一致。四份发行材料匿名 HTTPS 下载校验一致，旧标签和资产身份保留。公开起步包跟进固定 alpha3，详细范围见[发布证据](evidence/sdk-alpha3-release-2026-11-29.json)。这些维护者合成验收不替代 INT-99 真人接入，SDK 继续保持 0.x。

之后继续 INT-116 首次下载进度、INT-117 Goose、INT-118 模型错误及时反馈和 INT-119 长命令等待；再推进 [INT-120 OpenCode 代码工作流](https://linear.app/intsheep/issue/INT-120)。当前八 Agent 的隔离报告流程与仅 Codex 已验的完整代码模式分别记录；后续逐个补真实项目修改、固定测试、跨 Pod 续轮和独立 gVisor 校验，不提前标支持。

## 当前收尾：固定 CLI 安装进度已验收

[INT-116](https://linear.app/intsheep/issue/INT-116) 的执行源码 `7e4c438` 已补下载字节进度、校验与安装回执，以及验证后不覆盖发布。原固定版本、渠道与摘要保持；Gemini 私有 Node 布局和 Qwen 安装路径已重新经过原生恢复与真实 gVisor 验收。公开入门示例完成三轮报告，完整八 Agent 文本矩阵通过 32 检查、16 次新 Pod 追问与 8 次取消。同一公开构建上下文另验证安装层缓存命中并跳过下载。[安装排错](cli-installation.md) · [来源和限制](evidence/cli-installation-acceptance-v1.json)

按用户要求，本轮在此项验收、PR 合并与 Linear 同步后收尾。Goose、模型错误反馈、长命令等待和其余 Agent 代码工作流保留在 Roadmap，未开始下一项实现。SDK 继续为 0.x；真实模型和真人独立接入的门槛保持。
