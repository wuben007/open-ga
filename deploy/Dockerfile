# RG 取流网关 - 多架构 Linux 镜像
# 构建: docker buildx build --platform linux/amd64,linux/arm64 -t rg:latest .
FROM --platform=$BUILDPLATFORM golang:1.25-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev

WORKDIR /src
# go.mod 通过 replace 引用 third_party/go2rtc，必须先复制源码再下载依赖。
COPY . .
RUN go mod download
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/rg ./cmd/rg

FROM node:22-alpine
ARG TARGETARCH
ARG VERSION=dev

LABEL org.opencontainers.image.title="RG 取流网关" \
      org.opencontainers.image.description="基于 go2rtc 的家庭监控取流网关，支持和目 CMCC-V1 多路接入" \
      org.opencontainers.image.source="https://github.com/wuben007/open-ga" \
      org.opencontainers.image.url="https://github.com/wuben007/open-ga" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${VERSION}"

# Node 22 用于 andmu-bridge；chromium 用于 WebCodecs 解码。
RUN apk add --no-cache ca-certificates tzdata chromium nss freetype harfbuzz \
    && chromium --version

# go2rtc 已随 RG 源码编译进单一可执行文件，无需单独安装 go2rtc 二进制。
COPY --from=build /out/rg /usr/local/bin/rg
COPY bridge/andmu-bridge /opt/rg/andmu-bridge
COPY LICENSE NOTICE /opt/rg/
RUN mkdir -p /data && chmod 700 /data

ENV RG_LISTEN=0.0.0.0:8080
ENV RG_DATA_DIR=/data
# RTSP/WebRTC 对外供流；go2rtc API(1984) 仍只绑 127.0.0.1，仅在容器内可见。
ENV RG_RTSP_BIND=0.0.0.0
ENV RG_RTSP_PORT=8554
ENV RG_ANDMU_BRIDGE_ENABLED=1
ENV RG_ANDMU_BRIDGE_NODE=node
ENV RG_ANDMU_BRIDGE_SCRIPT=/opt/rg/andmu-bridge/index.js
ENV RG_ANDMU_BRIDGE_EDGE_BIN=/usr/bin/chromium
ENV ANDMU_BRIDGE_HEADLESS=1

EXPOSE 8080/tcp 8554/tcp 8555/udp
# 1984 只在容器内监听，无需暴露。
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/rg"]
