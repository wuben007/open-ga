# RG 取流网关 - 多架构 Linux 镜像
# 构建: docker buildx build --platform linux/amd64,linux/arm64 -t rg:latest .
FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=dev

WORKDIR /src
COPY go.mod go.sum ./
RUN GOPROXY=https://goproxy.cn,direct GOSUMDB=sum.golang.google.cn go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    GOPROXY=https://goproxy.cn,direct GOSUMDB=sum.golang.google.cn \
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

# 按目标架构安装 go2rtc（版本锁定，见 README）
ARG GO2RTC_VERSION=1.9.12
ADD https://github.com/AlexxIT/go2rtc/releases/download/v${GO2RTC_VERSION}/go2rtc_linux_${TARGETARCH} /usr/local/bin/go2rtc
RUN chmod +x /usr/local/bin/go2rtc

COPY --from=build /out/rg /usr/local/bin/rg
COPY bridge/andmu-bridge /opt/rg/andmu-bridge
RUN mkdir -p /data && chmod 700 /data

ENV RG_LISTEN=0.0.0.0:8080
ENV RG_DATA_DIR=/data
ENV RG_GO2RTC_BIN=/usr/local/bin/go2rtc
ENV RG_ANDMU_BRIDGE_ENABLED=1
ENV RG_ANDMU_BRIDGE_NODE=node
ENV RG_ANDMU_BRIDGE_SCRIPT=/opt/rg/andmu-bridge/index.js
ENV RG_ANDMU_BRIDGE_EDGE_BIN=/usr/bin/chromium
ENV ANDMU_BRIDGE_HEADLESS=1

EXPOSE 8080
# 1984/8554 仅绑定 127.0.0.1，无需暴露；如需 SP 拉流请用 host 网络
VOLUME ["/data"]
ENTRYPOINT ["/usr/local/bin/rg"]
