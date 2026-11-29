# GitHub Copilot CLI 适配器

适配器 ID 为 `copilot`，版本 **0.1.0**，固定验证 GitHub Copilot CLI **1.0.117**。使用官方固定版本 npm 平台包；相同版本号的其它发行渠道不混用安装摘要。

## 能做什么

| 能力 | 当前实现范围 |
| --- | --- |
| 资产发现 | `.github/copilot-instructions.md`、`.github/copilot/` 或 `.copilot/` 专属标记；共享 `AGENTS.md` 或 Skill 目录不单独识别 Agent。 |
| Session 保存与恢复 | 保存 `session-state/<原 UUID>/` 整个原生子树，保留 `events.jsonl`、原生 ID 和字节。 |
| 文本与连续追问 | 显式关闭原生工具，使用原生 `--resume` 接续。 |
| 文件报告 | 只开放部署方固定的 `report-render` MCP 工具。 |
| 第三方 Skill | 文件任务可分配一个固定版本的原生 Skill；保留 manifest、脚本和资源原字节。 |

本页实现正在验收，尚不宣称已通过 Linux/gVisor 集群。当前本机固定 CLI 已完成文件、Skill、文本各三轮接续；集群结果另行记录。客户代码与第三方 Skill 必须走已验证的强隔离提供方，未配置或不可用时拒绝执行。[执行边界](security-boundary.md)

## 目录、配置与恢复

typed 执行由受信启动器明确分配全新的 Home、Workspace 和 `ControlDir`。三个可写目录互不包含；ControlDir 必须是规范绝对路径、为空且权限为 0700。报告工具位于这些目录之外。恢复不从会话字段推导宿主目录，也不改写旧会话的 cwd。每轮 HOME 和工作区可以使用不同绝对路径，使用原生禁止恢复时自动切换 cwd 的配置。

只有受信本地、未设置 `Environment.Model` 的文本路径可在明确分配的 HOME 内新建私有 controller。typed 执行及文件任务均要求显式 ControlDir；这个开发兼容路径不提供生产隔离能力。

使用私有 Copilot/GitHub/XDG 目录及固定环境变量白名单。停用自动更新、遥测、内置 MCP、交互追问、实验功能、项目插件和自动 Skill 检索。文本显式使用非空的封闭工具选择，避免原生空配置重新开放默认工具；文件只开放报告工具，分配 pin 时才开放原生 Skill 激活。

恢复前验证完整原生事件、身份、控制元数据和工具配置。父事件允许原生的合法分支；每进程重新从 0 计数的 turnId 不能单独标识本轮。当前用户问题、事件 ID、实际工具调用和结果必须一致。后续 Skill 上下文引用还要绑定最初激活内容和当前分配的 manifest，不能只核对一个策略名称。

执行恢复仅接受已验证的主会话格式：五个原生文件与已知空目录，不接受 fork、rewind、compaction 或未知控制记录。其它原始资产仍可无损保存，但超出这份执行格式时会明确拒绝。相同控制目录下原生省略重复记录的行为，须由仍保留的有效历史上下文和当前回合证据共同验证。

CLI 退出 0 或最终回复 `done` 都不足以发布结果：工具错误、未知工具、未关闭的工具池、错误或缺失的 Skill、截断记录以及原包变化均拒绝。Skill 资源摘要按文件长度分帧，避免不同文件拆分得到相同摘要。

## 模型与运行

隔离启动器使用 `Environment.Model`，协议为 `chat-completions.v1`。模型、端点、CA、输出上限和工具路径由部署配置决定，SaaS 请求不提供原生命令参数。共享模型密钥留在可信网关；原生 CLI 只拿本轮限权 capability，并通过原生 secret 环境过滤避免传给 MCP 子进程。

受信本地开发兼容配置使用 `COPILOT_PROVIDER_BASE_URL`、`COPILOT_PROVIDER_API_KEY`、`COPILOT_PROVIDER_MODEL_ID`、`NODE_EXTRA_CA_CERTS` 和 `COPILOT_FILE_TOOL`；默认模型为 `gpt-4.1`，输出上限 1024。文件仍要求显式分配 ControlDir。

原生版本输出为完整两行，适配器通过可选 `RuntimeVersionNormalizer` 识别后返回 `1.0.117`；未知、不完整或附加输出不会标记为已验证。SDK 迁移范围见[未发布预览说明](releases/unreleased-preview.md)。

```sh
make fmt
make check
make demo
# 使用刚构建的 AgentMoor 验证固定原生 CLI。
python3 tests/native_roundtrip.py copilot /absolute/path/to/copilot
AGENTMOOR_COPILOT_NATIVE=/absolute/path/to/copilot go test -count=1 -run '^TestNativeTypedNineRoundTrips$' ./internal/adapters/copilot
make test-k8s AGENT=copilot
make test-k8s-sandbox-provider PROVIDER_AGENT=copilot PROVIDER_SCENARIO=all
```

测试使用真实固定 CLI 与合成模型，不需要真实模型密钥。集群验收通过后才加入默认完整矩阵。真实模型质量、其它 CPU 架构和独立用户接入反馈保留各自验证范围。
