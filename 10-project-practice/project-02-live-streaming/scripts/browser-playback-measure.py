#!/usr/bin/env python3
"""Repeated real-browser startup and rebuffer measurements for HTTP-FLV and HLS."""
from __future__ import annotations

import json
import math
import os
import statistics
import sys
from datetime import datetime, timezone
from pathlib import Path

from playwright.sync_api import Error as PlaywrightError
from playwright.sync_api import sync_playwright

BASE_URL = os.environ.get("PLAYER_BASE_URL", "http://127.0.0.1:8080/player/")
ARTIFACT_DIR = Path(os.environ.get("ARTIFACT_DIR", "artifacts"))
SAMPLE_COUNT = int(os.environ.get("P2_SAMPLE_COUNT", "5"))
OBSERVATION_WINDOW_MS = int(os.environ.get("P2_OBSERVATION_WINDOW_MS", "10000"))
PLAYBACK_TIMEOUT_MS = int(os.environ.get("PLAYBACK_TIMEOUT_MS", "60000"))


def percentile(values: list[float], p: float) -> float:
    ordered = sorted(values)
    if not ordered:
        return 0.0
    return float(ordered[max(0, math.ceil(p * len(ordered)) - 1)])


def summarize(samples: list[dict[str, object]]) -> dict[str, object]:
    ttff = [float(x["time_to_first_frame_ms"]) for x in samples]
    playing = [float(x["time_to_playing_ms"]) for x in samples]
    rebuffer_ms = [float(x["rebuffer_ms"]) for x in samples]
    rebuffer_count = [float(x["rebuffer_count"]) for x in samples]
    rebuffer_ratio = [float(x["rebuffer_ratio_pct"]) for x in samples]
    return {
        "sample_count": len(samples),
        "time_to_first_frame_ms": {"p50": statistics.median(ttff), "p95": percentile(ttff, 0.95)},
        "time_to_playing_ms": {"p50": statistics.median(playing), "p95": percentile(playing, 0.95)},
        "rebuffer_count": {"mean": statistics.mean(rebuffer_count), "p95": percentile(rebuffer_count, 0.95)},
        "rebuffer_ms": {"mean": statistics.mean(rebuffer_ms), "p95": percentile(rebuffer_ms, 0.95)},
        "rebuffer_ratio_pct": {"mean": statistics.mean(rebuffer_ratio), "p95": percentile(rebuffer_ratio, 0.95)},
        "observation_window_ms": OBSERVATION_WINDOW_MS,
    }


def write_markdown(report: dict[str, object]) -> None:
    summaries = report["summary"]
    rows = []
    for protocol in ("flv", "hls"):
        summary = summaries[protocol]
        rows.append(
            "| {protocol} | {n} | {ttff50:.1f} / {ttff95:.1f} | "
            "{play50:.1f} / {play95:.1f} | {rbc_mean:.2f} / {rbc_p95:.2f} | "
            "{rbms_mean:.1f} / {rbms_p95:.1f} | {rbr_mean:.3f}% / {rbr_p95:.3f}% |".format(
                protocol=protocol,
                n=summary["sample_count"],
                ttff50=summary["time_to_first_frame_ms"]["p50"],
                ttff95=summary["time_to_first_frame_ms"]["p95"],
                play50=summary["time_to_playing_ms"]["p50"],
                play95=summary["time_to_playing_ms"]["p95"],
                rbc_mean=summary["rebuffer_count"]["mean"],
                rbc_p95=summary["rebuffer_count"]["p95"],
                rbms_mean=summary["rebuffer_ms"]["mean"],
                rbms_p95=summary["rebuffer_ms"]["p95"],
                rbr_mean=summary["rebuffer_ratio_pct"]["mean"],
                rbr_p95=summary["rebuffer_ratio_pct"]["p95"],
            )
        )
    content = "\n".join([
        "# Project 02 P2 Browser Playback Measurement",
        "",
        f"- Created: {report['created_at']}",
        f"- Browser: {report['browser']}",
        f"- Samples per protocol: {SAMPLE_COUNT}",
        f"- Steady-state observation window: {OBSERVATION_WINDOW_MS} ms after first frame",
        "- Source: one continuously running FFmpeg lavfi H.264/AAC stream through SRS v6.0-r3",
        "",
        "## Summary",
        "",
        "| Protocol | Samples | First-frame p50/p95 (ms) | Playing p50/p95 (ms) | Rebuffer count mean/p95 | Rebuffer ms mean/p95 | Rebuffer ratio mean/p95 |",
        "|---|---:|---:|---:|---:|---:|---:|",
        *rows,
        "",
        "## Definitions and limits",
        "",
        "- First-frame time: Play click to the first requestVideoFrameCallback callback.",
        "- Playing time: Play click to the first playing event.",
        "- Rebuffering starts at post-first-frame waiting and closes on resumed playing; an interval still open at Stop contributes duration but not the recovered-event count.",
        "- Rebuffer ratio is cumulative post-first-frame waiting time divided by the fixed observation window. p95 uses the nearest-rank method (for n=5, p95 is the maximum observed sample).",
        "- This is a local Chromium runner baseline. It does not measure capture-to-display latency.",
        "- currentTime and mediaTime are media-timeline values; expectedDisplayTime is browser compositor metadata, not a capture timestamp.",
        "- Results depend on browser build, runner, SRS configuration, source profile and CDN/browser cache state; do not interpret as a universal protocol ranking.",
        "",
        "See p2-measurements.json for all per-run timing, frame metadata, buffer and playback-state fields.",
        "",
    ])
    (ARTIFACT_DIR / "p2-measurement-summary.md").write_text(content, encoding="utf-8")


def main() -> int:
    ARTIFACT_DIR.mkdir(parents=True, exist_ok=True)
    report: dict[str, object] = {
        "created_at": datetime.now(timezone.utc).isoformat(),
        "browser": "Chromium (Playwright)",
        "player_url": BASE_URL,
        "sample_count_per_protocol": SAMPLE_COUNT,
        "observation_window_ms": OBSERVATION_WINDOW_MS,
        "raw_samples": [],
        "summary": {},
    }
    console_errors: list[str] = []
    page_errors: list[str] = []

    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(headless=True)
        context = browser.new_context(viewport={"width": 1440, "height": 1000})
        context.tracing.start(screenshots=True, snapshots=True, sources=True)
        page = context.new_page()
        page.on("console", lambda message: console_errors.append(message.text)
                if message.type == "error" else None)
        page.on("pageerror", lambda error: page_errors.append(str(error)))

        try:
            response = page.goto(BASE_URL, wait_until="domcontentloaded", timeout=30000)
            if response is None or response.status != 200:
                raise RuntimeError("Player page did not return HTTP 200")
            page.wait_for_function(
                "() => Boolean(window.flvjs && window.Hls && window.__p2Metrics)",
                timeout=30000,
            )
            report["libraries"] = page.evaluate(
                "() => ({flv: window.flvjs.version, hls: window.Hls.version})"
            )

            all_samples: list[dict[str, object]] = []
            for sample_index in range(SAMPLE_COUNT):
                order = ("flv", "hls") if sample_index % 2 == 0 else ("hls", "flv")
                for protocol in order:
                    page.locator("#protocol").select_option(protocol)
                    page.locator("#play-button").click()

                    page.wait_for_function(
                        """() => {
                          const status = document.querySelector("#player-status");
                          const metrics = window.__p2Metrics && window.__p2Metrics.snapshot();
                          const video = document.querySelector("#video");
                          return status && status.dataset.state === "playing" &&
                            metrics && metrics.time_to_first_frame_ms !== null &&
                            video.videoWidth > 0 && video.videoHeight > 0 && !video.paused;
                        }""",
                        timeout=PLAYBACK_TIMEOUT_MS,
                    )

                    page.wait_for_timeout(OBSERVATION_WINDOW_MS)
                    active_metrics = page.evaluate("() => window.__p2Metrics.snapshot()")
                    if active_metrics["video_width"] <= 0 or active_metrics["video_height"] <= 0:
                        raise RuntimeError(protocol + ": no decoded video dimensions before teardown")
                    page.locator("#stop-button").click()
                    page.wait_for_function(
                        """() => document.querySelector("#player-status").dataset.state === "idle" &&
                          document.querySelector("#video").paused""",
                        timeout=10000,
                    )
                    stopped_metrics = page.evaluate("() => window.__p2Metrics.snapshot()")
                    # stopPlayback removes src and calls video.load(), which clears
                    # videoWidth/videoHeight. Preserve the final in-session decode
                    # snapshot while using post-stop metrics for the teardown state
                    # and final rebuffer accounting.
                    metrics = {
                        **stopped_metrics,
                        "video_width": active_metrics["video_width"],
                        "video_height": active_metrics["video_height"],
                        "ready_state": active_metrics["ready_state"],
                        "current_time": active_metrics["current_time"],
                        "active_playback_snapshot": active_metrics,
                    }
                    sample: dict[str, object] = {
                        "sample": sample_index + 1,
                        "protocol": protocol,
                        "order_in_pair": order.index(protocol) + 1,
                        **metrics,
                    }
                    if not metrics["frame_callback_supported"]:
                        raise RuntimeError("requestVideoFrameCallback is required for P2")
                    if metrics["time_to_first_frame_ms"] is None or metrics["time_to_playing_ms"] is None:
                        raise RuntimeError(protocol + ": missing first-frame or playing timestamp")
                    if metrics["video_width"] <= 0 or metrics["video_height"] <= 0:
                        raise RuntimeError(protocol + ": no decoded video dimensions")
                    if metrics["observation_window_ms"] < OBSERVATION_WINDOW_MS - 500:
                        raise RuntimeError(protocol + ": observation window was shorter than configured")
                    if metrics["paused"] is not True:
                        raise RuntimeError(protocol + ": player did not stop after the sample")
                    all_samples.append(sample)

                    if sample_index == SAMPLE_COUNT - 1:
                        page.screenshot(
                            path=str(ARTIFACT_DIR / (protocol + "-measurement.png")),
                            full_page=True,
                        )

            if page_errors:
                raise RuntimeError("Browser page errors: " + "; ".join(page_errors))
            if len(all_samples) != SAMPLE_COUNT * 2:
                raise RuntimeError("Incorrect total sample count")

            report["raw_samples"] = all_samples
            report["summary"] = {
                "flv": summarize([x for x in all_samples if x["protocol"] == "flv"]),
                "hls": summarize([x for x in all_samples if x["protocol"] == "hls"]),
            }
            report["console_errors"] = console_errors
            report["page_errors"] = page_errors
            report["passed"] = True
            (ARTIFACT_DIR / "p2-measurements.json").write_text(
                json.dumps(report, indent=2, ensure_ascii=False) + "\n",
                encoding="utf-8",
            )
            write_markdown(report)
            print(json.dumps(report["summary"], indent=2, ensure_ascii=False))
            print("P2 browser playback measurement passed.")
            return 0

        except Exception as error:
            report["passed"] = False
            report["error"] = str(error)
            report["console_errors"] = console_errors
            report["page_errors"] = page_errors
            (ARTIFACT_DIR / "p2-measurements.json").write_text(
                json.dumps(report, indent=2, ensure_ascii=False) + "\n",
                encoding="utf-8",
            )
            try:
                page.screenshot(path=str(ARTIFACT_DIR / "p2-measurement-failure.png"), full_page=True)
            except PlaywrightError:
                pass
            print(json.dumps(report, indent=2, ensure_ascii=False), file=sys.stderr)
            return 1
        finally:
            context.tracing.stop(path=str(ARTIFACT_DIR / "p2-playwright-trace.zip"))
            context.close()
            browser.close()


if __name__ == "__main__":
    raise SystemExit(main())
