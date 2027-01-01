# 架构和阶段计划

## 目标

每台局域网主机部署一个 `cache-agent`。Docker daemon 只访问本机的 OCI Registry mirror，agent 在本地缓存、其他节点和上游 Registry 之间选择数据源。镜像层通过 digest 标识，数据层定义为 `store.BlobStore` 接口，默认实现是文件系统 CAS。

## 数据路径

```text
Docker -> 本机 Registry Proxy -> 本地 CAS
                         |-> P2P peer blob provider
                         `-> 上游 OCI Registry
```

Leader 只负责控制平面。节点使用 Raft 选举 Leader，Leader 通过 UDP 广播 `cluster_id`、`node_id`、Raft 地址和时间戳。镜像 blob 不经过 Leader 转发。

## 四个阶段

### 阶段一

- OCI Distribution v2 的 `/v2/`、manifest 和 blob 代理
- Docker Hub Bearer token challenge
- manifest TTL 缓存
- 本地文件 CAS、原子写入、digest 校验
- 磁盘容量回收

### 阶段二

- `BlobStore` 和 `BlobSource` 接口
- 节点间 `/cache/v1/blobs/<digest>` 传输
- peer 优先、上游回源
- blob 内容校验继续由 CAS 负责

### 阶段三

- embedded HashiCorp Raft
- Leader 状态和节点状态 API
- Leader UDP 广播
- Leader HTTP join 入口

### 阶段四

- 健康检查和就绪检查
- systemd 安装单元
- 配置幂等生成
- 磁盘自动清理
- 版本和升级接口的基础位置

## 重要边界

Docker registry mirror 的核心兼容面是 OCI Distribution API。Docker daemon 插件不是数据路径依赖，因为插件不能完整重写镜像拉取流程。安装脚本只负责 daemon 配置和进程生命周期，agent 保持独立可测试。
