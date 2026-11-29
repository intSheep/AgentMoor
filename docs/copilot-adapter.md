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

实现源码 `bbcaa1c8c3e331b2036b3f6440d9aee829aa5cc3` 已通过固定Mac原生九轮、标准原生往返、单Copilot普通文本4检查/2新Pod追问及真实Linux ARM64 gVisor ALL14 guest。文件/Skill/文本各三轮、取消0.627秒、UID丢失恢复、缺pin真实工具失败及owned清理均已完成。独立完整七CLI源码 `b5c7f3178d6683b493363b7338d637dc541aa6c3` 已通过28检查/14次新Pod追问及七个原生取消；只有run.sh默认列表改变，其余739个tracked输入相同。普通Worker直接执行仍只支持文本，文件/Skill走隔离启动器。客户代码与第三方 Skill 必须走已验证的强隔离提供方，未配置或不可用时拒绝执行。[执行边界](security-boundary.md)

## 目录、配置与恢复

typed 执行由受信启动器明确分配全新的 Home、Workspace 和 `ControlDir`。三个可写目录互不包含；ControlDir 必须是规范绝对路径、为空且权限为 0700。报告工具位于这些目录之外。恢复不从会话字段推导宿主目录，也不改写旧会话的 cwd。每轮 HOME 和工作区可以使用不同绝对路径，使用原生禁止恢复时自动切换 cwd 的配置。

只有受信本地、未设置 `Environment.Model` 的文本路径可在明确分配的 HOME 内新建私有 controller。typed 执行及文件任务均要求显式 ControlDir；这个开发兼容路径不提供生产隔离能力。

使用私有 Copilot/GitHub/XDG 目录及固定环境变量白名单。停用自动更新、遥测、内置 MCP、交互追问、实验功能、项目插件和自动 Skill 检索。文本显式使用非空的封闭工具选择，避免原生空配置重新开放默认工具；文件只开放报告工具，分配 pin 时才开放原生 Skill 激活。

恢复前验证完整原生事件、身份、控制元数据和工具配置。父事件允许原生的合法分支；每进程重新从 0 计数的 turnId 不能单独标识本轮。当前用户问题、事件 ID、实际工具调用和结果必须一致。后续 Skill 上下文引用还要绑定最初激活内容和当前分配的 manifest，不能只核对一个策略名称。

执行恢复仅接受已验证的主会话格式：五个原生文件与已知空目录，不接受 fork、rewind、compaction 或未知控制记录。其它原始资产仍可无损保存，但超出这份执行格式时会明确拒绝。同cwd合法resume允许继承已经验证、未变化的有效system上下文；初次/换cwd/上下文变更仍要求新system。原生可省略重复零计费usage snapshot，当前使用记录与递增watermark仍必需。固定CLI在此恢复形状下首个stdout turn_start的parent可能不同，只有该打印字段按已观察投影比较；其ID/data和整个durable父图仍严格绑定。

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


## 验收来源与限制

Copilot ALL 首次通过；同源码的 OpenCode 回归首轮在依赖构建阶段超时，未启动应用 guest，随后重试14 guest通过。`ac89099` 的首次同目录恢复校验误拒已保留，适配器与独立校验根据实际原件同步修复后重跑。错误 CA 的本机控制为12秒诊断终止、HTTP0，不称自然退出。公开包仅记录原生请求、SSE、Session 和 stdout 原件的哈希与大小；原始字节保留本地，派生 fixtures 另记变换与摘要。

完整七CLI普通文本矩阵在独立b5源码通过28/14；其Copilot原生取消3.1秒。两个gVisor ALL使用BBC源码，Copilot取消0.627秒，OpenCode重试取消1.269秒；r2流水线明确复用先前已完成的普通Copilot和CopilotALL，通过不冒称重新运行。每次与最终跨场owned清理、所有失败来源及原件/派生索引见 [copilot-gvisor-execution-2026-11-29.json](evidence/copilot-gvisor-execution-2026-11-29.json)。真实供应商模型与模型质量、Linux x64执行及独立第三方接入仍未验证；SDK新增可选接口仅属于source-only预览，已发布alpha.2不会被原位改写。


辅助依赖准备保留各次构建与重试来源，使用相同固定 Dockerfile 和 CLI 摘要；这些构建不计作业务执行或强隔离验收。
