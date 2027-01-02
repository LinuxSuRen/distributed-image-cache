#!/bin/sh
set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
PREFIX=${PREFIX:-/usr/local}
CONFIG_DIR=${CONFIG_DIR:-/etc/image-cache}
DATA_DIR=${DATA_DIR:-/var/lib/image-cache}
BINARY=${BINARY:-./bin/image-cache}
SERVICE_FILE=${SERVICE_FILE:-deployments/systemd/image-cache.service}
DROPIN_DIR=${DROPIN_DIR:-/etc/systemd/system/image-cache.service.d}
DROPIN_FILE=${DROPIN_DIR}/10-runtime-paths.conf

if [ "$(id -u)" -ne 0 ]; then
  echo "install.sh requires root" >&2
  exit 1
fi

RUNTIME_PATHS_LIB=${SCRIPT_DIR}/systemd-paths.sh
if [ ! -r "$RUNTIME_PATHS_LIB" ]; then
  echo "install.sh: missing helper $RUNTIME_PATHS_LIB" >&2
  exit 1
fi
. "$RUNTIME_PATHS_LIB"

# systemd resolves relative paths from /; use the same absolute directories
# for installation and for the generated ReadWritePaths entries.
DATA_DIR=$(service_absolute_path "$DATA_DIR")
CONFIG_DIR=$(service_absolute_path "$CONFIG_DIR")
CONFIG_FILE=${CONFIG_DIR}/config.yaml

if ! getent group image-cache >/dev/null 2>&1; then
  groupadd --system image-cache
fi
if ! id image-cache >/dev/null 2>&1; then
  useradd --system --gid image-cache --home-dir "$DATA_DIR" --shell /usr/sbin/nologin image-cache
fi

install -d -m 0755 "$PREFIX/bin" "$DATA_DIR" "$CONFIG_DIR"
install -m 0755 "$BINARY" "$PREFIX/bin/image-cache"
install -m 0644 "$SERVICE_FILE" /etc/systemd/system/image-cache.service
chown -R image-cache:image-cache "$DATA_DIR"

# The management API replaces config.yaml atomically. The service user needs
# write access to the directory, but the configuration can contain tokens, so
# it stays readable only by root and the service group.
chown root:image-cache "$CONFIG_DIR"
chmod 0770 "$CONFIG_DIR"

if [ ! -f "$CONFIG_FILE" ]; then
  install -m 0640 configs/dev.yaml "$CONFIG_FILE"
  sed -i.bak \
    -e "s#storage_path: \"./data\"#storage_path: \"$DATA_DIR\"#" \
    -e "s#raft_data_dir: \"./data/raft\"#raft_data_dir: \"$DATA_DIR/raft\"#" \
    "$CONFIG_FILE"
  rm -f "$CONFIG_FILE.bak"
fi
chown root:image-cache "$CONFIG_FILE"
chmod 0640 "$CONFIG_FILE"

STORAGE_PATH=$(config_storage_path "$CONFIG_FILE")
RAFT_PATH=$(config_raft_path "$CONFIG_FILE" "$STORAGE_PATH")

for runtime_path in "$STORAGE_PATH" "$RAFT_PATH"; do
  case $runtime_path in
  /)
    echo "install.sh: refusing to use / as a runtime data path" >&2
    exit 1
    ;;
  esac
  case "$CONFIG_FILE" in
  "$runtime_path"|"$runtime_path"/*)
    echo "install.sh: runtime path $runtime_path must not contain the configuration directory $CONFIG_DIR" >&2
    exit 1
    ;;
  esac
  install -d "$runtime_path"
  chown -R image-cache:image-cache "$runtime_path"
done

# Runtime paths can live below the config directory; keep the configuration
# itself owned by root and group-readable only, even after the chown above.
chown root:image-cache "$CONFIG_DIR" "$CONFIG_FILE"
chmod 0770 "$CONFIG_DIR"
chmod 0640 "$CONFIG_FILE"

install -d -m 0755 "$DROPIN_DIR"
DROPIN_TMP=${DROPIN_DIR}/.10-runtime-paths.conf.$$
if render_systemd_dropin "$STORAGE_PATH" "$RAFT_PATH" "$CONFIG_DIR" "$DATA_DIR" > "$DROPIN_TMP"; then
  chmod 0644 "$DROPIN_TMP"
  mv "$DROPIN_TMP" "$DROPIN_FILE"
else
  rm -f "$DROPIN_TMP"
  exit 1
fi

"$PREFIX/bin/image-cache" docker configure --daemon-config /etc/docker/daemon.json

systemctl daemon-reload
systemctl enable image-cache.service
systemctl restart image-cache.service
systemctl try-restart docker.service || true
printf '%s\n' "image-cache installed. Config: $CONFIG_FILE"
printf '%s\n' "Systemd writable paths: $DROPIN_FILE"
