# 部署与自动运维

## Docker daemon

安装后将本机代理加入 `/etc/docker/daemon.json`：

```json
{"registry-mirrors":["http://127.0.0.1:5000"]}
```

修改后重启 Docker daemon。原有 JSON 配置必须合并保留，不能覆盖其他字段。

## 健康检查

- `GET /healthz` 进程存活
- `GET /readyz` HTTP 服务可接收请求
- `GET /cluster/status` Raft 状态和最近 Leader 广播
- `GET /metrics` 基础 Prometheus 指标

## 故障恢复

blob 是按 digest 原子提交的临时文件。下载中断时临时文件会被清理，下一次请求可从 peer 或上游重新获取。容量达到上限时按最近访问时间从旧到新回收。

## 当前限制

当前版本的 Leader 广播不承担共识，Raft 状态仍然是选举权威。P2P provider 目前是整 blob HTTP 传输，分块下载和 mTLS 将在后续迭代中补齐。

## 内置管理界面

浏览器访问 `http://<node>:5000/` 即可打开控制台。静态资源通过 Go `embed` 编译进二进制，不需要 Node.js、Nginx 或单独的前端进程。控制台每 5 秒读取 `/api/overview`。

## Raspberry Pi 2B

使用 `./deployments/build-pi2.sh` 生成 `linux/arm/v7` 产物。Pi 2B 建议使用 32 位 Raspberry Pi OS，并把缓存目录放在可靠的 USB SSD 或高耐久 microSD 卡。由于 Pi 2B 只有有限的 CPU 和内存，systemd 单元会设置 `GOMAXPROCS=4` 和 `GOMEMLIMIT=512MiB`。

Pi 2B 适合做局域网边缘缓存节点。镜像首次回源、多个节点同时下载和低速存储清理仍然会受设备性能影响。
