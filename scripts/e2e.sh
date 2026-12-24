#!/usr/bin/env bash
# 端到端验证：compose 起 server + 两个 client，建 demo 会话，
# 发 @echo:alpha / @echo:beta 消息，校验两条 echo 回帖且无回环；
# 再 at 一个不存在的 agent，校验其被当作普通文本（不路由、不报错）。
set -euo pipefail
cd "$(dirname "$0")/.."

BASE=http://localhost:8080

echo "== 启动 compose =="
docker compose down -v >/dev/null 2>&1 || true
docker compose up -d --build server 2>&1 | tail -2

# admin 登录（默认 admin/admin123；AGENTMESH_ADMIN_USER / AGENTMESH_ADMIN_PASSWORD 可改）
# server 启动需要几秒，重试等待就绪
admin_token=""
for i in $(seq 1 30); do
  admin_token=$(curl -sf -X POST "$BASE/api/auth/login" -H "Content-Type: application/json" \
    -d '{"username": "admin", "password": "admin123"}' 2>/dev/null |
    python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))' 2>/dev/null || true)
  [ -n "$admin_token" ] && break
  sleep 1
done
[ -n "$admin_token" ] || { echo "❌ admin 登录失败"; exit 1; }
AUTH="Authorization: Bearer $admin_token"

echo "== 创建 demo 会话（幂等）=="
for i in $(seq 1 30); do
  code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/user/conversations" \
    -H "$AUTH" -H "Content-Type: application/json" \
    -d '{"id": "demo", "title": "演示会话", "auto_round_limit": 20}' || echo "000")
  if [ "$code" = "200" ] || [ "$code" = "400" ]; then break; fi
  sleep 1
done

echo "== 创建测试 client（alpha/beta，仅 admin 可创建）=="
alpha_token=$(curl -sf -X POST "$BASE/api/clients" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "alpha", "display": "alpha 机器"}' |
  python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))' 2>/dev/null || true)
beta_token=$(curl -sf -X POST "$BASE/api/clients" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "beta", "display": "beta 机器"}' |
  python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))' 2>/dev/null || true)
[ -n "$alpha_token" ] && [ -n "$beta_token" ] || { echo "❌ 创建测试 client 失败"; exit 1; }

AM_ALPHA_TOKEN="$alpha_token" AM_BETA_TOKEN="$beta_token" \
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
echo "== 验收3+5：停掉 alpha → @echo:alpha（离线应出系统提示）→ 重启（应补偿重放）=="
docker compose stop client-alpha >/dev/null
# 等 server 感知 alpha 离线（SSE 断连检测有最多 15s 心跳延迟），再发消息才确定走离线分支
for i in $(seq 1 30); do
  agents=$(curl -sf -H "$AUTH" "$BASE/api/agents" || echo "[]")
  alpha_online=$(echo "$agents" | python3 -c 'import json,sys; print(sum(1 for a in json.load(sys.stdin) if a["client_name"]=="alpha" and a.get("online")))')
  [ "$alpha_online" = "0" ] && break
  sleep 1
done
[ "$alpha_online" = "0" ] || echo "⚠️ 等待 alpha 离线超时（30s），验收3 结果可能不可靠"

curl -sf -X POST "$BASE/api/user/conversations/demo/messages" \
  -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"body": "离线测试 @echo:alpha"}' >/dev/null

notice_ok=0
for i in $(seq 1 20); do
  msgs2=$(curl -sf -H "$AUTH" "$BASE/api/user/conversations/demo/messages?after=0" || echo "[]")
  notice_ok=$(echo "$msgs2" | python3 -c 'import json,sys; print(sum(1 for m in json.load(sys.stdin) if not m.get("sender") and "离线" in m["body"]))')
  [ "$notice_ok" -ge 1 ] && break
  sleep 1
done
[ "$notice_ok" -ge 1 ] || { echo "❌ 验收3：@ 离线 agent 未出现系统提示消息"; fail=1; }

docker compose start client-alpha >/dev/null
replay_ok=0
for i in $(seq 1 40); do
  msgs2=$(curl -sf -H "$AUTH" "$BASE/api/user/conversations/demo/messages?after=0" || echo "[]")
  replay_ok=$(echo "$msgs2" | python3 -c 'import json,sys; print(sum(1 for m in json.load(sys.stdin) if m.get("sender") and m["sender"].get("token")=="@echo:alpha" and "离线测试" in m["body"]))')
  [ "$replay_ok" -ge 1 ] && break
  sleep 1
done
[ "$replay_ok" -ge 1 ] || { echo "❌ 验收5：client 重启后未补偿重放离线期间的 mention"; fail=1; }

echo
echo "== 用户体系：注册/登录/client 管理/消息发送者 =="
reg=$(curl -sf -X POST "$BASE/api/auth/register" -H "Content-Type: application/json" \
  -d '{"username": "alice", "password": "secret123"}')
alice_token=$(echo "$reg" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')
[ -n "$alice_token" ] || { echo "❌ 注册未返回 token"; fail=1; }

# 重复注册应失败
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/auth/register" \
  -H "Content-Type: application/json" -d '{"username": "alice", "password": "secret123"}')
[ "$code" = "400" ] || { echo "❌ 重复注册应返回 400，实际 $code"; fail=1; }

# 登录 + me
login=$(curl -sf -X POST "$BASE/api/auth/login" -H "Content-Type: application/json" \
  -d '{"username": "alice", "password": "secret123"}')
me=$(echo "$login" | python3 -c 'import json,sys; print(json.load(sys.stdin)["user"]["username"])')
[ "$me" = "alice" ] || { echo "❌ 登录返回的用户异常: $me"; fail=1; }
alice_token=$(echo "$login" | python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])')
AAUTH="Authorization: Bearer $alice_token"

# 错误密码应 401
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/auth/login" \
  -H "Content-Type: application/json" -d '{"username": "alice", "password": "wrong"}')
[ "$code" = "401" ] || { echo "❌ 错误密码应返回 401，实际 $code"; fail=1; }

# 普通用户不能创建 client（仅 admin 可在页面创建）
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/clients" -H "$AAUTH" \
  -H "Content-Type: application/json" -d '{"name": "delta", "display": ""}')
[ "$code" = "403" ] || { echo "❌ 普通用户创建 client 应返回 403，实际 $code"; fail=1; }

# admin 创建 client（device token 只返回一次）
curl -sf -X POST "$BASE/api/clients" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "gamma", "display": "Gamma 设备"}' >/dev/null
gamma_token=$(curl -sf -X POST "$BASE/api/clients" -H "$AUTH" -H "Content-Type: application/json" \
  -d '{"name": "gamma2", "display": ""}' |
  python3 -c 'import json,sys; print(json.load(sys.stdin).get("token",""))' 2>/dev/null || true)
[ -n "$gamma_token" ] || { echo "❌ 创建 client 未返回 token"; fail=1; }

# 可见范围：普通用户看不到任何 client；admin 看全部
alice_clients=$(curl -sf -H "$AAUTH" "$BASE/api/clients")
alice_sees=$(echo "$alice_clients" | python3 -c 'import json,sys; print(",".join(sorted(c["name"] for c in json.load(sys.stdin))))')
[ "$alice_sees" = "" ] || { echo "❌ alice 不应看到任何 client，实际: $alice_sees"; fail=1; }
admin_clients_json=$(curl -sf -H "$AUTH" "$BASE/api/clients")
for n in alpha beta gamma gamma2; do
  echo "$admin_clients_json" | grep -q "\"$n\"" || { echo "❌ admin 的 client 列表缺少 $n"; fail=1; }
done

# alice 发消息：sender 应是 alice（而不是写死的 admin）
curl -sf -X POST "$BASE/api/user/conversations/demo/messages" -H "$AAUTH" \
  -H "Content-Type: application/json" -d '{"body": "用户体系测试消息"}' >/dev/null
sender_ok=$(curl -sf -H "$AUTH" "$BASE/api/user/conversations/demo/messages?after=0" | python3 -c 'import json,sys; print(sum(1 for m in json.load(sys.stdin) if m.get("sender") and m["sender"]["kind"]=="user" and m["sender"]["display"]=="alice" and "用户体系测试消息" in m["body"]))')
[ "$sender_ok" -ge 1 ] || { echo "❌ 消息发送者不是 alice"; fail=1; }

# alice 不能删别人的 client（alpha 归属 admin）
alpha_id=$(echo "$admin_clients_json" | python3 -c 'import json,sys; print([c["id"] for c in json.load(sys.stdin) if c["name"]=="alpha"][0])')
code=$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "$BASE/api/clients/$alpha_id" -H "$AAUTH")
[ "$code" = "403" ] || { echo "❌ 删除他人 client 应返回 403，实际 $code"; fail=1; }

# client 身份：server 从 device token 推导注册名；注册请求不携带 client_name
me=$(curl -sf -X POST "$BASE/api/clients/register" -H "Authorization: Bearer $gamma_token" \
  -H "Content-Type: application/json" -d '{"agents": []}')
reg_name=$(echo "$me" | python3 -c 'import json,sys; print(json.load(sys.stdin)["client_name"])')
[ "$reg_name" = "gamma2" ] || { echo "❌ 注册应回带注册名 gamma2，实际: $reg_name"; fail=1; }
me=$(curl -sf "$BASE/api/clients/me" -H "Authorization: Bearer $gamma_token")
me_name=$(echo "$me" | python3 -c 'import json,sys; print(json.load(sys.stdin)["name"])')
[ "$me_name" = "gamma2" ] || { echo "❌ /api/clients/me 应返回 gamma2，实际: $me_name"; fail=1; }
# 即使乱传 client_name 也被忽略（本地名称仅信息展示，不参与校验）
resp=$(curl -sf -X POST "$BASE/api/clients/register" \
  -H "Authorization: Bearer $gamma_token" -H "Content-Type: application/json" \
  -d '{"client_name": "wrong-name", "agents": []}')
echo "$resp" | python3 -c 'import json,sys; sys.exit(0 if json.load(sys.stdin)["client_name"]=="gamma2" else 1)' \
  || { echo "❌ 错误的 client_name 应被忽略，仍回带 gamma2"; fail=1; }
echo "client 身份校验通过"

# admin 删掉 gamma2 → device token 立即失效
gamma2_id=$(echo "$admin_clients_json" | python3 -c 'import json,sys; print([c["id"] for c in json.load(sys.stdin) if c["name"]=="gamma2"][0])')
curl -sf -X DELETE "$BASE/api/clients/$gamma2_id" -H "$AUTH" >/dev/null
code=$(curl -s -o /dev/null -w '%{http_code}' -X POST "$BASE/api/clients/register" \
  -H "Authorization: Bearer $gamma_token" -H "Content-Type: application/json" \
  -d '{"agents": []}')
[ "$code" = "401" ] || { echo "❌ 删除 client 后 device token 应失效（401），实际 $code"; fail=1; }
echo "用户体系校验通过"

echo
echo "== 日志 =="
docker compose logs --tail=5 client-alpha client-beta | grep -v "^$" || true

if [ "$fail" -eq 0 ]; then
  echo "✅ e2e 通过，清理测试环境"
  docker compose down -v >/dev/null 2>&1 || true
else
  echo "❌ e2e 失败（容器仍在运行，可 docker compose logs 排查）"
  exit 1
fi