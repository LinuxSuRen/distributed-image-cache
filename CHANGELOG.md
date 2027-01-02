# Changelog

## Unreleased

- 默认服务端口由 `5000` 调整为 `5050`，避开 macOS AirPlay Receiver 占用的 5000 端口导致的 AirTunes 403；旧配置可显式保留 `listen: "127.0.0.1:5000"`（macOS 需关闭 AirPlay Receiver）
- 新增 `log_level`（`debug`/`info`/`warn`/`error`，默认 `info`）和 `IMAGE_CACHE_LOG_LEVEL` 环境变量覆盖；服务日志改为结构化分级输出
- 新增结构化请求日志：每次收到请求记录方法、Host、路径、状态和耗时，`debug` 级别追加路由、上游、缓存命中与 blob 来源；4xx/5xx 分别按 warn/error 记录
- 新增 `upstream_credentials` 上游 Registry 凭据配置，支持 `default` 与 `upstreams` 别名 key，以及 `password_env`/`password_file` 运行时解析；内联密码保存时保留并将配置文件权限收紧为 `0600`
- Registry 客户端支持 `WWW-Authenticate: Basic` 重试和 Docker Hub 风格 Bearer token endpoint 的 Basic 认证；401 只重试一次
- 凭据只在运行时解析，不写入日志、配置文件或 `/api/config` 响应；缺失或无效凭据会在启动或路由配置落盘前报错
- 修复 `/api/peers` 只返回默认上游 peer 统计的问题，现在按路由聚合默认与 `upstreams` 路由的 peer 健康数据，并带 `route`、`upstream` 维度
- systemd 安装脚本根据 `storage_path`、`raft_data_dir` 和配置目录生成 `ReadWritePaths` drop-in，并授予配置目录受控写权限
- 管理台保存配置失败时只返回稳定错误码和可读提示，内部路径等细节写入服务日志
- 修复容器镜像启动：内置容器配置监听 `0.0.0.0:5000`，缓存与 Raft 数据写入 `/var/lib/image-cache` 卷
- CI 新增容器构建、宿主访问和卷数据冒烟测试
- 修复修改默认上游或 `upstreams` 后 manifest 仍命中旧上游缓存的问题，manifest 缓存键现在包含上游 URL
- 新增 manifest 缓存 TTL 清理与 `max_cache_bytes` 容量回收，并计入 `/api/overview` 与 Prometheus 指标
- 修复 `/api/peers` 变慢时管理台停在“连接中”的问题，各区块独立超时并展示降级错误
- 新增 `image-cache docker probe` 只读检查 Docker mirror 健康状态
- 管理台新增受保护的上游 Registry 配置表单
- 配置保存后原子写入文件并立即替换运行中的 Registry 路由
- 配置编辑使用管理员令牌，前端不持久化令牌

## v0.0.14

多 Registry 上游路由版本，包含以下能力：

- 配置 `upstreams`，按缓存 Host 或 `X-Registry-Host` 选择不同上游 Registry
- manifest 缓存键包含路由，避免相同仓库名在不同 Registry 之间串缓存
- peer provider 与上游回源按 Registry 路由隔离健康状态
- 管理台概览显示域名上游映射
- 补充 Docker 客户端 DNS 别名、默认上游和请求头边界说明

## v0.0.13

CLI 运维和跨平台增强版本，包含以下能力：

- 新增 `image-cache cache list` 查看本节点缓存条目
- 新增 `image-cache cache delete` 通过管理员令牌删除指定 blob
- `docker configure --restart` 按平台选择 systemd 或 Docker Desktop CLI
- Docker mirror 配置保留已有 daemon 字段并原子写入
- 推进 issue #7 的本地缓存管理切片，跨节点转移仍在路线图中

## v0.0.12

CLI 运维入口版本，包含以下能力：

- 新增 `image-cache docker configure` 子命令
- 原子、幂等地写入 Docker `registry-mirrors`，保留已有 daemon 配置
- 可选 `--restart` 按平台原生方式重启 Docker daemon，Linux 使用 systemd，macOS/Windows 使用 Docker Desktop CLI
- 安装流程复用 CLI，不再用内嵌 Python 逻辑改写 daemon 配置
- 修复管理台并行请求互相取消导致的“连接失败 / canceled”

## v0.0.11

Peer provider 可运维性版本，完成 issue #8 的一个垂直切片：

- 按上游 Registry 和 repository 记录 peer blob 请求成功、延迟和失败原因
- 优先选择已有成功记录的 peer，失败 peer 达到 3 次后进入 30 秒临时熔断
- 熔断、成功次数和最近一次拉取错误通过 `/api/peers` 暴露
- 保持失败时按剩余 peer 和上游回退，新增自适应选择和熔断回归测试

## v0.0.10

启动和恢复修复版本，包含以下能力：

- 检测已有 Raft 持久化状态，重启时跳过重复 bootstrap
- 新增 Raft 重启回归测试，覆盖 `bootstrap: true` 配置
- 二进制在默认配置文件不在当前目录时使用内置单节点开发配置
- 补充默认启动、数据目录和 Raft 恢复说明

## v0.0.9

并行数据传输版本，包含以下能力：

- 大于 16 MiB 的 peer blob 自动启用并行 Range 分块下载
- 4 个并发 worker 写入临时文件并完成原子读取
- 分块失败会取消本次传输并回退到其他 peer 或上游
- 新增大 blob Range 下载集成测试


## v0.0.8

节点健康增强版本，包含以下能力：

- 新增 peer blob 服务健康探针
- 新增 `/api/peers` peer 状态接口
- 管理台展示 peer 可用性和延迟
- peer 健康探测遵循 cluster token


## v0.0.7

可观测性增强版本，包含以下能力：

- 增加 blob hit/miss 和命中率统计
- Prometheus 暴露缓存命中率指标
- 管理台展示当前缓存命中率
- 补充可操作的值班排查说明


## v0.0.6

集群管理台增强版本，包含以下能力：

- 管理台展示 Raft 节点成员和 Leader 角色
- 新增 `/api/nodes` 节点查询 API
- 补充单节点和管理台节点列表测试


## v0.0.5

控制面安全版本，包含以下能力：

- Raft transport 支持双向 TLS
- 支持 CA 校验和节点证书 SAN 校验
- 节点间 token 和 Raft mTLS 可以同时启用


## v0.0.4

安全边界增强版本，包含以下能力：

- peer blob 接口支持 cluster token
- 节点自动加入接口支持 cluster token
- Registry、管理台和 peer 服务支持可选 HTTPS
- 文档增加安全上线清单


## v0.0.3

数据层扩展版本，包含以下能力：

- 公开 `pkg/provider.BlobSource` 扩展接口
- peer blob 服务支持 HTTP Range 和断点续传
- 为后续并行分块 provider 保留兼容协议


## v0.0.2

运维增强版本，包含以下能力：

- 管理台显示最近访问的缓存 blob
- 新增缓存列表 API 和受保护的单 blob 删除 API
- 管理令牌支持配置文件和 `IMAGE_CACHE_ADMIN_TOKEN` 环境变量
- Prometheus 指标增加缓存大小、blob 数量和 Raft 状态


## v0.0.1

首个可运行版本，包含以下能力：

- OCI Registry pull-through cache 和本地 CAS
- 可替换的 BlobStore 数据层接口
- 节点间 blob 获取和上游 Registry 回源
- Raft Leader 选举与 UDP Leader 广播
- 内置 Web 管理台
- Docker daemon mirror 配置安装器
- systemd、自检、磁盘回收和升级脚本
- Raspberry Pi 2B 的 `linux/arm/v7` 构建支持
