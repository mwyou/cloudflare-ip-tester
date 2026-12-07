FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETARCH
RUN apk add --no-cache unzip ca-certificates
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p /rootfs/app && CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /rootfs/app/cloudflare-ip-tester .
RUN unzip -q third_party/cfst/source.zip -d /tmp/cfst && cd /tmp/cfst/CloudflareSpeedTest-2.3.5 && CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=v2.3.5" -o /rootfs/app/cfst .
RUN mkdir -p /rootfs/data /rootfs/etc/ssl/certs && chown 10001:10001 /rootfs/data && chmod 700 /rootfs/data && mkdir -m 1777 /rootfs/tmp && cp /etc/ssl/certs/ca-certificates.crt /rootfs/etc/ssl/certs/
FROM scratch
COPY --from=build /rootfs/ /
USER 10001:10001
ENV WARP_DATA_DIR=/data WARP_LISTEN=0.0.0.0:8787
EXPOSE 8787
VOLUME ["/data"]
ENTRYPOINT ["/app/cloudflare-ip-tester"]
