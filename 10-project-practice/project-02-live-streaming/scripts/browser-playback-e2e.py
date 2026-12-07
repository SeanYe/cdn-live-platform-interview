#!/usr/bin/env python3
"""Real Chromium playback checks for HTTP-FLV (flv.js) and HLS (hls.js)."""
from __future__ import annotations

import json
import os
import sys
from datetime import datetime, timezone
from pathlib import Path

from playwright.sync_api import Error as PlaywrightError
from playwright.sync_api import sync_playwright

BASE_URL = os.environ.get("PLAYER_BASE_URL", "http://127.0.0.1:8080/player/")
ARTIFACT_DIR = Path(os.environ.get("ARTIFACT_DIR", "artifacts"))
PLAYBACK_TIMEOUT_MS = int(os.environ.get("PLAYBACK_TIMEOUT_MS", "60000"))


def main() -> int:
    ARTIFACT_DIR.mkdir(parents=True, exist_ok=True)
    result: dict[str, object] = {
        "started_at": datetime.now(timezone.utc).isoformat(),
        "player_url": BASE_URL,
        "protocols": [],
        "console_errors": [],
        "page_errors": [],
        "checks": {},
    }

    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(headless=True)
        context = browser.new_context(viewport={"width": 1440, "height": 1000})
        context.tracing.start(screenshots=True, snapshots=True, sources=True)
        page = context.new_page()
        page.on("console", lambda message: result["console_errors"].append(message.text)
                if message.type == "error" else None)
        page.on("pageerror", lambda error: result["page_errors"].append(str(error)))

        try:
            response = page.goto(BASE_URL, wait_until="domcontentloaded", timeout=30000)
            if response is None or response.status != 200:
                raise RuntimeError(
                    "Player page did not return HTTP 200: "
                    + (str(None) if response is None else str(response.status))
                )

            page.wait_for_function(
                "() => Boolean(window.flvjs && window.Hls)",
                timeout=30000,
            )
            libraries = page.evaluate(
                "() => ({flv: window.flvjs.version, hls: window.Hls.version})"
            )
            result["libraries"] = libraries

            for protocol in ("flv", "hls"):
                page.locator("#protocol").select_option(protocol)
                page.locator("#play-button").click()

                page.wait_for_function(
                    """() => {
                      const video = document.querySelector("#video");
                      const status = document.querySelector("#player-status");
                      return status && status.dataset.state === "playing" &&
                        !video.paused && video.videoWidth > 0 &&
                        video.videoHeight > 0 && video.currentTime > 0.25;
                    }""",
                    timeout=PLAYBACK_TIMEOUT_MS,
                )

                before = page.locator("#video").evaluate("(video) => video.currentTime")
                page.wait_for_timeout(1800)
                after = page.locator("#video").evaluate("(video) => video.currentTime")
                if after <= before + 0.5:
                    raise RuntimeError(
                        protocol + ": playback clock did not advance enough: "
                        + str(round(before, 3)) + " -> " + str(round(after, 3))
                    )

                metrics = page.locator("#video").evaluate(
                    """(video) => {
                      let bufferedEnd = 0;
                      if (video.buffered.length) {
                        bufferedEnd = video.buffered.end(video.buffered.length - 1);
                      }
                      return {
                        videoWidth: video.videoWidth,
                        videoHeight: video.videoHeight,
                        currentTime: video.currentTime,
                        readyState: video.readyState,
                        paused: video.paused,
                        bufferedEnd: bufferedEnd,
                        networkState: video.networkState
                      };
                    }"""
                )
                if metrics["videoWidth"] <= 0 or metrics["videoHeight"] <= 0:
                    raise RuntimeError(protocol + ": no decoded video dimensions: " + str(metrics))
                if metrics["paused"]:
                    raise RuntimeError(protocol + ": video is unexpectedly paused: " + str(metrics))

                page.screenshot(path=str(ARTIFACT_DIR / (protocol + "-playing.png")), full_page=True)
                result["protocols"].append({
                    "protocol": protocol,
                    "current_time_before_seconds": before,
                    "current_time_after_seconds": after,
                    "metrics": metrics,
                    "passed": True,
                })

                page.locator("#stop-button").click()
                page.wait_for_function(
                    """() => {
                      const video = document.querySelector("#video");
                      const status = document.querySelector("#player-status");
                      return video.paused && status.dataset.state === "idle";
                    }""",
                    timeout=10000,
                )

            if result["page_errors"]:
                raise RuntimeError("Browser page errors: " + "; ".join(result["page_errors"]))

            result["checks"] = {
                "http_flv_decoded_video": True,
                "hls_decoded_video": True,
                "both_playback_clocks_advanced": True,
                "protocol_teardown_completed": True,
                "page_errors": 0,
            }
            result["passed"] = True
            print(json.dumps(result, indent=2, ensure_ascii=False))
            return 0

        except Exception as error:
            result["passed"] = False
            result["error"] = str(error)
            try:
                page.screenshot(path=str(ARTIFACT_DIR / "browser-failure.png"), full_page=True)
            except PlaywrightError:
                pass
            print(json.dumps(result, indent=2, ensure_ascii=False), file=sys.stderr)
            return 1
        finally:
            result["finished_at"] = datetime.now(timezone.utc).isoformat()
            (ARTIFACT_DIR / "browser-playback-result.json").write_text(
                json.dumps(result, indent=2, ensure_ascii=False) + "\n",
                encoding="utf-8",
            )
            context.tracing.stop(path=str(ARTIFACT_DIR / "playwright-trace.zip"))
            context.close()
            browser.close()


if __name__ == "__main__":
    raise SystemExit(main())
