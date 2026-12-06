#!/usr/bin/env bash
set -euo pipefail
ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT_DIR"
MODE="${1:-}"
CONTROL_URL="${CONTROL_URL:-http://127.0.0.1:8080}"
ADMIN_TOKEN="${ADMIN_TOKEN:-}"
NODE_ID="${NODE_ID:-}"
POLL_INTERVAL="${POLL_INTERVAL:-0.25}"
WAIT_SECONDS="${WAIT_SECONDS:-45}"
REPORT_FILE="${REPORT_FILE:-$ROOT_DIR/experiments/results/p3-$(date -u +%Y%m%dT%H%M%SZ).log}"
mkdir -p "$(dirname "$REPORT_FILE")"
: > "$REPORT_FILE"
require_command() { command -v "$1" >/dev/null 2>&1 || { printf 'required command not found: %s\n' "$1" >&2; exit 2; }; }
record() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$REPORT_FILE"; }
require_common() {
  require_command curl; require_command jq
  [[ -n "$ADMIN_TOKEN" && -n "$NODE_ID" ]] || { echo "ADMIN_TOKEN and NODE_ID are required" >&2; exit 2; }
}
node_json() { curl -fsS --connect-timeout 1 --max-time 3 -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/nodes/$NODE_ID"; }
wait_for_state() {
  local target="$1" deadline=$((SECONDS + WAIT_SECONDS)) current=""
  while (( SECONDS < deadline )); do
    current="$(node_json 2>/dev/null | jq -r '.lifecycle_state // empty' 2>/dev/null || true)"
    [[ "$current" == "$target" ]] && { record "node=$NODE_ID lifecycle_state=$target"; return 0; }
    sleep "$POLL_INTERVAL"
  done
  record "TIMEOUT node=$NODE_ID expected_state=$target observed_state=${current:-unavailable}"
  return 1
}
wait_ready() {
  local deadline=$((SECONDS + WAIT_SECONDS))
  while (( SECONDS < deadline )); do
    curl -fsS --connect-timeout 1 --max-time 2 "$CONTROL_URL/readyz" >/dev/null && { record "control_plane=ready"; return 0; }
    sleep "$POLL_INTERVAL"
  done
  record "TIMEOUT control_plane_not_ready"; return 1
}
case "$MODE" in
agent-loss)
  require_common
  AGENT_PID="${AGENT_PID:-}"
  [[ -n "$AGENT_PID" ]] && kill -0 "$AGENT_PID" 2>/dev/null || { echo "AGENT_PID must identify a running Agent process" >&2; exit 2; }
  resumed=0
  resume_agent() { [[ "$resumed" == "0" ]] && kill -CONT "$AGENT_PID" 2>/dev/null || true; }
  trap resume_agent EXIT
  initial_state="$(node_json | jq -r '.lifecycle_state // empty')"
  [[ "$initial_state" == "Online" ]] || { echo "node must be Online before stopping its Agent; found: $initial_state" >&2; exit 1; }
  record "experiment=agent-loss node=$NODE_ID action=SIGSTOP"
  kill -STOP "$AGENT_PID"
  wait_for_state "Offline"
  record "experiment=agent-recovery node=$NODE_ID action=SIGCONT"
  kill -CONT "$AGENT_PID"; resumed=1
  wait_for_state "Online"
  record "result=PASS experiment=agent-loss-and-recovery"
  ;;
control-restart)
  require_common
  CONTROL_PID="${CONTROL_PID:-}"; CONTROL_BIN="${CONTROL_BIN:-}"
  [[ -n "$CONTROL_PID" && -n "$CONTROL_BIN" && -x "$CONTROL_BIN" ]] || { echo "CONTROL_PID and executable CONTROL_BIN are required" >&2; exit 2; }
  before="$(node_json)"
  record "experiment=control-restart action=SIGTERM pid=$CONTROL_PID"
  kill -TERM "$CONTROL_PID"
  deadline=$((SECONDS + 15))
  while (( SECONDS < deadline )); do
    ! curl -fsS --connect-timeout 1 --max-time 1 "$CONTROL_URL/readyz" >/dev/null 2>&1 && break
    sleep 0.2
  done
  if curl -fsS --connect-timeout 1 --max-time 1 "$CONTROL_URL/readyz" >/dev/null 2>&1; then echo "control service did not stop within 15 seconds" >&2; exit 1; fi
  "$CONTROL_BIN" >> "${CONTROL_LOG:-$ROOT_DIR/experiments/results/control-restart.log}" 2>&1 &
  new_pid=$!; record "control_restarted_pid=$new_pid"; wait_ready
  after="$(node_json)"
  before_registered="$(jq -r '.registered_at' <<<"$before")"; after_registered="$(jq -r '.registered_at' <<<"$after")"
  before_applied="$(jq -r '.applied_config_version' <<<"$before")"; after_applied="$(jq -r '.applied_config_version' <<<"$after")"
  if [[ "$before_registered" != "$after_registered" || "$before_applied" != "$after_applied" ]]; then
    record "result=FAIL persistence_mismatch registered_at=$before_registered/$after_registered applied_version=$before_applied/$after_applied"; exit 1
  fi
  record "result=PASS experiment=control-restart registered_at=$after_registered applied_config_version=$after_applied"
  ;;
config-apply-failure)
  require_command curl; require_command jq
  AGENT_BIN="${AGENT_BIN:-}"; FAILURE_AGENT_NODE_ID="${FAILURE_AGENT_NODE_ID:-}"; FAILURE_AGENT_TOKEN="${FAILURE_AGENT_TOKEN:-}"
  [[ -n "$ADMIN_TOKEN" && -n "$AGENT_BIN" && -x "$AGENT_BIN" && -n "$FAILURE_AGENT_NODE_ID" && -n "$FAILURE_AGENT_TOKEN" ]] || { echo "ADMIN_TOKEN, AGENT_BIN, FAILURE_AGENT_NODE_ID and FAILURE_AGENT_TOKEN are required" >&2; exit 2; }
  failure_config_path="${FAILURE_CONFIG_PATH:-$ROOT_DIR/data/p3-failure-$FAILURE_AGENT_NODE_ID-$BASHPID.json}"
  if [[ -e "$failure_config_path" ]]; then echo "FAILURE_CONFIG_PATH already exists; choose a dedicated unused path" >&2; exit 2; fi
  agent_log="${FAILURE_AGENT_LOG:-$ROOT_DIR/experiments/results/failure-agent.log}"
  env CONTROL_URL="$CONTROL_URL" NODE_ID="$FAILURE_AGENT_NODE_ID" NODE_REGION="${NODE_REGION:-test-region}" NODE_ISP="${NODE_ISP:-test-isp}" \
    AGENT_VERSION="${AGENT_VERSION:-p3-fault-test}" AGENT_TOKEN="$FAILURE_AGENT_TOKEN" AGENT_HEALTH_STATUS=healthy AGENT_FAULT_CONFIG_WRITE=1 AGENT_CONFIG_PATH="$failure_config_path" \
    "$AGENT_BIN" >> "$agent_log" 2>&1 &
  agent_pid=$!
  cleanup_agent() { kill -TERM "$agent_pid" 2>/dev/null || true; wait "$agent_pid" 2>/dev/null || true; }
  trap cleanup_agent EXIT
  deadline=$((SECONDS + WAIT_SECONDS)); state=""
  while (( SECONDS < deadline )); do
    state="$(curl -fsS --connect-timeout 1 --max-time 3 -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/nodes/$FAILURE_AGENT_NODE_ID" 2>/dev/null | jq -r '.lifecycle_state // empty' 2>/dev/null || true)"
    [[ "$state" == "Online" ]] && break
    sleep "$POLL_INTERVAL"
  done
  [[ "$state" == "Online" ]] || { record "TIMEOUT failure_injection_agent_not_online state=${state:-unavailable}"; exit 1; }
  draft="$(curl -fsS -X POST "$CONTROL_URL/api/v1/configs" -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
    -d '{"schema_version":"1","description":"P3 intentional local config replacement failure","content":{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://origin.example.com","purge_on_update":true}}')"
  version="$(jq -er '.version' <<<"$draft")"
  curl -fsS -X POST "$CONTROL_URL/api/v1/configs/$version/validate" -H "Authorization: Bearer $ADMIN_TOKEN" >/dev/null
  rollout="$(curl -fsS -X POST "$CONTROL_URL/api/v1/configs/$version/publish" -H "Authorization: Bearer $ADMIN_TOKEN" -H 'Content-Type: application/json' \
    -d "{\"target_node_ids\":[\"$FAILURE_AGENT_NODE_ID\"],\"batch_size\":1}")"
  rollout_id="$(jq -er '.rollout_id // .id' <<<"$rollout")"
  record "experiment=config-apply-failure node=$FAILURE_AGENT_NODE_ID version=$version rollout=$rollout_id fault=AGENT_FAULT_CONFIG_WRITE"
  deadline=$((SECONDS + WAIT_SECONDS)); rollout_status=""
  while (( SECONDS < deadline )); do
    rollout_status="$(curl -fsS --connect-timeout 1 --max-time 3 -H "Authorization: Bearer $ADMIN_TOKEN" "$CONTROL_URL/api/v1/rollouts/$rollout_id" 2>/dev/null | jq -r '.status // empty' 2>/dev/null || true)"
    [[ "$rollout_status" == "Failed" ]] && break
    sleep "$POLL_INTERVAL"
  done
  [[ "$rollout_status" == "Failed" ]] || { record "result=FAIL expected_rollout_status=Failed observed=${rollout_status:-unavailable}"; exit 1; }
  record "result=PASS experiment=config-apply-failure rollout_status=Failed"
  ;;
*)
  cat >&2 <<'USAGE'
Usage:
  scripts/fault-injection.sh agent-loss
    Requires ADMIN_TOKEN, NODE_ID and AGENT_PID (running Agent already registered).
  scripts/fault-injection.sh control-restart
    Requires ADMIN_TOKEN, NODE_ID, CONTROL_PID and executable CONTROL_BIN.
    Exports used to start the original service must also be present in this shell.
  scripts/fault-injection.sh config-apply-failure
    Requires ADMIN_TOKEN, AGENT_BIN, FAILURE_AGENT_NODE_ID and FAILURE_AGENT_TOKEN.
    The failure Agent token must already be configured in AGENT_TOKENS_JSON.
    This mode sets AGENT_FAULT_CONFIG_WRITE=1 to inject a failure at the local atomic-write boundary after the Agent starts normally.
USAGE
  exit 2
  ;;
esac
record "report_file=$REPORT_FILE"
