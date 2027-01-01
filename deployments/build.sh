#!/bin/sh
set -eu

GO_BIN=${GO_BIN:-go}
OUTPUT=${OUTPUT:-bin/image-cache}
mkdir -p "$(dirname "$OUTPUT")"
GOOS=${GOOS:-$("$GO_BIN" env GOOS)} \
GOARCH=${GOARCH:-$("$GO_BIN" env GOARCH)} \
GOARM=${GOARM:-} \
CGO_ENABLED=${CGO_ENABLED:-0} \
  "$GO_BIN" build -trimpath -ldflags='-s -w' -o "$OUTPUT" ./cmd/image-cache
printf '%s\n' "Built $OUTPUT for ${GOOS}/${GOARCH}${GOARM:+/v$GOARM}"
