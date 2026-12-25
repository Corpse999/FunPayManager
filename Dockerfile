# Нода FunPay Manager (headless). Готовые образы публикуются в GitHub Container Registry
# (.github/workflows/release.yml). Локальная сборка из корня репозитория:
#   docker build -t funpay-manager-node:latest --build-arg VERSION=1.0.0 .

# Сборка идёт на платформе сборщика с кросс-компиляцией под целевую (linux/amd64, linux/arm64): без эмуляции QEMU.
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine3.24 AS build
ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X funpay-manager/internal/nodeapi.Version=${VERSION}" \
    -o /out/fpm-node ./cmd/fpm-node

FROM alpine:3.23.3
ARG VERSION=dev
LABEL org.opencontainers.image.title="FunPay Manager Node" \
      org.opencontainers.image.description="Headless-нода FunPay Manager: аккаунты, плагины, API для панели по mTLS" \
      org.opencontainers.image.version="${VERSION}" \
      com.funpay-manager.node-update="1"
# Непривилегированный пользователь; /data принадлежит ему (именованный том наследует владельца).
RUN addgroup -S -g 10001 fpm \
 && adduser -S -u 10001 -G fpm -h /data -H -s /sbin/nologin fpm \
 && mkdir -p /data \
 && chown fpm:fpm /data \
 && chmod 700 /data
# Корневые сертификаты нужны для HTTPS-запросов к funpay.com (и плагинов с правом net).
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/fpm-node /usr/local/bin/fpm-node
ENV DATA_DIR=/data NODE_PORT=7443
USER fpm
VOLUME /data
EXPOSE 7443
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
  CMD ["/usr/local/bin/fpm-node", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/fpm-node"]
