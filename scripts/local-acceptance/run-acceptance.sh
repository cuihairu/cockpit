#!/usr/bin/env bash
# Cockpit Compose Stack (P1/M1) local end-to-end acceptance.
#
# No real Docker needed on this machine: uses a real server binary + real agent binary +
# fake Docker Engine (fake-docker-daemon) + fake compose CLI (fake-docker)
# to drive the full Web API -> JWT -> audit -> WebSocket RPC -> stack provider -> compose chain.
# Acceptance items on a real Docker host are in the M1 checklist of docs/guide/stack-deploy-design.md.
#
# Coverage assertions:
#   A1  agent registers with the docker-api capability
#   A2  create stack (compose validation passes, created=true, audit stack.create)
#   A3  compose/.env read-back matches
#   A4  invalid compose fails validation -> non-2xx and nothing persisted
#   A5  list includes the new stack
#   A6  up returns a taskId (async task)
#   A7  concurrent up with the same name -> 409
#   A8  task polls to success
#   A9  status reflects the fake engine: correct running/total
#   A10 compose logs returns log text
#   A11 down -> task success -> running drops to zero
#   A12 remove -> directory deleted, removed from list
#   A13 agent disconnects -> list shows cached gray state online=false
#   A14 audit contains stack up/down/remove/restart/pull events; .env content must not leak into audit
#   A15 restart / pull actions (M1.5) -> task success
#   A16 deploy history: server record + background backfill of terminal state (covers up/restart/pull)
#   A17 directory self-check info (stack.info -> agentInfo.dirWritable)
#   A18 Git-to-deploy (1) (P2): attach a bare remote -> pull lands -> fast-forward ->
#       drift 409 -> drift list -> ext:: rejected -> audit stack_git_pull
#   A19 Git-to-deploy (2) (P2): webhook token auth -> triggers pull+deploy ->
#       deploy history -> task log follow stream eof -> audit stack_webhook_deploy
#   A20 inventory linkage (P2 (3)): published ports of a stack are folded into a CMDB service ledger row
#       (labels.source=stack); udp/unpublished ports are not recorded; service view carries the port list
set -u

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HERE="$(cd "$(dirname "$0")" && pwd)"
WORK="$(mktemp -d /tmp/cockpit-accept.XXXXXX)"
PORT="${ACCEPTANCE_PORT:-18099}"
BASE="http://127.0.0.1:$PORT"
API="$BASE/api"
ADMIN_PASS='Accept-Test-2026'
AGENT_ID='accept-agent'
ENV_SECRET='accept-secret-9f3a'

PASS=0
FAIL=0
SERVER_PID=''
AGENT_PID=''
DAEMON_PID=''

cleanup() {
  for pid in "$AGENT_PID" "$SERVER_PID" "$DAEMON_PID"; do
    [ -n "$pid" ] && kill "$pid" 2>/dev/null
  done
  wait 2>/dev/null
  rm -rf "$WORK"
}
trap cleanup EXIT

step()  { printf '\n\033[1m== %s ==\033[0m\n' "$*"; }
pass()  { printf 'PASS: %s\n' "$*"; PASS=$((PASS+1)); }
fail()  { printf 'FAIL: %s\n' "$*"; FAIL=$((FAIL+1)); }

# check_eq <name> <actual> <expected>
check_eq() {
  if [ "$2" = "$3" ]; then pass "$1 ($2)"; else fail "$1 — got [$2] want [$3]"; fi
}
# check_ne <name> <actual> <unexpected>
check_ne() {
  if [ "$2" != "$3" ]; then pass "$1 ($2)"; else fail "$1 — unexpectedly [$2]"; fi
}
retry() { # retry <count> <command...>: returns as soon as the command succeeds (exit 0)
  local n="$1"; shift
  for _ in $(seq "$n"); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}

step "0. 构建 server / agent"
( cd "$ROOT" && go build -o "$WORK/cockpit" ./cmd/cockpit ) || { fail "build server"; exit 1; }
( cd "$ROOT" && go build -o "$WORK/cockpit-agent" ./cmd/cockpit-agent ) || { fail "build agent"; exit 1; }
pass "build ok"

step "1. 启动 fake Docker Engine + fake compose CLI"
mkdir -p "$WORK/bin" "$WORK/state" "$WORK/stacks"
cp "$HERE/fake-docker" "$WORK/bin/docker"
chmod +x "$WORK/bin/docker"
# Build to a binary first and start that: go run's DAEMON_PID is a wrapper process and kill does not reap
# the real child (9 leaked daemons piled up on this machine once)
( go build -o "$WORK/fake-docker-daemon" "$HERE/fake-docker-daemon.go" ) || { fail "build fake daemon"; exit 1; }
FAKE_DOCKER_SOCK="$WORK/docker.sock" FAKE_COMPOSE_STATE_DIR="$WORK/state" \
  "$WORK/fake-docker-daemon" >"$WORK/daemon.log" 2>&1 &
DAEMON_PID=$!
retry 10 bash -c "[ -S '$WORK/docker.sock' ]" || { fail "fake daemon socket"; exit 1; }
pass "fake engine on $WORK/docker.sock"

step "2. 启动 server"
cat > "$WORK/config.yaml" <<EOF
server:
  host: 127.0.0.1
  port: $PORT
database:
  path: $WORK/cockpit.db
jwt:
  secret: acceptance-test-jwt-secret-0123456789
  expiration: 1h
stacks:
  webhook_token: accept-stack-webhook-token
EOF
ADMIN_USERNAME=admin ADMIN_PASSWORD="$ADMIN_PASS" \
  "$WORK/cockpit" server -config "$WORK/config.yaml" >"$WORK/server.log" 2>&1 &
SERVER_PID=$!
retry 30 curl -s -o /dev/null "$API/auth/login" || { fail "server did not start"; tail -20 "$WORK/server.log"; exit 1; }
pass "server on :$PORT"

TOKEN="$(curl -s -X POST "$API/auth/login" -H 'Content-Type: application/json' \
  -d "{\"username\":\"admin\",\"password\":\"$ADMIN_PASS\"}" | jq -r '.token // empty')"
check_eq "登录获取 token" "$([ -n "$TOKEN" ] && echo yes || echo no)" "yes"
AUTH=(-H "Authorization: Bearer $TOKEN")

step "3. 启动 agent（fake engine + fake compose CLI 在 PATH）"
DOCKER_HOST="unix://$WORK/docker.sock" \
COCKPIT_STACKS_DIR="$WORK/stacks" \
FAKE_COMPOSE_STATE_DIR="$WORK/state" \
PATH="$WORK/bin:$PATH" \
  "$WORK/cockpit-agent" start -server "ws://127.0.0.1:$PORT/ws" -id "$AGENT_ID" >"$WORK/agent.log" 2>&1 &
AGENT_PID=$!

ag_online() {
  curl -s -H "Authorization: Bearer $TOKEN" "$API/agents" | jq -e \
    --arg id "$AGENT_ID" '(.agents? // .)[] | select(.id == $id and .status == "online")' >/dev/null
}
retry 30 ag_online || { fail "agent 上线"; tail -20 "$WORK/agent.log"; exit 1; }
pass "agent $AGENT_ID 在线"

cap_ok() {
  # capabilities 已是对象数组（storageAgentToResponse 保留 metadata），按 .type 取
  curl -s -H "Authorization: Bearer $TOKEN" "$API/agents" | jq -e \
    --arg id "$AGENT_ID" '(.agents? // .)[] | select(.id == $id)
      | (.capabilities | map(.type) | index("docker-api"))' >/dev/null
}
check_eq "A1 agent 带 docker-api capability" "$(cap_ok && echo yes || echo no)" "yes"

COMPOSE_OK='services:
  nginx:
    image: nginx:alpine
    ports:
      - "8080:80"
  redis:
    image: redis:7-alpine
    ports:
      - "5353:53/udp"
'
COMPOSE_BAD='services:
  web:
    image: nginx:alpine
    invalid-something: true
'

step "A2. 创建 stack demo（compose + .env）"
resp="$(curl -s -w '\n%{http_code}' -X PUT "$API/stacks/agents/$AGENT_ID/demo/compose" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg c "$COMPOSE_OK" --arg e "SECRET_VALUE=$ENV_SECRET" '{compose:$c,env:$e}')")"
code="$(echo "$resp" | tail -1)"; body="$(echo "$resp" | head -n -1)"
check_eq "A2 保存返回 200" "$code" "200"
check_eq "A2 created=true（审计 stack.create）" "$(echo "$body" | jq -r '.created // empty')" "true"

step "A3. 回读 compose / .env"
# 内容含换行，用 md5 对比（jq -j 与 printf '%s' 都不追加尾换行）
want_md5="$(printf '%s' "$COMPOSE_OK" | md5sum | cut -d' ' -f1)"
readback="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/demo/compose")"
check_eq "A3 compose 内容一致" "$(echo "$readback" | jq -j '.compose' | md5sum | cut -d' ' -f1)" "$want_md5"
check_eq "A3 env 内容一致" "$(echo "$readback" | jq -r '.env')" "SECRET_VALUE=$ENV_SECRET"

step "A4. 非法 compose 校验失败不落盘"
code="$(curl -s -o /dev/null -w '%{http_code}' -X PUT "$API/stacks/agents/$AGENT_ID/demo/compose" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg c "$COMPOSE_BAD" '{compose:$c}')")"
check_ne "A4 非法 compose 被拒绝" "$code" "200"
after="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/demo/compose")"
check_eq "A4 原文件未被覆盖" "$(echo "$after" | jq -j '.compose' | md5sum | cut -d' ' -f1)" "$want_md5"

step "A5. 列表包含 demo"
listed() {
  # -L：/api/stacks 无尾斜杠会被 ServeMux 301（浏览器 XHR 自动跟随）
  curl -sL "${AUTH[@]}" "$API/stacks" | jq -e --arg id "$AGENT_ID" \
    '(.stacks? // .)[] | select(.agentId == $id and .name == "demo")' >/dev/null
}
retry 10 listed
check_eq "A5 列表含 demo" "$(listed && echo yes || echo no)" "yes"

step "A6. up → taskId（异步任务）"
resp="$(curl -s -w '\n%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/demo/up" "${AUTH[@]}")"
code="$(echo "$resp" | tail -1)"; body="$(echo "$resp" | head -n -1)"
check_eq "A6 up 返回 200" "$code" "200"
TASK_ID="$(echo "$body" | jq -r '.taskId // empty')"
check_ne "A6 返回 taskId" "$TASK_ID" ""

step "A7. 同名并发 up → 409"
code="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/demo/up" "${AUTH[@]}")"
check_eq "A7 并发 up 得 409" "$code" "409"

step "A8. 任务轮询到 success"
task_ok() {
  curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/tasks/$TASK_ID" | jq -e '.status == "success"' >/dev/null
}
retry 30 task_ok
check_eq "A8 任务 success" "$(task_ok && echo yes || echo no)" "yes"

step "A9. status 联动 fake engine（2 服务 running）"
st="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/demo")"
check_eq "A9 running=2" "$(echo "$st" | jq -r '.running // empty')" "2"
check_eq "A9 total=2" "$(echo "$st" | jq -r '.total // empty')" "2"

step "A10. compose logs"
logs="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/demo/logs")"
check_eq "A10 日志含标记行" "$(echo "$logs" | grep -c 'accept-logs-ok' || true)" "1"

step "A11. down → running 归零"
resp="$(curl -s -X POST "$API/stacks/agents/$AGENT_ID/demo/down" "${AUTH[@]}")"
DOWN_TASK="$(echo "$resp" | jq -r '.taskId // empty')"
check_ne "A11 down 返回 taskId" "$DOWN_TASK" ""
retry 30 bash -c "curl -s '${AUTH[@]}' '$API/stacks/agents/$AGENT_ID/tasks/$DOWN_TASK' | jq -e '.status == \"success\"' >/dev/null"
check_eq "A11 down 任务 success" "$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/tasks/$DOWN_TASK" | jq -r '.status')" "success"

step "A12. remove → 目录删除"
# 先建第二个 stack 供 A13 灰态使用
curl -s -o /dev/null -X PUT "$API/stacks/agents/$AGENT_ID/cache-demo/compose" \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg c "$COMPOSE_OK" '{compose:$c}')"
resp="$(curl -s -X DELETE "$API/stacks/agents/$AGENT_ID/demo" "${AUTH[@]}")"
RM_TASK="$(echo "$resp" | jq -r '.taskId // empty')"
check_ne "A12 remove 返回 taskId" "$RM_TASK" ""
retry 30 bash -c "curl -s '${AUTH[@]}' '$API/stacks/agents/$AGENT_ID/tasks/$RM_TASK' | jq -e '.status == \"success\"' >/dev/null"
check_eq "A12 remove 任务 success" "$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/tasks/$RM_TASK" | jq -r '.status')" "success"
check_eq "A12 磁盘目录已删" "$([ -d "$WORK/stacks/demo" ] && echo exists || echo gone)" "gone"
gone() {
  curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID" | jq -e '(.stacks? // .)[] | select(.name == "demo")' >/dev/null 2>&1 && echo no || echo yes
}
retry 10 bash -c "true"
check_eq "A12 列表已移除 demo" "$(gone)" "yes"

step "A15. cache-demo 重建 + restart / pull（M1.5 新动作）"
resp="$(curl -s -X POST "$API/stacks/agents/$AGENT_ID/cache-demo/up" "${AUTH[@]}")"
UP2_TASK="$(echo "$resp" | jq -r '.taskId // empty')"
retry 30 bash -c "curl -s '${AUTH[@]}' '$API/stacks/agents/$AGENT_ID/tasks/$UP2_TASK' | jq -e '.status == \"success\"' >/dev/null"
check_eq "A15.1 cache-demo up success" "$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/tasks/$UP2_TASK" | jq -r '.status')" "success"
resp="$(curl -s -w '\n%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/cache-demo/restart" "${AUTH[@]}")"
code="$(echo "$resp" | tail -1)"; body="$(echo "$resp" | head -n -1)"
check_eq "A15.2 restart 返回 200" "$code" "200"
RESTART_TASK="$(echo "$body" | jq -r '.taskId // empty')"
retry 30 bash -c "curl -s '${AUTH[@]}' '$API/stacks/agents/$AGENT_ID/tasks/$RESTART_TASK' | jq -e '.status == \"success\"' >/dev/null"
check_eq "A15.3 restart 任务 success" "$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/tasks/$RESTART_TASK" | jq -r '.status')" "success"
resp="$(curl -s -X POST "$API/stacks/agents/$AGENT_ID/cache-demo/pull" "${AUTH[@]}")"
PULL_TASK="$(echo "$resp" | jq -r '.taskId // empty')"
retry 30 bash -c "curl -s '${AUTH[@]}' '$API/stacks/agents/$AGENT_ID/tasks/$PULL_TASK' | jq -e '.status == \"success\"' >/dev/null"
check_eq "A15.4 pull 任务 success" "$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/tasks/$PULL_TASK" | jq -r '.status')" "success"

step "A16. 部署历史（server 侧记录 + 后台回填终态）"
hist_ok() {
  curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/cache-demo/history" | jq -e \
    '[.deployments[] | select(.action == "up" and .status == "success" and .finishedAt > 0)] | length > 0' >/dev/null
}
retry 30 hist_ok
check_eq "A16.1 up 历史带终态" "$(hist_ok && echo yes || echo no)" "yes"
actions="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/cache-demo/history" | jq -r '[.deployments[].action] | unique | sort | join(",")')"
check_eq "A16.2 历史含 up/restart/pull" "$actions" "pull,restart,up"

step "A17. 目录自检信息（stack.info）"
agg="$(curl -sL "${AUTH[@]}" "$API/stacks")"
check_eq "A17.1 聚合响应含 agentInfo" "$(echo "$agg" | jq -r --arg id "$AGENT_ID" '.agentInfo[$id].dirWritable // empty')" "true"
check_eq "A17.2 自检带 stacks 目录路径" "$(echo "$agg" | jq -r --arg id "$AGENT_ID" '.agentInfo[$id].dir // empty' | grep -c 'stacks' || true)" "1"

step "A20. inventory 联动（P2 ③）：stack 端口 → CMDB 服务台账行"
# cache-demo 已在 A15 up（compose 带 8080:80 tcp + 5353:53 udp）；
# 触发一次列表同步（handleAgentStacks → cacheStack → syncStackServices）
curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID" >/dev/null
ROW_ID="stackport-$AGENT_ID-cache-demo-8080-tcp"
svc_row() {
  curl -s "${AUTH[@]}" "$API/resources/services" | jq -e --arg id "$ROW_ID" \
    '.data[]? | select(.id == $id and .labels.source == "stack" and .labels.stack == "cache-demo" and .type == "tcp")' >/dev/null
}
retry 10 svc_row
check_eq "A20.1 发布端口收编为台账行" "$(svc_row && echo yes || echo no)" "yes"
row="$(curl -s "${AUTH[@]}" "$API/resources/services" | jq -r --arg id "$ROW_ID" '.data[]? | select(.id == $id)')"
check_eq "A20.2 台账行 name 定型" "$(echo "$row" | jq -r '.name // empty')" "cache-demo-8080"
check_eq "A20.2 URL 指向 agent 主机端口" "$(echo "$row" | jq -r '.url // empty | test("^tcp://.+:8080$")')" "true"
check_eq "A20.3 udp 端口不入台账（probe 仅 TCP/HTTP）" \
  "$(curl -s "${AUTH[@]}" "$API/resources/services" | jq --arg id "stackport-$AGENT_ID-cache-demo-5353-udp" '[.data[]? | select(.id == $id)] | length')" "0"
st="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/cache-demo")"
check_eq "A20.4 服务视图带端口列表" \
  "$(echo "$st" | jq -r '[.services[]? | select(.name == "nginx") | .ports[]? | select(.hostPort == 8080 and .proto == "tcp")] | length')" "1"
check_eq "A20.4 udp 端口原样展示" \
  "$(echo "$st" | jq -r '[.services[]? | select(.name == "redis") | .ports[]? | select(.hostPort == 5353 and .proto == "udp")] | length')" "1"

step "A18. Git-to-deploy ①（远端仓库接入 + 拉取 + drift + 冲突）"
# 本地 bare 仓当远端（不依赖外网凭据）；seed 工作仓推一版初始内容
GIT_REMOTE="$WORK/stacks-remote.git"
git init --bare "$GIT_REMOTE" >/dev/null 2>&1
git -C "$GIT_REMOTE" symbolic-ref HEAD refs/heads/main >/dev/null 2>&1
SEED="$WORK/stacks-seed"
git init "$SEED" >/dev/null 2>&1
git -C "$SEED" symbolic-ref HEAD refs/heads/main >/dev/null 2>&1
mkdir -p "$SEED/git-stack-demo"
printf 'services:\n  web:\n    image: nginx:1.25\n' > "$SEED/git-stack-demo/compose.yml"
seed_git() { git -C "$SEED" -c user.name=accept -c user.email=accept@local "$@"; }
seed_git add .
seed_git commit -m seed >/dev/null 2>&1
seed_git remote add origin "$GIT_REMOTE"
seed_git push -u origin main >/dev/null 2>&1

st="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/git")"
check_eq "A18.1 未接入 reason=not-a-repo" "$(echo "$st" | jq -r '.reason // empty')" "not-a-repo"

body="$(curl -s -X POST "$API/stacks/agents/$AGENT_ID/git/pull" "${AUTH[@]}" -H 'Content-Type: application/json' \
  -d "$(jq -n --arg r "$GIT_REMOTE" '{remote:$r,branch:"main"}')")"
check_eq "A18.2 attach enabled=true" "$(echo "$body" | jq -r '.enabled // empty')" "true"
check_eq "A18.2 远端文件落地" "$([ -f "$WORK/stacks/git-stack-demo/compose.yml" ] && echo yes || echo no)" "yes"
check_eq "A18.2 head=remoteHead" "$(echo "$body" | jq -r '.head // empty')" "$(echo "$body" | jq -r '.remoteHead // empty')"

# 远端新提交 → pull 快进，磁盘内容更新
printf 'services:\n  web:\n    image: nginx:1.27\n' > "$SEED/git-stack-demo/compose.yml"
seed_git add . && seed_git commit -m v2 >/dev/null 2>&1 && seed_git push origin main >/dev/null 2>&1
resp="$(curl -s -w '\n%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/git/pull" "${AUTH[@]}" -H 'Content-Type: application/json' -d '{}')"
code="$(echo "$resp" | tail -1)"
check_eq "A18.3 二次 pull 200" "$code" "200"
check_eq "A18.3 快进到新内容" "$(grep -c 'nginx:1.27' "$WORK/stacks/git-stack-demo/compose.yml" || true)" "1"

step "A19. webhook 触发部署 + 任务日志流（P2 ②）"
WH_TOKEN=accept-stack-webhook-token
# 远端新提交：改已接入 stack + 新增一个 stack
printf 'services:\n  web:\n    image: nginx:webhook\n' > "$SEED/git-stack-demo/compose.yml"
mkdir -p "$SEED/webhook-stack"
printf 'services:\n  w:\n    image: nginx:wh\n' > "$SEED/webhook-stack/compose.yml"
seed_git add . && seed_git commit -m webhook >/dev/null 2>&1 && seed_git push origin main >/dev/null 2>&1

code="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/stacks/webhook" \
  -H 'Content-Type: application/json' -d '{}')"
check_eq "A19.1 无 token → 401" "$code" "401"

resp="$(curl -s -w '\n%{http_code}' -X POST "$API/stacks/webhook" \
  -H "X-Cockpit-Token: $WH_TOKEN" -H 'Content-Type: application/json' \
  -d '{"agentId":"'"$AGENT_ID"'","branch":"main","remote":"ext::sh -c touch /tmp/pwned"}')"
code="$(echo "$resp" | tail -1)"
body="$(echo "$resp" | head -1)"
check_eq "A19.2 webhook 受理 200" "$code" "200"
check_eq "A19.2 triggered 含 agent" "$(echo "$body" | jq -r '.triggered | index("'"$AGENT_ID"'") != null')" "true"

# 部署异步执行：新增 stack 落盘 + 已接入 stack 快进
retry 20 bash -c "[ -f '$WORK/stacks/webhook-stack/compose.yml' ]" || fail "webhook 部署未落地"
check_eq "A19.3 webhook 部署新增 stack" "$(grep -c 'nginx:wh' "$WORK/stacks/webhook-stack/compose.yml" 2>/dev/null || echo 0)" "1"
check_eq "A19.3 已接入 stack 快进" "$(grep -c 'nginx:webhook' "$WORK/stacks/git-stack-demo/compose.yml" || true)" "1"

# 部署历史异步落库 + 任务终态：webhook 受理后 startStackDeployment 写 running 行、
# trackStackTask 轮询到终态才翻转 status，因此轮询到 action=up 且 status!=running 的行
h=""
for _ in $(seq 1 20); do
  h="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/webhook-stack/history?limit=5")"
  [ -n "$(echo "$h" | jq -r '.deployments[]? | select(.action=="up" and .status!="running") | .action' | head -1)" ] && break
  sleep 1
done
check_eq "A19.4 部署历史 action=up" "$(echo "$h" | jq -r '.deployments[]? | select(.action=="up") | .action' | head -1)" "up"

# 任务日志流：取一个已终态任务，follow 流必须有 eof 帧
TASK="$(echo "$h" | jq -r '.deployments[]? | select(.status!="running") | .taskId // empty' | head -1)"
eof="$(curl -s -X POST "$API/stacks/agents/$AGENT_ID/tasks/$TASK/follow" "${AUTH[@]}" \
  -H 'Content-Type: application/json' -d '{}' | grep -o '"eof":true' | head -1)"
check_eq "A19.5 follow 流有 eof 帧" "$([ -n "$eof" ] && echo yes || echo no)" "yes"

code="$(curl -s -o /dev/null -w '%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/tasks/nope/follow" \
  "${AUTH[@]}" -H 'Content-Type: application/json' -d '{}')"
check_eq "A19.6 follow 未知任务 404" "$code" "404"

audit="$(curl -s "${AUTH[@]}" "$API/admin/audit/logs?page=1&page_size=100&resource=stack")"
check_eq "A19.7 审计含 stack_webhook_deploy" "$(echo "$audit" | grep -c 'stack_webhook_deploy' || true)" "1"

# 本地改 tracked 文件 + 远端再新提交 → pull 被拒 409（drift 保护）
printf 'services:\n  web:\n    image: nginx:local-edit\n' > "$WORK/stacks/git-stack-demo/compose.yml"
printf 'services:\n  web:\n    image: nginx:1.28\n' > "$SEED/git-stack-demo/compose.yml"
seed_git add . && seed_git commit -m v3 >/dev/null 2>&1 && seed_git push origin main >/dev/null 2>&1
resp="$(curl -s -w '\n%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/git/pull" "${AUTH[@]}" -H 'Content-Type: application/json' -d '{}')"
code="$(echo "$resp" | tail -1)"
check_eq "A18.4 本地改动 pull → 409" "$code" "409"

st="$(curl -s "${AUTH[@]}" "$API/stacks/agents/$AGENT_ID/git")"
check_eq "A18.5 drift 列出改动文件" "$(echo "$st" | jq -r '[.changes[]?.path] | index("git-stack-demo/compose.yml") != null')" "true"
# UI 建的 stack（attach 前已存在）作为 untracked 出现在 drift 是预期语义
check_eq "A18.5 UI 建的 stack 记为 untracked" "$(echo "$st" | jq -r '[.changes[]? | select(.path == "cache-demo/compose.yml") | .code] | join("")')" "??"

# ext:: 传输助手语法（RCE 面）必须被拒
resp="$(curl -s -w '\n%{http_code}' -X POST "$API/stacks/agents/$AGENT_ID/git/pull" "${AUTH[@]}" -H 'Content-Type: application/json' \
  -d '{"remote":"ext::sh -c touch /tmp/pwned"}')"
code="$(echo "$resp" | tail -1)"
check_ne "A18.6 ext:: 远端被拒" "$code" "200"

audit="$(curl -s "${AUTH[@]}" "$API/admin/audit/logs?page=1&page_size=100&resource=stack")"
check_eq "A18.7 审计含 stack_git_pull" "$(echo "$audit" | grep -c 'stack_git_pull' || true)" "1"

step "A13. agent 断连 → 缓存灰态"
kill "$AGENT_PID" 2>/dev/null; wait "$AGENT_PID" 2>/dev/null; AGENT_PID=''
gray() {
  curl -sL "${AUTH[@]}" "$API/stacks" | jq -e --arg id "$AGENT_ID" \
    '(.stacks? // .)[] | select(.agentId == $id and .name == "cache-demo" and .online == false)' >/dev/null
}
retry 30 gray
check_eq "A13 cache-demo 灰态 online=false" "$(gray && echo yes || echo no)" "yes"

step "A14. 审计事件 + .env 不泄漏"
audit="$(curl -s "${AUTH[@]}" "$API/admin/audit/logs?page=1&page_size=100&resource=stack")"
for ev in stack_create stack_up stack_down stack_remove stack_restart stack_pull; do
  check_eq "A14 审计含 $ev" "$(echo "$audit" | grep -c "$ev" || true)" "1"
done
check_eq "A14 .env 值不进审计" "$(echo "$audit" | grep -c "$ENV_SECRET" || true)" "0"

step "汇总"
printf 'PASS: %d  FAIL: %d\n' "$PASS" "$FAIL"
[ "$FAIL" -eq 0 ]
