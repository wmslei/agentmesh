#!/bin/sh
# e2e 用 client 入口（POSIX sh）：重试 init 直到 server 就绪 → bind → start。
# demo 会话由宿主机 scripts/e2e.sh 预先创建；
# device token 由宿主机以 admin 身份创建 client 后经 AM_DEVICE_TOKEN 注入。
set -eu

: "${AM_SERVER:?}" "${AM_NAME:?}" "${AM_CONV:?}" "${AM_DEVICE_TOKEN:?device token 缺失：需由 e2e 脚本以 admin 身份创建 client 后注入}"

HOME=/tmp/am-home
export HOME
mkdir -p "$HOME" /tmp/work

# init 需要 server 可达；失败则重试（最多 120s）
i=0
until agentmesh init -server "$AM_SERVER" -token "$AM_DEVICE_TOKEN"; do
  i=$((i + 1))
  if [ "$i" -ge 120 ]; then
    echo "[$AM_NAME] init 重试超限" >&2
    exit 1
  fi
  sleep 1
done

# echo 不再由 init 默认带入，e2e 显式添加（唯一不依赖真实 CLI 的可用 agent）
agentmesh agent add echo echo

agentmesh bind -cwd /tmp/work "$AM_CONV"
agentmesh start