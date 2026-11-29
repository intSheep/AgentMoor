# Kimi Code 适配器

适配器 ID 为 `kimi`，版本 **0.2.0**，固定验证 Kimi Code **2.8.1**。项目标记与会话格式来自 `MoonshotAI/kimi-code`，不混用已归档的旧 `kimi-cli`。

## 能做什么

| 能力 | 当前范围 |
| --- | --- |
| 资产发现 | 专属 `.kimi-code/` 工作区标记；候选 Skill 来自 `.kimi-code/skills/` 与 `.agents/skills/`，共享目录不单独识别 Agent。 |
| Session 保存与恢复 | 保留 `sessions/<原 bucket>/<session_id>/` 原文件、原生 ID 和字节，不改写 `state.cwd`。 |
| 文本与连续追问 | 不开放工具；每轮一个完整模型 step，使用原生会话 ID。 |
| 文件报告 | 固定部署的 `mcp__report__render` 工具；从交付的 CSV 生成报告，后续任务在新执行区继续同一会话。 |
| 第三方 Skill | 每次文件任务最多一个明确固定版本的 Skill，以原生 `Skill` 工具激活，保留 manifest、脚本和资源原字节。 |

本次强隔离集群验收尚在进行；完成前不将原生测试或普通容器测试当作 gVisor 验收。强隔离提供方未配置或不可用时拒绝执行，不回退到本地子进程或普通 runc。[执行边界](security-boundary.md)

## 原生配置与恢复检查

每轮由受信启动器明确分配 Home、Workspace 和 `ControlDir`。三者必须分离；ControlDir 是全新、空的、规范绝对路径，权限为 0700。跨 Pod 追问可以重建同一逻辑控制路径，但原目录、Home 和工作目录均可销毁。适配器不从恢复资产推导宿主路径，也不修改原生 cwd 来伪装可恢复。ControlDir 的分配不授予父目录访问权。[启动器约定](native-guest.md)

私有 `.kimi-code/` 只包含本轮生成的配置和明确分配的 Skill。停用项目设置、内置 Skill、未分配工具、子 Agent、hooks、自动更新、cron、watch 与后台保活。文本只开放空工具列表；文件只开放报告工具，配置一个 Skill 时再开放该 Skill 的原生激活。报告工具必须是部署方选定的可执行文件，位于三个可写目录之外。

恢复前检查会话 ID、原目录层级、控制路径、固定 Agent 配置、模型与工具目录，以及完整历史的顺序、UUID、模型 step、工具调用和结果。继续执行必须保留旧记录，并为当前追问产生完整的新记录。CLI 退出 0 或顶层 `done` 不能替代成功证明：原生 durable 记录中的工具错误、未知调用、错误 Skill 激活、缺失或截断终态都会拒绝发布。文件任务还要求本轮生成新的普通报告文件，Skill 原包未被修改。

当前原生 Skill 执行支持字面量 `name`、`description` frontmatter 和指令正文；不支持会改变执行上下文或展开原生参数占位符的 manifest。执行验证上限为整个 Skill 包 32 MiB、单主 Agent wire 8 MiB、完整 `-p` 提示 64 KiB；文件轮最多八个模型 step，模型请求不自动重试。超出执行范围仍可保存原始资产，不会为执行而重写内容。原生 `/goal` 命令提前拒绝。

## 模型与部署

隔离启动器传入受信 `Environment.Model`，协议固定为 Chat Completions。模型、端点、输出上限、CA 和报告工具均由部署配置决定，SaaS 任务不接收这些原生参数。原生命令行与 MCP 只继承明确允许的环境变量；模型密钥是本轮网关 capability，平台共享密钥留在执行区外。MCP 不以“同名变量设置为空字符串”冒充凭据不存在。

普通受信 Worker 的直接执行路径目前只支持文本；文件和 Skill 任务通过已验证的隔离启动器运行。SDK 自建受信启动器调用文件接口时也必须明确分配 ControlDir，环境变量兼容配置不会自动补齐这个目录。

受信本地开发的兼容路径使用 `OPENAI_BASE_URL`、`OPENAI_API_KEY`、`KIMI_MODEL`、`NODE_EXTRA_CA_CERTS` 和 `KIMI_FILE_TOOL`；默认模型为 `gpt-4.1`，输出上限 2048。这个路径不提供不可信任务的生产隔离能力。新增 `Environment.ControlDir` 的 SDK 迁移见[未发布预览说明](releases/unreleased-preview.md)。

```sh
make fmt
make check
make demo
# demo/build 完成后，再用刚构建的 AgentMoor 做原生往返。
python3 tests/native_roundtrip.py kimi /absolute/path/to/kimi
AGENTMOOR_KIMI_NATIVE=/absolute/path/to/kimi go test -count=1 -run TestNativeTypedNineRoundTrips ./internal/adapters/kimi
make test-k8s-sandbox-provider PROVIDER_AGENT=kimi PROVIDER_SCENARIO=all
make test-k8s
```

测试使用固定真实 CLI 与合成模型服务，不需要真实模型密钥。原生测试和集群验收分别记录，真实模型质量、独立用户接入反馈和其它 CPU 架构不能由这些测试代替。

固定上游来源：[CLI 2.8.1 发行](https://github.com/MoonshotAI/kimi-code/releases/tag/%40moonshot-ai/kimi-code%402.8.1)。原始 Session 格式不变，版本仍为 `kimi-code-session-tree.v2`。

## 首批文本接入的历史验收

`f4e2512` 通过常规检查、macOS ARM64 平台保存/销毁/恢复原生会话，以及 Linux ARM64 单 Kimi 集群验收。随后 `2438c78` 才把它加入默认矩阵并完成六个 CLI 的回归，24 组检查与 12 次新 Pod 追问通过。Linux x64 本轮只固定官方安装摘要，没有执行该架构的真实 CLI。

保留一次原生复验失败：检查误将官方可选的 `lastTurnReason` 状态投影当作必有字段。现场中该键缺失，但本轮 wire、结束原因与回答完整；修正只允许省略该字段，显式 null、失败/取消、缺 wire 结束或不一致文本仍拒绝。没有等待缓存、改写原始数据或重试放行。固定源码中此字段属于可选摘要，最终成功仍由当前完整 durable 记录证明。

原生工具启用、项目配置、强塞未广告工具调用、恢复根边界、权限/step/UUID/block/结束状态均有具名正反控制，关键数据和源码摘要归档。[完整证据及限制](evidence/kimi-adapter-2026-11-29.json)。这些是合成文本验收，执行沙箱与真实模型仍按独立范围验证。
