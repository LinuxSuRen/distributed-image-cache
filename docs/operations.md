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
