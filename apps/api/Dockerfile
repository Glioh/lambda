FROM golang:1.27.4 AS build
WORKDIR /src
COPY apps/api/go.mod apps/api/go.sum ./
RUN go mod download
COPY apps/api/cmd ./cmd
COPY apps/api/internal ./internal
COPY apps/api/migrations ./migrations
RUN --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/api ./cmd/worker ./cmd/migrate ./cmd/mockllm

FROM alpine:3.23 AS runtime
RUN apk upgrade --no-cache
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
USER 65532:65532

FROM runtime AS mockllm
COPY --from=build /out/mockllm /mockllm
ENTRYPOINT ["/mockllm"]

FROM runtime AS migrate
COPY --from=build /out/migrate /migrate
ENTRYPOINT ["/migrate"]

FROM runtime AS worker
COPY --from=build /out/worker /worker
ENTRYPOINT ["/worker"]

FROM runtime AS api
COPY --from=build /out/api /api
ENV API_HOST=0.0.0.0 API_PORT=4000
EXPOSE 4000
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s \
    CMD wget -q -O /dev/null "http://127.0.0.1:${API_PORT}/api/health" || exit 1
ENTRYPOINT ["/api"]
