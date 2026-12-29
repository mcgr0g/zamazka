ARG GO_VERSION=1.26.12
ARG ALPINE_VERSION=3.23

FROM --platform=$BUILDPLATFORM golang:${GO_VERSION}-alpine AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd ./cmd
COPY internal ./internal

ARG TARGETOS=linux
ARG TARGETARCH
ARG APP_VERSION=dev

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X 'main.appVersion=${APP_VERSION}'" \
    -o /out/zamazka ./cmd/zamazka

FROM ghcr.io/linuxserver/baseimage-alpine:${ALPINE_VERSION}

RUN apk add --no-cache ca-certificates mkvtoolnix tzdata

COPY docker/root/ /

RUN chmod +x \
    /etc/s6-overlay/s6-rc.d/init-zamazka-config/run \
    /etc/s6-overlay/s6-rc.d/svc-zamazka/run

ENV CONFIG_DIR=/config \
    DATA_DIR=/data \
    WEB_HOST=0.0.0.0 \
    WEB_PORT=20260 \
    S6_SERVICES_GRACETIME=25000 \
    S6_KILL_GRACETIME=5000

EXPOSE 20260
VOLUME ["/config", "/data"]

COPY --from=builder /out/zamazka /usr/local/bin/zamazka

ARG APP_VERSION=dev
ARG BUILD_DATE=""

LABEL org.opencontainers.image.title="zamazka" \
      org.opencontainers.image.description="qBittorrent download enrichment tool for Jellyfin" \
      org.opencontainers.image.authors="Ronnie McGrog" \
      org.opencontainers.image.documentation="https://github.com/mcgr0g/zamazka/blob/master/docs/steering/product.md" \
      org.opencontainers.image.source="https://github.com/mcgr0g/zamazka/tree/master/Dockerfile" \
      org.opencontainers.image.version="${APP_VERSION}" \
      org.opencontainers.image.created="${BUILD_DATE}"
