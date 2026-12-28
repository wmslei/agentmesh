#!/usr/bin/env bash
# 开发辅助：在 Docker 里跑 go 命令（本机无需 Go 环境）。
# 用法: scripts/dev.sh <go 子命令...>   例如 scripts/dev.sh build ./...
# 镜像不带 git，而 client 的 git 同步测试依赖它：首次运行 apk 安装一次，
# 在模块缓存卷打标记避免重复；安装失败时测试按 LookPath 自行跳过。
set -euo pipefail
cd "$(dirname "$0")/.."
exec docker run --rm \
  -v "$PWD":/src \
  -v agentmesh-gomod:/go/pkg/mod \
  -w /src \
  golang:1.27-alpine \
  sh -c '
    if command -v git >/dev/null 2>&1; then
      touch /go/pkg/mod/.agentmesh-git 2>/dev/null || true
    elif [ ! -f /go/pkg/mod/.agentmesh-git ]; then
      apk add --no-cache git >/dev/null 2>&1 || true
    fi
    exec go "$@"
  ' sh "$@"