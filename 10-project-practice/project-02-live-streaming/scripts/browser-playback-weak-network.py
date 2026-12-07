#!/usr/bin/env python3
"""Real Chromium weak-network and recovery experiments using scoped Linux tc netem."""
from __future__ import annotations
import json, math, os, re, statistics, subprocess, sys, time
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import urlsplit
from playwright.sync_api import Error as PlaywrightError
from playwright.sync_api import sync_playwright

BASE_URL = os.environ.get("PLAYER_BASE_URL", "http://127.0.0.1:8080/player/")
ARTIFACT_DIR = Path(os.environ.get("ARTIFACT_DIR", "artifacts"))
SAMPLE_COUNT = int(os.environ.get("P3_SAMPLE_COUNT", "3"))
WINDOW_MS = int(os.environ.get("P3_OBSERVATION_WINDOW_MS", "10000"))
PLAY_TIMEOUT_MS = int(os.environ.get("PLAYBACK_TIMEOUT_MS", "60000"))
OUTAGE_MS = int(os.environ.get("P3_OUTAGE_DURATION_MS", "4000"))
RECOVERY_TIMEOUT_MS = int(os.environ.get("P3_RECOVERY_TIMEOUT_MS", "30000"))
HOST, PORT = "127.0.0.1", int(os.environ.get("P3_PLAYER_HTTP_PORT", "8080"))
PROFILES = [
    {"name": "baseline", "delay_ms": 0, "jitter_ms": 0, "loss_pct": 0.0, "rate_kbit": 0},
    {"name": "constrained", "delay_ms": 80, "jitter_ms": 20, "loss_pct": 0.5, "rate_kbit": 2500},
    {"name": "poor_mobile", "delay_ms": 150, "jitter_ms": 35, "loss_pct": 1.0, "rate_kbit": 1600},
]
OUTAGE = {"name": "temporary_outage", "delay_ms": 0, "jitter_ms": 0, "loss_pct": 100.0, "rate_kbit": 0}


def percentile(values: list[float], p: float) -> float:
    ordered = sorted(values)
    return float(ordered[max(0, math.ceil(p * len(ordered)) - 1)]) if ordered else 0.0


class Netem:
    def __init__(self, marker: Path) -> None:
        self.marker, self.active = marker, False

    @staticmethod
    def tc(args: list[str], check: bool = True) -> subprocess.CompletedProcess[str]:
        result = subprocess.run(["sudo", "-n", "tc", *args], text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
        if check and result.returncode:
            raise RuntimeError("tc " + " ".join(args) + " failed:\n" + result.stdout + result.stderr)
        return result

    def preflight(self) -> dict[str, str]:
        version = self.tc(["-V"])
        root = self.tc(["qdisc", "show", "dev", "lo"])
        if not re.search(r"qdisc noqueue \S+ root", root.stdout):
            raise RuntimeError("Refusing to replace an existing loopback root qdisc; expected default noqueue:\n" + root.stdout)
        return {"tc_version": (version.stdout + version.stderr).strip(),
                "loopback_qdisc_before": root.stdout.strip()}

    def apply(self, profile: dict[str, object]) -> None:
        self.clear()
        if not (profile["loss_pct"] or profile["delay_ms"] or profile["rate_kbit"]):
            return
        self.active = True
        try:
            self.tc(["qdisc", "replace", "dev", "lo", "root", "handle", "1:", "prio", "bands", "3"])
            args = ["qdisc", "add", "dev", "lo", "parent", "1:3", "handle", "30:", "netem"]
            delay, jitter = int(profile["delay_ms"]), int(profile["jitter_ms"])
            if delay:
                args += ["delay", f"{delay}ms"]
                if jitter:
                    args += [f"{jitter}ms"]
            if profile["loss_pct"]:
                args += ["loss", f"{float(profile['loss_pct']):g}%"]
            if profile["rate_kbit"]:
                args += ["rate", f"{int(profile['rate_kbit'])}kbit"]
            self.tc(args)
            # Filter both directions on player HTTP TCP only; publisher port 1935 is excluded.
            common = ["filter", "add", "dev", "lo", "protocol", "ip", "parent", "1:"]
            self.tc(common + ["prio", "10", "u32", "match", "ip", "protocol", "6", "0xff",
                "match", "ip", "src", HOST + "/32", "match", "ip", "sport", str(PORT), "0xffff", "flowid", "1:3"])
            self.tc(common + ["prio", "11", "u32", "match", "ip", "protocol", "6", "0xff",
                "match", "ip", "dst", HOST + "/32", "match", "ip", "dport", str(PORT), "0xffff", "flowid", "1:3"])
            self.marker.write_text("active\n", encoding="utf-8")
        except Exception:
            self.clear()
            raise

    def snapshot(self) -> dict[str, object]:
        qdisc = self.tc(["-s", "qdisc", "show", "dev", "lo"])
        filters = self.tc(["-s", "filter", "show", "dev", "lo", "parent", "1:"], check=False)
        section, rows = "", qdisc.stdout.splitlines()
        for i, row in enumerate(rows):
            if row.startswith("qdisc netem 30:"):
                selected = [row]
                for next_row in rows[i + 1:]:
                    if next_row.startswith("qdisc "):
                        break
                    selected.append(next_row)
                section = "\n".join(selected)
                break
        found = re.search(r"Sent\s+(\d+)\s+bytes\s+(\d+)\s+pkt\s+\(dropped\s+(\d+)", section)
        byte_count, packet_count, drops = (
            (int(found.group(1)), int(found.group(2)), int(found.group(3))) if found else (0, 0, 0))
        return {"qdisc_output": qdisc.stdout.strip(), "filter_output": filters.stdout.strip(),
                "netem_output": section, "sent_bytes": byte_count, "sent_packets": packet_count,
                "dropped_packets": drops, "matched_packets": packet_count + drops}

    def clear(self) -> None:
        if self.active:
            self.tc(["qdisc", "del", "dev", "lo", "root"], check=False)
            self.active = False
        try:
            self.marker.unlink()
        except FileNotFoundError:
            pass


def playback_metrics(page) -> dict[str, object]:
    return page.evaluate("() => window.__p2Metrics.snapshot()")


def video_state(page) -> dict[str, float | bool]:
    return page.evaluate("""() => {
      const v = document.querySelector("#video");
      const end = v.buffered && v.buffered.length ? v.buffered.end(v.buffered.length - 1) : 0;
      return {current_time: Number.isFinite(v.currentTime) ? v.currentTime : 0,
        buffered_end: end, width: v.videoWidth, height: v.videoHeight,
        ready_state: v.readyState, paused: v.paused};
    }""")


def wait_startup_outcome(page) -> dict[str, object]:
    """Wait for a first decoded frame or an explicit terminal player error.

    A transient buffering state after a first frame is not a startup failure.
    """
    started = time.perf_counter()
    try:
        page.wait_for_function("""() => {
          const status = document.querySelector("#player-status");
          const metrics = window.__p2Metrics && window.__p2Metrics.snapshot();
          const video = document.querySelector("#video");
          const error = document.querySelector("#error-message");
          const firstFrameReady = Boolean(
            metrics && metrics.time_to_first_frame_ms !== null &&
            video && video.videoWidth > 0 && video.videoHeight > 0 && !video.paused
          );
          const explicitFailure = Boolean(
            (status && status.dataset.state === "error") ||
            (error && !error.hidden && error.textContent.trim().length > 0)
          );
          return firstFrameReady || explicitFailure;
        }""", timeout=PLAY_TIMEOUT_MS)
    except PlaywrightError:
        # A timeout is a captured startup outcome; inspect current page state
        # before deciding whether a first frame was actually presented.
        pass

    state = page.evaluate("""() => {
      const status = document.querySelector("#player-status");
      const video = document.querySelector("#video");
      const error = document.querySelector("#error-message");
      const metrics = window.__p2Metrics && window.__p2Metrics.snapshot();
      const firstFrameReady = Boolean(
        metrics && metrics.time_to_first_frame_ms !== null &&
        video && video.videoWidth > 0 && video.videoHeight > 0 && !video.paused
      );
      return {
        state: status ? status.dataset.state : "unknown",
        error: error && !error.hidden ? error.textContent.trim() : "",
        media_error_code: video && video.error ? video.error.code : null,
        paused: video ? video.paused : true,
        first_frame_ready: firstFrameReady,
        time_to_first_frame_ms: metrics ? metrics.time_to_first_frame_ms : null
      };
    }""")
    if state["first_frame_ready"]:
        outcome = "started"
    elif state["state"] == "error" or state["error"] or state["media_error_code"] is not None:
        outcome = "playback_error"
    else:
        outcome = "startup_timeout"

    return {
        "outcome": outcome,
        "elapsed_ms": (time.perf_counter() - started) * 1000,
        "player_state": state["state"],
        "start_error": state["error"] or (
            f"HTMLMediaElement error code {state['media_error_code']}"
            if state["media_error_code"] is not None else None
        ),
        "media_error_code": state["media_error_code"],
        "first_frame_ready": state["first_frame_ready"],
        "time_to_first_frame_ms": state["time_to_first_frame_ms"],
    }


def wait_playing(page) -> None:
    result = wait_startup_outcome(page)
    if result["outcome"] != "started":
        raise RuntimeError(
            f"Playback did not start for recovery scenario: {result['outcome']}; "
            f"{result.get('start_error') or 'no terminal media error was reported'}"
        )

def stop(page) -> None:
    button = page.locator("#stop-button")
    if button.count() and button.is_enabled():
        button.click()
        page.wait_for_function("""() => document.querySelector("#player-status").dataset.state === "idle" &&
          document.querySelector("#video").paused""", timeout=10000)


def summarize(items: list[dict[str, object]]) -> dict[str, object]:
    started = [item for item in items if item["startup_success"]]
    continuous = [item for item in items if item["playback_success"]]
    startup_failed = [item for item in items if not item["startup_success"]]
    runtime_interrupted = [item for item in items if item["startup_success"] and not item["playback_success"]]
    observed = [
        item for item in items
        if float(item.get("observation_window_ms") or 0) >= WINDOW_MS - 500
    ]

    def values(source: list[dict[str, object]], key: str) -> list[float]:
        return [float(item[key]) for item in source if item.get(key) is not None]

    fields: dict[str, object] = {
        "sample_count": len(items),
        "startup_success_count": len(started),
        "playback_continuous_count": len(continuous),
        "startup_failure_count": len(startup_failed),
        "runtime_interruption_count": len(runtime_interrupted),
        "startup_success_rate_pct": len(started) / len(items) * 100 if items else 0.0,
        "playback_continuous_rate_pct": len(continuous) / len(items) * 100 if items else 0.0,
        "observation_sample_count": len(observed),
        "startup_outcomes": {
            outcome: sum(1 for item in items if item["startup_outcome"] == outcome)
            for outcome in ("started", "playback_error", "startup_timeout")
        },
    }
    for key in ("time_to_first_frame_ms", "time_to_playing_ms"):
        found = values(started, key)
        fields[key] = {
            "p50": statistics.median(found) if found else None,
            "p95": percentile(found, .95) if found else None,
        }
    for key in ("rebuffer_count", "rebuffer_ms", "rebuffer_ratio_pct"):
        found = values(observed, key)
        fields[key] = {
            "mean": statistics.mean(found) if found else None,
            "p95": percentile(found, .95) if found else None,
        }
    fields["qdisc_matched_packets"] = {
        "total": sum(float(item["qdisc_matched_packets"]) for item in items)
    }
    fields["qdisc_dropped_packets"] = {
        "total": sum(float(item["qdisc_dropped_packets"]) for item in items)
    }
    return fields

def weak_sample(page, tc: Netem, profile: dict[str, object], protocol: str, index: int) -> dict[str, object]:
    tc.apply(profile)
    try:
        page.locator("#protocol").select_option(protocol)
        page.locator("#play-button").click()
        startup = wait_startup_outcome(page)
        if startup["outcome"] == "started":
            page.wait_for_timeout(WINDOW_MS)

        active = playback_metrics(page)
        player_state = page.evaluate("""() => {
          const telemetry = window.__playerTelemetry || {};
          const video = document.querySelector("#video");
          return {
            state: telemetry.state || "unknown",
            last_error: telemetry.lastError || null,
            media_error_code: video && video.error ? video.error.code : null
          };
        }""")
        qstats = tc.snapshot()
        if profile["name"] != "baseline" and qstats["matched_packets"] <= 0:
            raise RuntimeError(f"{profile['name']}/{protocol}: qdisc did not match player traffic")

        startup_success = startup["outcome"] == "started"
        observation_complete = (
            startup_success and active["observation_window_ms"] >= WINDOW_MS - 500
        )
        playback_success = (
            observation_complete
            and active["video_width"] > 0
            and active["video_height"] > 0
            and not active["paused"]
            and player_state["state"] in ("playing", "buffering")
            and player_state["media_error_code"] is None
        )

        if profile["name"] == "baseline" and not startup_success:
            raise RuntimeError(
                f"Baseline {protocol} playback must start; observed {startup['outcome']}: "
                f"{startup.get('start_error') or 'startup timeout'}"
            )
        if profile["name"] == "baseline" and not playback_success:
            raise RuntimeError(
                f"Baseline {protocol} playback did not remain active for the observation window: "
                f"state={player_state['state']}, paused={active['paused']}, "
                f"media_error={player_state['media_error_code']}"
            )
        if startup_success and (
            active["time_to_first_frame_ms"] is None or active["time_to_playing_ms"] is None
        ):
            raise RuntimeError(f"{profile['name']}/{protocol}: missing playback timing after startup")

        if not startup_success:
            failure_kind = "startup_failure"
        elif not playback_success:
            failure_kind = "runtime_interruption"
        else:
            failure_kind = None

        return {
            "profile": profile["name"], "protocol": protocol, "sample": index + 1,
            "startup_success": startup_success,
            "playback_success": playback_success,
            "observation_complete": observation_complete,
            "failure_kind": failure_kind,
            "startup_outcome": startup["outcome"],
            "startup_observation_ms": startup["elapsed_ms"],
            "terminal_player_state": player_state["state"],
            "start_error": startup["start_error"],
            "runtime_error": player_state["last_error"],
            "media_error_code": player_state["media_error_code"] or startup["media_error_code"],
            "time_to_first_frame_ms": active["time_to_first_frame_ms"],
            "time_to_playing_ms": active["time_to_playing_ms"],
            "rebuffer_count": active["rebuffer_count"], "rebuffer_ms": active["rebuffer_ms"],
            "observation_window_ms": active["observation_window_ms"],
            "rebuffer_ratio_pct": active["rebuffer_ratio_pct"],
            "video_width": active["video_width"], "video_height": active["video_height"],
            "ready_state": active["ready_state"], "current_time": active["current_time"],
            "paused_at_window_end": active["paused"],
            "active_metrics": active, "player_state": player_state, "qdisc": qstats,
            "qdisc_matched_packets": qstats["matched_packets"],
            "qdisc_dropped_packets": qstats["dropped_packets"],
        }
    finally:
        tc.clear()
        stop(page)

def outage_test(page, tc: Netem, protocol: str) -> dict[str, object]:
    tc.clear()
    page.locator("#protocol").select_option(protocol)
    page.locator("#play-button").click()
    wait_playing(page)
    page.wait_for_timeout(1500)
    before = video_state(page)
    tc.apply(OUTAGE)
    started = time.perf_counter()
    page.wait_for_timeout(OUTAGE_MS)
    elapsed = (time.perf_counter() - started) * 1000
    during = video_state(page)
    qstats = tc.snapshot()
    tc.clear()
    restored = video_state(page)
    recovered, recovery_ms, error_text = False, None, None
    recovery_started = time.perf_counter()
    try:
        page.wait_for_function("""(baseline) => {
          const v = document.querySelector("#video");
          const end = v.buffered && v.buffered.length ? v.buffered.end(v.buffered.length - 1) : 0;
          const bufferAdvanced = end >= baseline.buffered_end + 1.0;
          const mediaAdvanced = Number.isFinite(v.currentTime) &&
            v.currentTime >= baseline.current_time + 1.0;
          return !v.paused && !v.error && bufferAdvanced && mediaAdvanced;
        }""", arg={
            "buffered_end": restored["buffered_end"],
            "current_time": restored["current_time"],
        }, timeout=RECOVERY_TIMEOUT_MS)
        recovered = True
        recovery_ms = (time.perf_counter() - recovery_started) * 1000
    except PlaywrightError as error:
        error_text = str(error)
    after = video_state(page)
    result = {
        "protocol": protocol, "outage_duration_ms": OUTAGE_MS, "observed_outage_duration_ms": elapsed,
        "before_outage": before, "during_outage": during, "at_restore": restored,
        "after_recovery_window": after,
        "buffered_end_growth_seconds": max(0.0, after["buffered_end"] - restored["buffered_end"]),
        "current_time_growth_seconds": max(0.0, after["current_time"] - restored["current_time"]),
        "qdisc": qstats, "qdisc_matched_packets": qstats["matched_packets"],
        "qdisc_dropped_packets": qstats["dropped_packets"], "recovery_wait_ms": recovery_ms,
        "recovered": recovered, "recovery_error": error_text, "playback_metrics": playback_metrics(page),
    }
    result["passed"] = recovered and qstats["matched_packets"] > 0 and qstats["dropped_packets"] > 0
    tc.clear()
    stop(page)
    return result


def write_summary(report: dict[str, object]) -> None:
    def fmt(value: object, digits: int = 1) -> str:
        return "-" if value is None else f"{float(value):.{digits}f}"

    lines = [
        "# Project 02 P3 Weak-Network Experiment", "",
        f"- Created: {report['created_at']}", f"- Browser: {report['browser']}",
        f"- Player endpoint: {report['player_url']}", f"- Samples per protocol/profile: {SAMPLE_COUNT}",
        f"- Observation window after first frame: {WINDOW_MS} ms",
        f"- Scope: loopback TCP port {PORT}; request and response directions; RTMP 1935 excluded",
        "- Startup failures and playback interruptions are both captured as sample outcomes for impaired profiles.",
        "- All baseline samples and both outage-recovery checks must succeed for CI to pass.", "",
        "## Playback measurements", "",
        "| Profile | Protocol | Samples | Started | Active at window end | Startup failures | Runtime interruptions | First-frame p50/p95 (ms) | Playing p50/p95 (ms) | Rebuffer count mean/p95 | Rebuffer ms mean/p95 | Rebuffer ratio mean/p95 | qdisc matched | dropped |",
        "|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
    ]
    for profile in ("baseline", "constrained", "poor_mobile"):
        for protocol in ("flv", "hls"):
            s = report.get("summary", {}).get(profile, {}).get(protocol)
            if not s:
                continue
            lines.append(
                f"| {profile} | {protocol} | {s['sample_count']} | "
                f"{s['startup_success_count']} | {s['playback_continuous_count']} | "
                f"{s['startup_failure_count']} | {s['runtime_interruption_count']} | "
                f"{fmt(s['time_to_first_frame_ms']['p50'])}/{fmt(s['time_to_first_frame_ms']['p95'])} | "
                f"{fmt(s['time_to_playing_ms']['p50'])}/{fmt(s['time_to_playing_ms']['p95'])} | "
                f"{fmt(s['rebuffer_count']['mean'], 2)}/{fmt(s['rebuffer_count']['p95'], 2)} | "
                f"{fmt(s['rebuffer_ms']['mean'])}/{fmt(s['rebuffer_ms']['p95'])} | "
                f"{fmt(s['rebuffer_ratio_pct']['mean'], 3)}%/{fmt(s['rebuffer_ratio_pct']['p95'], 3)}% | "
                f"{s['qdisc_matched_packets']['total']} | {s['qdisc_dropped_packets']['total']} |"
            )
    lines += ["", "### Startup failures and runtime interruptions captured", ""]
    failures = [
        item for item in report.get("raw_samples", [])
        if item.get("failure_kind") is not None
    ]
    if failures:
        for item in failures:
            reason = item.get("start_error") or item.get("runtime_error") or "no terminal error reported"
            lines.append(
                f"- {item['profile']} / {item['protocol']} / sample {item['sample']}: "
                f"{item['failure_kind']}; startup={item['startup_outcome']}; "
                f"window={item.get('observation_window_ms', 0):.0f} ms; "
                f"state={item.get('terminal_player_state')}; "
                f"paused={item.get('paused_at_window_end')}; "
                f"media error code={item.get('media_error_code')}; error={reason}"
            )
    else:
        lines.append("- No startup failures or runtime interruptions were observed.")
    lines += ["", "## Outage recovery", "",
        "| Protocol | Outage ms | matched packets | dropped packets | buffered-end growth s | currentTime growth s | recovery wait ms | recovered |",
        "|---|---:|---:|---:|---:|---:|---:|---|"]
    for item in report.get("recovery", []):
        lines.append(f"| {item.get('protocol')} | {item.get('outage_duration_ms')} | "
                     f"{item.get('qdisc_matched_packets', 0)} | {item.get('qdisc_dropped_packets', 0)} | "
                     f"{item.get('buffered_end_growth_seconds', 0):.3f} | "
                     f"{item.get('current_time_growth_seconds', 0):.3f} | "
                     f"{item.get('recovery_wait_ms') if item.get('recovery_wait_ms') is not None else 'timeout'} | "
                     f"{'yes' if item.get('recovered') else 'no'} |")
    lines += ["", "## Interpretation limits", "",
        "- Linux tc/netem shapes TCP packets on the local player HTTP port; this is not a radio/network-emulator model.",
        "- qdisc counters are preserved per sample; non-zero matched packets prove that the filter saw traffic.",
        "- Startup errors and playback interruptions in impaired profiles are observed outcomes and remain in raw JSON and this report.",
        "- Startup/rebuffer metrics are browser media events, not capture-to-display or glass-to-glass latency.",
        "- p95 uses nearest rank; small sample counts make it descriptive rather than a stable population estimate.",
        "- Results characterize this Linux runner, Chromium, SRS and FFmpeg configuration only; no universal protocol ranking follows.", "",
        "See p3-weak-network.json for raw samples, qdisc/filter output, recovery snapshots and browser errors.", ""]
    (ARTIFACT_DIR / "p3-weak-network-summary.md").write_text("\n".join(lines), encoding="utf-8")

def main() -> int:
    ARTIFACT_DIR.mkdir(parents=True, exist_ok=True)
    parsed = urlsplit(BASE_URL)
    if parsed.hostname != HOST or (parsed.port or 80) != PORT:
        raise RuntimeError(f"P3 requires PLAYER_BASE_URL on http://{HOST}:{PORT}; got {BASE_URL}")
    if SAMPLE_COUNT < 1 or WINDOW_MS < 1000:
        raise RuntimeError("P3 sample count must be >= 1 and observation window >= 1000 ms")
    tc = Netem(ARTIFACT_DIR / ".tc-netem-active")
    environment = tc.preflight()
    report: dict[str, object] = {
        "created_at": datetime.now(timezone.utc).isoformat(), "browser": "Chromium (Playwright)",
        "player_url": BASE_URL, "environment": environment,
        "network_scope": {"interface": "lo", "host": HOST, "tcp_port": PORT,
          "directions": ["source_port", "destination_port"], "excluded_rtmp_port": 1935,
          "profiles": PROFILES, "outage_profile": OUTAGE},
        "sample_count_per_protocol_profile": SAMPLE_COUNT, "observation_window_ms": WINDOW_MS,
        "libraries": {}, "raw_samples": [], "summary": {}, "recovery": [],
        "console_errors": [], "page_errors": [], "passed": False}
    console_errors: list[str] = []
    page_errors: list[str] = []
    failure: str | None = None
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(headless=True)
        context = browser.new_context(viewport={"width": 1440, "height": 1000})
        context.tracing.start(screenshots=True, snapshots=True, sources=True)
        page = context.new_page()
        page.on("console", lambda msg: console_errors.append(msg.text) if msg.type == "error" else None)
        page.on("pageerror", lambda error: page_errors.append(str(error)))
        try:
            response = page.goto(BASE_URL, wait_until="domcontentloaded", timeout=30000)
            if response is None or response.status != 200:
                raise RuntimeError("Player page did not return HTTP 200")
            page.wait_for_function("() => Boolean(window.flvjs && window.Hls && window.__p2Metrics)", timeout=30000)
            report["libraries"] = page.evaluate("() => ({flv: window.flvjs.version, hls: window.Hls.version})")
            samples: list[dict[str, object]] = []
            summary: dict[str, object] = {}
            for profile in PROFILES:
                protocol_samples: dict[str, list[dict[str, object]]] = {"flv": [], "hls": []}
                for index in range(SAMPLE_COUNT):
                    order = ("flv", "hls") if index % 2 == 0 else ("hls", "flv")
                    for protocol in order:
                        item = weak_sample(page, tc, profile, protocol, index)
                        protocol_samples[protocol].append(item)
                        samples.append(item)
                        if index == SAMPLE_COUNT - 1:
                            page.screenshot(path=str(ARTIFACT_DIR / f"p3-{profile['name']}-{protocol}.png"), full_page=True)
                summary[profile["name"]] = {p: summarize(items) for p, items in protocol_samples.items()}
            report["raw_samples"], report["summary"] = samples, summary
            recovery = []
            for protocol in ("flv", "hls"):
                try:
                    item = outage_test(page, tc, protocol)
                except Exception as error:
                    tc.clear()
                    item = {"protocol": protocol, "outage_duration_ms": OUTAGE_MS,
                            "recovered": False, "passed": False, "error": str(error)}
                    try:
                        stop(page)
                    except Exception:
                        pass
                recovery.append(item)
                page.screenshot(path=str(ARTIFACT_DIR / f"p3-recovery-{protocol}.png"), full_page=True)
            report["recovery"] = recovery
            report["console_errors"], report["page_errors"] = console_errors, page_errors
            baseline_ok = all(
                item["startup_success"] and item["playback_success"]
                for item in samples if item["profile"] == "baseline"
            ) and sum(1 for item in samples if item["profile"] == "baseline") == SAMPLE_COUNT * 2
            shaped_ok = all(
                item["qdisc_matched_packets"] > 0
                for item in samples if item["profile"] != "baseline"
            )
            passed = (
                len(samples) == len(PROFILES) * SAMPLE_COUNT * 2
                and baseline_ok
                and shaped_ok
                and all(item["passed"] for item in recovery)
                and not page_errors
            )
            report["passed"] = passed
            failure = None if passed else "One or more baseline, qdisc-routing or outage-recovery acceptance checks failed."
            exit_code = 0 if passed else 1
        except Exception as error:
            failure, exit_code = str(error), 1
            report["error"] = failure
            report["console_errors"], report["page_errors"] = console_errors, page_errors
            try:
                page.screenshot(path=str(ARTIFACT_DIR / "p3-weak-network-failure.png"), full_page=True)
            except PlaywrightError:
                pass
        finally:
            tc.clear()
            try:
                context.tracing.stop(path=str(ARTIFACT_DIR / "p3-playwright-trace.zip"))
            finally:
                context.close()
                browser.close()
    report["passed"] = exit_code == 0
    (ARTIFACT_DIR / "p3-weak-network.json").write_text(
        json.dumps(report, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    write_summary(report)
    print(json.dumps({"passed": report["passed"], "summary": report.get("summary", {}),
                      "recovery": report.get("recovery", []), "error": failure},
                     indent=2, ensure_ascii=False))
    if failure:
        print(failure, file=sys.stderr)
    return exit_code


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except Exception as error:
        print(f"P3 preflight failed: {error}", file=sys.stderr)
        raise SystemExit(1)
