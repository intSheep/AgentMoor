# 上传项目，下载代码修复

本例是 Python 标准库小项目：`total_cents` 多加了 1，已有两个测试会失败。SaaS 上传源文件，让原生 Codex 修复并运行测试，再使用同一会话提出两次修改。每轮下载 patch、测试收据、日志以及固定版本的工作区和会话。

代码工作流已在 `471a979` 完成固定 Codex 的 Linux ARM64/gVisor 合成模型验收；尚未发布包含这些新接口的 SDK 版本。完整部署、权限及支持范围见[代码任务说明](../../docs/code-workflow.md)。

部署者先配置已验证的 Linux/gVisor、固定镜像与模型；`configure.py` 只生成可审阅的配置文件，不连接集群。SaaS 只运行 `client.py`，持有 Read/Submit 凭据及上传用的 Read/Write 凭据，不持有 Execute、平台签名或上游模型密钥。

```sh
tar -C examples/code-task/project -cf /tmp/agentmoor-code-project.tar src tests
python3 examples/code-task/client.py \
  --endpoint https://localhost:7401 --ca /path/to/public-ca.crt \
  --token-file /path/to/submit-token \
  --upload-token-file /path/to/upload-token \
  --task code-job --source-tar /tmp/agentmoor-code-project.tar \
  --instruction 'Fix total_cents so both existing tests pass. Preserve the original tests.' \
  --follow-up 'Treat None as an empty input. Add a new test and preserve earlier behavior.' \
  --follow-up 'Accept integer strings including negative refunds. Add a new test.' \
  --output-dir /tmp/agentmoor-code-downloads
```

首次下载目录必须是新路径；中断后使用 `--resume <原目录>`。独立复制客户端时，把同版本 `examples/client_state.py` 放在脚本旁。[断线恢复与冲突处理](../../docs/client-resume.md)。客户端校验下载摘要并只解开固定的交付槽，不执行项目。测试失败时保存独立 `diagnostics.tar`；没有完整诊断包时写明 unavailable。失败草稿不会成为下一轮 checkpoint。
