# 路线图与差距分析

## v0.0.14 当前基线

v0.0.14 在 v0.0.13 的基础上增加了按缓存 Host 选择不同上游 Registry 的 `upstreams` 配置。manifest 缓存键包含路由，blob 回源和 peer 健康状态也按 Registry 隔离。Docker Hub 仍使用默认 `upstream`，因为 Docker daemon 的 `registry-mirrors` 不携带原始 Registry 域名。issue #9 的默认启动路径已覆盖，issue #7 的跨节点转移仍在路线图中。


已经具备四阶段的最小可运行骨架：

| 领域 | 当前能力 | 与目标形态的差距 |
|---|---|---|
| Registry | OCI manifest/blob 代理、manifest TTL、Docker Hub Bearer token、按缓存 Host 的多上游路由、上游 Registry Basic/Bearer 凭据 | 还没有 push-through、签名策略、OAuth 刷新和完整 Registry 兼容矩阵；同一个缓存 Host 不能从 Docker 请求中推断多个原始 Registry |
| 数据层 | `BlobStore` 接口、本地 CAS、HTTP peer provider | 已提供公开 BlobSource 接口、HTTP Range、固定大小的并发 Range 分块下载，以及按上游 Registry/repository 的 peer 健康评分和临时熔断，仍缺少 provider 插件注册机制、持久化健康历史和跨节点 Registry 探测 |
| 集群 | Raft、持久化状态、自动 join、Leader UDP 广播，重启幂等恢复 | 还没有成员认证、网络分区策略和状态重建工具 |
| 管理台 | 内置只读概览、缓存容量、Leader 状态、缓存条目 CLI 查询和受保护删除 | 还没有节点操作、跨节点缓存转移、配置编辑、任务和审计页面 |
| 运维 | systemd、健康检查、GC、CLI Docker 配置、Pi 2B 构建 | 还没有签名升级、回滚、备份恢复和安装前检查 |
| 观测 | 结构化分级日志、基础 metrics | 已增加 `log_level`（debug/info/warn/error）、请求摘要、debug 缓存/路由/来源细节、blob 命中率、命中/未命中计数和 Raft 状态指标，仍缺少告警和追踪 |

## 后续里程碑

### M1 安全和可运维性（进行中）

- 证书化 Raft transport（已支持）
- 已有 Raft 数据目录的重启恢复和重复 bootstrap 防护（已支持）
- 管理 API 认证和只读/管理员权限（已支持管理令牌）
- 配置校验、磁盘预检查和安全默认值（已支持 peer token、join token 和可选 HTTPS）
- 上游 Registry 凭据（已支持 `upstream_credentials` 的 `default`/别名 key、`password_env`/`password_file`，以及 Basic 与 Docker Hub Bearer token 认证；仍不支持 OAuth 刷新和运行时 API 编辑凭据）
- 结构化分级日志（已支持请求摘要、debug 缓存/路由/来源细节）和完整 Prometheus 指标
- Docker mirror CLI 配置和安装流程复用（已支持）

验收标准是未经授权的节点不能加入，管理 API 不再默认暴露写操作。

### M2 可扩展数据层（进行中）

- 将 blob provider 注册抽象公开
- 分块传输、断点续传和并发下载
- provider 健康评分、超时和熔断（已支持 peer 请求结果记录、成功优先和 30 秒临时熔断）
- 多 Registry 路由（已支持 `upstreams`，仍缺少运行时热加载和跨 Registry 主动探测）
- 保留 HTTP provider，并增加可选 BitTorrent/Dragonfly 适配层

验收标准是替换 provider 不需要修改 Registry proxy。

issue #8 的当前切片只在本节点进程内维护 peer 选择状态。它可以根据实际 blob 请求识别超时、HTTP 错误和成功响应，但还不会跨重启保存历史，也不会主动让 peer 代表某个上游 Registry 执行探测。

### M3 管理台和控制面

- 节点列表、peer 健康、缓存命中率（已支持节点列表和 peer 探测）
- 缓存条目浏览和受保护的清理操作（管理台 API 与 `image-cache cache list/delete` CLI 已支持）
- Leader 转移、节点排空和加入审批
- 配置导出、审计日志和问题诊断包

issue #7 的当前切片只提供本节点缓存的查询和受保护删除。跨节点转移、空闲镜像识别和自动再平衡仍需要后续设计。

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
