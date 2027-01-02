# Distributed Image Cache

一个面向局域网 Docker 节点的分布式 OCI 镜像缓存。每个节点运行一个 `cache-agent`，Docker 通过本机 Registry mirror 访问它。缓存数据按 OCI blob digest 存储，数据层通过接口抽象，默认实现为本地 CAS，后续可以接入其他存储或 P2P 传输实现。

当前仓库按四个阶段演进：

1. 单节点 OCI Registry pull-through cache 和本地 CAS。
2. 可插拔 blob provider 与节点间 P2P blob 获取。
3. Leader election 和 UDP Leader 广播。
4. 自动安装、健康检查、磁盘回收、节点自恢复和滚动升级基础设施。

## 快速启动

在仓库目录中可以显式使用示例配置：

```sh
go run ./cmd/image-cache --config configs/dev.yaml
```

发布的二进制也支持直接启动。没有找到默认的 `configs/dev.yaml` 时，会使用内置的单节点开发配置，数据写入当前目录的 `./data`：

```sh
image-cache
```

生产环境请显式传入自己的配置文件。内置配置只绑定本机的 `127.0.0.1:5050`，适合首次验证。

默认端口使用 `5050`，避开 macOS AirPlay Receiver 默认占用的 `5000`。如果显式把 `listen` 配成 `5000`，macOS 上需要关闭 AirPlay Receiver 或改用其他端口，否则浏览器和镜像代理可能收到来自 AirTunes 的 403。

Docker daemon 指向本机代理。推荐使用二进制子命令，它会保留已有配置并幂等写入 mirror。默认配置路径按平台选择：Linux 为 `/etc/docker/daemon.json`，macOS/Windows 的 Docker Desktop 为 `~/.docker/daemon.json`；也可以用 `--daemon-config` 显式指定。

```sh
# Linux（systemd）
sudo image-cache docker configure --restart

# macOS / Windows Docker Desktop
image-cache docker configure --restart
```

在 Docker Desktop 上可以先用只读的 `image-cache docker probe` 检查 mirror；如果 mirror 使用 `host.docker.internal` 或 `gateway.docker.internal`，probe 会提示该地址只能在 Docker Desktop VM/容器网络内验证，并给出容器内验证命令。

查看和清理本地缓存条目：

```sh
image-cache cache list --limit 20
IMAGE_CACHE_ADMIN_TOKEN='strong-random-token' image-cache cache delete sha256:<digest>
```

删除需要服务端启用管理员操作。完整的运维说明见 [部署与自动运维](docs/operations.md)。

打开管理界面：

```text
http://127.0.0.1:5050/
```

管理台直接嵌入 `cache-agent`，展示服务状态、缓存容量、blob 数量、Raft Leader 和上游 Registry。

测试代理：

```sh
curl http://127.0.0.1:5050/v2/
```

日志默认使用 `info` 等级输出每个收到的请求摘要；排查缓存命中、路由或 peer 来源时，可设置 `log_level: debug`，或在启动时用 `IMAGE_CACHE_LOG_LEVEL=debug` 覆盖。完整字段和等级说明见 [运行配置](docs/configuration.md#日志)。

默认上游是 `https://registry-1.docker.io`。可以在 `upstreams` 中把缓存 Host 别名映射到多个 Registry，并使用 `upstream_credentials` 为默认上游（key 为 `default`）或每个别名配置上游 Registry 凭据：

```yaml
upstream_credentials:
  default:
    username: "docker-user"
    password_env: "IMAGE_CACHE_UPSTREAM_PASSWORD"
  ghcr-cache.example:
    username: "ghcr-user"
    password_file: "/run/secrets/ghcr-password"
```

推荐通过 `password_env` 或 `password_file` 提供密码，避免把明文密码写进配置文件。内联 `password` 仅适合本地验证，保存包含内联密码的配置时文件权限会收紧为 `0600`。凭据只在运行时解析，不会写入日志或管理 API 响应。生产环境仍建议使用 HTTPS 上游和节点间 mTLS。完整说明和当前限制见 [运行配置](docs/configuration.md#上游-registry-凭据)。

## 安装方式

Release、Go 安装和容器运行方式请参阅 [使用说明](docs/user-guide.md)。Linux systemd 主机可以在仓库目录执行 `sudo ./deployments/install.sh`，安装脚本会根据当前配置生成可写路径 drop-in。查看版本：

```sh
./image-cache version
```

当前版本基线是 `v0.0.14`。距离最终生产形态的差距记录在 [路线图与差距分析](docs/roadmap.md)。

## 设计文档

- [架构和阶段计划](docs/architecture.md)
- [运行配置](docs/configuration.md)
- [协议和数据层接口](docs/protocol.md)
- [部署与自动运维](docs/operations.md)

## Raspberry Pi 2B

Raspberry Pi 2B 使用 ARMv7。仓库提供交叉编译脚本，构建产物可以直接复制到 32 位 Raspberry Pi OS：

```sh
./deployments/build-pi2.sh
scp bin/image-cache-linux-armv7 pi@raspberrypi:/tmp/image-cache
```

目标架构是 `linux/arm/v7`，需要 Raspberry Pi OS 32-bit、可用的 Docker Engine armhf/armv7 安装，以及至少一个局域网上游 Registry。管理界面不需要 Node.js 或独立 Web 服务，适合 Pi 2B 的资源限制。
