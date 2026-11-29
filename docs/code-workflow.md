# 上传代码、修改并运行测试（验收中）

代码任务让 SaaS 上传一个固定版本的项目，下载原生 Agent 实际修改的代码与测试结果，并在新的 Pod 中继续修改同一个会话。当前实现使用 Codex `0.171.0-alpha.13`、adapter `0.6.0` 和固定 `gpt-5.5` Responses 工具格式；正式支持范围待本项真实 gVisor 验收记录完成后确认。

## 部署者配置

先按[第一个任务](first-task.md)准备专用 Linux Kubernetes/gVisor、公开 CA、固定摘要镜像、平台 PVC/RBAC、受信 Worker 和模型网关。代码任务复用该例的 Dockerfile 和部署模板；镜像包含 Python 标准库及固定 Codex。生产节点与网络须实际验证，普通容器或 RuntimeClass 名字不代替隔离验收。

使用本例固定作用域 `example / code / code-job / codex`。平台、Worker、追问配置和三份凭据必须相同；每个作用域只有一个不可变首轮任务。为新的首轮项目分配新作用域，不改写已经交付的版本。

本例的[配置生成器](../examples/code-task/configure.py)复用原部署模板，增加部署方固定的代码检查配方。`--image` 必须是包含本功能的固定源码所构建的 `仓库@sha256:...`；`--upstream` 必须是受信的 HTTPS `/v1/responses` 地址。

```sh
python3 examples/code-task/configure.py \
  --image "$CODE_TASK_IMAGE" \
  --upstream "$CODE_TASK_UPSTREAM" \
  --service-ip "$CODE_TASK_SERVICE_IP" \
  --output-dir "$CODE_TASK_DIR/config"
```

它生成 `sandbox.json`、`worker.json`、`turns.json`、`platform.json` 和 `initial-job.json`。审核并在专用部署中使用这些文件；首轮 Job 名为 `first-code-task`。其余 TLS、Secret、ConfigMap、PVC 与端口转发步骤沿用起步文档，凭据签发改为：

```sh
./bin/agentmoor issue --data "$CODE_TASK_DIR/private/issuer" \
  --tenant example --project code --runtime code-job --adapter codex \
  --submit --ttl 2h > "$CODE_TASK_DIR/private/submit-token"
./bin/agentmoor issue --data "$CODE_TASK_DIR/private/issuer" \
  --tenant example --project code --runtime code-job --adapter codex \
  --write --ttl 2h > "$CODE_TASK_DIR/private/upload-token"
./bin/agentmoor issue --data "$CODE_TASK_DIR/private/issuer" \
  --tenant example --project code --runtime code-job --adapter codex \
  --execute --ttl 2h > "$CODE_TASK_DIR/private/execute-token"
```

SaaS 使用前两份凭据和公开 CA；Execute 凭据只交给受信 Worker。上游模型密钥只交给 guest 外的限权网关。代码的原生内层策略固定为 `danger-full-access`，其唯一生产执行入口是已经验证的外层 gVisor；缺隔离配置时拒绝，不动态降级或提升权限。

代码 profile 中的配置为：

```json
"code": {
  "check_argv": ["/usr/local/bin/python3", "-I", "-m", "unittest", "discover", "-s", "tests", "-v"],
  "max_output_bytes": 65536
}
```

它纳入 profile 摘要，只由部署者选择。SaaS 不传命令、环境、工具、模型、运行时、宿主挂载或网络设置。原生 CLI 完成修改后，适配器在同一 guest 另行执行这条固定检查，记录真实退出码和分开的 stdout/stderr，仍受原期限和共用输出上限约束。

## SaaS 上传与三轮修改

[可运行示例](../examples/code-task/README.md)包含一个有 bug 的项目和纯 HTTP 客户端。先生成只含 `src/`、`tests/` 的未压缩 tar，再运行客户端。无需把项目塞进提示词，也无需 SaaS 知道 guest 的目录或原生命令。

首次代码请求使用 `code-turn.v1`，在 `initial_workspace` 中固定上传资产的 kind、ID、version、SHA-256 和 `content_path`。更改同名资产的 head 不会改变本轮输入。追问仍发送原 `session_id` 与新的 message，由成功 checkpoint 提供父工作区和会话；不重复指定初始项目。

| 用户拿到的文件 | 内容 |
| --- | --- |
| `delivery.tar` | 固定四槽：`changes.patch`、`tests.json`、`tests.stdout`、`tests.stderr` |
| `changes.patch` | 相对本轮确切父项目的 unified diff，包含新增、删除及文件模式变化 |
| `tests.json` | 实际原生工具账本、独立最终检查的命令/退出码/输出摘要、父项目与交付项目文件清单 |
| `workspace.tar`、`session.tar` | 本轮不可变版本的完整工作区与原生会话，保留原 ID 和旧会话字节前缀 |
| `diagnostics.tar` | 完整失败时的独立五槽诊断包，不进入成功资产或 checkpoint |

原生工具可能只提供合并的命令输出；收据如实记录该格式。`tests.stdout` 和 `tests.stderr` 来自另行执行的最终检查。项目清单和 patch 排除 `out/`、交付暂存文件及 Python 测试缓存；它们不代表整个工作区 tar 的每个字节都由 patch 重建。

## 失败、取消与恢复

已有 `tests/` 文件的内容和模式在发布前必须保持，可以新增测试。最终检查失败、原测试被删改、未知原生调用、未完成会话或输出超界，都不会产生成功 checkpoint。失败记录中的 `diagnostics` 引用通过普通固定版本下载接口读取，包含 `receipt.json`、`check.stdout`、`check.stderr`、`native.stdout`、`native.stderr`。

取消或超时后不会延长执行期限来补日志。未完成完整封包时，诊断可以缺省；客户端写明 unavailable。下一条新 UUID 追问从最近成功 checkpoint 继续，失败草稿不参与恢复，原版本仍可下载。

首版最多比较 256 个常规文件，单文件 8 MiB、合计 32 MiB；patch 上限 8 MiB，变更的内容支持 UTF-8 文本。`.git`、`.codex`、`.env` / `.env.*`、符号链接，以及包含空格等不支持字符的路径在任务执行前拒绝。原上传资产仍保留原字节。`AGENTS.md` 可以作为源文件保留，自动项目规则读取在此模式中关闭。

预检失败会给出有界 `preflight` 诊断及固定原因，帮助区分不支持的项目布局、模型配置和父会话；不把宿主路径或原始错误塞进任务状态。测试结果说明固定命令在该版本项目上的实际观察；独立合成验收另用全新 gVisor Pod 对下载 patch 和冻结断言复验，不能将它当成任意客户程序正确性的证明。

当前代码路径覆盖同步命令和 patch；命令工作目录为分配的项目根。原生 `write_stdin` 异步等待、交互输入及子目录工作目录尚未验收。长命令的等待与结果绑定见 [INT-119](https://linear.app/intsheep/issue/INT-119)，此处不把广告中的工具名当成已支持能力。

## 实际验收

本项实现中。离线契约已验证旧任务 JSON 身份保持、没有本地执行入口、失败诊断与成功 checkpoint 分开。固定原生 CLI、三轮新 Pod、独立验证 Pod、失败和取消的最终源码/实际结果待验收后补充；真实模型密钥按既定安排后补，SDK 保持 0.x。
