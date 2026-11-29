# Qwen Code 适配器

适配器 ID 为 `qwen-code`，版本 **0.1.0**，固定原生 Qwen Code **0.29.0** 和 Node **24.22.3**。当前分支正在实现与验收；以下说明实现边界，最终支持结论以本页附录和验收矩阵为准。

## 目录与原会话恢复

工作区使用 `.qwen/` 或 `QWEN.md` 专属标记识别；共享 `AGENTS.md` 或 `.agents/skills` 不单独识别 Qwen。Skill 从原生 `.qwen/skills` 及共享 `.agents/skills` 发现，保留 manifest、脚本和资源原字节。

原生 Session 根为私有 HOME 下的 `.qwen/projects`。资产格式 `qwen-session-jsonl.v1` 保存选定的 `<project-slug>/chats/<原 UUID>.jsonl` 原路径和字节，不带入账号设置、更新指针、其它会话或执行配置。

每份原始 JSONL 最多 8 MiB，超界时拒绝，不截断。原生运行后自动产生的同 ID `title.json` 和 `prompt-time.json` 旁文件仅在完成检查中允许为有界普通文件，不作为恢复材料；恢复输入仍只接受选定的原 JSONL。

Qwen 0.29.0 把原生会话绑定到控制目录的绝对路径。因此本适配器只支持**相同逻辑控制目录路径的新实例续聊**：每轮 HOME、业务工作区和物理控制目录都重新创建，控制目录的绝对路径保持一致。客户项目放在独立 Workspace。改变控制目录时拒绝恢复，不改写旧 JSONL、cwd 或原生运行状态，也不从旧会话推导宿主路径。

typed 执行和文件任务由受信启动器明确分配 `Environment.ControlDir`。它必须是为空、0700、规范绝对路径的私有目录，与 HOME 和 Workspace 互不包含。隔离启动器在全新 guest 根中创建固定的 `controller`；SaaS 任务不能选择这个路径。

直接 SDK 调用也要求明确分配独立 ControlDir，不在 HOME 内自动选择目录。普通受信 Worker 可在部署配置中显式指定稳定的 `control_dir`，见[配置与信任策略](operations.md#任务执行的信任策略)。该开发路径不提供生产隔离能力；客户代码和第三方 Skill 使用已验证的 Linux/gVisor 提供方。

## 工具和凭据

文本任务显式排除原生工具。`--bare` 本身仍会开放六个内建工具，不能当成已经关闭工具；文件任务只开放部署方固定的报告 MCP。分配一个固定版本 Skill 后，使用私有 `agentmoor-pins` extension 和原生 slash 激活，正文来自原生展开，不能由测试模型或服务端 pin 补写。

首版每个文件任务最多分配一个 Skill，执行支持 `name` / `description` frontmatter 和原包内的脚本、资源；未验证的其它 frontmatter 控制会拒绝执行，原始资产仍可保存。

执行前检查完整 JSONL 与恢复身份，执行后要求原 UUID 不变、旧字节保持前缀、当前工具调用与成功结果相匹配，并实际产生新的报告文件。原生 stdout 与持久记录的 assistant UUID 可以不同，按照原始内容与调用绑定；不能仅凭 CLI 退出 0 或最终回复 `done` 发布结果。未知控制记录、截断或改变的历史、工具错误、错误 Skill 和资源变化均拒绝。

当前回合的 Skill 基目录必须精确匹配本次分配的 manifest；历史记录可以保留旧 HOME 路径，正文和资源声明仍与当前固定包绑定。不能把历史路径兼容规则用于本轮目录授权。

共享模型密钥留在执行区外的限权网关。原生 CLI 仅取得本轮 capability；启动批准的 MCP 工具前，适配器使用固定 `/usr/bin/env -i` 清空继承环境，只传报告需要的固定变量，然后直接执行部署方的绝对工具路径，不经过 shell。凭据 absence 的验收位置是清理后的 MCP 工具入口；它不表示可信环境清理程序刚启动时没有继承变量，也不只检查更下游的 Skill 脚本。

模型协议使用已有 `chat-completions.v1`。端点、模型、CA、预算、原生命令和工具路径都由受信部署固定，不增加供 SaaS 选择运行时参数的字段。

## 固定安装与复验

集群测试使用独立 `Dockerfile.qwen` / `install_qwen.py`，不改变其余 CLI 的固定安装层。Qwen 使用固定官方 npm 完整 bundle；不执行 npm 安装脚本或下载可选依赖。Node 使用官方固定 Linux tar 和二进制摘要。两种架构的来源校验不等于两种架构已实际执行。

```sh
make fmt
make check
make demo
python3 tests/native_roundtrip.py qwen-code /absolute/path/to/qwen
AGENTMOOR_QWEN_NATIVE=/absolute/path/to/qwen go test -count=1 -run '^TestNativeTypedNineRoundTrips$' ./internal/adapters/qwencode
make test-k8s AGENT=qwen-code
make test-k8s-sandbox-provider PROVIDER_AGENT=qwen-code PROVIDER_SCENARIO=all
```

普通集群测试验证受信合成文本任务，不能代替真实 gVisor ALL。单 Agent 两条集群路径通过后才加入默认完整矩阵。测试模型使用合成响应，真实供应商模型质量与独立用户 SDK 接入仍分别验收。

## 验收来源

正式适配器与集群结果待本分支验收完成后填写。已有固定 CLI 研究已观察到更换控制目录拒绝恢复，以及私有 API key 设置被 bare 模式忽略；这些失败原件保留，不追认为通过。
