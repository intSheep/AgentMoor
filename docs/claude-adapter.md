# Claude Code 适配器

适配器 ID 为 `claude-code`，版本 **0.4.0**，固定针对 **Claude Code 2.1.330**。本页描述当前实现与复验方式；新的 gVisor 全场景验收仍在进行，完成前不扩大首页已验收范围。

## 原生会话与任务

Session 保留原生 JSONL 和关联文件，继续使用 `claude-project-jsonl.v1`。每轮分配新的私有 HOME，恢复后用 `--resume <原 JSONL 绝对路径>` 继续同一个原生 UUID。执行前读取并验证原始 transcript，冻结完整字节；完成后要求这些字节仍为新 transcript 的原始前缀。单条 transcript 最大 32 MiB，超限明确失败，不截断资产。

文件任务只开放部署者提供的 stdio MCP `mcp__report__render`，程序必须是可写 HOME 和工作区之外的绝对可执行文件。新结果必须为当前分配内的新普通文件。原生 stdout 和 JSONL 都必须证明当前回合的工具参数、成功结果与最终回答相符；工具报错时，即使 CLI 退出码为零、最终 `result.is_error=false`，任务仍失败。

文件任务首版允许一个显式固定版本 Skill。原包保持清单、脚本及参考文件原样，安装在私有 `pinned-plugin/skills/<name>`；适配器在包外生成最小 plugin 描述，原生 slash command `/agentmoor-pins:<name>` 加载原始 Skill 正文。多个 pins 明确拒绝。文本任务关闭工具并拒绝 pins。

原生命令使用 `--bare --restricted --setting-sources '' --tools '' --strict-mcp-config --permission-prompts none`，仅传入本次私有 MCP 和 plugin。项目设置、同名项目 Skill、外部 Skill 和其他 MCP 不能替换本次分配。第三方 Skill 的程序仍按不可信代码处理，留在已验证的隔离区执行；这些参数本身不建立强隔离。

## 模型与部署

隔离模型协议固定为 `messages.v1`。`execution.scope.adapter` 为 `claude-code`，`runtime_executable` 指向 image 内固定的官方程序，`file_tool` 指向受信部署选择的 MCP。模型上游为 `https://<部署方模型服务>/v1/messages` 或精确的 `?beta=true` 形式，不能填 Responses 或 Chat Completions 地址。网关不做协议转换。

guest 的 `Environment.Model.BaseURL` 是网关 origin，原生程序自行请求 `/v1/messages?beta=true`。运行级 capability 只通过 `ANTHROPIC_AUTH_TOKEN` 传入，使用单一 Bearer；typed 分配优先，不继承宿主模型凭据。网关消费 capability 后，用可信侧共享 key 设置上游 `X-Api-Key`，固定版本 `2023-06-01` 和已捕获的 beta 集合；不转发原生设备、账户或会话 telemetry。共享模型 key、平台签名、资产凭据和 Worker 状态不进入 guest。

`model.max_output_tokens` 和可选的 `execution.model_max_tokens` 共同限制输出，后者不得更大。原生请求关闭 prompt cache 和 thinking；模型、版本、路由、文本/本地工具字段及 SSE 顺序按固定版原生 wire 校验。尚未捕获的远程资源、服务端工具、额外 beta 和响应事件明确拒绝；更换 CLI 或模型服务需要复验兼容性。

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
