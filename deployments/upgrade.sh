#!/bin/sh
set -eu

BINARY=${1:?usage: upgrade.sh /path/to/image-cache}
install -m 0755 "$BINARY" /usr/local/bin/image-cache
systemctl restart image-cache.service
systemctl is-active --quiet image-cache.service
if ! curl --fail --silent http://127.0.0.1:5050/readyz >/dev/null 2>&1; then
  # 兼容升级前仍显式监听 5000 的旧配置
  curl --fail --silent http://127.0.0.1:5000/readyz >/dev/null
fi
