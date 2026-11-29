# Gemini CLI 适配器

适配器 ID 为 `gemini-cli`，版本 **0.4.0**，固定针对 **Gemini CLI 0.70.0**。本页描述当前实现；真实 gVisor 全场景仍在验收，完成前不扩大首页支持范围。

## 原生会话和任务

原始 Session 保持 `gemini-chats.jsonl.v1`；旧 JSON 资产的发现和读取规则不变。执行前校验并冻结原始 JSONL，执行后要求完整原字节前缀仍在。单条 journal 和任务 Skill 包的执行校验上限各为 32 MiB，超限明确失败，不截断资产。

Gemini 会用相同 message ID 追加工具从 scheduled 到 success/error 的更新，恢复时还会追加 `$set` 和 `$patch`。适配器构建派生校验视图，保留原始字节；不把更新算作另一次调用，也不忽略能改写历史的控制记录。未知控制、清空或回退、改旧问题/参数/结果、外来身份、未完成工具和额外当前消息均拒绝。

每轮在新 HOME 内建立私有 `controller` 目录作为原生工作目录，报告 MCP 的 cwd 单独指向业务工作区。这样，客户的 GEMINI.md、settings、hooks、MCP 和同名 Skill 仍保存在资产中，但不会替换本次执行配置。恢复使用原生 `--list-sessions` 建立本轮项目映射，再按原 UUID `--resume`；查询不是一次任务执行。

文件任务只开放部署者选定的 `mcp_report_render`。程序必须是可写 HOME 和业务工作区之外的绝对可执行文件；结果必须是分配的新普通文件。stdout、持久化工具结果、参数、结果顺序和最终回答必须一致，不能只看 CLI 退出码、`result.status=success` 或 `done`。

首版文件任务允许一个显式固定版本 Skill。原包清单、脚本、参考文件及权限恢复到私有 `HOME/.gemini/skills/<name>`，由原生 `activate_skill` 加载；激活结果必须绑定分配的原始正文和资源目录，然后才允许报告工具执行。包内符号链接、嵌套清单、多个 pins 和执行期间改写固定包均拒绝；输出和缓存应放在分配的工作区或私有缓存目录。文本任务关闭工具并拒绝 pins。

升级时，把显式 `adapter_version` 配置更新到 `0.4.0`；原生 CLI 版本和 Session 格式保持不变。已有资产仍可按固定版本下载，不符合受限执行格式的旧历史会拒绝执行。

## 模型和部署

模型协议为 `generate-content.v1`，保留原生 GenerateContent 格式。受信部署固定模型 ID，使用以下精确上游地址：

```text
https://<部署方模型服务>/v1beta/models/<固定模型>:streamGenerateContent?alt=sse
```

模型名首版只支持最多 128 字符的字母、数字、点、短横线和下划线，首字符必须为字母或数字；不支持带 slash/colon 的资源名。URL 中的模型由部署 profile 派生并绑定本轮 capability，任务不能换模型、路径或 query。

guest 的 BaseURL 为网关 origin；`GEMINI_API_KEY` 只持本轮短期 capability，原生请求使用唯一 `X-Goog-Api-Key`。原生 bearer 开关会产生双认证，适配器不启用它；网关拒绝双认证、重复 key 和其他认证来源。共享模型 key 留在可信网关，出站才替换为上游 `X-Goog-Api-Key`。input/output 交接仍用各自的 Bearer capability。

`Environment.Model` 由受信启动器提供，优先于宿主环境。输出上限采用分配的 `maxOutputTokens`，thinking 关闭；请求、工具定义、原生 data-only SSE、STOP/EOF、预算、撤销和期限都须通过校验。原生参数、admin policy、模型设置和文件工具均留在适配器/受信部署，不交给 SaaS。 响应的标识、审核标记和 token 分类统计按[厂商公开 schema](https://aistudio.google.com/api-reference/generate-content)做有界校验及离线重放，受阻响应、隐藏 thinking、超预算或未完成终态仍拒绝；不将文档构造的样本当作真实供应商流量。

仅在明确受信的本机开发环境，无 typed 分配时可以使用 `GEMINI_API_KEY`、`GOOGLE_GEMINI_BASE_URL`、`GEMINI_MODEL`、`NODE_EXTRA_CA_CERTS` 和 `GEMINI_FILE_TOOL`。这不授权客户程序在可信 Worker 内直接执行。[隔离部署](sandbox-provider.md)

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
