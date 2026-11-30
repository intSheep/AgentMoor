# AgentMoor

在 Kubernetes 上运行原生 Coding Agent CLI，并在 Pod 销毁后继续同一段会话。

**v0.1 技术预览** · [MIT License](LICENSE) · Go `1.27.4` · [English](README.md) · [完整文档目录](docs/README.md)

AgentMoor 让 SaaS 应用通过同一套 HTTPS 接口把任务交给 Kubernetes 上的原生 Agent CLI，并将每次执行产生的会话（Session）、Skill、工作区（Workspace）和产物文件（Artifact）独立存储在计算 Pod 之外。目前已接入 8 个主流 Agent 适配器，统一由平台管理租户作用域、版本、SHA-256 校验和与访问控制。

举个例子：你的 SaaS 可以让 Agent 汇总一份 CSV、下载报告并删除执行 Pod。如果用户之后追问某个数字是如何算出来的，SaaS 只需带着原 `session_id` 再发一次请求，AgentMoor 会拉起新 Pod、恢复工作区和原生会话，并把新的回答保存下来供下载。

## 工作原理

```mermaid
flowchart LR
    SaaS["SaaS 应用"] -- "HTTPS API (提交 / 查询 / 追问)" --> CP["AgentMoor 控制面"]
    CP <--> Store[("SQLite / PostgreSQL + S3")]
    CP --> W1["可信 Worker Job (持有密钥与游标)"]
    W1 --> G1["隔离 gVisor Guest Pod #1 (原生 CLI + 工作区)"]
    G1 -. "Pod 销毁；会话与产物已持久化" .-> Store
    Store -. "携带原 session_id 发起追问" .-> W2["新 Worker + Guest Pod #2 (恢复会话与工作区)"]
```

一次最小化的 SaaS 接入只需使用控制面签发的作用域凭据调用以下 HTTPS 接口：

```http
# 1. 提交不可变任务（传入指令、输入文本与期望输出文件名）
PUT /v1/tasks/{id}
{"instruction": "按 region 汇总 amount_cents 并输出 JSON。", "input": "region,amount_cents\neast,105\n", "output": "report.json"}

# 2. 轮询状态，并按 assets[].content_path 下载产物后校验 sha256
GET /v1/tasks/{id}

# 3. 在新 Pod 中继续同一原生会话（或通过 POST .../cancel 取消）
PUT /v1/tasks/{id}/turns/{uuid}
{"session_id": "<原生会话 ID>", "message": "哪个地区的合计最高？"}
```

请求体上限、状态码与断线续传约定见[任务契约](docs/task-contract.md)和[客户端断线恢复](docs/client-resume.md)。

### 平台保存哪些资产

| 资产类型 | 保存内容与恢复方式 |
| --- | --- |
| Session | 保留原生对话记录、Session ID 及适配器识别的关联文件。文件型 Agent 支持整目录恢复；OpenCode 通过原生 CLI 导入导出。 |
| Skill | 打包清单、脚本与参考文件，记录名称、声明版本、依赖与来源；恢复到全新路径。 |
| Artifact | 扫描控制面指定的输出目录，每次内容变更生成不可变新版本，历史版本仍可按固定引用下载。 |
| Workspace | 快照目录树、普通文件、标准权限及受支持的相对软链接；恢复时校验 SHA-256，目标已存在时拒绝覆盖。 |

运行时钩子可执行一次 `sync`，也可用 `watch` 持续扫描变更。每个 Worker 只获取与当前任务绑定的短期凭据；存储默认使用 SQLite + 本地磁盘，也支持 PostgreSQL + S3 兼容对象存储。

## 支持的 Agent

| Agent | 固定 CLI 版本 | 文本任务与同会话追问 | 文件工具与固定 Skill 脚本 | gVisor 报告、Skill 与文本 | [代码修改任务](docs/code-workflow.md) |
| --- | --- | --- | --- | --- | --- |
| Codex CLI | `0.171.0-alpha.13` | 支持 | 支持 | 支持 | 支持 |
| [Pi](docs/pi-adapter.md) | `1.7.0` | 支持 | 支持 | 支持 | 暂不支持 |
| [Claude Code](docs/claude-adapter.md) | `2.1.330` | 支持 | 支持 | 支持 | 暂不支持 |
| [Gemini CLI](docs/gemini-adapter.md) | `0.70.0` | 支持 | 支持 | 支持 | 暂不支持 |
| [OpenCode](docs/opencode-adapter.md) | `1.19.6` | 支持 | 支持 | 支持 | 暂不支持 |
| [Kimi Code](docs/kimi-adapter.md) | `2.8.1` | 支持 | 支持* | 支持 | 暂不支持 |
| [GitHub Copilot CLI](docs/copilot-adapter.md) | `1.0.117` | 支持 | 支持* | 支持 | 暂不支持 |
| [Qwen Code](docs/qwen-adapter.md) | `0.29.0` / Node `24.22.3` | 支持（需固定控制路径） | 支持 | 支持 | 暂不支持 |

- 8 个适配器均已保存 Session、Skill、Workspace、Artifact 四类资产，并通过 gVisor 隔离下的报告、固定 Skill 与文本全流程验收；完整代码项目修改与固定测试复验（[代码工作流](docs/code-workflow.md)）当前由 Codex 提供，OpenCode 代码支持已在规划中。
- `*` Kimi Code 与 GitHub Copilot CLI 的文件和 Skill 执行通过隔离启动器完成；其普通可信 Worker 直接路径仅支持文本任务。
- Qwen Code 跨轮续聊需要保持相同的绝对控制路径，同时由调度端重建物理控制目录、`HOME` 与工作区；其 Linux gVisor 执行已在 ARM64 合成模型下验收，x64 仅完成源码核验。

完整验收矩阵、已验证提交与限制见 [v0.1 验收记录](docs/mvp.md)。

## 安全与不可信执行边界

- **不可信代码必须强隔离：** 客户代码与第三方 Skill 统一按不可信代码处理，在部署方配置的 Linux/gVisor Guest Pod（`untrusted-isolated.v1`）中运行，绝不进入可信 Worker 容器。
- **密钥留在可信侧：** 平台签名密钥、Write/Execute 凭据、数据库/对象存储凭据、Worker 游标与平台共享上游模型密钥均不挂入 Guest；模型访问通过执行区外的限权网关转发。
- **失败关闭，不静默回退：** 执行策略、RuntimeClass、宿主挂载和网络策略由受信部署配置决定，SaaS 任务文本无法覆写。未配置或未验证隔离提供方时直接拒绝执行，不回退为本地子进程或普通 `runc`。
- **区分开发直跑路径：** 本地直接执行仅用于明确受信的开发环境与合成验收。详见[不可信执行边界](docs/security-boundary.md)与[隔离提供方](docs/sandbox-provider.md)。

## 快速开始

### 选择你的接入路径

| 你的目标 | 从哪里开始 |
| --- | --- |
| 2 分钟本地体验资产保存与恢复 | 运行 `make demo`（见下文） |
| 在本地 `kind` 集群一键复现跨 Pod 追问（免模型 Key） | 运行 `make test-k8s AGENT=codex`（见下文） |
| 部署到自有 Linux/gVisor 集群并从 SaaS 提交任务 | [提交第一个任务](docs/first-task.md) · [断线恢复](docs/client-resume.md) · [报告消费端示例](examples/report-consumer/README.md) |
| 上传代码项目、修改并运行测试（Codex 预览） | [代码工作流](docs/code-workflow.md) |
| 在独立 Go 模块中实现新的 Agent 适配器 | [Go Adapter SDK](docs/adapter-sdk.md)（`github.com/intSheep/AgentMoor/sdk@v0.1.0-alpha.3`）· [起步示例](examples/sdk-adapter/README.md) |

### 1. 本地资产恢复演示

在 macOS 或 Linux 安装 Go `1.27.4`、C 编译器、Make 和 Python 3 后执行：

```sh
make demo
```

该命令会启动本地服务、依次上传四类资产、重复同步一次，再恢复工作区并逐字节比对（输出四条 `v1` 记录及 `Workspace restored and verified.`）。也可直接用构建产物检查示例工作区：

```sh
./bin/agentmoor adapters
./bin/agentmoor detect testdata/codex
./bin/agentmoor skills codex testdata/codex
```

### 2. Kubernetes 跨 Pod 追问复验（`kind`，无需模型密钥）

```sh
make check-kind-prereqs  # 检查本机 Docker、kind、kubectl 等前置工具
make test-k8s AGENT=codex
```

`make test-k8s` 会拉起一次性 `kind` 集群与确定性模拟模型端点（无需真实模型 API Key；首次拉取镜像与固定 CLI 需联网），验证首轮交付、执行中取消以及换新 Pod 连续追问两次。前置条件与预期输出见[一条命令复验](docs/task-contract.md#一条命令复验)。

## 开发与测试

```sh
make check                 # 格式检查、go vet、竞态测试与构建
make demo                  # 本地服务端上传、重同步与工作区恢复演示
make test-k8s              # 在 kind 集群验证交付、取消与跨 Pod 追问
make test-k8s-file-report  # 在 kind 验证 Codex 文件工具与跨 Pod 编辑
make test-k8s-skills       # 在 kind 验证固定原生 Skill、脚本执行与跨 Pod 加载
make test-k8s-code CODE_OUTPUT=/tmp/code-acceptance.json  # Codex 代码修改与独立 gVisor 重放
make test-services         # 通过 Docker Compose 测试 PostgreSQL 与 S3 兼容存储
make test-k8s-persistent   # 在 PostgreSQL + S3 与 API 重启条件下跑通 Codex 文件/Skill 流程
```

原生 CLI 会话恢复也可脱离集群在本地运行（`python3 tests/native_roundtrip.py <adapter> <可执行文件绝对路径>`）。Worker 配置、文件/Skill 契约细节与版本冲突处理见[运行手册](docs/operations.md)和[文件交付和多份产物](docs/task-contract.md#文件交付和多份产物)。

## 当前状态与边界

- **技术预览（`v0.1`）：** 集群验收在本地 `kind`/gVisor 环境下使用真实固定版本 CLI 对接确定性模拟模型端点；欢迎使用真实模型跑通后通过 [CONTRIBUTING.md](CONTRIBUTING.md) 反馈（请附带 CLI 与模型版本）。
- **Go Adapter SDK（`0.x`）：** 请固定 `github.com/intSheep/AgentMoor/sdk@v0.1.0-alpha.3`；在积累足够独立外部接入反馈（[适配器接入反馈模板](.github/ISSUE_TEMPLATE/adapter-integration.md)）并冻结 `1.0` 前，`0.x` 接口仍可能调整。
- **暂不做：** 跨 CLI 原生会话迁移、运行中进程的热迁移，以及任务取消后对外部副作用的自动回滚。
- **详细进展：** 见 [v0.1 验收记录](docs/mvp.md) 与 [路线图](docs/roadmap.md)。

## 文档导航

常用文档如下，全部设计、安全与验收文档请见 [docs/README.md](docs/README.md)：

- **上手与集成：** [提交第一个任务](docs/first-task.md) · [代码工作流](docs/code-workflow.md) · [任务契约](docs/task-contract.md) · [运行手册](docs/operations.md)
- **安全与底层架构：** [不可信执行边界](docs/security-boundary.md) · [隔离提供方](docs/sandbox-provider.md) · [资产生命周期](docs/asset-lifecycle.md) · [凭据生命周期](docs/authentication-policy.md)
- **SDK、验收与协作：** [Go Adapter SDK](docs/adapter-sdk.md) · [v0.1 验收记录](docs/mvp.md) · [路线图](docs/roadmap.md) · [仓库协作规范](AGENTS.md)

## 参与贡献与开源协议

参与流程、SDK 接入反馈与 PR 规范见 [CONTRIBUTING.md](CONTRIBUTING.md)。本项目基于 [MIT License](LICENSE) 开源。
