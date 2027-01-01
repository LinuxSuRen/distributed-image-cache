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

if [ -f /etc/docker/daemon.json ]; then
  python3 - "$PREFIX" <<'PY'
import json, pathlib, sys
path = pathlib.Path('/etc/docker/daemon.json')
try:
    value = json.loads(path.read_text())
except json.JSONDecodeError as exc:
    raise SystemExit(f'invalid Docker daemon.json: {exc}')
mirrors = value.setdefault('registry-mirrors', [])
if 'http://127.0.0.1:5000' not in mirrors:
    mirrors.insert(0, 'http://127.0.0.1:5000')
path.write_text(json.dumps(value, indent=2) + '\n')
PY
else
  printf '%s\n' '{"registry-mirrors":["http://127.0.0.1:5000"]}' > /etc/docker/daemon.json
fi

systemctl daemon-reload
systemctl enable --now image-cache.service
systemctl try-restart docker.service || true
printf '%s\n' "image-cache installed. Config: $CONFIG_DIR/config.yaml"
