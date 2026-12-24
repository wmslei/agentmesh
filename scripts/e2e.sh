#!/usr/bin/env bash
# 端到端验证：compose 起 server + 两个 client，建 demo 会话，
# 发 @echo:alpha / @echo:beta 消息，校验两条 echo 回帖且无回环；
# 再 at 一个不存在的 agent，校验其被当作普通文本（不路由、不报错）。
set -euo pipefail
cd "$(dirname "$0")/.."

BASE=http://localhost:8080
AUTH="Authorization: Bearer devtoken"

echo "== 启动 compose =="
docker compose down -v >/dev/null 2>&1 || true
docker compose up -d --build server 2>&1 | tail -2

echo "== 创建 demo 会话（幂等）=="
for i in $(seq 1 30); do
  code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/user/conversations" \
    -H "$AUTH" -H "Content-Type: application/json" \
    -d '{"id": "demo", "title": "演示会话", "auto_round_limit": 20}' || echo "000")
  if [ "$code" = "200" ] || [ "$code" = "400" ]; then break; fi
  sleep 1
done

docker compose up -d --build client-alpha client-beta 2>&1 | tail -2

echo "== 等待 client 注册（最多 60s）=="
for i in $(seq 1 60); do
  agents=$(curl -sf -H "$AUTH" "$BASE/api/agents" || echo "[]")
  alpha=$(echo "$agents" | grep -o '"alpha"' | wc -l | tr -d ' ')
  beta=$(echo "$agents" | grep -o '"beta"' | wc -l | tr -d ' ')
  if [ "$alpha" -ge 1 ] && [ "$beta" -ge 1 ]; then
    echo "两个 client 已注册"; break
  fi
  sleep 1
done

echo "== 发消息 @echo:alpha @echo:beta =="
curl -sf -X POST "$BASE/api/user/conversations/demo/messages" \
  -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"body": "请大家自我介绍 @echo:alpha @echo:beta"}' >/dev/null

echo "== at 不存在的 agent（应为普通文本，不路由不报错）=="
curl -sf -X POST "$BASE/api/user/conversations/demo/messages" \
  -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"body": "@ghost:nowhere 在吗"}' >/dev/null

echo "== 等待回帖（最多 40s）=="
for i in $(seq 1 40); do
  msgs=$(curl -sf -H "$AUTH" "$BASE/api/user/conversations/demo/messages?after=0" || echo "[]")
  alpha_ok=$(echo "$msgs" | grep -o 'echo:alpha' | wc -l | tr -d ' ')
  beta_ok=$(echo "$msgs" | grep -o 'echo:beta' | wc -l | tr -d ' ')
  if [ "$alpha_ok" -ge 2 ] && [ "$beta_ok" -ge 2 ]; then
    break
  fi
  sleep 1
done

echo
echo "== 会话消息 =="
tmpmsgs=$(mktemp)
echo "$msgs" > "$tmpmsgs"
python3 - "$tmpmsgs" <<'PYEOF'
import json, sys
for m in json.load(open(sys.argv[1])):
    who = m["sender"]["display"] if m.get("sender") else "（系统）"
    print("  seq=%2d [%s] %s" % (m["seq"], who, m["body"][:80]))
PYEOF
rm -f "$tmpmsgs"

# 断言
fail=0
[ "$alpha_ok" -ge 2 ] || { echo "❌ 缺少 echo:alpha 的回帖"; fail=1; }
[ "$beta_ok"  -ge 2 ] || { echo "❌ 缺少 echo:beta 的回帖"; fail=1; }
# echo 回帖不应再触发新一轮路由（@ 已清洗）
rounds=$(echo "$msgs" | python3 -c 'import json,sys; print(sum(1 for m in json.load(sys.stdin) if m.get("sender") and m["sender"]["kind"]=="agent"))')
[ "$rounds" -le 5 ] || { echo "❌ 出现消息回环（agent 消息 $rounds 条）"; fail=1; }

echo
echo "== 日志 =="
docker compose logs --tail=5 client-alpha client-beta | grep -v "^$" || true

if [ "$fail" -eq 0 ]; then
  echo "✅ e2e 通过"
else
  echo "❌ e2e 失败（容器仍在运行，可 docker compose logs 排查）"
  exit 1
fi