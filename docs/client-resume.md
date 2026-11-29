# 客户端断线后继续下载

公开的文字任务和代码任务客户端可以从保存目录继续。`--resume` 查询原任务与原 UUID，补齐经 SHA-256 校验的下载；不会把断线解释成一次新的任务执行，也不会自动取消服务器上的任务。

## 使用同一个目录继续

第一次仍按[文字任务](first-task.md)或[代码任务](code-workflow.md)运行，指定不存在的 `--output-dir`。两个脚本共用 [client_state.py](../examples/client_state.py)。从仓库运行会自动找到它；独立复制脚本时把该文件放在客户端旁，使用同一份源码版本。

网络恢复后，不再传 `--output-dir`，使用原目录：

```sh
python3 examples/first-task/client.py   --resume "$FIRST_TASK_DIR/downloads"   --token-file "$FIRST_TASK_DIR/private/submit-token"   --ca "$FIRST_TASK_DIR/public/ca.crt"

python3 examples/code-task/client.py   --resume "$CODE_TASK_DIR/downloads"   --token-file "$CODE_TASK_DIR/private/submit-token"   --ca "$CODE_TASK_DIR/public/ca.crt"
```

endpoint、task、原始内容、追问 UUID 和父版本来自目录里的原计划。如果再次显式传这些参数，必须与保存值相同。可以换用同作用域的新 token；token 不写进下载目录。代码初始上传还未完成时，另传 `--upload-token-file`；上传引用已经保存后不再需要它，原 `--source-tar` 也可以不再提供。

源码上传前会先保存私有字节副本，因此原文件随后删除也不会把上传换成另一个项目。新建目录为 0700，控制文件和下载为 0600；不把目录作为可执行工作区。

## 恢复时会发生什么

- 发送前保存准确请求字节、UUID 和完整父 checkpoint。先 GET 原请求，只有明确 404 才考虑同字节 PUT；401、403 或冲突不会当作不存在。
- 已接受的 UUID 直接继续读取，不再分配另一个。未接受的新 UUID 附带 `expected_parent`，平台在分配执行记录的同一临界段比较完整父版本。
- 已下载的文件先核固定版本、SHA 和大小。相同文件原地复用，内容冲突则停止并保留现场；文件已发布但本地收据未提交时，可以只补收据。
- 已完成目录再次恢复只复核已有请求和下载。失败、取消或中断保留原终态，不重新执行；代码完整失败诊断可补下载，缺省时明确 unavailable。

另一提交者推进了同一会话时，新追问的旧父版本会得到 409。客户端不会悄悄改为最新版本；先检查双方结果，再明确选择新的业务请求。已接受 UUID 的重放仍绑定它原来的 Parent，即使 latest 已前进。

## 保存文件与限制

`intent.json` 是不可变计划，`run.json` 保存请求、终态、上传引用和下载收据。不要手工改 UUID、内容、Ref 或摘要。文字示例同时保留 `requests.json`、`receipts.json` 和三个回复文件；代码示例保留各轮的 record、工作区、原生会话及固定交付槽。

客户端拒绝缺失或不一致的日志、未知冲突文件、符号链接、非私有目录和并行持锁进程。下载单文件上限 64 MiB，控制文件上限 8 MiB，最多 512 文件、合计 1 GiB；代码交付和诊断另有更小的固定槽限额。恢复需要服务器仍保有相应记录与版本，不延长任务期限，也不能恢复未归档的执行中进程。

旧客户端仅有 `requests.json` 的目录缺少完整绑定，不能自动导入。新的条件追问需要包含本功能的服务器；旧服务器拒绝该字段时应升级，客户端不降级成无条件提交。Adapter SDK 的发布标签和接口范围没有因此变化。

## 验证范围

`make test-client-resume` 用本机真实 HTTPS、合成数据和纯 HTTP 服务器注入丢回包、下载/收据间中断、错误 CA、冲突与日志损坏，不执行下载项目、Agent 或模型。fixture 的接收计数是不同逻辑请求的数量，不冒称真实 Worker 执行。真实平台 HTTP/Catalog 测试另验证完整父版本竞争返回 409 且零插入/调度。正式仓库、存储服务和八 Agent 矩阵结果随对应 PR 记录；真实模型和真实独立用户反馈仍分别保留门槛。

`0332a34` 已完成 `make fmt`、`make check`、`make demo` 和 `make test-services`；检查包含最终源码的 23 项真实本机 HTTPS 故障方法、29 项代码工作流控制及真实平台 API 三轮正控。PG/S3 的实际 `TestPostgresAndS3` 含同一完整父版本竞争检查，整套通过；日志并未单列每个内嵌检查的时间。默认八 Agent 普通文本矩阵另通过 32 检查、16 次新 Pod 追问及八个活跃取消。

[本轮源码、范围和清理证据](evidence/client-resume-2026-11-29.json)不包含私有日志正文。HTTP 故障 fixture 的逻辑接受计数不等同于真实 Worker 执行；已有 `471a979` 代码 gVisor 验收仍保留原执行来源，不重标为本轮结果。
