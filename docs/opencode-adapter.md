# OpenCode 适配器

适配器 ID 为 `opencode`，版本 **0.4.0**，固定针对 **OpenCode 1.19.6**。支持文本、文件任务及按原生会话 ID 追问，已在参考 Linux/gVisor 提供方完成真实文件、固定 Skill 和文本验收。模型仍使用无需密钥的脚本端点，实际范围见本页末尾。

## 会话与文件任务

Session 资产使用 `opencode-export-json.v1`，保存原生 `export` 的完整 JSON 字节，不打成 JSONL 或 tar，也不调用 `--sanitize`。恢复时由原生 `import` 在新目录建立数据库，再用 `run --session <原 ID>` 继续执行；隔离任务的可信 Worker 只传输资产，原生导入与执行留在 guest。[固定版 export](https://github.com/anomalyco/opencode/blob/v1.19.6/packages/opencode/src/cli/cmd/export.ts) · [固定版 import](https://github.com/anomalyco/opencode/blob/v1.19.6/packages/opencode/src/cli/cmd/import.ts)

每轮使用私有 HOME 和 XDG data/config/state/cache。导入也有独立的临时 HOME，完成后清理。导入前先校验原始 export 的 Session、message、part、call 归属和全局唯一性；导入后立即用同一 HOME/XDG 原生导出，与原始消息逐值比较，避免原生导入静默去重后丢失历史。新回合导出继续保持原会话 ID 和全部旧消息字段值。旧资产保留原字节，新结果发布为新版本。

0.4.0 的原生导入与任务接续检查单条 export 最大 **32 MiB**。超限会明确失败，原始资产仍可按固定版本下载，不会截断历史。升级时，显式固定 `adapter_version` 的部署配置也要更新到 `0.4.0`；Session 格式仍为 `opencode-export-json.v1`。

文本入口关闭工具，并明确拒绝 Skill pins。`file-turn.v1` 只放行固定 MCP 的 `report_render`，以及显式 pins 对应的原生 `skill` 工具。Skill 包恢复到私有 `pinned-skills/<name>`，保持清单、脚本和参考文件原样；适配器只传名称和路径，由原生工具加载正文。重名、越界路径及包内嵌套 `SKILL.md` 会被拒绝，实际加载结果中的名称和目录也必须对应分配的 pin。[固定版 Skill 工具](https://github.com/anomalyco/opencode/blob/v1.19.6/packages/opencode/src/tool/skill.ts)

MCP 程序必须是受信 image 提供的可执行文件，位于可写 HOME 和工作区之外。工作目录、新结果文件、上一轮报告路径及 Skill 路径由执行分配提供，任务正文不能选择程序。适配器关闭项目配置、外部 Skill、外部插件及不需要的资源发现，不开放 shell、编辑或网络工具。第三方 Skill 中的程序仍按不可信代码处理，必须留在已验证的隔离区。

文件成功需要真实的多步原生工具完成记录和最终回答。适配器逐项比对 stdout 与原始导出的 message、part、call ID、参数及结果，要求最终 assistant 为 `finish=stop`、有完成时间且没有错误；工具失败、截断、额外工具、错误目录或改写旧历史均拒绝。guest 随后还要验证分配的新结果是普通文件。仅打印 `done` 或一个 `step_finish` 不足以成功。[固定版原生事件输出](https://github.com/anomalyco/opencode/blob/v1.19.6/packages/opencode/src/cli/cmd/run.ts)

## 模型与部署边界

隔离路径固定为 `chat-completions.v1`，使用原生内置的 `@ai-sdk/openai-compatible`，provider 名为 `agentmoor`；主模型和辅助模型都固定为同一分配。它访问执行区外限权网关的 `/v1/chat/completions`。现有受信文本入口保留内置 `openai` provider 的行为，默认 `openai/gpt-4.1`；不能仅靠修改 `OPENAI_BASE_URL` 把该入口当成隔离 Chat 配置。[固定版 provider 实现](https://github.com/anomalyco/opencode/blob/v1.19.6/packages/opencode/src/provider/provider.ts)

`Environment.Model` 只由受信 guest 启动器分配，不属于 SaaS 任务字段。协议、网关地址、模型、CA、输出 token 上限和 image 文件工具必须符合固定配置；存在 typed 配置时不回退到宿主环境。运行级模型 capability 仅通过 `OPENAI_API_KEY` 环境传递，不写入 provider/options；CA 使用显式 `NODE_EXTRA_CA_CERTS`。真实共享模型密钥、平台签名密钥、资产 Write/Execute 凭据、存储凭据和 Worker journal 均留在可信侧。

生产 image 须提前安装校验和固定的 **rg 15.1.0** 到 `/usr/local/bin/rg`。原生 Skill 工具依赖它；缺失时原生 CLI 可能尝试下载，不能临时给 guest 开外网补依赖。[固定版 rg 查找与下载逻辑](https://github.com/anomalyco/opencode/blob/v1.19.6/packages/core/src/ripgrep/binary.ts) · [本仓库固定安装夹具](../tests/kubernetes/install_rg.py)

适配器使用 `--pure`，另显式设置 `npm_config_offline=true`；`--pure` 本身只表示不加载外部插件，不能当成整个 CLI 已离线的证明。实际出站权限仍由受信部署的 NetworkPolicy 和限权网关限制。image 摘要、原生程序、MCP、资源预算和 gVisor 运行时均由部署 profile 固定，SaaS 文本不能覆盖。未配置或不可用时拒绝运行，不回退到本地子进程或普通 runc。[执行边界](security-boundary.md)

## 受信本机开发

只有明确受信的开发环境可配置 Worker 的绝对 `runtime_cli`，并使用以下进程环境变量：

| 变量 | 用途 |
| --- | --- |
| `OPENAI_BASE_URL` | 受信入口的模型地址。 |
| `OPENAI_API_KEY` | 此开发环境的模型凭据。 |
| `OPENCODE_MODEL` | 原生模型名，默认 `openai/gpt-4.1`。 |
| `OPENCODE_FILE_TOOL` | 批准的本地文件工具绝对路径，仅无 typed 分配时使用。 |

这些变量不授权客户代码或第三方 Skill 在可信 Worker 内执行。当前专项脚本配置固定 `gpt-4.1`，使用合成模型端点；这不表示已验证真实模型质量或任意模型。更换模型、CLI、依赖或运行时后要重新复验。

## 复验与当前范围

准备好项目工具链后，先运行固定版本的原生检查和单 Agent 契约：

```sh
make fmt
make check
make demo
make build
python3 tests/native_roundtrip.py opencode /absolute/path/to/opencode
make test-k8s AGENT=opencode
```

`native_roundtrip.py` 验证真实 CLI 创建、保存、销毁目录、原生导入和续聊。单 Agent 的普通 Kubernetes 契约验证报告、两次新 Job 追问及取消；它不替代 gVisor 验收。

在已满足[节点与网络前置条件](sandbox-provider.md)的环境中，使用新的证据路径运行专项，再跑完整矩阵：

```sh
make test-k8s-sandbox-provider PROVIDER_AGENT=opencode PROVIDER_SCENARIO=all PROVIDER_OUTPUT=/tmp/opencode-provider-all-new.json
make test-k8s
```

专项 `all` 覆盖文件、固定 Skill、无工具文本，以及取消、guest 丢失后恢复和缺 pin 拒绝。必须记录不同 guest Pod UID 对应的真实 CRI/Sentry、原生执行、旧 ID/历史/pin 保留、控制面网络拒绝和自然停止清理。配置或 RuntimeClass 检查通过不能代替真实执行，也不把按 UID 删除 guest 的测试说成等待原期限自然到期。

截至 2026-11-29，本轮已在 macOS ARM64 完成固定官方 1.19.6 二进制来源比对、标准原生往返、Go 文件/Skill 各三轮与两次销毁 HOME 后恢复、固定 rg 15.1.0 补验、项目 MCP 与外部 Skill 拒绝，以及正确 CA 通过、错误 CA 无模型 HTTP 请求的对照。原生事件和 raw export 使用合成业务保留为[包内解析夹具](../internal/adapters/opencode/testdata/native-1.19.6/provenance.json)。独立合成反例依据固定版原生导入的去重规则，重现了历史丢失后仍被旧校验接受的盲点；修复后原始重复身份在导入前拒绝，导入丢失或改写消息、part、参数也会失败，真实六轮和标准恢复检查重新通过。

源码 `7d0cb519fb527b20634404eaf73d6877420cab48` 的 `PROVIDER_SCENARIO=all` 在 Linux ARM64 首轮通过。文件、Skill、文本各三轮，使用三个不同 Pod 恢复原生 ID；共 14 个实际 gVisor guest。活跃工具取消约 **1.261 秒**，旧 checkpoint 和版本保持；按 UID 删除运行中 guest 后任务失败，原 UUID 重投不另建 guest，新 UUID 从旧成功结果恢复。缺 pin 真实工具失败，无成功资产或 checkpoint。

三次 Skill 脚本 proof 核对九个私有路径不可读、共享凭据环境缺失、只读镜像写入 EROFS、主 API/Kubernetes API 两条连接超时；来源 head 升到 v2 后仍执行固定 v1 包。每轮核对实际 CRI、runsc/Sentry 和停止清理，最后独立确认自有节点、临时镜像标签已删除，原有集群不变。文本场景另复读 11 份旧资产字节。实际参考组合为 containerd 2.4.2、runsc release-20261123.1/systrap、Calico 3.33 和禁 swap 的专属节点；Linux x64 仅固定官方摘要，未执行本轮原生程序。真实模型质量、生产 HA、任意逃逸与实等十五分钟自然到期不属于本轮结论。

同一源码的完整六 CLI `make test-k8s` 通过 24 组公开 HTTP 检查和 12 次新 Pod 追问，六个运行时的原生执行取消均通过；这是普通受信文本回归。索引分别保留各阶段的实际源码与未提交文件摘要，原始归档含 401 个校验过的普通文件；没有把后续文档头或早期本机控制冒充最终集群来源。[完整来源与原始证据](evidence/opencode-gvisor-execution-2026-11-29.json)
