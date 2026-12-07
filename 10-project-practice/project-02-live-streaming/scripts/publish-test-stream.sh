#!/usr/bin/env bash
set -euo pipefail

command -v ffmpeg >/dev/null 2>&1 || {
  echo "ffmpeg is required; install a build with lavfi and libx264 support." >&2
  exit 1
}
if ! ffmpeg -hide_banner -encoders 2>/dev/null | grep -q 'libx264'; then
  echo "The installed FFmpeg does not expose the libx264 encoder." >&2
  exit 1
fi

RTMP_URL="${RTMP_URL:-rtmp://127.0.0.1:${SRS_RTMP_PORT:-1935}/live/livestream}"
echo "Publishing synthetic H.264/AAC stream to ${RTMP_URL}"
exec ffmpeg \
  -hide_banner -loglevel info -stats_period 5 \
  -re -f lavfi -i "testsrc2=size=1280x720:rate=25" \
  -re -f lavfi -i "sine=frequency=1000:sample_rate=48000" \
  -map 0:v:0 -map 1:a:0 \
  -c:v libx264 -preset veryfast -tune zerolatency -profile:v baseline \
  -pix_fmt yuv420p -r 25 -g 50 -keyint_min 50 -sc_threshold 0 \
  -b:v 1200k -maxrate 1200k -bufsize 2400k \
  -c:a aac -b:a 96k -ar 48000 -ac 2 \
  -f flv "${RTMP_URL}"
