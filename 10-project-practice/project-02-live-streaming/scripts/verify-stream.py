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
from urllib.parse import urljoin, urlparse
from urllib.request import urlopen

BASE_URL = os.environ.get("HTTP_BASE_URL", "http://127.0.0.1:8080").rstrip("/")
HLS_URL = os.environ.get("HLS_URL", f"{BASE_URL}/live/livestream.m3u8")
FLV_URL = os.environ.get("HTTP_FLV_URL", f"{BASE_URL}/live/livestream.flv")
READY_TIMEOUT = int(os.environ.get("STREAM_READY_TIMEOUT_SECONDS", "60"))


def fetch(url: str, timeout: float = 5.0) -> bytes:
    with urlopen(url, timeout=timeout) as response:
        if response.status != 200:
            raise RuntimeError(f"{url} returned HTTP {response.status}")
        return response.read()


def is_mpeg_ts(data: bytes) -> bool:
    if len(data) < 188 or data[0] != 0x47:
        return False
    # MPEG-TS packets are 188 bytes and each packet starts with sync byte 0x47.
    return all(data[offset] == 0x47 for offset in range(0, min(len(data), 188 * 4), 188))


def is_playlist_uri(uri: str) -> bool:
    return urlparse(uri).path.lower().endswith(".m3u8")


def wait_for_hls() -> tuple[str, str, str, bytes]:
    deadline = time.monotonic() + READY_TIMEOUT
    last_error = "playlist not available"
    while time.monotonic() < deadline:
        try:
            current_url = HLS_URL
            visited: set[str] = set()
            playlist = ""
            # SRS hls_ctx mode returns a per-viewer child media playlist.
            # Follow playlist-to-playlist URIs before fetching TS media files.
            for _ in range(4):
                if current_url in visited:
                    raise RuntimeError(f"playlist context loop detected at {current_url}")
                visited.add(current_url)

                playlist = fetch(current_url).decode("utf-8", errors="replace")
                if not playlist.lstrip().startswith("#EXTM3U"):
                    raise RuntimeError(
                        f"{current_url} is not an M3U8 playlist: {playlist[:160]!r}"
                    )

                refs = [
                    line.strip()
                    for line in playlist.splitlines()
                    if line.strip() and not line.lstrip().startswith("#")
                ]
                if not refs:
                    last_error = f"{current_url} has no media URI yet"
                    break

                child_playlist = next((ref for ref in refs if is_playlist_uri(ref)), None)
                if child_playlist:
                    current_url = urljoin(current_url, child_playlist)
                    continue

                # This is a media playlist. Prefer newest segments: SRS removes
                # old TS files as its live playlist window advances.
                diagnostics: list[str] = []
                for segment_ref in reversed(refs):
                    segment_url = urljoin(current_url, segment_ref)
                    try:
                        segment = fetch(segment_url)
                    except (OSError, URLError, RuntimeError) as exc:
                        diagnostics.append(f"{segment_ref!r}: {exc}")
                        continue
                    if is_mpeg_ts(segment):
                        return playlist, current_url, segment_url, segment
                    diagnostics.append(
                        f"{segment_ref!r} -> {segment_url}: "
                        f"{len(segment)} bytes, prefix={segment[:16].hex() or '<empty>'}"
                    )

                last_error = (
                    f"media playlist {current_url} has no complete MPEG-TS segment; "
                    + "; ".join(diagnostics[-3:])
                )
                break
            else:
                last_error = f"too many nested playlists starting from {HLS_URL}"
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


def verify_codecs(segment_data: bytes) -> tuple[set[str], Path]:
    ffprobe = shutil.which("ffprobe")
    if not ffprobe:
        raise RuntimeError("ffprobe is required to inspect HLS media tracks")
    with tempfile.NamedTemporaryFile(suffix=".ts", delete=False) as temp:
        temp.write(segment_data)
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
        playlist, media_playlist_url, segment_url, segment_data = wait_for_hls()
        verify_flv()
        codecs, segment_path = verify_codecs(segment_data)
        print("PASS: HTTP-FLV returned a valid FLV header.")
        print("PASS: SRS HLS context playlist and media playlist were followed.")
        print("PASS: HLS media playlist and a complete MPEG-TS segment are available.")
        print(f"PASS: ffprobe detected codecs: {', '.join(sorted(codecs))}.")
        print(f"HLS entry playlist: {HLS_URL}")
        print(f"HLS media playlist: {media_playlist_url}")
        print(f"HTTP-FLV: {FLV_URL}")
        print(f"Verified HLS segment: {segment_url}")
        print(f"Verified segment size: {len(segment_data)} bytes")
        print(f"Media playlist segment count: {sum(1 for line in playlist.splitlines() if line.strip() and not line.lstrip().startswith('#'))}")
        print(f"Temporary segment inspected: {segment_path}")
        segment_path.unlink(missing_ok=True)
        return 0
    except Exception as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    raise SystemExit(main())
