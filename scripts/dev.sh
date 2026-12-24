#!/usr/bin/env bash
# 开发辅助：在 Docker 里跑 go 命令（本机无需 Go 环境）。
# 用法: scripts/dev.sh <go 子命令...>   例如 scripts/dev.sh build ./...
set -euo pipefail
cd "$(dirname "$0")/.."
exec docker run --rm \
  -v "$PWD":/src \
  -v agentmesh-gomod:/go/pkg/mod \
  -w /src \
  golang:1.27-alpine \
  go "$@"