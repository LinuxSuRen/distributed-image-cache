# 协议和数据层接口

## OCI 代理

代理实现以下只读接口：

- `GET /v2/`
- `GET /v2/<repository>/manifests/<reference>`
- `HEAD /v2/<repository>/manifests/<reference>`
- `GET /v2/<repository>/blobs/<digest>`
- `HEAD /v2/<repository>/blobs/<digest>`

代理会保留上游 `Content-Type` 和 `Docker-Content-Digest`。blob 写入完成后必须通过 `sha256:<hex>` 校验。配置 `upstreams` 后，manifest 和 blob 请求根据缓存 Host 或 `X-Registry-Host` 选择对应 Registry，未匹配请求使用默认 `upstream`。manifest 缓存键包含路由名称、上游 URL、repository、reference 和 `Accept` 请求头；修改默认 `upstream` 或 `upstreams` 后，新旧上游的缓存条目使用不同键，后续请求会立即回源新上游，不需要清空缓存。

manifest 缓存按 `cache_ttl` 过期。后台 GC 会删除过期的 `.body`/`.meta`、不完整条目和写入中断遗留的临时文件。`max_cache_bytes` 同时约束 blob 与 manifest 的总占用：GC 先清理过期 manifest，再按最旧优先回收 blob（最后访问时间）与 manifest（文件修改时间），直到总占用不超过上限。`/api/overview` 的 `cache.bytes` 是 blob 与 manifest 占用之和，`cache.manifest_bytes` 和 `cache.manifest_count` 分别表示 manifest 字节数和条目数。

## P2P blob 接口

```text
GET /cache/v1/blobs/sha256:<hex>
HEAD /cache/v1/blobs/sha256:<hex>
```

该接口只读取本节点 CAS，不接受写入。节点列表由 `BlobSource` 负责选择。当前 HTTP provider 会按上游 Registry 和 repository 维护本进程内的 peer 结果，优先使用已有成功记录的 peer，连续 3 次网络错误或非 404 失败后暂时跳过该 peer 30 秒。普通的 blob 未命中不会触发熔断。后续可以新增分块协议或 BitTorrent provider，而不改变 Registry proxy。

## Leader 广播

UDP 广播负载为 JSON：

```json
{
  "cluster_id": "edge-a",
  "node_id": "node-1",
  "address": "10.0.0.2:7949",
  "at": "2027-01-01T00:00:00Z"
}
```

Raft 状态是 Leader 权威来源，广播用于节点发现和可观测性。数据路径不依赖广播消息。

## 管理台 API

- `GET /api/overview` 返回当前节点、Leader、上游和本地 CAS 容量统计，响应使用 `{data: ...}` envelope
- `GET /` 返回内置管理界面
- `/ui.css` 和 `/ui.js` 是嵌入式静态资源

## 缓存管理 API

- `GET /api/cache/blobs?limit=50` 查询最近访问的 blob，limit 最大为 200
- `DELETE /api/cache/blobs/<digest>` 删除单个 blob，需要管理员令牌和 `enable_admin_operations: true`

删除接口默认关闭，服务不会因为缺少令牌而拒绝只读查询。

P2P blob endpoint支持标准 HTTP `Range` 请求。节点可以从中断位置继续下载，后续的并行分块 provider 可以复用该接口。

- `GET /api/nodes` 返回 Raft 成员、地址、投票角色和当前 Leader 标记

Prometheus 指标包括 `image_cache_blob_hits_total`、`image_cache_blob_misses_total` 和 `image_cache_blob_hit_ratio`，用于判断缓存是否有效以及回源压力是否异常。`image_cache_bytes` 表示 blob 与 manifest 的总占用，`image_cache_blob_bytes`、`image_cache_manifest_bytes` 和 `image_cache_manifest_count` 提供拆分统计。

- `GET /api/peers` 探测配置的 peer blob 服务，按路由聚合返回健康状态、HTTP 状态码、延迟、自适应选择次数、失败次数、熔断状态和最近一次拉取错误，响应保持 `{"data":{"items":[...]}}` 结构
- `/api/peers` 的每个条目带 `route` 和 `upstream`：默认路由的 `route` 为 `default`，`upstreams` 路由使用其缓存 Host 别名；`upstream` 是对应的上游 URL。同一 peer URL 在不同路由下分别返回独立统计
- `GET /cache/v1/health` 是节点间的轻量健康探针，也遵循 `cluster_token`
