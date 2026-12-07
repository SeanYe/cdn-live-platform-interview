#!/usr/bin/env python3
"""Verify SRS HTTP-FLV and HLS outputs for the synthetic test stream."""
from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from urllib.error import URLError
from urllib.parse import urljoin
from urllib.request import urlopen

BASE_URL = os.environ.get("HTTP_BASE_URL", "http://127.0.0.1:8080").rstrip("/")
HLS_URL = os.environ.get("HLS_URL", f"{BASE_URL}/live/livestream.m3u8")
FLV_URL = os.environ.get("HTTP_FLV_URL", f"{BASE_URL}/live/livestream.flv")
READY_TIMEOUT = int(os.environ.get("STREAM_READY_TIMEOUT_SECONDS", "45"))


def fetch(url: str, timeout: float = 5.0) -> bytes:
    with urlopen(url, timeout=timeout) as response:
        if response.status != 200:
            raise RuntimeError(f"{url} returned HTTP {response.status}")
        return response.read()


def wait_for_hls() -> str:
    deadline = time.monotonic() + READY_TIMEOUT
    last_error = "playlist not available"
    while time.monotonic() < deadline:
        try:
            playlist = fetch(HLS_URL).decode("utf-8", errors="replace")
            if not playlist.lstrip().startswith("#EXTM3U"):
                raise RuntimeError("HLS response does not start with #EXTM3U")
            ref = next((line.strip() for line in playlist.splitlines()
                        if line.strip() and not line.lstrip().startswith("#")), None)
            if ref:
                segment_url = urljoin(HLS_URL, ref)
                segment = fetch(segment_url)
                if len(segment) >= 188 and segment[0] == 0x47:
                    return segment_url
                raise RuntimeError("HLS segment is too small or lacks MPEG-TS sync byte")
            last_error = "valid playlist has no media segment URI yet"
        except (OSError, URLError, UnicodeError, RuntimeError) as exc:
            last_error = str(exc)
        time.sleep(1)
    raise TimeoutError(f"HLS not ready within {READY_TIMEOUT}s: {last_error}")


def verify_flv() -> None:
    deadline = time.monotonic() + READY_TIMEOUT
    last_error = "HTTP-FLV not available"
    while time.monotonic() < deadline:
        try:
            with urlopen(FLV_URL, timeout=6) as response:
                header = bytearray()
                while len(header) < 13:
                    chunk = response.read(13 - len(header))
                    if not chunk:
                        break
                    header.extend(chunk)
                if bytes(header[:3]) != b"FLV" or len(header) < 13:
                    raise RuntimeError(f"invalid FLV header: {bytes(header)!r}")
                if header[3] != 1:
                    raise RuntimeError(f"unexpected FLV version: {header[3]}")
                return
        except (OSError, URLError, RuntimeError, IndexError) as exc:
            last_error = str(exc)
        time.sleep(1)
    raise TimeoutError(f"HTTP-FLV not ready within {READY_TIMEOUT}s: {last_error}")


def verify_codecs(segment_url: str) -> tuple[set[str], Path]:
    ffprobe = shutil.which("ffprobe")
    if not ffprobe:
        raise RuntimeError("ffprobe is required to inspect HLS media tracks")
    data = fetch(segment_url)
    if len(data) < 188 or data[0] != 0x47:
        raise RuntimeError("downloaded HLS segment is not valid MPEG-TS")
    with tempfile.NamedTemporaryFile(suffix=".ts", delete=False) as temp:
        temp.write(data)
        path = Path(temp.name)
    try:
        result = subprocess.run(
            [ffprobe, "-v", "error", "-show_streams", "-of", "json", str(path)],
            check=True, capture_output=True, text=True, timeout=20,
        )
        streams = json.loads(result.stdout).get("streams", [])
        codecs = {stream.get("codec_name", "") for stream in streams}
        if not {"h264", "aac"}.issubset(codecs):
            raise RuntimeError(f"expected H.264/AAC tracks, got {sorted(codecs)}")
        return codecs, path
    except Exception:
        path.unlink(missing_ok=True)
        raise


def main() -> int:
    try:
        segment_url = wait_for_hls()
        verify_flv()
        codecs, segment_path = verify_codecs(segment_url)
        print("PASS: HTTP-FLV returned a valid FLV header.")
        print("PASS: HLS playlist and MPEG-TS segment are available.")
        print(f"PASS: ffprobe detected codecs: {', '.join(sorted(codecs))}.")
        print(f"HLS playlist: {HLS_URL}")
        print(f"HTTP-FLV: {FLV_URL}")
        print(f"Verified HLS segment: {segment_url}")
        segment_path.unlink(missing_ok=True)
        return 0
    except Exception as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
