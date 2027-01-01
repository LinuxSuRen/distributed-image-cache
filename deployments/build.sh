#!/bin/sh
set -eu
mkdir -p bin
/usr/local/go/bin/go build -trimpath -ldflags='-s -w' -o bin/image-cache ./cmd/image-cache
