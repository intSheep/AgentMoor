# SDK 0.x 后续预览变更

[v0.1.0-alpha.3](v0.1.0-alpha.3.md) 已发布，主指南与资产起步包推荐固定 alpha3。对应接口、迁移及[真实远程来源验证](../evidence/sdk-alpha3-release-2026-11-29.json)已归入该版本；本页保留导航，后续未发布变化另行记录。历史标签和版本说明保持原内容。

## 执行环境

`Environment.Model`、`ControlDir` 和 `Code` 是受信 launcher 交给适配器的值，不是 SaaS 运行时选项。Worker JSON 配置 `control_dir` 也不是 SDK 部署请求类型；适配器收到的 `Environment.ControlDir` 已由启动器明确分配。具名字段迁移和目录责任见[版本说明](v0.1.0-alpha.3.md#执行环境与模型)。

## 原生模型协议

四个原生协议常量、网关 BaseURL 与 capability 边界见[执行环境与模型](v0.1.0-alpha.3.md#执行环境与模型)。声明 IsolatedRuntime 不等于通过隔离验收。

## 代码任务接口（alpha3）

CodeExecutor、固定 CodeConfig、AssetRef/InitialWorkspace、有界 CodeFailure 与双流 helper 的变化见[代码任务接口](v0.1.0-alpha.3.md#代码任务接口)及[CLI helper](v0.1.0-alpha.3.md#原生版本与-cli-helper)。客户项目只在外层已验证 gVisor 中执行，不提供本地/runc fallback。

## 原生版本输出

可选 RuntimeVersionNormalizer 的完整输出识别、规范版本匹配与旧适配器行为见[版本说明](v0.1.0-alpha.3.md#原生版本与-cli-helper)。

## 公开 HTTP 客户端恢复

`--resume` 和 `expected_parent` 属 HTTP/示例契约，没有新增 SDK Question/Checkpoint 别名。[支持范围](v0.1.0-alpha.3.md#http-客户端与支持范围)单独列出其与 SDK 验收的关系。远程模块验证已经单独记录；维护者合成验收仍不等于真人第三方反馈。
