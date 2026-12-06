# syntax=docker/dockerfile:1
# ビルドはビルドホストのアーキテクチャで行い、Go のクロスコンパイルで対象アーキテクチャのバイナリを作る。
FROM --platform=$BUILDPLATFORM golang:1.27-trixie AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/shoka ./cmd/shoka

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends poppler-utils libjxl-tools libavif-bin webp ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 10001 --home-dir /data shoka \
 && mkdir -p /data && chown shoka /data
COPY --from=build /out/shoka /usr/local/bin/shoka
USER shoka
ENV DATA_DIR=/data LISTEN_ADDR=:8080
VOLUME /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/shoka"]
