#!/bin/sh
set -eu

BINARY=${1:?usage: upgrade.sh /path/to/image-cache}
install -m 0755 "$BINARY" /usr/local/bin/image-cache
systemctl restart image-cache.service
systemctl is-active --quiet image-cache.service
curl --fail --silent http://127.0.0.1:5000/readyz >/dev/null
