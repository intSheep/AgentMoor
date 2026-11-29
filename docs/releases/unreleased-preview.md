# 下一版 SDK 0.x 预览（准备中）

当前准备版本为 [v0.1.0-alpha.3](v0.1.0-alpha.3.md)。版本说明列出本轮新增 API 与迁移；本页保留准备状态，不表示新标签已发布或远程安装已通过。主指南的固定安装和资产起步包仍使用已发布 alpha2，历史版本保持原内容。

## 执行环境

`Environment.Model`、`ControlDir` 和 `Code` 是受信 launcher 交给适配器的值，不是 SaaS 运行时选项。Worker JSON 配置 `control_dir` 也不是 SDK 部署请求类型；适配器收到的 `Environment.ControlDir` 已由启动器明确分配。具名字段迁移和目录责任见[版本说明](v0.1.0-alpha.3.md#执行环境与模型)。

## 原生模型协议

四个原生协议常量、网关 BaseURL 与 capability 边界见[执行环境与模型](v0.1.0-alpha.3.md#执行环境与模型)。声明 IsolatedRuntime 不等于通过隔离验收。

## 代码任务接口（源码预览）

CodeExecutor、固定 CodeConfig、AssetRef/InitialWorkspace、有界 CodeFailure 与双流 helper 的变化见[代码任务接口](v0.1.0-alpha.3.md#代码任务接口)及[CLI helper](v0.1.0-alpha.3.md#原生版本与-cli-helper)。客户项目只在外层已验证 gVisor 中执行，不提供本地/runc fallback。

## 原生版本输出

可选 RuntimeVersionNormalizer 的完整输出识别、规范版本匹配与旧适配器行为见[版本说明](v0.1.0-alpha.3.md#原生版本与-cli-helper)。

## 公开 HTTP 客户端恢复

`--resume` 和 `expected_parent` 属 HTTP/示例契约，没有新增 SDK Question/Checkpoint 别名。[支持范围](v0.1.0-alpha.3.md#http-客户端与支持范围)单独列出其与 SDK 验收的关系。发布后按实际来源另记远程下载结果，不把源码准备或维护者合成验收当作真人第三方反馈。
