#!/usr/bin/env bash
set -euo pipefail

PROJECT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT_DIR="$PROJECT_DIR/scripts"
ARTIFACT_DIR="${ARTIFACT_DIR:-$PROJECT_DIR/artifacts}"
SRS_RTMP_PORT="${SRS_RTMP_PORT:-1935}"
SRS_HTTP_PORT="${SRS_HTTP_PORT:-8080}"
export SRS_RTMP_PORT SRS_HTTP_PORT
export RTMP_URL="${RTMP_URL:-rtmp://127.0.0.1:$SRS_RTMP_PORT/live/livestream}"
export HTTP_BASE_URL="${HTTP_BASE_URL:-http://127.0.0.1:$SRS_HTTP_PORT}"
export HLS_URL="${HLS_URL:-$HTTP_BASE_URL/live/livestream.m3u8}"
export HTTP_FLV_URL="${HTTP_FLV_URL:-$HTTP_BASE_URL/live/livestream.flv}"
export STREAM_READY_TIMEOUT_SECONDS="${STREAM_READY_TIMEOUT_SECONDS:-45}"

mkdir -p "$ARTIFACT_DIR"
for binary in docker curl ffmpeg ffprobe python3; do
  command -v "$binary" >/dev/null 2>&1 || {
    echo "Missing required command: $binary" >&2
    exit 1
  }
done
docker compose version >/dev/null

COMPOSE=(docker compose --project-directory "$PROJECT_DIR" -f "$PROJECT_DIR/docker-compose.yml")
PUBLISHER_PID=""
cleanup() {
  set +e
  if [[ -n "$PUBLISHER_PID" ]] && kill -0 "$PUBLISHER_PID" 2>/dev/null; then
    kill -TERM "$PUBLISHER_PID" 2>/dev/null
    wait "$PUBLISHER_PID" 2>/dev/null
  fi
  "${COMPOSE[@]}" logs --no-color srs > "$ARTIFACT_DIR/srs.log" 2>&1
  mkdir -p "$ARTIFACT_DIR/hls-snapshot"
  cp -a "$PROJECT_DIR/data/hls/." "$ARTIFACT_DIR/hls-snapshot/" 2>/dev/null || true
  "${COMPOSE[@]}" down --remove-orphans
}
trap cleanup EXIT

"${COMPOSE[@]}" config -q
"${COMPOSE[@]}" up -d srs

ready=0
for _ in $(seq 1 30); do
  if curl -sS --connect-timeout 1 --max-time 2 "$HTTP_BASE_URL/" >/dev/null 2>&1; then
    ready=1
    break
  fi
  sleep 1
done
if [[ "$ready" != "1" ]]; then
  "${COMPOSE[@]}" logs --no-color srs >&2
  echo "SRS HTTP server did not become ready." >&2
  exit 1
fi

"$SCRIPT_DIR/publish-test-stream.sh" > "$ARTIFACT_DIR/ffmpeg.log" 2>&1 &
PUBLISHER_PID=$!
if ! python3 "$SCRIPT_DIR/verify-stream.py" > "$ARTIFACT_DIR/verify.log" 2>&1; then
  cat "$ARTIFACT_DIR/verify.log" >&2
  cat "$ARTIFACT_DIR/ffmpeg.log" >&2
  exit 1
fi
if ! kill -0 "$PUBLISHER_PID" 2>/dev/null; then
  cat "$ARTIFACT_DIR/ffmpeg.log" >&2
  echo "FFmpeg publisher exited before verification completed." >&2
  exit 1
fi

cat "$ARTIFACT_DIR/verify.log"
echo "P0 streaming end-to-end smoke test passed."
echo "Logs and verification output: $ARTIFACT_DIR"
