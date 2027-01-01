# Changelog

## v0.0.1

首个可运行版本，包含以下能力：

- OCI Registry pull-through cache 和本地 CAS
- 可替换的 BlobStore 数据层接口
- 节点间 blob 获取和上游 Registry 回源
- Raft Leader 选举与 UDP Leader 广播
- 内置 Web 管理台
- Docker daemon mirror 配置安装器
- systemd、自检、磁盘回收和升级脚本
- Raspberry Pi 2B 的 `linux/arm/v7` 构建支持
