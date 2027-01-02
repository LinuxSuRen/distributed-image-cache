# 运行配置

```yaml
listen: "127.0.0.1:5050"
peer_listen: "0.0.0.0:7947"
upstream: "https://registry-1.docker.io"
# Optional per-domain upstreams. Keys are cache host aliases, values are
# upstream Registry URLs.
upstreams:
  ghcr-cache.example: "https://ghcr.io"
  quay-cache.example: "https://quay.io"
# Optional upstream Registry credentials. Keys are "default" for the default
# upstream or a host alias from upstreams. Prefer password_env or password_file.
upstream_credentials:
  default:
    username: "docker-user"
    password_env: "IMAGE_CACHE_UPSTREAM_PASSWORD"
  ghcr-cache.example:
    username: "ghcr-user"
    password_file: "/run/secrets/ghcr-password"
storage_path: "./data"
cache_ttl: "10m"
gc_interval: "30m"
max_cache_bytes: 10737418240
log_level: "info"
node_id: "node-1"
cluster_id: "edge-a"
raft_bind: "0.0.0.0:7949"
raft_advertise: "10.0.0.2:7949"
control_peers:
  - "http://10.0.0.2:5050"
raft_data_dir: "./data/raft"
bootstrap: true
broadcast_address: "255.255.255.255:7948"
broadcast_interval: "3s"
peers:
  - "http://10.0.0.3:7947"
peer_timeout: "5s"
```

服务默认端口是 `5050`，用于避开 macOS AirPlay Receiver 默认占用的 `5000`。macOS 上如果显式把 `listen` 配成 `5000`，浏览器或镜像代理请求可能被 AirTunes 接管并返回 403；请改用 `5050`，或在系统设置中关闭 AirPlay Receiver。Linux 上继续使用 5000 不受此影响。

`bootstrap` 用于空的 Raft 数据目录。程序会在第一次启动时初始化单节点集群，之后即使配置仍然保留 `bootstrap: true`，也会检测已有 Raft 状态并恢复集群，不会再次调用 bootstrap。后续节点设置 `bootstrap: false`，通过 Leader join 接口加入。`peers` 是 blob P2P 地址，不是 Raft 地址。`control_peers` 是可用于自动加入的 Registry 控制地址，`raft_advertise` 必须是其他节点可连接的地址。配置中的时间值使用 Go duration 格式，例如 `10m`、`30s`。

`cache_ttl` 同时控制 manifest 缓存过期；`gc_interval` 是后台清理周期；`max_cache_bytes` 约束 blob 与 manifest 的总占用，超限时按最旧优先回收，`/api/overview` 的 `cache.bytes` 反映两者之和。

`peer_timeout` 用于限制 peer 健康探测，以及 peer blob 请求的 TCP 连接、TLS 握手和等待 HTTP 响应头的时间，默认值为 `5s`；未配置该项的旧配置文件会自动使用默认值。超时会记为 peer 失败并参与熔断。该超时不会限制已经建立连接后的大 blob 流式传输，避免把正常但较慢的下载误判为失败。健康探测会并发执行，多个无响应的 peer 不会串行累加等待时间。

`upstream` 是未匹配请求使用的默认 Registry。`upstreams` 按缓存请求的 Host 选择上游，键值不带协议，例如 `ghcr-cache.example`。反向代理保留原始 Registry 域名时，也可以设置 `X-Registry-Host`，服务只会在配置映射中选择，不会根据请求头动态访问任意地址。Docker Registry 协议请求本身不会携带“原始上游”字段，因此同一个缓存 Host 无法自动区分多个 Registry。对于 Docker 客户端，请为每个上游配置一个指向缓存节点的 DNS 别名，并在镜像引用中使用该别名，例如 `ghcr-cache.example/org/image:tag`。Docker Hub 的 `registry-mirrors` 仍然走默认 `upstream`。

## 日志

`log_level` 控制服务日志等级，支持 `debug`、`info`、`warn`、`error`，默认 `info`。也可以设置 `IMAGE_CACHE_LOG_LEVEL` 在启动时覆盖配置文件，环境变量优先级更高；覆盖值不会在通过管理 API 保存配置时写回配置文件。修改日志等级需要重启服务。

- `debug`：在 `info` 基础上，为每个请求追加路由、上游 URL、缓存命中状态和 blob 来源（`local`、`manifest-cache`、`peer:<地址>` 或 `upstream`）。
- `info`：记录启动和配置日志，以及每个收到的请求的摘要（方法、Host、路径、状态码和耗时）。
- `warn`：只记录 4xx 请求摘要以及 warning/error 日志。
- `error`：只记录 5xx 请求摘要以及 error 日志。

服务日志使用结构化文本格式写入 stderr。请求日志覆盖 Registry、管理 API、健康检查和 peer 服务，`server` 字段区分 `registry` 与 `peer`；请求中不记录 `Authorization`、Cookie、密码、令牌或查询参数，日志中的上游/peer URL 会移除用户信息、查询参数和 fragment。例如排查缓存命中时可以使用：

```sh
IMAGE_CACHE_LOG_LEVEL=debug image-cache --config configs/dev.yaml
```

`log_level` 只影响运行日志，不改变 CLI 子命令的输出或管理 API 响应。

## 上游 Registry 凭据

需要认证的上游 Registry 可以使用 `upstream_credentials` 配置 HTTP Basic 凭据。key 必须是 `default`（作用于默认 `upstream`）或 `upstreams` 中的缓存 Host 别名（作用于对应路由），主机别名按大小写不敏感匹配。每个条目必须配置 `username`，并且只能使用以下一种密码来源：

- `password_env`：推荐。运行时从环境变量读取密码；启动或保存路由配置时变量缺失或为空会明确报错。
- `password_file`：推荐。运行时从文件读取密码并去掉末尾换行；文件缺失或为空会报错，建议文件权限设为 `0600`，例如使用容器 secret 或 systemd 凭据文件。
- `password`：内联明文，仅建议本地验证。它会随配置文件保存；只要配置中存在内联密码，保存后的配置文件权限就会收紧为 `0600`，但仍不建议提交到版本库。

`password_env` 和 `password_file` 在运行时解析，解析后的密码只交给内存中的 Registry 客户端，不会写回配置文件；保存配置时仍保留原来的环境变量名或文件路径。配置加载会校验条目结构和 key 归属，启动时会完成凭据解析；通过 `PUT /api/config` 更新路由时也会先完成解析，缺失或无效的凭据会让启动失败，或让路由更新在写入配置文件前被拒绝。

`/api/config` 和 `/api/overview` 不返回凭据字段或密码。当前管理 API 只支持编辑 `upstream` 和 `upstreams`，不支持新增、修改或查看凭据；修改凭据需要编辑配置文件并重启服务。由于凭据 key 必须对应 `default` 或 `upstreams` 中存在的别名，删除带凭据的别名时也需要在配置文件中同步删除对应凭据条目。Registry 客户端支持在收到 `WWW-Authenticate: Basic` 时携带 Basic 凭据重试，也支持 Docker Hub 风格的 Bearer token 流程（向 token endpoint 发送 Basic 凭据换取 Bearer token 后访问 Registry）；401 只重试一次，不会无凭据发送 Basic。当前不支持 OAuth 刷新、token 自动续期或其他非 Basic 认证方式。

如果启动时没有找到默认的 `configs/dev.yaml`，二进制会使用内置的单节点开发配置。该回退只适用于默认路径，显式传入的配置路径不存在时仍会报错。内置配置把数据放在当前目录的 `./data`，生产环境应显式指定配置文件。

在 systemd 安装方式下，`deployments/install.sh` 会读取 `storage_path` 和 `raft_data_dir` 并生成可写路径 drop-in。修改这两个值后需要重新运行安装脚本，仅修改 YAML 不会放开 `ProtectSystem=strict` 的只读沙箱。详见 [部署与自动运维](operations.md#systemd-安装与可写路径)。

## 容器配置

容器镜像使用仓库中的 `configs/container.yaml`：`listen: "0.0.0.0:5050"`、`peer_listen: "0.0.0.0:7947"`，`storage_path` 和 `raft_data_dir` 分别指向 `/var/lib/image-cache` 与 `/var/lib/image-cache/raft`，配合镜像声明的 `/var/lib/image-cache` 卷持久化。默认配置是单节点模式，`raft_bind` 与 `raft_advertise` 保持 `127.0.0.1:7949`。多节点部署需要提供自定义配置，设置唯一的 `node_id`、`cluster_id`、`control_peers` 和 `peers`，并把 `raft_bind` 与 `raft_advertise` 改成其他节点可访问的地址。该配置只影响容器镜像启动，不改变二进制默认使用的 `configs/dev.yaml` 或内置单节点开发配置。

## Raspberry Pi 2B 配置

仓库提供 `configs/raspberry-pi-2b.yaml`。Pi 节点需要把 `listen` 和 `raft_advertise` 改为局域网可访问地址。`listen` 使用 `0.0.0.0:5050` 时，管理台可从局域网浏览器打开，Docker mirror 仍然指向运行 Docker 的本机地址。`raft_bind` 可以保持 `0.0.0.0:7949` 监听所有网卡，Raft transport 会使用 `raft_advertise` 作为对外地址；未配置 `raft_advertise` 时回退到 bind 地址。

## 管理操作令牌

只读管理台不需要令牌。启用缓存删除等管理操作时，必须同时设置：

```yaml
enable_admin_operations: true
admin_token: "change-me"
```

生产环境建议通过环境变量注入，环境变量优先级高于配置文件：

```sh
export IMAGE_CACHE_ADMIN_TOKEN='strong-random-token'
```

通过 `PUT /api/config` 保存上游配置时，只由环境变量注入的 `admin_token` / `cluster_token` 不会写回配置文件；如果配置文件原本已有令牌，会保留文件中的原值，不会用环境变量覆盖后的值替换。若保存后的文件仍包含任一令牌，文件权限会被收紧为 `0600`；不包含令牌时保留原有权限，新文件默认为 `0644`。因此，生产环境推荐只通过环境变量注入令牌，不要将明文令牌提交到版本库。

管理 API 使用 `Authorization: Bearer <token>` 或 `X-Admin-Token`。令牌不会写入日志，也不会由前端自动保存。

## 节点访问保护和 HTTPS

设置 `cluster_token` 或环境变量 `IMAGE_CACHE_CLUSTER_TOKEN` 后，peer blob 接口和节点自动加入接口要求 Bearer token。管理操作仍使用独立的 `admin_token`。

如果配置 `tls_cert` 和 `tls_key`，Registry、管理台和 peer HTTP 服务都会启用 HTTPS：

```yaml
tls_cert: "/etc/image-cache/tls/server.crt"
tls_key: "/etc/image-cache/tls/server.key"
```

当前 Raft TCP transport 仍需要在可信局域网或受防火墙保护的网络中运行，Raft mTLS 是后续安全里程碑。

## Raft mTLS

在所有集群节点配置同一 CA 签发的节点证书：

```yaml
raft_tls_cert: "/etc/image-cache/tls/node.crt"
raft_tls_key: "/etc/image-cache/tls/node.key"
raft_tls_ca: "/etc/image-cache/tls/cluster-ca.crt"
```

证书的 SAN 必须包含 `raft_advertise` 中的主机名或 IP。启用后 Raft transport 使用双向 TLS，缺少 CA 或证书不匹配的节点无法建立复制连接。
