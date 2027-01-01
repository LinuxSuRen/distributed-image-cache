# 部署与自动运维

## Docker daemon

安装后将本机代理加入 `/etc/docker/daemon.json`：

```json
{"registry-mirrors":["http://127.0.0.1:5000"]}
```

修改后重启 Docker daemon。原有 JSON 配置必须合并保留，不能覆盖其他字段。

## Docker daemon 配置

节点服务启动不会改写 Docker 配置。安装后可以直接使用 CLI 子命令：

```sh
sudo image-cache docker configure --daemon-config /etc/docker/daemon.json --restart
```

命令会保留现有 JSON 字段，重复执行不会添加重复 mirror。`--restart` 依赖 systemd，其他环境执行配置后请按平台方式重启 Docker daemon。

## 健康检查

- `GET /healthz` 进程存活
- `GET /readyz` HTTP 服务可接收请求
- `GET /cluster/status` Raft 状态和最近 Leader 广播
- `GET /metrics` 基础 Prometheus 指标

## 故障恢复

blob 是按 digest 原子提交的临时文件。下载中断时临时文件会被清理，下一次请求可从 peer 或上游重新获取。容量达到上限时按最近访问时间从旧到新回收。

## 当前限制

当前版本的 Leader 广播不承担共识，Raft 状态仍然是选举权威。P2P provider 使用带 Range 支持的 HTTP blob 传输，并在本节点内按上游 Registry 和 repository 记录 peer 结果。

连续 3 次网络错误或非 404 的 peer 请求失败会打开 30 秒临时熔断。普通的 blob 未命中不会熔断 peer，因为未缓存某个 digest 不代表节点无法访问上游。后续请求会优先使用已有成功记录的 peer，并在剩余 peer 失败后回退到上游。熔断状态只保存在进程内，重启后会重新学习。`/api/peers` 的 `success_count`、`failure_count`、`circuit_open` 和 `last_fetch_error` 字段可用于排查 issue #8 中的网络差异。

## 重启和 Raft 数据恢复

Raft 状态保存在 `raft_data_dir`，默认是 `storage_path/raft`。配置文件可以继续保留 `bootstrap: true`，程序会检测持久化状态，只在空数据目录上执行初始化。重启时如果仍看到 `bootstrap only works on new clusters`，请确认运行用户对 `raft_data_dir` 有读写权限，并检查是否有两个进程同时使用同一个数据目录。不要删除 Raft 数据目录来绕过错误，除非你已经决定重建集群并清空该节点状态。

## 内置管理界面

浏览器访问 `http://<node>:5000/` 即可打开控制台。静态资源通过 Go `embed` 编译进二进制，不需要 Node.js、Nginx 或单独的前端进程。控制台每 5 秒读取 `/api/overview`。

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

值班时可以先回答以下问题：

- 缓存是否有效：查看 `image_cache_blob_hit_ratio`
- 回源是否增加：查看 `image_cache_blob_misses_total`
- 集群是否稳定：查看 `image_cache_raft_state` 和 `/api/nodes`

管理台会同时显示命中率和最近访问的 blob。

Peer 健康探测只验证 blob 数据服务，不等同于 Raft 成员状态。管理台同时展示两者，避免把“节点已加入集群”误判为“数据通道可用”。
