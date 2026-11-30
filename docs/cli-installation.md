# 固定 CLI 的下载与安装

AgentMoor 的镜像构建夹具安装固定版本的官方 CLI。构建日志会显示包名、来源、累计下载字节、摘要和阶段。使用[首份报告指南](first-task.md)或[代码任务指南](code-workflow.md)的 `tee` 命令，可以边下载边查看日志并保留失败结果。

`download` 表示仍在读取；`verified` 表示完整下载已通过固定摘要校验，不表示 CLI 已运行。原生安装器还输出 `installed`，记录实际二进制或文件树摘要。查看程序版本、原生会话往返和 gVisor 执行是后续独立验收。

## 下载很慢或失败

每个调用方都有下载大小上限，读取时按实际字节计数，SHA-256/SHA-512 不符立即失败。只接受 HTTPS，重定向也不能降级；保持证书与主机名验证。日志中的来源去掉 query，不打印响应正文、环境或认证内容。

持续读到数据时，进度按字节或约五秒更新；没有新数据时不伪造心跳。最多输出 64 条中间进度，加上开始和校验完成两条。网络 timeout 是 socket 操作超时，不承诺整次下载的统一截止时间。

下载或摘要校验失败会输出 `phase=failed`，用 `stage=download` 或 `stage=verify` 区分阶段，并记录实际收到的字节数；不足一次中间进度的小文件也会记录。失败回执只包含固定来源、摘要与错误类型，不复制异常原文。

遇到失败，先检查日志末尾的包名和阶段：网络/CA、摘要不符、包结构不符和目标路径碰撞需要分别处理。保持固定来源和摘要；不要关闭 TLS 校验或临时更换下载渠道。在同一指南中重新执行原来的完整 `docker build` 命令；需要重跑所有安装层时，给该命令添加 `--no-cache`。已发布的完整私有目录会保留，不能当成一次新安装。

## 文件何时可见

安装器先在目标文件系统的私有暂存目录中完成复制、包结构与摘要校验，再发布完整文件或目录，最后创建公开入口。已有文件、目录和符号链接都会导致碰撞失败，旧内容和权限保持。

文件通过同文件系统的 hard link 发布；目录使用 Linux `renameat2(RENAME_NOREPLACE)` 或 macOS `renameatx_np(RENAME_EXCL)`。系统或文件系统不支持时拒绝，不改为覆盖或直接写正式路径。多个 `/opt` 根与 `/usr/local/bin` 不是一个原子事务：后续入口失败时，前面已发布的完整根会保留，不执行可能误删内容的全局回滚。

每个包保留自己的规则：选中二进制、完整目录、成员类型、重复路径、元数据和原有二进制摘要分别验证。安装器不运行 npm、生命周期脚本或下载包里的程序。

## Node 与固定入口

| CLI | 私有运行时与入口 |
| --- | --- |
| Gemini 0.70.0 | 原 NPM 渠道的 Node 24.22.3 与完整 Gemini 包放在 `/opt/gemini`，入口仍是 `/usr/local/bin/gemini`。不再先向全局安装 Node。 |
| Qwen 0.29.0 | 官方 Node tar 的固定二进制和 LICENSE 位于 `/opt/qwen-node`，完整 Qwen 包位于 `/opt/qwen-code`，原 `/usr/local/bin/qwen` wrapper 最后发布。20 项 optionalDependencies 不自动安装。 |

两者的 Node 二进制可以相同，但 NPM repack 与官方 Node tar 是不同归档，不能交换其校验和。Copilot 保留已验证的五个普通文件及原二进制路径；Pi 保留完整 bundle；其它 CLI 和 rg 保持各自固定来源与选择规则。版本见 [Agent 列表](../README.md#choose-an-agent)。

这些是受信的 Linux 镜像构建配置，SaaS 请求不能选择来源、架构、执行策略或宿主路径。客户代码与第三方 Skill 仍只通过已验证的 [gVisor 提供方](sandbox-provider.md)执行。

## 维护者验证

```sh
PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s tests/kubernetes -p 'install*_test.py' -v
make fmt
make check
make demo
```

单元测试使用合成包、真实本机 HTTPS 和临时目录，不执行厂商程序。Linux 原子发布、真实固定包、镜像、原生 CLI 与集群回归分别记录在[验收矩阵](mvp.md)，不把静态校验当成实际运行。

已完成的固定提交验收包括两平台各 53 项安装测试、八 Agent 文本矩阵、Gemini/Qwen 的 gVisor 回归和公开入门示例。另有同一公开构建上下文的真实下载与安装层缓存命中对照，缓存复用时不会重新下载；这不承诺固定安装时长。来源、历史失败、清理范围和独立复核见[精选证据](evidence/cli-installation-acceptance-v1.json)。
