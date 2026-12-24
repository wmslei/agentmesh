#!/usr/bin/env bash
# 交叉编译各平台 client 二进制到 dist/（在 Docker 里构建，本机无需 Go）。
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p dist
rm -f dist/agentmesh-*   # 清理旧产物，避免遗留文件混入
docker run --rm \
  -v "$PWD":/src \
  -v agentmesh-gomod:/go/pkg/mod \
  -w /src \
  golang:1.27-alpine \
  sh -c '
    CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o dist/agentmesh-darwin-arm64  ./cmd/agentmesh &&
    CGO_ENABLED=0 GOOS=darwin  GOARCH=amd64 go build -o dist/agentmesh-darwin-amd64  ./cmd/agentmesh &&
    CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o dist/agentmesh-linux-amd64   ./cmd/agentmesh &&
    CGO_ENABLED=0 GOOS=linux   GOARCH=arm64 go build -o dist/agentmesh-linux-arm64   ./cmd/agentmesh &&
    CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dist/agentmesh-windows-amd64.exe ./cmd/agentmesh
  '
echo "构建完成:"
ls -lh dist/