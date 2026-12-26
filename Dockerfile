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
COPY --from=build --chown=65532:65532 /out/data /data

VOLUME ["/data"]
EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=5s --start-period=20s --retries=3 \
    CMD ["/usr/local/bin/wecom-hub", "healthcheck"]

ENTRYPOINT ["/usr/local/bin/wecom-hub"]