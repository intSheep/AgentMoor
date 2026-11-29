# Gemini CLI 适配器

适配器 ID 为 `gemini-cli`，版本 **0.4.1**，固定针对 **Gemini CLI 0.70.0**。源码 `fc062b9` 已完成真实 Linux ARM64/gVisor 全场景验收；范围和原始证据见下方。

## 原生会话和任务

原始 Session 保持 `gemini-chats.jsonl.v1`；旧 JSON 资产的发现和读取规则不变。执行前校验并冻结原始 JSONL，执行后要求完整原字节前缀仍在。单条 journal 和任务 Skill 包的执行校验上限各为 32 MiB，超限明确失败，不截断资产。

Gemini 会用相同 message ID 追加工具从 scheduled 到 success/error 的更新，恢复时还会追加 `$set` 和 `$patch`。适配器构建派生校验视图，保留原始字节；不把更新算作另一次调用，也不忽略能改写历史的控制记录。未知控制、清空或回退、改旧问题/参数/结果、外来身份、未完成工具和额外当前消息均拒绝。

每轮在新 HOME 内建立私有 `controller` 目录作为原生工作目录，报告 MCP 的 cwd 单独指向业务工作区。这样，客户的 GEMINI.md、settings、hooks、MCP 和同名 Skill 仍保存在资产中，但不会替换本次执行配置。恢复使用原生 `--list-sessions` 建立本轮项目映射，再按原 UUID `--resume`；查询不是一次任务执行。

文件任务只开放部署者选定的 `mcp_report_render`。程序必须是可写 HOME 和业务工作区之外的绝对可执行文件；结果必须是分配的新普通文件。stdout、持久化工具结果、参数、结果顺序和最终回答必须一致，不能只看 CLI 退出码、`result.status=success` 或 `done`。

首版文件任务允许一个显式固定版本 Skill。原包清单、脚本、参考文件及权限恢复到私有 `HOME/.gemini/skills/<name>`，由原生 `activate_skill` 加载；激活结果必须绑定分配的原始正文和资源目录，然后才允许报告工具执行。包内符号链接、嵌套清单、多个 pins 和执行后检查发现固定包变化均拒绝；输出和缓存应放在分配的工作区或私有缓存目录。文本任务关闭工具并拒绝 pins。

升级时，把显式 `adapter_version` 配置更新到 `0.4.1`；原生 CLI 版本和 Session 格式保持不变。已有资产仍可按固定版本下载，不符合受限执行格式的旧历史会拒绝执行。

## 模型和部署

模型协议为 `generate-content.v1`，保留原生 GenerateContent 格式。受信部署固定模型 ID，使用以下精确上游地址：

```text
https://<部署方模型服务>/v1beta/models/<固定模型>:streamGenerateContent?alt=sse
```

模型名首版只支持最多 128 字符的字母、数字、点、短横线和下划线，首字符必须为字母或数字；不支持带 slash/colon 的资源名。URL 中的模型由部署 profile 派生并绑定本轮 capability，任务不能换模型、路径或 query。

guest 的 BaseURL 为网关 origin；`GEMINI_API_KEY` 只持本轮短期 capability，原生请求使用唯一 `X-Goog-Api-Key`。原生 bearer 开关会产生双认证，适配器不启用它；网关拒绝双认证、重复 key 和其他认证来源。共享模型 key 留在可信网关，出站才替换为上游 `X-Goog-Api-Key`。input/output 交接仍用各自的 Bearer capability。

`Environment.Model` 由受信启动器提供，优先于宿主环境。输出上限采用分配的 `maxOutputTokens`，thinking 关闭；请求、工具定义、原生 data-only SSE、STOP/EOF、预算、撤销和期限都须通过校验。原生参数、admin policy、模型设置和文件工具均留在适配器/受信部署，不交给 SaaS。 响应的标识、审核标记和 token 分类统计按[厂商公开 schema](https://aistudio.google.com/api-reference/generate-content)做有界校验及离线重放，受阻响应、隐藏 thinking、超预算或未完成终态仍拒绝；不将文档构造的样本当作真实供应商流量。

仅在明确受信的本机开发环境，无 typed 分配时可以使用 `GEMINI_API_KEY`、`GOOGLE_GEMINI_BASE_URL`、`GEMINI_MODEL`、`NODE_EXTRA_CA_CERTS` 和 `GEMINI_FILE_TOOL`。这不授权客户程序在可信 Worker 内直接执行。[隔离部署](sandbox-provider.md)

## 2026-11-29：实际验收

固定源码 `fc062b9b1d3951c173d3e534cef61e4f4d2b62ba` 的 `make fmt/check/demo`、标准原生 roundtrip、Go 文件/Skill 各三轮、typed 文本三轮和正确 CA 均通过。六份 MCP 报告逐项确认三个模型凭据变量名不存在；错误 CA 为 12 秒诊断截止后终止、零 HTTP，不写成 CLI 自然退出。

真实 `PROVIDER_SCENARIO=all` 通过 14 个 gVisor guest：文件、固定 Skill、文本各三轮新 Pod 同 UUID；执行中取消约 0.943 秒，精确 guest UID 丢失后的原请求重投/恢复与缺 pin 拒绝均通过。每个 guest 原生任务计数为 1，关联实际 CRI/runsc/Sentry 及停止清理。三次原包脚本 proof 核对九个私有路径、限权模型环境、只读镜像 EROFS 和两条控制面端口超时拒绝；来源更新后仍执行固定旧 pin。

首次 `9f76b68` 的真实 Skill 失败保留：MCP 配置把凭据变量显式设为空值，违反了变量名须不存在的检查；旧本地测试只查长度 0，漏掉该差别。删除三个空覆盖、补存在性断言后重跑。第二次 `e4ca84f` 已完成文件、Skill 与故障恢复，但纯文本原生空函数声明被网关误拒 400；兼容空数组而不授予工具权限，并补真实 typed 文本三轮及越权/pin 负例后完整重跑，未放宽隔离探针。

同源码 Codex、OpenCode、Claude Code 全场景各 14 个 guest 回归通过，四协议共 56 个成功 guest；普通完整六 CLI 文本矩阵另通过 24 组检查和 12 次新 Pod 追问。专属节点、临时标签及运行时停止均独立核对；原有集群保持。实际为 Linux ARM64、固定 containerd 2.4.2/runsc systrap/Calico 3.33.0、SQLite/本地对象及脚本模型；Linux x64 只固定发行摘要。真实模型密钥/答案质量、生产 HA、任意逃逸及实等十五分钟自然到期另验。[全部来源、失败记录和原始归档](evidence/gemini-gvisor-execution-2026-11-29.json)

## 复验

```sh
make fmt
make check
make demo
make build
python3 tests/native_roundtrip.py gemini-cli /absolute/path/to/gemini
make test-k8s AGENT=gemini-cli
make test-k8s-sandbox-provider PROVIDER_AGENT=gemini-cli PROVIDER_SCENARIO=all PROVIDER_OUTPUT=/tmp/gemini-provider-all-new.json
make test-k8s
```

普通 Kubernetes 矩阵与可信本机原生检查不代替 gVisor。专项另记录实际 guest/CRI/Sentry、原会话和固定 pin、资源限制、网络允许/拒绝及停止清理。当前真实模型调用按既定安排后补，合成模型不用于证明真实答案质量。

## 2026-11-29：0.4.1 Skill 资源完整性修复

`3c339c7` 修复资源树摘要的文件边界歧义：每个普通文件将长度与原字节一同纳入摘要，目录长度固定为 0。原先一个文件的内容可能包含下个文件的头部，拆成两个文件后旧摘要输入仍相同；现在能区分两棵资源树。内容、模式、名称、层级、空文件/目录变化均有真实文件测试，原包与目录元数据稳定性保持。

固定 Gemini 0.70.0 的两组真实 Mac 合成执行中，同一原始 Skill 脚本实际拆分资源，SKILL.md、脚本和规则文件不动；两边 native CLI 均退出 0、实际写入报告并给出成功终态。只替换旧摘要的对照错误接受，新生产摘要在同一执行后检查明确拒绝原包变化。原请求/SSE、stdout、journal 和资源前后字节已独立复核；这组私有目录留作证据，不声称已销毁，也不作为 gVisor 或续问验收。

同一源码另在真实 Linux ARM64/gVisor 完成 Skill 三轮同 UUID 接续和缺 pin 拒绝，共 4 个实际 guest；普通受信六 CLI 矩阵另通过 24 组检查、12 次新 Pod 追问。make fmt/check/demo、刚构建程序的原生往返与 typed 原生文件/Skill/文本九轮及既有错误控制均通过。两个专属集群、9 个镜像标签与 31 个构建容器已独立核实回收，原 3 节点及原 API-Kimi 缓存不变。

CLI 版本、`gemini-chats.jsonl.v1`、任务接口、模型协议和 SDK 均未变。固定 adapter_version 的部署改用 0.4.1；历史资产字节与版本不重写。原 0.4.0 全场景证据保留其历史来源，本次只声明上述增量复验。[源码、实际允许/拒绝与原件/派生说明](evidence/gemini-skill-integrity-2026-11-29.json)。
