# Claude Code 适配器

适配器 ID 为 `claude-code`，版本 **0.4.0**，固定针对 **Claude Code 2.1.330**。文件、固定 Skill、文本与原会话追问已在参考 Linux/gVisor 提供方完成真实验收。模型使用无需密钥的合成端点，当前范围见页末。

## 原生会话与任务

Session 保留原生 JSONL 和关联文件，继续使用 `claude-project-jsonl.v1`。每轮分配新的私有 HOME，恢复后用 `--resume <原 JSONL 绝对路径>` 继续同一个原生 UUID。执行前读取并验证原始 transcript，冻结完整字节；完成后要求这些字节仍为新 transcript 的原始前缀。单条 transcript 最大 32 MiB，超限明确失败，不截断资产。

升级到 0.4.0 时，显式固定 `adapter_version` 的部署配置也要更新；原生 CLI 仍为 2.1.330，Session 格式保持不变。已有资产仍可按固定版本读取；不符合当前受限工具和主会话检查的旧 transcript 会拒绝执行，不会被静默改写。

文件任务只开放部署者提供的 stdio MCP `mcp__report__render`，程序必须是可写 HOME 和工作区之外的绝对可执行文件。新结果必须为当前分配内的新普通文件。原生 stdout 和 JSONL 都必须证明当前回合的工具参数、成功结果与最终回答相符；工具报错时，即使 CLI 退出码为零、最终 `result.is_error=false`，任务仍失败。

文件任务首版允许一个显式固定版本 Skill。原包保持清单、脚本及参考文件原样，安装在私有 `pinned-plugin/skills/<name>`；适配器在包外生成最小 plugin 描述，原生 slash command `/agentmoor-pins:<name>` 加载原始 Skill 正文。多个 pins、包内符号链接及嵌套 `SKILL.md` 明确拒绝。文本任务关闭工具并拒绝 pins。

原生命令使用 `--bare --restricted --setting-sources '' --tools '' --strict-mcp-config --permission-prompts none`，仅传入本次私有 MCP 和 plugin。项目设置、同名项目 Skill、外部 Skill 和其他 MCP 不能替换本次分配。第三方 Skill 的程序仍按不可信代码处理，留在已验证的隔离区执行；这些参数本身不建立强隔离。

## 模型与部署

隔离模型协议固定为 `messages.v1`。`execution.scope.adapter` 为 `claude-code`，`runtime_executable` 指向 image 内固定的官方程序，`file_tool` 指向受信部署选择的 MCP。模型上游为 `https://<部署方模型服务>/v1/messages` 或精确的 `?beta=true` 形式，不能填 Responses 或 Chat Completions 地址。网关不做协议转换。

guest 的 `Environment.Model.BaseURL` 是网关 origin，原生程序自行请求 `/v1/messages?beta=true`。运行级 capability 只通过 `ANTHROPIC_AUTH_TOKEN` 传入，使用单一 Bearer；typed 分配优先，不继承宿主模型凭据。网关消费 capability 后，用可信侧共享 key 设置上游 `X-Api-Key`，固定版本 `2023-06-01` 和已捕获的 beta 集合；不转发原生设备、账户或会话 telemetry。共享模型 key、平台签名、资产凭据和 Worker 状态不进入 guest。

`model.max_output_tokens` 和可选的 `execution.model_max_tokens` 共同限制输出，后者不得更大。原生请求关闭 prompt cache 和 thinking；模型、版本、路由、文本/本地工具字段及 SSE 顺序按固定版原生 wire 校验。标准心跳和缓存统计另按[厂商公开协议](https://platform.claude.com/docs/en/build-with-claude/streaming)进行离线 HTTPS 重放；这不是实际模型账户调用。未支持的远程资源、服务端工具、额外 beta 和响应事件明确拒绝，更换 CLI 或模型服务需要复验兼容性。

仅在明确受信的本机开发入口中，无 typed 分配时可使用 `ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN`、`ANTHROPIC_BASE_URL`、`ANTHROPIC_MODEL`、`NODE_EXTRA_CA_CERTS` 和 `CLAUDE_FILE_TOOL`。这不授权客户代码在可信 Worker 直接执行。[部署边界](sandbox-provider.md)

## 复验

```sh
make fmt
make check
make demo
make build
python3 tests/native_roundtrip.py claude-code /absolute/path/to/claude
make test-k8s AGENT=claude-code
make test-k8s-sandbox-provider PROVIDER_AGENT=claude-code PROVIDER_SCENARIO=all PROVIDER_OUTPUT=/tmp/claude-provider-all-new.json
make test-k8s
```

普通 Kubernetes 契约检查报告、取消与两次新 Job 追问，不能代替 gVisor。专项必须另有实际 Pod/CRI/Sentry、原生 ID/历史/固定 pin、凭据与网络正反例及物理清理证据。当前真实模型测试按既定安排后补，合成端点只验接口和任务流程，不验模型答案质量。

截至 2026-11-29，macOS ARM64 官方固定二进制的标准原生往返、真实 Go 文件/Skill 各三轮销毁 HOME 恢复，以及正确 CA 通过、错误 CA 原生自行结束且零 HTTP 请求均通过。项目设置、hooks、MCP 和同名/外部 Skill 的投毒未生效。独立反例发现并修复了外来子调用 parent、未对应 stdout 的额外 assistant 分支；原反例现在被拒绝。恢复前原始 JSONL 就已验证并冻结，不能在原生程序改写历史之后再建立基准。

源码 `15becb10f7e3f9512b6ec783e1571b902b48d56d` 的 `PROVIDER_SCENARIO=all` 通过：14 个实际 gVisor guest，文件、Skill、文本各三轮新 Pod 同 ID 续聊，执行中取消约 **1.591 秒**，精确 UID guest 丢失后从旧成功结果恢复，原 UUID 重投不新增 guest。缺少 pin 时出现真实工具错误，没有成功资产或 checkpoint。

三个 Skill 脚本 proof 核对九个私有路径不可读、限权模型环境、只读镜像 EROFS 和两个控制面端口超时拒绝；来源 head 已更新时仍执行固定 v1。每个 guest 关联实际 CRI/Sentry 并核对停止和删除，专属节点、外部 fixture 及三个临时镜像标签另经独立确认清理，原有三个集群节点身份不变。参考环境为 Linux ARM64/containerd 2.4.2/runsc release-20261123.1/systrap/Calico 3.33，guest 64 与宿主 256 两层任务数、4 GiB 禁 swap 节点。Linux x64 仅固定官方包摘要。实际结果不推导真实模型质量、生产 HA、任意逃逸或实等十五分钟自然到期。

同一源码另完成 Codex、OpenCode `PROVIDER_SCENARIO=all` 回归，各 14 个真实 guest；三种原生模型协议合计 42 个实际 guest 全部通过并独立清理。首次 Codex 回归在应用任务启动前遇到官方 Go 依赖下载 EOF，失败及清理记录保留；同固定 Dockerfile/版本的独立预热成功后，以新输出路径重跑通过，没有跳过校验。Claude 构建时的 legacy Docker cache restore 失败及无 cache hints 的同构建重试也如实保留。

完整六 CLI `make test-k8s` 通过 24 组公开 HTTP 检查、12 次新 Pod 追问和全部执行中取消；这是普通受信文本矩阵。独立核实该矩阵的节点、六个镜像标签及日志中 15 个构建容器已不存在。这些验收的临时集群均已删除，既有三个集群与不含本轮 CA/密钥的公开依赖缓存保留。[来源与结果索引](evidence/claude-gvisor-execution-2026-11-29.json) · [原始记录及派生件归档](evidence/claude-gvisor-execution-raw-2026-11-29.tar.gz)
