# Pi 适配器

适配器 ID 为 `pi`，针对官方 **Pi 1.7.0**。它通过同一套 SaaS HTTP 接口运行文本任务、下载版本化结果，并在新 Pod 恢复同一个原生会话继续追问。模型端点仍由部署方配置。

## 能力范围

| 能力 | 本适配器的处理方式 |
| --- | --- |
| 工作区发现 | 使用专属 `.pi/` 目录。共享 `.agents/skills/` 本身不作为 Pi 身份。 |
| Skill 资产 | 从 `.pi/skills/` 与 `.agents/skills/` 发现，保留原始清单与包内文件，恢复到新路径。 |
| Session 资产 | 读取原生 v3 JSONL 的 session header，使用其中的 ID，保留原文件字节和文件名。 |
| 文本任务与追问 | 声明 `text-turn.v1`、`continue-turn.v1`；首轮分配 UUID，追问加载已恢复的原 JSONL。 |
| Workspace / Artifact | 复用共用快照、不可变版本与校验恢复。 |

首批文本模式关闭工具、Skill 加载、扩展、MCP、提示模板、主题与工作区上下文文件，忽略需要信任的项目配置，并关闭启动时网络目录获取。Skill 的资产管理与在任务中执行 Skill 是分别验收的能力。文件工具任务仍使用已经通过对应验收的适配器。

## 部署配置

在 Worker 的受信配置中选择 `scope.adapter: "pi"`，`runtime_cli` 指向官方 Pi 安装包内可执行文件的绝对路径。保留整份发行目录；原生模块和资源与可执行文件一同安装，不能只复制一个文件。

本适配器使用 OpenAI Chat Completions 兼容端点。部署方通过 `OPENAI_BASE_URL`、`OPENAI_API_KEY`、`PI_MODEL` 指定端点、模型凭据与模型 ID；凭据使用部署环境的 Secret 注入，不放进任务正文或 Agent 工作区。适配器生成私有模型配置，密钥通过显式环境变量引用，按数据处理。

每个任务都有私有 Home、Agent 配置与分配的 Session 目录。继续执行先把固定父版本恢复到新目录，再核对原生 ID 和工作目录，加载原文件。Pi 使用 header 中的原工作目录，部署模板应像现有集群契约一样，在各 Pod 保持稳定的工作区路径；恢复过程不改写 header 或把旧提示重新提交为新会话。

客户代码与第三方 Skill 仍必须经过已验证的强隔离提供方。当前 Pi 的文本接入不改变既有 Codex 生产提供方范围；部署方不能据此把不可信 Pi 任务改为本地子进程运行。缺少匹配隔离提供方时继续拒绝。[执行边界](security-boundary.md)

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

原生往返检查真实 CLI 创建会话、平台保存、删除原目录、恢复原文件后续聊；本机脚本模型确认新请求确实包含第一轮随机标记。集群契约通过公开 HTTP 检查文本报告、固定版本、执行中取消及两次新 Pod 原 ID 追问，不需要真实模型密钥。这些合成模型结果与真实模型、实际文件工具及强隔离运行分别记录。

固定上游来源：[Pi v1.7.0](https://github.com/earendil-works/pi/releases/tag/v1.7.0) · [会话格式](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/session-format.md) · [自定义模型](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/docs/models.md) · [CLI 参数](https://github.com/earendil-works/pi/blob/v1.7.0/packages/coding-agent/src/cli/args.ts)。Linux ARM64/x64 的发行校验和固定在[安装夹具](../tests/kubernetes/install_native.py)，实际版本和通过范围见[验收矩阵](mvp.md)。

2026-11-28 至 29 日，修复源码 `584d541` 的原生 macOS ARM64 往返、Linux ARM64 单 CLI 集群验收通过；`a41925e` 的完整五 CLI 矩阵和 `make fmt/check/demo` 通过。保留首版集群失败与真实 system 字符串事件解析的修复前后对照，完整包校验、同 ID 历史、密钥按数据处理、具名拒绝和资源清理均有独立记录。[源码与原始证据](evidence/pi-adapter-2026-11-29.json)。Linux x64 仅固定了官方安装摘要，本轮没有执行该架构的真实 CLI。
