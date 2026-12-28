# syntax=docker/dockerfile:1
# 多阶段构建 GM 控制台、服务端和发布工具。运行凭证与发布单只在运行时挂载。

FROM node:22-bookworm AS ui

WORKDIR /src/web/gm-console
COPY web/gm-console/package.json web/gm-console/package-lock.json ./
RUN npm ci
COPY web/gm-console/ ./
RUN npm run build

FROM golang:1.24-bookworm AS builder

WORKDIR /src

COPY go.mod go.sum ./
COPY cherry-framework ./cherry-framework
RUN --mount=type=cache,target=/go/pkg/mod go mod download && go mod verify

COPY cmd ./cmd
COPY gameconfig ./gameconfig
COPY internal ./internal
COPY migrations ./migrations
COPY --from=ui /src/internal/gmapp/ui ./internal/gmapp/ui

ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    mkdir /out && \
    go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/ \
      ./cmd/master ./cmd/login ./cmd/game ./cmd/gateway ./cmd/gm \
      ./cmd/gate-entry ./cmd/lt-scale ./cmd/db-migrate ./cmd/db-release && \
    go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/import-config ./gameconfig/cmd/import

FROM debian:bookworm-slim AS runtime

RUN apt-get update && \
    apt-get install -y --no-install-recommends ca-certificates && \
    rm -rf /var/lib/apt/lists/*

WORKDIR /app

COPY --from=builder /out/ /app/
COPY gameconfig/gen/data /app/gameconfig/gen/data

EXPOSE 10100 9080
