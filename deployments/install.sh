#!/bin/sh
set -eu

PREFIX=${PREFIX:-/usr/local}
CONFIG_DIR=${CONFIG_DIR:-/etc/image-cache}
DATA_DIR=${DATA_DIR:-/var/lib/image-cache}
BINARY=${BINARY:-./bin/image-cache}
SERVICE_FILE=${SERVICE_FILE:-deployments/systemd/image-cache.service}

if [ "$(id -u)" -ne 0 ]; then
  echo "install.sh requires root" >&2
  exit 1
fi

install -d -m 0755 "$PREFIX/bin" "$CONFIG_DIR" "$DATA_DIR"
install -m 0755 "$BINARY" "$PREFIX/bin/image-cache"
install -m 0644 "$SERVICE_FILE" /etc/systemd/system/image-cache.service

if ! id image-cache >/dev/null 2>&1; then
  useradd --system --home-dir /var/lib/image-cache --shell /usr/sbin/nologin image-cache
fi
chown -R image-cache:image-cache "$DATA_DIR"

if [ ! -f "$CONFIG_DIR/config.yaml" ]; then
  install -m 0644 configs/dev.yaml "$CONFIG_DIR/config.yaml"
  sed -i.bak \
    -e "s#storage_path: \"./data\"#storage_path: \"$DATA_DIR\"#" \
    -e "s#raft_data_dir: \"./data/raft\"#raft_data_dir: \"$DATA_DIR/raft\"#" \
    "$CONFIG_DIR/config.yaml"
  rm -f "$CONFIG_DIR/config.yaml.bak"
fi

"$PREFIX/bin/image-cache" docker configure --daemon-config /etc/docker/daemon.json

systemctl daemon-reload
systemctl enable --now image-cache.service
systemctl try-restart docker.service || true
printf '%s\n' "image-cache installed. Config: $CONFIG_DIR/config.yaml"
