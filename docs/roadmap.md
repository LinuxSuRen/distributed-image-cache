# 路线图与差距分析

## v0.0.10 当前基线

v0.0.10 修复了重复 bootstrap 导致的重启失败，并让二进制在默认配置文件不在当前目录时使用内置单节点开发配置。GitHub issue #9 的默认启动路径已覆盖，issue #8 和 #7 仍在路线图中。


已经具备四阶段的最小可运行骨架：

| 领域 | 当前能力 | 与目标形态的差距 |
|---|---|---|
| Registry | OCI manifest/blob 代理、manifest TTL、Docker Hub Bearer token | 还没有 push-through、签名策略和完整 Registry 兼容矩阵 |
| 数据层 | `BlobStore` 接口、本地 CAS、HTTP peer provider | 已提供公开 BlobSource 接口和 HTTP Range，已支持固定大小的并发 Range 分块下载，仍缺少 provider 插件注册机制、健康评分和熔断 |
| 集群 | Raft、持久化状态、自动 join、Leader UDP 广播，重启幂等恢复 | 还没有成员认证、网络分区策略和状态重建工具 |
| 管理台 | 内置只读概览、缓存容量、Leader 状态 | 还没有节点操作、缓存清理、配置编辑、任务和审计页面 |
| 运维 | systemd、健康检查、GC、升级脚本、Pi 2B 构建 | 还没有签名升级、回滚、备份恢复和安装前检查 |
| 观测 | 基础 metrics、日志 | 已增加 blob 命中率、命中/未命中计数和 Raft 状态指标，仍缺少结构化日志、告警和追踪 |

## 后续里程碑

### M1 安全和可运维性（进行中）

- 证书化 Raft transport（已支持）
- 已有 Raft 数据目录的重启恢复和重复 bootstrap 防护（已支持）
- 管理 API 认证和只读/管理员权限（已支持管理令牌）
- 配置校验、磁盘预检查和安全默认值（已支持 peer token、join token 和可选 HTTPS）
- 结构化日志和完整 Prometheus 指标

验收标准是未经授权的节点不能加入，管理 API 不再默认暴露写操作。

### M2 可扩展数据层（进行中）

- 将 blob provider 注册抽象公开
- 分块传输、断点续传和并发下载
- provider 健康评分、超时和熔断
- 保留 HTTP provider，并增加可选 BitTorrent/Dragonfly 适配层

验收标准是替换 provider 不需要修改 Registry proxy。

### M3 管理台和控制面

- 节点列表、peer 健康、缓存命中率（已支持节点列表和 peer 探测）
- 缓存条目浏览和受保护的清理操作
- Leader 转移、节点排空和加入审批
- 配置导出、审计日志和问题诊断包

验收标准是常见运维操作可以在管理台完成，并且所有危险操作都有权限和审计记录。

### M4 边缘设备稳定性

- Pi 2B 实机压测和长时间运行
- 低内存、低磁盘和断网恢复测试
- armv7 Release 产物和校验和
- systemd 看门狗、滚动升级和回滚

验收标准是 Pi 2B 在固定容量和并发目标下连续运行通过。

### M5 生产候选

- OCI 兼容矩阵和多 Registry 集成测试
- 多节点网络分区演练
- 二进制、容器、配置和文档同版本发布
- 安全审查和可重复安装验证

达到 M5 后再评估 `v1.0.0`，之前的版本保持兼容性谨慎演进。
