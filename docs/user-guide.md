# 使用说明

## 1. 选择分发方式

### Release 二进制

从 GitHub Release 下载对应平台的压缩包，解压后运行：

```sh
./image-cache --config /etc/image-cache/config.yaml
```

### Go 安装

```sh
go install github.com/LinuxSuRen/distributed-image-cache/cmd/image-cache@v0.0.1
```

### 容器运行

```sh
docker run --rm \
  -p 5050:5050 -p 7947:7947 -p 7948:7948/udp -p 7949:7949 \
  -v image-cache-data:/var/lib/image-cache \
  ghcr.io/linuxsuren/distributed-image-cache:v0.0.1
```

镜像内置容器配置 `configs/container.yaml`：服务监听 `0.0.0.0:5050` 和 `0.0.0.0:7947`，`storage_path` 与 `raft_data_dir` 位于 `/var/lib/image-cache`，上面的命名卷会持久化缓存和 Raft 数据，端口发布后可直接从宿主机访问。容器以非 root 用户 `imagecache` 运行。

需要自定义上游、节点身份或集群配置时，挂载自己的配置文件覆盖 `/etc/image-cache/config.yaml`：

```sh
docker run --rm \
  -p 5050:5050 -p 7947:7947 -p 7948:7948/udp -p 7949:7949 \
  -v image-cache-data:/var/lib/image-cache \
  -v "$PWD/config.yaml:/etc/image-cache/config.yaml:ro" \
  ghcr.io/linuxsuren/distributed-image-cache:v0.0.1
```

默认容器配置是单节点模式，Raft 只监听容器回环地址。多节点容器部署时，需要提供自定义配置，设置唯一的 `node_id`、`cluster_id`、`control_peers` 和 `peers`，并把 `raft_bind` 与 `raft_advertise` 设为其他节点可访问的地址。生产环境应提供自己的配置文件和上游 Registry 凭据（推荐通过环境变量或密钥文件注入密码），并使用 HTTPS。

## 2. 配置 Docker mirror

推荐使用二进制自带的 CLI 子命令。它会保留已有 JSON 字段，幂等地加入 mirror，并使用临时文件原子替换配置。默认配置路径按平台选择：Linux 为 `/etc/docker/daemon.json`，macOS/Windows 的 Docker Desktop 为 `~/.docker/daemon.json`，通常不需要手动传 `--daemon-config`；需要覆盖路径时仍可显式指定：

```sh
# Linux，显式指定系统级路径
sudo image-cache docker configure --daemon-config /etc/docker/daemon.json
sudo systemctl restart docker.service

# Docker Desktop，显式指定用户目录路径
image-cache docker configure --daemon-config ~/.docker/daemon.json --restart
```

Docker Desktop 的配置会写入当前用户目录，不需要 `sudo`。可以让子命令在修改后使用平台原生方式重启 Docker：

```sh
# Linux
sudo image-cache docker configure --restart

# macOS / Windows Docker Desktop
image-cache docker configure --restart
```

修改前可以使用只读诊断：

```sh
image-cache docker probe
```

它会读取当前 `registry-mirrors`，请求 mirror 的 `/healthz`，并在 Docker Desktop 使用 loopback 地址时给出虚拟机网络提示。

`host.docker.internal` 和 `gateway.docker.internal` 是 Docker Desktop VM/容器网络内的宿主机别名，宿主机无法解析。probe 在 macOS/Windows 上遇到这类地址时不会从宿主机发起请求，而是输出 `reachable: skipped (Docker Desktop VM network)`、说明原因，并给出在容器内验证的命令，例如：

```sh
docker run --rm --add-host=host.docker.internal:host-gateway curlimages/curl -fsS http://host.docker.internal:5050/healthz
```

如果探测失败或出现 loopback 提示，请先让缓存服务监听 Docker daemon 可访问的地址，再使用 `--mirror` 更新配置并重启 Docker：

```sh
image-cache docker configure --mirror http://<host-reachable-address>:5050 --restart
image-cache docker probe
```

确认 probe 输出 `reachable: true` 后再执行镜像拉取。如果输出 `reachable: skipped`，请按 `verification` 行的命令在 Docker Desktop VM/容器网络内验证。HTTP mirror 还需要 Docker daemon 的 `insecure-registries` 配置，生产环境建议使用 HTTPS。

Linux 优先使用 `systemctl try-restart docker.service`。macOS 和 Windows 使用 `docker desktop restart`，适用于 Docker Desktop。没有可用的原生管理器时，命令会提示手动重启，不会假设当前系统是 Linux。

Docker 官方的 `registry-mirrors` 只用于 Docker Hub。对于其他 Registry，请在镜像引用中使用缓存节点的 Registry 地址，或使用目标运行时自己的 registry 配置机制。CLI 不会写入 Docker daemon 不认识的通用 `registries` 字段。

服务支持按域名选择不同上游。在配置中用缓存别名作为 key：

```yaml
upstream: "https://registry-1.docker.io"
upstreams:
  ghcr-cache.example: "https://ghcr.io"
  quay-cache.example: "https://quay.io"
```

把 `ghcr-cache.example` 和 `quay-cache.example` 解析到缓存节点后，使用 `ghcr-cache.example/org/image:tag` 或 `quay-cache.example/org/image:tag` 拉取。反向代理也可以传递 `X-Registry-Host` 来选择已配置的映射。未匹配的 Host 使用默认 `upstream`，服务不会根据请求动态访问未配置的域名。

需要认证的私有 Registry 用 `upstream_credentials` 配置 Basic 凭据。key 为 `default` 时作用于默认 `upstream`，为 `upstreams` 中的缓存 Host 别名时作用于对应路由：

```yaml
upstream_credentials:
  default:
    username: "docker-user"
    password_env: "IMAGE_CACHE_UPSTREAM_PASSWORD"
  ghcr-cache.example:
    username: "ghcr-user"
    password_file: "/run/secrets/ghcr-password"
```

每个条目只能设置 `password`、`password_env`、`password_file` 之一。推荐使用环境变量或密钥文件，避免把明文密码写进配置文件；内联 `password` 仅建议本地验证，保存含内联密码的配置时文件权限会收紧为 `0600`，但仍不应提交到版本库。环境变量和密码文件在运行时解析，解析后的密码不会写回配置文件，也不会出现在日志或管理 API 响应中。缺失或无效的凭据会在启动时或路由配置落盘前报错。管理 API 当前只编辑 `upstream` 和 `upstreams`，不支持修改或查看凭据；修改凭据或删除带凭据的别名需要编辑配置文件并重启服务。当前支持 Basic 认证和 Docker Hub 风格 Bearer token 的 Basic 换取流程，不支持 OAuth 刷新或 token 自动续期。

普通启动 `image-cache` 或 `image-cache.service` 不会修改 Docker daemon 配置。`deployments/install.sh` 负责安装文件、创建运行目录并生成 systemd 可写路径 drop-in，Docker daemon 配置动作也委托给同一个 CLI 子命令。

## 3. 打开管理台

访问：

```text
http://<cache-node>:5050/
```

> macOS 提示：AirPlay Receiver 默认监听 5000，并会以 403 响应来自 `localhost` / `[::1]` 的请求。服务默认端口已改为 5050；如果沿用旧配置的 5000，请关闭“系统设置 → 通用 → 隔空播放与接力 → AirPlay 接收器”，或把 `listen` 改为 5050 后重启服务，并重新执行 `image-cache docker configure` 更新 mirror 地址。

管理台会显示节点状态、缓存大小、blob 数量、Leader 和上游 Registry。它每 5 秒刷新一次，不需要额外的前端服务。

管理台的“运行配置”区域可以编辑默认上游和域名映射。服务端需要在配置中启用 `enable_admin_operations: true` 并设置 `admin_token`，保存时在页面输入令牌。配置会原子写入当前配置文件并立即更新 Registry 路由，令牌只在当前页面内存中使用。

通过 `deployments/install.sh` 安装的 systemd 实例会为配置目录配置受控写权限，因此管理台可以直接保存配置。如果是手工部署 systemd 单元，需要按 [部署与自动运维](operations.md#systemd-安装与可写路径) 为配置目录授予 `image-cache` 组写权限，并把配置目录加入 `ReadWritePaths`。保存失败时页面只显示可读提示和错误码，详细原因写服务日志。

## 4. 多节点部署

先启动一个 `bootstrap: true` 的节点。其他节点设置唯一的 `node_id`、可访问的 `raft_advertise` 和 `control_peers`：

```yaml
bootstrap: false
raft_advertise: "192.168.1.21:7949"
control_peers:
  - "http://192.168.1.20:5050"
peers:
  - "http://192.168.1.20:7947"
```

节点会自动请求 Leader 的 join API。blob 数据由 peer 直接传输，Leader 只处理控制面。

## 5. Raspberry Pi 2B

在开发机执行：

```sh
./deployments/build-pi2.sh
```

复制 `bin/image-cache-linux-armv7` 到 32 位 Raspberry Pi OS。建议把 `storage_path` 放在 USB SSD 或高耐久 microSD 卡，并使用 `configs/raspberry-pi-2b.yaml` 作为起点。

修改 `storage_path` 或 `raft_data_dir` 后，需要重新运行 `sudo ./deployments/install.sh`，让 systemd 的 `ReadWritePaths` 和目录属主同步更新；只修改 YAML 不会放开 `ProtectSystem=strict` 的只读沙箱。建议使用绝对路径，并选择独立目录，不要指向 `/etc`、`/var` 等共享系统目录。详细说明和手工验证步骤见 [部署与自动运维](operations.md#systemd-安装与可写路径)。

Pi 2B 适合做边缘缓存节点。首次回源和大量并发拉取会受其 CPU、内存和存储性能影响。

## 6. 常用检查

```sh
curl http://127.0.0.1:5050/healthz
curl http://127.0.0.1:5050/readyz
curl http://127.0.0.1:5050/api/overview
curl http://127.0.0.1:5050/cluster/status
./image-cache version
```

请求日志默认位于 `info` 等级：每次收到的请求都会记录方法、Host、路径、状态和耗时；需要查看缓存命中、路由和 blob 来源时，把 `log_level` 设为 `debug`，或在启动时使用 `IMAGE_CACHE_LOG_LEVEL=debug`。完整说明见 [运行配置](configuration.md#日志)。

管理台的节点列表来自 Raft 配置。单节点模式会显示本机节点，多节点模式会显示当前已加入的 voter 和 Leader。
