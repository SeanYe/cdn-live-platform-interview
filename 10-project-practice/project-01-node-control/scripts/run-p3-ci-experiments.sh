#!/usr/bin/env bash
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$PROJECT_DIR"

ARTIFACT_DIR="${P3_EXPERIMENT_ARTIFACT_DIR:-$PROJECT_DIR/experiments/results/p3-ci}"
mkdir -p "$ARTIFACT_DIR"
REPORT="$ARTIFACT_DIR/p3-multiprocess-report.md"
CONTROL_LOG="$ARTIFACT_DIR/control.log"
LOSS_AGENT_LOG="$ARTIFACT_DIR/agent-loss.log"
FAIL_AGENT_LOG="$ARTIFACT_DIR/agent-config-failure.log"
: > "$REPORT"
printf '| 实验步骤 | 结果 | 耗时 | 观测 |\n|---|---|---:|---|\n' >> "$REPORT"

ADMIN_TOKEN="p3-ci-admin-token-012345678901234567890123456789"
LOSS_NODE_ID="edge-p3-loss"
FAIL_NODE_ID="edge-p3-config-failure"
LOSS_TOKEN="p3-ci-loss-agent-token-012345678901234567890123456789"
FAIL_TOKEN="p3-ci-failure-agent-token-012345678901234567890123456789"
DATABASE_PATH="$ARTIFACT_DIR/control.db"

CONTROL_PID=""
LOSS_AGENT_PID=""
FAIL_AGENT_PID=""

cleanup() {
  set +e
  if [[ -n "$LOSS_AGENT_PID" ]] && kill -0 "$LOSS_AGENT_PID" 2>/dev/null; then
    kill -CONT "$LOSS_AGENT_PID" 2>/dev/null
    kill -TERM "$LOSS_AGENT_PID" 2>/dev/null
    wait "$LOSS_AGENT_PID" 2>/dev/null
  fi
  if [[ -n "$FAIL_AGENT_PID" ]] && kill -0 "$FAIL_AGENT_PID" 2>/dev/null; then
    kill -TERM "$FAIL_AGENT_PID" 2>/dev/null
    wait "$FAIL_AGENT_PID" 2>/dev/null
  fi
  if [[ -n "$CONTROL_PID" ]] && kill -0 "$CONTROL_PID" 2>/dev/null; then
    kill -TERM "$CONTROL_PID" 2>/dev/null
    wait "$CONTROL_PID" 2>/dev/null
  fi
}
trap cleanup EXIT

record() {
  local name="$1" result="$2" detail="$3" elapsed="$4"
  printf '| %s | %s | %ss | %s |\n' "$name" "$result" "$elapsed" "$detail" >> "$REPORT"
  printf '[%s] %s: %s (%ss)\n' "$(date -u +%FT%TZ)" "$name" "$result" "$elapsed"
}

wait_ready() {
  local timeout="$1" start=$SECONDS
  while (( SECONDS - start < timeout )); do
    if curl -fsS --connect-timeout 1 --max-time 2 "$CONTROL_URL/readyz" >/dev/null 2>&1; then
      return 0
    fi
    sleep 0.1
  done
  return 1
}

wait_node_state() {
  local node_id="$1" wanted="$2" timeout="$3" require_heartbeat="${4:-0}"
  local start=$SECONDS state="" sequence=0 payload=""
  while (( SECONDS - start < timeout )); do
    payload="$(curl -fsS --connect-timeout 1 --max-time 3 \
      -H "Authorization: Bearer $ADMIN_TOKEN" \
      "$CONTROL_URL/api/v1/nodes/$node_id" 2>/dev/null || true)"
    state="$(jq -r '.lifecycle_state // empty' <<<"$payload" 2>/dev/null || true)"
    sequence="$(jq -r '.last_heartbeat_sequence // 0' <<<"$payload" 2>/dev/null || echo 0)"
    if [[ "$state" == "$wanted" ]] && { [[ "$require_heartbeat" == "0" ]] || (( sequence > 0 )); }; then
      return 0
    fi
    sleep 0.1
  done
  echo "node $node_id did not reach $wanted (last state=$state seq=$sequence)" >&2
  return 1
}

curl_json() {
  local method="$1" url="$2" data="${3:-}"
  if [[ -n "$data" ]]; then
    curl -fsS --connect-timeout 2 --max-time 5 -X "$method" "$url" \
      -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' -d "$data"
  else
    curl -fsS --connect-timeout 2 --max-time 5 -X "$method" "$url" \
      -H "Authorization: Bearer $ADMIN_TOKEN"
  fi
}

START=$SECONDS
mkdir -p "$ARTIFACT_DIR/bin"
go build -o "$ARTIFACT_DIR/bin/control" ./cmd/control
go build -o "$ARTIFACT_DIR/bin/agent" ./cmd/agent
record "build-binaries" "PASS" "Control and Agent executables built from the current checkout" "$((SECONDS - START))"

PORT="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()')"
CONTROL_URL="http://127.0.0.1:$PORT"
export CONTROL_URL
export HTTP_ADDR="127.0.0.1:$PORT"
export DATABASE_PATH
export ADMIN_TOKEN
export AGENT_TOKENS_JSON="{\"$LOSS_NODE_ID\":\"$LOSS_TOKEN\",\"$FAIL_NODE_ID\":\"$FAIL_TOKEN\"}"
export HEARTBEAT_INTERVAL=1s
export NODE_SUSPECT_AFTER=2s
export NODE_OFFLINE_AFTER=4s
export NODE_RECOVERY_WINDOW=2s
export NODE_RECOVERY_HEARTBEAT_GAP=3s
export NODE_SCAN_INTERVAL=100ms
export NODE_SCAN_BATCH_SIZE=100

START=$SECONDS
"$ARTIFACT_DIR/bin/control" > "$CONTROL_LOG" 2>&1 &
CONTROL_PID=$!
wait_ready 12 || { echo "initial Control Service readiness timeout" >&2; exit 1; }
record "control-start" "PASS" "Real Control Service child process ready on loopback" "$((SECONDS - START))"

START=$SECONDS
NODE_ID="$LOSS_NODE_ID" NODE_REGION=ci-test-region NODE_ISP=ci-test-isp \
  AGENT_VERSION=p3-ci-e2e AGENT_TOKEN="$LOSS_TOKEN" AGENT_HEALTH_STATUS=healthy \
  HEARTBEAT_INTERVAL=1s AGENT_CONFIG_PATH="$ARTIFACT_DIR/loss-agent-config.json" \
  "$ARTIFACT_DIR/bin/agent" > "$LOSS_AGENT_LOG" 2>&1 &
LOSS_AGENT_PID=$!
wait_node_state "$LOSS_NODE_ID" Online 12 1 || { echo "loss Agent did not register and heartbeat" >&2; exit 1; }
registered_before="$(curl -fsS -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/nodes/$LOSS_NODE_ID")"
record "agent-register" "PASS" "Agent child process registered and sent accepted heartbeats" "$((SECONDS - START))"

START=$SECONDS
kill -STOP "$LOSS_AGENT_PID"
wait_node_state "$LOSS_NODE_ID" Suspect 8 0 || { echo "paused Agent did not transition to Suspect" >&2; exit 1; }
record "agent-suspect" "PASS" "heartbeat age crossed the 2s suspect threshold" "$((SECONDS - START))"

START=$SECONDS
wait_node_state "$LOSS_NODE_ID" Offline 8 0 || { echo "paused Agent did not transition to Offline" >&2; exit 1; }
record "agent-loss" "PASS" "real Agent remained SIGSTOPed; heartbeat age crossed the 4s offline threshold" "$((SECONDS - START))"

START=$SECONDS
kill -CONT "$LOSS_AGENT_PID"
wait_node_state "$LOSS_NODE_ID" Recovering 8 1 || { echo "resumed Agent did not enter Recovering" >&2; exit 1; }
record "agent-recovering" "PASS" "resumed Agent sent healthy heartbeat and entered Recovering" "$((SECONDS - START))"

START=$SECONDS
wait_node_state "$LOSS_NODE_ID" Online 8 1 || { echo "recovery window did not return node to Online" >&2; exit 1; }
record "agent-recovery" "PASS" "continuous healthy heartbeats completed the 2s recovery window" "$((SECONDS - START))"

START=$SECONDS
kill -TERM "$CONTROL_PID"
wait "$CONTROL_PID"
CONTROL_PID=""
"$ARTIFACT_DIR/bin/control" > "$ARTIFACT_DIR/control-restarted.log" 2>&1 &
CONTROL_PID=$!
wait_ready 12 || { echo "restarted Control Service readiness timeout" >&2; exit 1; }
registered_after="$(curl -fsS -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/nodes/$LOSS_NODE_ID")"
before_registered="$(jq -r '.registered_at' <<<"$registered_before")"
after_registered="$(jq -r '.registered_at' <<<"$registered_after")"
before_applied="$(jq -r '.applied_config_version' <<<"$registered_before")"
after_applied="$(jq -r '.applied_config_version' <<<"$registered_after")"
[[ "$before_registered" == "$after_registered" && "$before_applied" == "$after_applied" ]] || {
  echo "node persistence changed across Control restart" >&2
  exit 1
}
restart_sequence="$(jq -r '.last_heartbeat_sequence // 0' <<<"$registered_after")"
heartbeat_deadline=$((SECONDS + 8))
while (( SECONDS < heartbeat_deadline )); do
  latest_node="$(curl -fsS --connect-timeout 1 --max-time 3 -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/nodes/$LOSS_NODE_ID" 2>/dev/null || true)"
  latest_sequence="$(jq -r '.last_heartbeat_sequence // 0' <<<"$latest_node" 2>/dev/null || echo 0)"
  latest_state="$(jq -r '.lifecycle_state // empty' <<<"$latest_node" 2>/dev/null || true)"
  [[ "$latest_state" == "Online" && "$latest_sequence" -gt "$restart_sequence" ]] && break
  sleep 0.1
done
[[ "$latest_state" == "Online" && "$latest_sequence" -gt "$restart_sequence" ]] || {
  echo "existing Agent did not send a newer accepted heartbeat after Control restart" >&2
  exit 1
}
record "control-restart" "PASS" "Control process restarted on same SQLite DB; registered_at and applied version persisted; Agent session resumed" "$((SECONDS - START))"

START=$SECONDS
NODE_ID="$FAIL_NODE_ID" NODE_REGION=ci-test-region NODE_ISP=ci-test-isp \
  AGENT_VERSION=p3-ci-fault AGENT_TOKEN="$FAIL_TOKEN" AGENT_HEALTH_STATUS=healthy \
  AGENT_FAULT_CONFIG_WRITE=1 HEARTBEAT_INTERVAL=1s \
  AGENT_CONFIG_PATH="$ARTIFACT_DIR/failure-agent-config.json" \
  "$ARTIFACT_DIR/bin/agent" > "$FAIL_AGENT_LOG" 2>&1 &
FAIL_AGENT_PID=$!
wait_node_state "$FAIL_NODE_ID" Online 12 1 || { echo "failure-injection Agent did not register" >&2; exit 1; }

draft="$(curl_json POST "$CONTROL_URL/api/v1/configs" \
  '{"schema_version":"1","description":"P3 real-process CI fault experiment","content":{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://origin.example.com","purge_on_update":true}}')"
version="$(jq -er '.version' <<<"$draft")"
curl_json POST "$CONTROL_URL/api/v1/configs/$version/validate" >/dev/null
rollout="$(curl_json POST "$CONTROL_URL/api/v1/configs/$version/publish" \
  "{\"target_node_ids\":[\"$FAIL_NODE_ID\"],\"batch_size\":1}")"
rollout_id="$(jq -er '.rollout_id' <<<"$rollout")"

rollout_status=""
deadline=$((SECONDS + 12))
while (( SECONDS < deadline )); do
  rollout_json="$(curl -fsS --connect-timeout 1 --max-time 3 \
    -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/rollouts/$rollout_id" 2>/dev/null || true)"
  rollout_status="$(jq -r '.status // empty' <<<"$rollout_json" 2>/dev/null || true)"
  [[ "$rollout_status" == "Failed" ]] && break
  sleep 0.1
done
[[ "$rollout_status" == "Failed" ]] || { echo "rollout did not fail after Agent rejection (state=$rollout_status)" >&2; exit 1; }

failure_node="$(curl -fsS -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/nodes/$FAIL_NODE_ID")"
desired="$(jq -r '.desired_config_version' <<<"$failure_node")"
applied="$(jq -r '.applied_config_version' <<<"$failure_node")"
rejected="$(jq -r '.rejected_count' <<<"$rollout_json")"
[[ "$desired" == "0" && "$applied" == "0" && "$rejected" == "1" ]] || {
  echo "Rejected config advanced version or unexpected rollout rejection count" >&2
  exit 1
}
metrics="$(curl -fsS "$CONTROL_URL/metrics")"
grep -Fq 'node_config_apply_total{result="rejected"} 1' <<<"$metrics" || {
  echo "rejected application counter was not incremented" >&2
  exit 1
}
record "config-apply-failure" "PASS" "Opt-in write fault produced Rejected; rollout Failed; desired/applied stayed 0; rejected metric incremented" "$((SECONDS - START))"

{
  printf '# P3 Linux 多进程故障实验记录\n\n'
  printf '> 本报告由 Linux CI 中真实 Control/Agent 子进程自动执行生成。该实验验证单机 SQLite 场景，不代表多实例 HA 或生产容量。\n\n'
  printf '%s\n' "- UTC: $(date -u +%FT%TZ)" "- OS: $(uname -a)" "- Go: $(go version)" "- Commit: ${GITHUB_SHA:-local}" "- Heartbeat interval: 1s" "- Suspect / Offline: 2s / 4s" "- Recovery window: 2s" "- Scan interval: 100ms" ""
  cat "$REPORT"
  printf '\n## 产物\n\n- control.log\n- control-restarted.log\n- agent-loss.log\n- agent-config-failure.log\n- control.db (SQLite persistence experiment data)\n'
} > "$REPORT.tmp"
mv "$REPORT.tmp" "$REPORT"
echo "P3 multi-process experiments passed. Report: $REPORT"
