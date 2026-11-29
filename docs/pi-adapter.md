# Pi 适配器

适配器 ID 为 `pi`，当前适配器版本为 **0.2.0**，针对官方 **Pi 1.7.0**。它通过同一套 SaaS HTTP 接口运行任务、下载版本化结果，并在新 Pod 恢复同一个原生会话继续追问。0.2.0 的源码新增文件工具与固定 Skill 接入；本页末尾单独记录实际验收范围。

## 能力范围

| 能力 | 本适配器的处理方式 |
| --- | --- |
| 工作区发现 | 使用专属 `.pi/` 目录。共享 `.agents/skills/` 本身不作为 Pi 身份。 |
| Skill 资产 | 从 `.pi/skills/` 与 `.agents/skills/` 发现，保留原始清单与包内文件，恢复到新路径。 |
| Session 资产 | 读取原生 v3 JSONL 的 session header，使用其中的 ID，保留原文件字节和文件名。 |
| 文本任务与追问 | 声明 `text-turn.v1`、`continue-turn.v1`；首轮分配 UUID，追问加载已恢复的原 JSONL。 |
| 文件任务与追问 | 新增 `file-turn.v1`；原生 Pi 调用固定 report MCP 的 `render`，写入分配的新结果文件，再由 guest 验证并交付。 |
| 任务中的 Skill | 将冻结的 pins 恢复到私有 `.pi/agent/skills/<name>`，保留原包内容；通过原生 Skill 参数选择清单，由原生 `read` 工具读取。 |
| Workspace / Artifact | 复用共用快照、不可变版本与校验恢复。 |

文本模式继续关闭工具、Skill 加载、扩展、MCP、提示模板、主题与工作区上下文文件，忽略需要信任的项目配置，并关闭启动时网络目录获取。文本入口收到 Skill pins 会明确拒绝，原生输出中出现工具执行或工具结果也会拒绝，不会忽略这些内容后报告成功。

文件模式只启用原生 `read` 和 `mcp__report__render`。适配器用 `--no-extensions --extension builtin:mcp` 只载入内置 MCP，用 `--no-skills --skill <已验证清单>` 显式选择冻结的 Skill。Pi 先广告 Skill 的名称、描述和路径；模型通过 `read` 读取原始清单，再调用文件工具。适配器不会把 Skill 正文改写成另一份提示。[固定版本的 Skill 规则](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/skills.md)

report MCP 的程序路径来自受信 image 配置，保存在私有原生 `mcp.json` 中；工作目录、结果路径和 Skill 路径也由分配决定。项目文件、任务正文和模型参数不能选择 MCP 程序。其它资源发现保持关闭，MCP 仅暴露 `render`。文件成功需要匹配的原生工具调用与实际执行结果、成功的工具记录、最终回答和未取消的 settled 终态；随后 guest 还要确认新结果是普通文件。[固定版本的 MCP 规则](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/mcp.md)

## 部署配置

保留整份官方 Pi 发行目录；原生模块和资源与可执行文件一同安装，不能只复制一个文件。受信开发环境中的 Worker 可以选择 `scope.adapter: "pi"`，并将 `runtime_cli` 指向官方安装包内可执行文件的绝对路径。

隔离部署由受信 profile 固定 Pi image 摘要、原生程序、文件工具、gVisor RuntimeClass、模型与资源预算。可信 Worker 只处理数据，不配置本地 `runtime_cli` 或原生 Session 目录。Pi 的模型协议固定为 `chat-completions.v1`，guest 只访问外部限权网关的 `POST /v1/chat/completions`；任务正文不能改上游、模型、协议或执行策略。

guest 分配通过内部 typed model 配置接收固定网关地址、模型、CA、输出预算、image 文件工具以及本次运行的模型 capability。这不是 SaaS 任务字段。配置存在时必须完整且协议匹配，不回退到进程环境；生成的私有 `models.json` 通过 `$OPENAI_API_KEY` 引用 capability，不写入真实共享模型密钥。共享模型密钥留在执行区外的网关，平台签名密钥、资产 Write/Execute 凭据、存储凭据和 Worker journal 也留在可信侧。

只有明确受信的开发环境使用 `OPENAI_BASE_URL`、`OPENAI_API_KEY`、`PI_MODEL` 配置直接模型访问；`PI_FILE_TOOL` 也只用于此类环境里的批准工具与合成复验。它们不授权客户代码或第三方 Skill 在本机运行。生产不可信任务必须匹配已验证的隔离提供方，配置缺失或不可用时拒绝，不回退为本地子进程或普通 runc。[执行边界](security-boundary.md)

每个任务都有私有 Home、Agent 配置与分配的 Session 目录。继续执行先把固定父版本恢复到新目录，再核对原生 ID 和工作目录，加载原文件。Pi 使用 header 中的原工作目录，部署模板应像现有集群契约一样，在各 Pod 保持稳定的工作区路径；恢复过程不改写 header 或把旧提示重新提交为新会话。

## 复验

按项目依赖准备好 Go、C 编译器、Docker、kind、kubectl 和 Python 后：

```sh
make fmt
make check
make demo
make build
python3 tests/native_roundtrip.py pi /absolute/path/to/pi
make test-k8s AGENT=pi
```

原生往返检查真实 CLI 创建会话、平台保存、删除原目录、恢复原文件后续聊；本机脚本模型确认新请求确实包含第一轮随机标记。`make test-k8s AGENT=pi` 通过公开 HTTP 检查文本报告、固定版本、执行中取消及两次新 Pod 原 ID 追问，不需要真实模型密钥。

Pi 的生产隔离路径使用独立专项命令，输出必须选择新证据文件：

```sh
make test-k8s-sandbox-provider PROVIDER_AGENT=pi PROVIDER_SCENARIO=all PROVIDER_OUTPUT=/tmp/pi-provider-all-new.json
```

`all` 覆盖文件、固定 Skill 和无工具的文本场景；也可用 `both` 只验文件/Skill，或用 `text` 单独验文本。专项验收需要在真实 gVisor guest 中执行合成 Skill 脚本，核对文件交付、两个新 Pod 原 ID 追问、执行中取消、按 UID 删除 guest 后失败并从成功 checkpoint 恢复，以及可信凭据和控制面网络的拒绝。原任务期限保持不变，这不是等待 15 分钟自然到期的验收。RuntimeClass 配置或请求协议检查通过，不能替代这些实际运行证据。改动任务、原生执行与集群交接后，还需运行完整 `make test-k8s` 矩阵。

固定上游来源：[Pi v1.7.0](https://github.com/earendil-works/pi/releases/tag/v1.7.0) · [会话格式](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/session-format.md) · [自定义模型](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/models.md) · [CLI 参数](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/cli.md)。Linux ARM64/x64 的发行校验和固定在[安装夹具](../tests/kubernetes/install_native.py)，实际版本和通过范围见[验收矩阵](mvp.md)。

## 验收记录与范围

2026-11-28 至 29 日，修复源码 `584d541` 的原生 macOS ARM64 往返、Linux ARM64 单 CLI 集群验收通过；`a41925e` 的完整五 CLI 矩阵和 `make fmt/check/demo` 通过。保留首版集群失败与真实 system 字符串事件解析的修复前后对照，完整包校验、同 ID 历史、密钥按数据处理、具名拒绝和资源清理均有独立记录。[源码与原始证据](evidence/pi-adapter-2026-11-29.json)。Linux x64 仅固定了官方安装摘要，本轮没有执行该架构的真实 CLI。

0.2.0 当前开发源码已完成 Pi 包测试、固定 Pi 1.7.0 的 macOS ARM64 原生保存/销毁/恢复检查，以及本机回环脚本模型驱动的原生 `read → report MCP → 最终回答`；该工具实际执行了合成 Skill 包中的脚本，原始原生事件也用于核对文件结果解析。上述本机检查只证明原生接线与解析行为。

2026-11-29，固定源码 `d20468a` 的 Pi `PROVIDER_SCENARIO=all` 已通过：文件、Skill、文本各三轮新 gVisor Pod，同一原生 ID 连续恢复；共 14 个真实执行 guest，覆盖执行中取消（约 0.946 秒）、精确 guest 丢失后恢复、缺 pin 失败且无成功 checkpoint。三份 Skill 脚本 proof 检查私有路径、环境、只读镜像和控制面网络；旧 pin 升为新 head 后仍执行原字节。每个成功或取消场景均核对原 Pod/CRI/Sentry 及清理，模型仍为脚本端点。

同一源码另完成 Codex 全场景隔离回归，使用真正的根 CA 与服务器叶证书链。早期依赖下载、CA-as-leaf 与缺标识字段失败保留各自来源；新增真实严格 TLS 正反例在创建集群前运行。[完整来源与范围](evidence/pi-gvisor-execution-2026-11-29.json)。Linux x64 尚未执行本轮原生程序；真实模型服务仍按计划后补。
