# Qwen Code 适配器（已验收）

适配器 ID 为 `qwen-code`，版本 **0.1.0**，固定原生 Qwen Code **0.29.0** 和 Node **24.22.3**。固定版本已完成原生恢复、单 Qwen 普通集群、真实 gVisor ALL 和八 CLI 文本矩阵验收。各次源码与边界见下方记录；SDK 仍按独立 0.x 预览流程发布。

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

共享模型密钥留在执行区外的限权网关。原生 CLI 仅取得本轮 capability；启动批准的 MCP 工具前，适配器使用固定 `/usr/bin/env -i` 清空继承环境，只传报告需要的固定变量，然后直接执行部署方的绝对工具路径，不经过 shell。受信 Mac 原生验收在清理后的 MCP 工具入口确认 17 个敏感变量按名称均不存在，包含空字符串也视为存在。Linux/gVisor Skill 脚本另检查 7 类模型凭据变量缺失，并保留既有平台/账号变量拒绝检查；这两处证据不合并成“Linux 入口已测 17 项”。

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

普通集群测试验证受信合成文本任务，不能代替真实 gVisor ALL。两条单 Agent 路径通过后，Qwen 已加入默认八 CLI `make test-k8s`。测试模型使用合成响应，真实供应商密钥及模型质量按既定安排后补，独立用户 SDK 接入另验。

## 验收来源

2026-11-29 UTC 的最终实现源码为 `da3bb9b5a923d9781c7eef0df53ad6adaf8595f9`。`make check/demo`、标准真实原生保存/删除/恢复/续聊，以及 Go 文件、Skill、typed 文本各三轮均通过。Linux 实际执行为 ARM64；x64 只核验固定官方来源与摘要，没有执行结论。

| 实际路径 | 源码 | 结果 |
| --- | --- | --- |
| 单 Qwen 普通受信文本 | `563ee0e` | 4 检查、2 次新 Pod 追问；复用这次真实结果，不重标为 da3 的新运行。 |
| Qwen gVisor ALL | `da3bb9b` | 14 个不同 guest；文件、Skill、文本各三轮，取消约 0.629 秒，精确 guest 丢失恢复、原 UUID 重投与缺 pin 失败均通过。 |
| 默认八 CLI 受信文本矩阵 | `f351c01594da7f8b261b66c3fc9744c069f990a0` | 32 检查、16 次新 Pod 追问及全部原生取消通过；仅追加默认列表，其余 774 份受验输入保持。 |

最终独立清理核对 4 个专属集群、15 枚临时镜像标签，以及构建日志识别的 76 个自有 legacy 构建容器 ID 均已不存在；原有 3 个节点和 12 个公共缓存镜像 ID 未变。两份固定 Qwen 公共依赖缓存按约定保留，未含本轮 CA 或运行密钥。

两次实际失败保留原来源：`f23cf7b` 的标准原生 harness 将 stdout 转成字符串并移除末尾 LF，导致严格原字节 oracle 误拒；修复后保留真实 pipe bytes 再校验。`563ee0e` 的首次 gVisor 已启动 1 个真实 guest，模型 fixture 漏接网关固定的 `store:false`，出现 16 次鉴权后 HTTP 400，随后预算返回 429，完成场景为 0。这次是执行阶段失败，不能写成仅构建失败或通过。更早研究中的变更逻辑 cwd 拒绝恢复、bare 忽略私有 key 设置等记录也保留。

[公开证据索引](evidence/qwen-gvisor-execution-2026-11-29.json)保留原件 SHA 与有限安全投影。原生 HTTP/SSE、会话、stdout、上游内置正文和完整 provider JSON 均只公开原 SHA，不公开原始内容；公开投影不充当原始 CLI 输入或恢复字节。11 份已提交的[派生 stdout 夹具与来源摘要](../internal/adapters/qwencode/testdata/native-stdout/provenance.json)仍在仓库原样保留，不在 tar 中重复复制。
