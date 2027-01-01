#!/bin/sh
set -eu

GO_BIN=${GO_BIN:-go}
OUTPUT=${OUTPUT:-bin/image-cache-linux-armv7}
mkdir -p "$(dirname "$OUTPUT")"
GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0 \
  "$GO_BIN" build -trimpath -ldflags='-s -w' -o "$OUTPUT" ./cmd/image-cache
file "$OUTPUT" 2>/dev/null || true
printf '%s\n' "Built $OUTPUT for Raspberry Pi 2B (linux/arm/v7)"
