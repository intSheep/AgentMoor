# 下一版 SDK 0.x 预览（未发布）

本页记录当前源码相对已发布 `v0.1.0-alpha.2` 的变化，不是新的发行标签。`alpha.2` 及历史标签保留原内容；积累真实独立接入反馈后才评审 1.0。

## 执行环境

- `Environment.Model *ModelConfig` 传入受信启动器固定的模型协议、网关、运行级 capability、CA、文件工具与输出预算。任务正文不能提供或覆盖这些设置。
- 新增可选 `Environment.ControlDir string`。需要原生 cwd 保持稳定的适配器可要求这个明确分配的全新私有目录；没有分配时拒绝该执行路径，不从资产 cwd 或 HOME 父路径推导。普通资产读取与已有适配器可以忽略该字段。
- 当前 `nativeguest` 在全新执行根内创建固定逻辑路径的 `controller` 目录，与业务工作区和每轮随机 HOME 分开。它不是新的 SaaS 请求字段；归档和 HTTP 的原有字段保持。

迁移时使用具名字段初始化 `sdk.Environment{Executable: ..., Workspace: ..., Home: ...}`。无字段名的结构体字面量会因字段增加而编译失败。需要上述新能力的调用方必须固定包含它们的后续预览版本，不能以 `alpha.2` 运行当前源码示例。

Worker 的受信部署配置另可指定 `control_dir`，仅在明确的 `execution_policy: trusted-local.v1` 和原生 CLI 配置下生效。它与状态、资产和可执行文件路径分开；每回合创建新目录，已存在则拒绝，结束后只删除本回合创建的目录。该字段没有加入 SDK 类型或 SaaS 任务格式；不可信隔离路径仍由 guest 启动器分配目录，拒绝这个本地配置字段。

## 原生模型协议

当前源码包含 `ModelProtocol`、`ModelConfig` 与可选 `IsolatedRuntime`，协议常量为 `ModelResponses`、`ModelChatCompletions`、`ModelMessages`、`ModelGenerateContent`。Messages 和 GenerateContent 使用网关 origin，另两种使用 `/v1`；模型与权限由受信部署固定。声明接口本身不证明隔离或运行时兼容性，仍须完成各固定版本的实际验收。

这些名称尚未进入 `alpha.2`。发布后另记确切版本、来源提交、校验和和仓库外接入结果；本页不提前声明外部用户验收完成。

## 代码任务接口（源码预览）

新增可选 `CodeExecutor` / `CodeTurn`，与现有报告文件接口分别声明。`Environment.Code *CodeConfig` 只接受受信部署固定的最终检查命令和输出上限；客户代码必须经已验证的 gVisor 提供方执行，声明接口或配置本身不授予本地执行权限。

`Spec.InitialWorkspace` 使用可比较的 `AssetRef` 值，首次代码任务固定上传项目的版本与摘要，续轮从成功 checkpoint 恢复。`AssetKey` 和 `AssetRef` 别名允许 SDK 接入方构造该值。旧模式不接受初始项目；零值不增加旧 JSON 字段。初始化 `Spec` 时也须使用具名字段。

`CodeFailure` 保留固定错误码及有界诊断数据。完整失败包通过独立的 HTTP `diagnostics` 引用下载，不进入成功资产或下一轮 checkpoint；取消或期限内未完成封包时可以没有诊断引用。

`RunCLIWithOutput` / `CommandOutput` 捕获真实进程退出码、时间和有界 stdout/stderr；`RunCLIWithOutputBudget` 另共用两流的总字节预算。它们只使用明确传入的环境，并在取消或输出超界时停止所分配的进程组；原生工具另建进程组时，完整 guest 停止仍由外层提供方确认。它们与已有 `RunCLIInput` 一样不提供隔离；旧函数的行为保持。上述接口尚未发布，正式执行范围以对应固定版本的实际验收为准。

## 原生版本输出

新增可选 `RuntimeVersionNormalizer` 接口，方法为 `NormalizeRuntimeVersion(string) (string, bool)`。输入是私有版本探针获得并去除首尾空白的原生 stdout；仅映射已验证的完整输出形状并返回 true，未知输出原样返回 false。`Inspect` 要求形状已识别且规范版本与 `Descriptor.TestedRuntime` 精确匹配，不实现该接口的旧适配器行为保持。

这让带固定版本提示行的 CLI 可以使用规范版本号，同时拒绝截断、额外输出和不同版本；没有增加 RuntimeInfo 字段或强制适配器方法。该接口是当前源码的 0.x 预览增量，尚未包含在 `alpha.2`，历史标签不移动。

## 公开 HTTP 客户端恢复

文字/代码示例新增显式 `--resume`，依赖同版本 `examples/client_state.py`。旧的仅含 requests/receipts 的目录不能自动导入；新目录在首次发送前保存完整请求与 UUID，下载冲突不会覆盖。追问新增可选 `expected_parent` 数据条件，旧省略 wire 保持；使用新客户端需要支持该字段的服务器，不回退为无条件追问。此变更没有给 Adapter SDK 添加 Question/Checkpoint 别名，也没有发布或移动既有标签。
