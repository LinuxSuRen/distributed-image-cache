# Contributing

提交前请运行：

```sh
/usr/local/go/bin/go test ./...
/usr/local/go/bin/go vet ./...
```

核心约束是 OCI digest 校验、数据层接口兼容性、Leader 控制面与 blob 数据面的隔离。新增 provider 时请实现 `store.BlobStore` 或 `registry.BlobSource`，并补充单元测试。
