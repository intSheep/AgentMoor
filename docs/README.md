# AgentMoor 文档目录

[English README](../README.md) · [中文 README](../README.zh-CN.md) · [参与贡献](../CONTRIBUTING.md) · [仓库协作规范](../AGENTS.md)

## 上手与集成

| 文档 | 内容 |
| --- | --- |
| [从 SaaS 提交第一个任务](first-task.md) | 在已有 Linux/gVisor 集群部署平台、配置凭据并完成首轮与两次跨 Pod 追问 |
| [上传代码、修改并运行测试](code-workflow.md) | Codex 代码工作流预览：上传项目、在 gVisor 内改代码跑测试并下载 patch 与日志 |
| [客户端断线后继续下载](client-resume.md) | 起步客户端 `--resume` 断点续接与原请求幂等重试 |
| [从 SaaS 提交任务到 Agent 交付](task-contract.md) | 公开 HTTPS 接口、文件与固定 Skill 交付契约、Kubernetes 自动调度与一条命令复验 |
| [运行手册](operations.md) | 启动控制面、配置 Worker、恢复会话与处理版本冲突 |
| [AgentMoor 路线图](roadmap.md) | 里程碑、各阶段完成标准与暂不做边界 |

## 适配器与 Go SDK

| 文档 | 内容 |
| --- | --- |
| [Go Adapter SDK 预览](adapter-sdk.md) | 固定 `0.x` SDK 模块、实现公开接口并在仓库外运行资产契约测试 |
| [当前适配器契约与合成验收](adapter-contract.md) | 适配器共用的契约测试套件与能力声明规则 |
| [Pi 适配器](pi-adapter.md) | Pi `1.7.0` 接入范围、配置与验收说明 |
| [Claude Code 适配器](claude-adapter.md) | Claude Code `2.1.330` 接入范围、配置与验收说明 |
| [Gemini CLI 适配器](gemini-adapter.md) | Gemini CLI `0.70.0` 接入范围、Skill 资源完整性修复与限制 |
| [OpenCode 适配器](opencode-adapter.md) | OpenCode `1.19.6` 导入导出会话规则与验收范围 |
| [Kimi Code 适配器](kimi-adapter.md) | Kimi Code `2.8.1` 隔离启动器配置与直连路径边界 |
| [GitHub Copilot CLI 适配器](copilot-adapter.md) | Copilot CLI `1.0.117` 隔离执行范围与配置说明 |
| [Qwen Code 适配器](qwen-adapter.md) | Qwen Code `0.29.0` 固定控制路径约定与 ARM64/x64 验收范围 |
| [通用 Agent 资产适配调研](research.md) | 参考设计调研与各 CLI 原生会话/Skill 格式分析 |

## 不可信执行、安全与审计

| 文档 | 内容 |
| --- | --- |
| [不可信代码的执行边界](security-boundary.md) | 可信控制面与不可信 Guest 的隔离边界及正反例验收要求 |
| [Linux 集群的隔离执行提供方](sandbox-provider.md) | `kubernetes-gvisor.v1` 部署约束、网络策略与节点配置 |
| [gVisor systrap 运行时可行性验收](gvisor-feasibility.md) | `runsc`/systrap Pod 与缺失 handler 拒绝探针的复验方法 |
| [gVisor 的网络、资源与运行时回收](gvisor-network-resources.md) | Guest 网络拒绝、资源限额与容器回收验证 |
| [原生 Guest 协议与执行核心](native-guest.md) | 隔离 Guest 内的执行协议与受限入口 |
| [Guest 的限权 TLS 传输](guest-capability-transport.md) | Guest 访问外部能力网关的 TLS 传输设计 |
| [独立能力网关](sandbox-capability-gateway.md) | 执行区外模型与受限能力的限权网关 |
| [任务与沙箱之间的交接接口](sandbox-task-handoff.md) | Worker 与沙箱提供方之间的任务交接契约 |
| [固定模板的沙箱 Pod 控制器](sandbox-pod-controller.md) | 受信 Pod 模板驱动的沙箱调度控制 |
| [沙箱执行的持久状态](sandbox-execution-intents.md) | 沙箱执行意图的持久化状态机 |
| [模型调用前的持久预算](sandbox-model-budget.md) | 按租户与 attempt 记录模型预算 |
| [节点失联时的沙箱停止证明](node-loss-cleanup.md) | 节点异常失联时的沙箱清理与停止证明 |
| [隔离结果的可信发布](isolated-result-publication.md) | Guest 输出在可信侧二次校验与发布流程 |
| [隔离成功回执与真实沙箱结果的关联](isolated-success-provenance.md) | 成功回执与真实沙箱执行来源的关联校验 |
| [签名密钥轮换与单凭据撤销](authentication-policy.md) | 运行时密钥轮换与单条凭据撤销策略 |
| [仅供平台运维读取的审计](audit.md) | 运维审计日志与访问隔离说明 |
| [成功回执的资产归属审计](audit-asset-links.md) | 成功任务与资产归属关系的审计记录 |
| [物理对象回收的持久审计](object-collection-audit.md) | 存储对象清理与持久审计追踪 |
| [仅供运维的脱敏请求遥测](http-telemetry.md) | HTTP 请求脱敏遥测结构与查询边界 |
| [可信期限巡检](deadline-sweep.md) | 排队与执行超时任务的期限巡检机制 |

## 资产与存储性能

| 文档 | 内容 |
| --- | --- |
| [资产怎样保存、更新和恢复](asset-lifecycle.md) | 资产创建、更新、本地删除、固定引用、恢复与 GC 规则 |
| [工作区上传基线](workspace-upload-baseline.md) | 大型合成工作区上传字节基线与固定版本恢复测试 |
| [工作区增量上传](workspace-incremental.md) | 内容复用增量上传与完整 tar 下载兼容策略 |

## 验收记录与归档

| 文档 | 内容 |
| --- | --- |
| [AgentMoor v0.1 验收记录](mvp.md) | 各已测试 CLI 版本、功能覆盖矩阵与已知限制汇总 |
| [验证矩阵](verification-matrix.md) | V1/V2 端到端验证场景、故障注入与证据记录 |
| [PostgreSQL/S3 发布故障与 Worker 丢失组合验收](persistent-faults-acceptance.md) | 持久化组合下的发布故障与 900 秒 Worker 失联验收 |
| [活跃 Worker Pod 突然丢失验收](pod-loss-acceptance.md) | 活跃 Pod 突然终止后的恢复与状态一致性验收 |
| [隔离执行与持久服务组合验收](sandbox-persistent-acceptance.md) | 隔离执行提供方与 PG/S3 持久存储组合验收 |
| [起步指南的维护者合成验收](first-task-acceptance-plan.md) | 首任务起步包在本地与 `kind` 下的维护者验收方案 |
| [PRD：Agent Asset Adapter（归档初稿）](PRD-v0.1.md) | 早期产品需求初稿（当前能力以 `mvp.md` 为准） |

此外，[evidence/](evidence) 目录保存各次验收的脱敏 JSON 证据索引，[releases/](releases) 目录保存各预览版本的发布记录。
