# Distributed Image Cache

一个面向局域网 Docker 节点的分布式 OCI 镜像缓存。每个节点运行一个 `cache-agent`，Docker 通过本机 Registry mirror 访问它。缓存数据按 OCI blob digest 存储，数据层通过接口抽象，默认实现为本地 CAS，后续可以接入其他存储或 P2P 传输实现。

当前仓库按四个阶段演进：

1. 单节点 OCI Registry pull-through cache 和本地 CAS。
2. 可插拔 blob provider 与节点间 P2P blob 获取。
3. Leader election 和 UDP Leader 广播。
4. 自动安装、健康检查、磁盘回收、节点自恢复和滚动升级基础设施。

## 快速启动

```sh
go run ./cmd/image-cache --config configs/dev.yaml
```

Docker daemon 指向本机代理：

```json
{"registry-mirrors":["http://127.0.0.1:5000"]}
```

测试代理：

```sh
curl http://127.0.0.1:5000/v2/
```

默认上游是 `https://registry-1.docker.io`。生产环境建议使用 HTTPS 上游、节点间 mTLS，以及专用的 Docker Hub 凭据配置。

## 设计文档

- [架构和阶段计划](docs/architecture.md)
- [运行配置](docs/configuration.md)
- [协议和数据层接口](docs/protocol.md)
- [部署与自动运维](docs/operations.md)
