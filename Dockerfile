FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS builder
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
ARG VERSION=dev
ARG COMMIT=unknown
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eux; \
    GOARM=""; \
    if [ "$TARGETARCH" = "arm" ] && [ "$TARGETVARIANT" = "v7" ]; then GOARM=7; fi; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" GOARM="$GOARM" \
      go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.buildCommit=${COMMIT}" -o /out/image-cache ./cmd/image-cache

FROM alpine:3.20
RUN apk add --no-cache ca-certificates && addgroup -S imagecache && adduser -S -G imagecache imagecache
COPY --from=builder /out/image-cache /usr/local/bin/image-cache
COPY configs/container.yaml /etc/image-cache/config.yaml
RUN chmod 0644 /etc/image-cache/config.yaml && mkdir -p /var/lib/image-cache && chown -R imagecache:imagecache /var/lib/image-cache
WORKDIR /var/lib/image-cache
USER imagecache
EXPOSE 5050 7947 7948 7949
VOLUME ["/var/lib/image-cache"]
ENTRYPOINT ["/usr/local/bin/image-cache"]
CMD ["--config", "/etc/image-cache/config.yaml"]
