# Kimi Code 适配器

适配器 ID 为 `kimi`，针对当前维护项目 `MoonshotAI/kimi-code` 的 **2.8.1**。它与已归档的旧 `kimi-cli` 实现不同，使用新版的 `.kimi-code/` 项目目录及 Session 格式。

## 首批接入范围

| 能力 | 处理方式 |
| --- | --- |
| 工作区与 Skill 发现 | 专属 `.kimi-code/` 标记；Skill 来自 `.kimi-code/skills/` 与 `.agents/skills/`，共享目录不单独识别运行时。 |
| Session 资产 | 保留 `sessions/<原 bucket>/<session_id>/` 内的原文件、原生 ID 和字节。恢复原有相对层级，CLI 自行按稳定的工作目录定位。 |
| 文本任务与追问 | 首轮由真实 CLI 生成原生 ID，继续执行沿用同一 ID；使用受信的固定文本 Agent 配置。 |
| Workspace / Artifact | 使用共用快照、不可变版本、原字节校验与新路径恢复。 |

原生 ID、目录、配置和命令都由独立适配器处理，SaaS 使用现有文本任务和追问 HTTP 接口。原生 CLI 只接收显式环境和私有配置。首批文本模式不开放工具、原生 Skill 执行或文件工具任务。

## 恢复前先检查执行配置

Kimi 会把创建会话时绑定的 Agent 配置带回恢复过程。单靠“新 Home”或工具开关不能保证恢复的是同一种受限文本配置；原生 wire 中的工具变更也可能影响后续执行。

任务入口在启动 CLI 前检查原 ID、工作目录、绑定的文本配置以及影响工具、后台任务和执行方式的记录。恢复目录只允许当前会话的原 `<bucket>/<session_id>` 子树及其祖先目录，不接受夹带的根索引或其它会话布局。不满足当前文本模式约束的会话直接拒绝继续执行；其 Session 资产仍可按原样保存和恢复，不会为了让它通过而改写原文件。

每轮使用私有 Home、空 Skill 目录，忽略不受信的项目设置，停用自动更新、遥测、cron、watch 和后台保活。原生输出的“进程成功”也不足以代表完整回答：需要同一轮的原生完成记录，截断、错误、取消或缺少终态都不能发布为成功。

这些检查是适配器的文本能力限制。客户代码与第三方 Skill 仍须通过已验证的强隔离提供方；当前新增 Kimi 不扩大已有 Codex 生产提供方范围，不允许把不可信 Kimi 任务退回本地子进程。[执行边界](security-boundary.md)

## 复验与部署

使用部署方配置的兼容模型端点与环境凭据，凭据不放进任务正文或工作区。原生发行包按官方摘要验证，运行时路径为受信部署配置。

Worker 的受信配置使用 `scope.adapter: "kimi"` 和原生 CLI 的绝对路径。`OPENAI_BASE_URL` 指向 Chat Completions 兼容端点，`OPENAI_API_KEY` 由部署环境 Secret 注入；`KIMI_MODEL` 选择模型，默认 `gpt-4.1`。配置通过环境变量名称引用凭据，不把密钥写入模型配置或原生 Session。

固定 CLI 通过 `-p` 参数接收提示，没有 stdin 提示模式。首版传给 CLI 的完整提示参数上限为 64 KiB，单个主 Agent wire 上限为 8 MiB，每轮只允许一个完整文本模型 step。会改变执行方式的原生 `/goal` 命令在分配目录或恢复文件前拒绝；不把它当作普通追问执行。超过这些范围的 Session 资产可按原始字节管理，继续执行仍须满足本适配器的检查。

```sh
make fmt
make check
make demo
make build
python3 tests/native_roundtrip.py kimi /absolute/path/to/kimi
make test-k8s AGENT=kimi
```

测试使用真实固定 CLI 与脚本模型，不需要真实模型密钥。原生往返会删除原运行目录再恢复；集群测试通过公开 HTTP 验证报告、执行中取消和两次新 Pod 原会话追问。单 CLI 验收通过后再加入默认完整矩阵，保留失败与修复的实际来源。

固定上游来源：[CLI 2.8.1 发行](https://github.com/MoonshotAI/kimi-code/releases/tag/%40moonshot-ai/kimi-code%402.8.1) · [原生命令](https://github.com/MoonshotAI/kimi-code/blob/62402f173c5a838a1c1f8fa263b637a22486fa39/docs/en/reference/kimi-command.md) · [配置文件](https://github.com/MoonshotAI/kimi-code/blob/62402f173c5a838a1c1f8fa263b637a22486fa39/docs/en/configuration/config-files.md)。

## 2026-11-29 实际验收

`f4e2512` 通过常规检查、macOS ARM64 平台保存/销毁/恢复原生会话，以及 Linux ARM64 单 Kimi 集群验收。随后 `2438c78` 才把它加入默认矩阵并完成六个 CLI 的回归，24 组检查与 12 次新 Pod 追问通过。Linux x64 本轮只固定官方安装摘要，没有执行该架构的真实 CLI。

保留一次原生复验失败：检查误将官方可选的 `lastTurnReason` 状态投影当作必有字段。现场中该键缺失，但本轮 wire、结束原因与回答完整；修正只允许省略该字段，显式 null、失败/取消、缺 wire 结束或不一致文本仍拒绝。没有等待缓存、改写原始数据或重试放行。固定源码中此字段属于可选摘要，最终成功仍由当前完整 durable 记录证明。

原生工具启用、项目配置、强塞未广告工具调用、恢复根边界、权限/step/UUID/block/结束状态均有具名正反控制，关键数据和源码摘要归档。[完整证据及限制](evidence/kimi-adapter-2026-11-29.json)。这些是合成文本验收，执行沙箱与真实模型仍按独立范围验证。
