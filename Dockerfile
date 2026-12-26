# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS build

ENV CGO_ENABLED=0 \
    GOTOOLCHAIN=auto

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN go build -trimpath -ldflags="-s -w" -o /out/wecom-hub ./cmd/wecom-hub \
    && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot

ENV TZ=Asia/Shanghai

COPY --from=build /out/wecom-hub /usr/local/bin/wecom-hub
# 使用与旧 Python 镜像相同的 uid/gid（10001），升级/回退时已有 /data 卷无需改属主
COPY --from=build --chown=10001:10001 /out/data /data
USER 10001:10001

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["/usr/local/bin/wecom-hub", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/wecom-hub"]