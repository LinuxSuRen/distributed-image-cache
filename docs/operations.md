# 部署与自动运维

## Docker daemon

安装后将本机代理加入 Docker daemon 配置：Linux 为 `/etc/docker/daemon.json`，macOS/Windows Docker Desktop 为 `~/.docker/daemon.json`：

```json
{"registry-mirrors":["http://127.0.0.1:5050"]}
```

修改后重启 Docker daemon。原有 JSON 配置必须合并保留，不能覆盖其他字段。

## 端口选择与 macOS AirPlay

服务默认监听 `5050`，避免与 macOS AirPlay Receiver 默认使用的 `5000` 冲突。AirPlay Receiver 开启时会在 `*:5000` 上响应请求并返回 403（响应头 `Server: AirTunes/...`），因此如果显式把 `listen` 配成 `5000`，管理台、镜像代理或 peer 请求可能命中 AirPlay。请使用默认的 5050，或关闭“系统设置 → 通用 → 隔空播放与接力 → AirPlay 接收器”。从旧配置迁移时，修改 `listen` 后重新运行 `image-cache docker configure`，让 Docker mirror 也指向新端口。

## Docker daemon 配置

节点服务启动不会改写 Docker 配置。安装后可以直接使用 CLI 子命令。默认路径按平台选择，Linux 为 `/etc/docker/daemon.json`，macOS/Windows Docker Desktop 为 `~/.docker/daemon.json`，也可以用 `--daemon-config` 显式指定：

```sh
# Linux
sudo image-cache docker configure --daemon-config /etc/docker/daemon.json --restart

# Docker Desktop，默认路径已是 ~/.docker/daemon.json，不需要 sudo
image-cache docker configure --restart
```

可以先执行只读探测，确认当前 mirror 和缓存节点健康接口：

```sh
image-cache docker probe
# 或显式指定路径
image-cache docker probe --daemon-config /etc/docker/daemon.json
```

在 macOS 或 Windows Docker Desktop 上，如果结果显示 `127.0.0.1` 或 `localhost`，会提示 Docker daemon 位于虚拟机中。此时应使用 Docker daemon 能访问的宿主机地址，并再次执行 probe 验证。probe 不修改 daemon 配置，也不会重启 Docker。

`host.docker.internal` 和 `gateway.docker.internal` 是 Docker Desktop VM/容器网络内的宿主机别名，无法从宿主机验证。probe 在 macOS/Windows 上遇到这类地址时会跳过健康请求，输出 `reachable: skipped (Docker Desktop VM network)`，并用 `verification` 给出容器内验证命令。Linux 上 probe 仍会按原行为直接请求该地址。

恢复步骤可以按这个顺序执行：

```sh
# 让缓存服务监听局域网地址后，写入 Docker Desktop 可访问的地址
image-cache docker configure --mirror http://<host-reachable-address>:5050 --restart
image-cache docker probe
# 需要时仍可显式指定路径
image-cache docker configure --daemon-config ~/.docker/daemon.json \
  --mirror http://<host-reachable-address>:5050 --restart
```

`<host-reachable-address>` 可以是 Docker Desktop 支持的宿主机别名，也可以是局域网 IP。probe 显示 `reachable: true` 后再执行 `docker pull`；显示 `reachable: skipped` 时，请按 `verification` 的容器内命令验证。如果使用 HTTP mirror，还需要在 Docker daemon 的 `insecure-registries` 中配置同一个地址，生产环境建议使用 HTTPS。

### Docker mirror probe 验证矩阵

| 环境 | mirror 地址 | probe 预期 | 处理方式 |
| --- | --- | --- | --- |
| Linux + systemd | `http://127.0.0.1:5050` | `reachable: true` | 直接重启 Docker daemon 后拉取镜像 |
| macOS Docker Desktop | `http://127.0.0.1:5050` | loopback VM warning | 改用 Docker Desktop 可访问的宿主机别名或局域网 IP |
| Windows Docker Desktop | `http://127.0.0.1:5050` | loopback VM warning | 改用 Docker Desktop 可访问的宿主机别名或局域网 IP |
| macOS/Windows Docker Desktop | `http://host.docker.internal:5050` 或 `http://gateway.docker.internal:5050` | `reachable: skipped (Docker Desktop VM network)` | 按 `verification` 提示在容器内验证 |
| 任意系统 | 不可达地址 | `reachable: false` | 检查缓存监听地址、端口、防火墙和 TLS/HTTP 配置 |

命令会保留现有 JSON 字段，重复执行不会添加重复 mirror。`--restart` 会按平台选择管理器。Linux 使用 systemd，macOS 和 Windows 使用 Docker Desktop CLI，其他环境在找不到管理器时提示手动重启。

Docker 官方的 `registry-mirrors` 只对 Docker Hub 生效。其他 Registry 需要显式使用缓存节点地址，或由 containerd/Podman 等运行时的 registry 配置完成。此命令不会写入 Docker daemon 不支持的通用 `registries` 字段。

同一个缓存服务可以在配置文件中用 `upstreams` 为不同的缓存 Host 设置不同的上游 Registry。路由依据请求 Host 或受信任反向代理传入的 `X-Registry-Host`，未匹配时回到 `upstream`。Docker daemon 的 Docker Hub mirror 不携带原始 Registry 域名，所以多 Registry 场景应为每个上游使用一个指向缓存节点的 DNS 别名，并在镜像名称中使用该别名。

## systemd 安装与可写路径

`deployments/install.sh` 在安装二进制和单元文件时，会读取 `CONFIG_DIR/config.yaml` 中当前的 `storage_path` 和 `raft_data_dir`，生成 `/etc/systemd/system/image-cache.service.d/10-runtime-paths.conf`，把存储路径、Raft 数据目录、配置目录和默认数据目录加入 `ReadWritePaths`：

```ini
[Service]
ReadWritePaths="/var/lib/image-cache"
ReadWritePaths="/var/lib/image-cache/raft"
ReadWritePaths="/etc/image-cache"
```

安装脚本同时会：

- 创建 `storage_path` 和 `raft_data_dir`，并把目录及其内容交给 `image-cache` 服务用户；
- 把配置目录设置为 `root:image-cache 0770`、配置文件设置为 `root:image-cache 0640`，让服务可以原子替换配置，同时配置文件不对全局可读；
- 保持单元原有的 `ProtectSystem=strict`，不会通过关闭沙箱来换取写权限。

修改 `storage_path` 或 `raft_data_dir` 后，只改配置不会更新 systemd 的可写路径。请重新运行安装脚本，脚本会刷新 drop-in、重启 `image-cache.service` 并让新路径立即生效：

```sh
sudo ./deployments/install.sh
systemctl cat image-cache.service
```

`storage_path` 和 `raft_data_dir` 建议始终使用绝对路径。相对路径按 systemd 系统服务的工作目录 `/` 解析；安装脚本会对解析后的目录执行 `chown -R image-cache:image-cache`，因此不要把它们指向 `/etc`、`/var` 这类共享系统目录，也不要让数据目录包含配置目录。

可以用以下步骤手工验证安装结果：

```sh
# 1. 确认 drop-in 已包含当前配置的存储目录
systemctl cat image-cache.service | grep ReadWritePaths

# 2. 检查 systemd 单元和 drop-in 的语法
systemd-analyze verify /etc/systemd/system/image-cache.service

# 3. 确认服务用户对实际存储目录可写（替换为你的 storage_path）
sudo -u image-cache test -w /mnt/usb/image-cache && echo writable

# 4. 验证管理台可以保存上游配置（令牌需要与服务端一致）
curl -fsS -X PUT http://127.0.0.1:5050/api/config \
  -H "Authorization: Bearer $IMAGE_CACHE_ADMIN_TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"upstream":"https://registry-1.docker.io","upstreams":{}}'

# 5. 检查配置目录和文件权限
ls -ld /etc/image-cache /etc/image-cache/config.yaml
```

管理台保存成功时，`/etc/image-cache/config.yaml` 的属主可能变为 `image-cache:image-cache`，但权限仍为 `0640`；重新运行安装脚本会恢复为 `root:image-cache`。保存失败时，管理 API 只返回稳定错误码和可读提示，不包含内部路径，详细错误记录在 `journalctl -u image-cache.service` 中。配置格式或字段校验失败（例如上游 URL 或域名映射非法）返回 `400` 和 `invalid_config` 以及通用可读提示；持久化失败返回 `500` 和 `config_save_failed`；配置已写入但未能立即应用时返回 `config_apply_failed`。

如果安装脚本报错称运行目录包含配置目录，或提示 `systemd path must not contain ':'`，请换用一个独立的存储目录，或调整包含 systemd 不支持字符的路径后重新运行。

## 缓存条目管理

可以使用 CLI 查看当前节点最近访问的 blob。默认连接本机管理台：

```sh
image-cache cache list
image-cache cache list --endpoint http://127.0.0.1:5050 --limit 50
```

需要释放本地磁盘空间时，可以先从列表复制完整的 `sha256:` digest，再使用管理员令牌删除指定条目：

```sh
export IMAGE_CACHE_ADMIN_TOKEN='strong-random-token'
image-cache cache delete sha256:<digest>
```

删除操作要求服务端同时启用 `enable_admin_operations`，只删除本节点的本地缓存。删除后再次请求镜像时，服务会从 peer 或上游重新获取缺失的 blob。这个 CLI 切片推进了 issue #7 的本地管理部分，跨节点转移和自动再平衡仍未实现。

## 健康检查

- `GET /healthz` 进程存活
- `GET /readyz` HTTP 服务可接收请求
- `GET /cluster/status` Raft 状态和最近 Leader 广播
- `GET /metrics` 基础 Prometheus 指标

## 故障恢复

blob 是按 digest 原子提交的临时文件。下载中断时临时文件会被清理，下一次请求可从 peer 或上游重新获取。容量达到上限时按最近访问时间从旧到新回收。

## 当前限制

当前版本的 Leader 广播不承担共识，Raft 状态仍然是选举权威。P2P provider 使用带 Range 支持的 HTTP blob 传输，并在本节点内按上游 Registry 和 repository 记录 peer 结果。

连续 3 次网络错误或非 404 的 peer 请求失败会打开 30 秒临时熔断。普通的 blob 未命中不会熔断 peer，因为未缓存某个 digest 不代表节点无法访问上游。后续请求会优先使用已有成功记录的 peer，并在剩余 peer 失败后回退到上游。熔断状态只保存在进程内，重启后会重新学习。`/api/peers` 按默认路由和各个 `upstreams` 路由分别返回 peer 条目，以 `route` 区分（默认路由为 `default`，其余为缓存 Host 别名）并附带对应的 `upstream` URL；`success_count`、`failure_count`、`circuit_open` 和 `last_fetch_error` 按路由独立统计，可用于排查 issue #8 中的网络差异。

## 重启和 Raft 数据恢复

Raft 状态保存在 `raft_data_dir`，默认是 `storage_path/raft`。配置文件可以继续保留 `bootstrap: true`，程序会检测持久化状态，只在空数据目录上执行初始化。重启时如果仍看到 `bootstrap only works on new clusters`，请确认运行用户对 `raft_data_dir` 有读写权限，并检查是否有两个进程同时使用同一个数据目录。不要删除 Raft 数据目录来绕过错误，除非你已经决定重建集群并清空该节点状态。

## 内置管理界面

浏览器访问 `http://<node>:5050/` 即可打开控制台。静态资源通过 Go `embed` 编译进二进制，不需要 Node.js、Nginx 或单独的前端进程。控制台每 5 秒读取 `/api/overview`。

管理台的运行配置区域支持修改默认上游和 `upstreams` 域名映射。该接口使用管理员令牌保护，服务端必须启用 `enable_admin_operations`。保存采用原子替换并立即更新内存中的路由。令牌不会写入浏览器存储。

## Raspberry Pi 2B

使用 `./deployments/build-pi2.sh` 生成 `linux/arm/v7` 产物。Pi 2B 建议使用 32 位 Raspberry Pi OS，并把缓存目录放在可靠的 USB SSD 或高耐久 microSD 卡。由于 Pi 2B 只有有限的 CPU 和内存，systemd 单元会设置 `GOMAXPROCS=4` 和 `GOMEMLIMIT=512MiB`。

Pi 2B 适合做局域网边缘缓存节点。镜像首次回源、多个节点同时下载和低速存储清理仍然会受设备性能影响。

## 安全上线清单

- 为管理操作设置 `IMAGE_CACHE_ADMIN_TOKEN`
- 为节点间 peer 和自动 join 设置 `IMAGE_CACHE_CLUSTER_TOKEN`
- 生产环境配置 `tls_cert` 和 `tls_key`
- 仅开放 Docker mirror、peer 和 Raft 所需端口
- 在可信局域网之外使用 VPN 或防火墙隔离 Raft 端口

## 可观测性排查

服务日志使用结构化文本格式，默认级别为 `info`，每个收到的请求会记录方法、Host、路径、状态和耗时；设置 `log_level: debug` 或 `IMAGE_CACHE_LOG_LEVEL=debug` 可以进一步查看路由、上游、缓存命中与 blob 来源。完整等级说明和字段边界见 [运行配置](configuration.md#日志)。

值班时可以先回答以下问题：

- 缓存是否有效：查看 `image_cache_blob_hit_ratio`
- 回源是否增加：查看 `image_cache_blob_misses_total`
- 缓存容量与回收：查看 `image_cache_bytes`、`image_cache_manifest_bytes` 和 `/api/overview` 的 `cache.bytes`、`cache.manifest_count`
- 集群是否稳定：查看 `image_cache_raft_state` 和 `/api/nodes`

管理台会同时显示命中率和最近访问的 blob。

Peer 健康探测只验证 blob 数据服务，不等同于 Raft 成员状态。管理台同时展示两者，避免把“节点已加入集群”误判为“数据通道可用”。
