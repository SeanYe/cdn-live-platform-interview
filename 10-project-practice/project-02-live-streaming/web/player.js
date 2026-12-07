(() => {
  "use strict";
  const video = document.querySelector("#video");
  const protocolSelect = document.querySelector("#protocol");
  const streamPathInput = document.querySelector("#stream-path");
  const playButton = document.querySelector("#play-button");
  const stopButton = document.querySelector("#stop-button");
  const statusElement = document.querySelector("#player-status");
  const urlElement = document.querySelector("#stream-url");
  const errorElement = document.querySelector("#error-message");
  const emptyState = document.querySelector("#empty-state");
  const eventLog = document.querySelector("#event-log");

  let activePlayer = null;
  let activeHls = null;
  let telemetryTimer = null;
  let playerGeneration = 0;

  const telemetry = {
    state: "idle", protocol: null, currentTime: 0, videoWidth: 0,
    videoHeight: 0, readyState: 0, paused: true, bufferedEnd: 0, lastError: null
  };
  window.__playerTelemetry = telemetry;
  const p2Measurement = {
    startedAt: null, timeToPlayingMs: null, firstFrameAt: null,
    timeToFirstFrameMs: null, firstFrameMetadata: null,
    frameCallbackSupported: false, frameCallbackId: null,
    observationEndAt: null, rebufferCount: 0, rebufferMs: 0,
    rebufferStartAt: null
  };

  function closeRebuffer(at, resumed) {
    if (p2Measurement.rebufferStartAt === null) return;
    const duration = Math.max(0, at - p2Measurement.rebufferStartAt);
    p2Measurement.rebufferMs += duration;
    if (resumed && duration > 0) p2Measurement.rebufferCount += 1;
    p2Measurement.rebufferStartAt = null;
  }

  function resetP2Measurement(playRequestedAt) {
    Object.assign(p2Measurement, {
      startedAt: Number.isFinite(playRequestedAt) ? playRequestedAt : performance.now(), timeToPlayingMs: null,
      firstFrameAt: null, timeToFirstFrameMs: null, firstFrameMetadata: null,
      frameCallbackSupported: typeof video.requestVideoFrameCallback === "function",
      frameCallbackId: null, observationEndAt: null,
      rebufferCount: 0, rebufferMs: 0, rebufferStartAt: null
    });
    if (!p2Measurement.frameCallbackSupported) {
      throw new Error("This browser does not expose requestVideoFrameCallback; P2 frame timing is unavailable.");
    }
  }

  function scheduleFirstFrame(generation) {
    p2Measurement.frameCallbackId = video.requestVideoFrameCallback((now, metadata) => {
      if (generation !== playerGeneration || p2Measurement.firstFrameAt !== null) return;
      p2Measurement.frameCallbackId = null;
      p2Measurement.firstFrameAt = now;
      p2Measurement.timeToFirstFrameMs = now - p2Measurement.startedAt;
      p2Measurement.firstFrameMetadata = {
        mediaTime: Number.isFinite(metadata.mediaTime) ? metadata.mediaTime : null,
        presentedFrames: Number.isFinite(metadata.presentedFrames) ? metadata.presentedFrames : null,
        expectedDisplayTime: Number.isFinite(metadata.expectedDisplayTime) ? metadata.expectedDisplayTime : null,
        processingDuration: Number.isFinite(metadata.processingDuration) ? metadata.processingDuration : null
      };
      log("P2: first video frame presented at " + p2Measurement.timeToFirstFrameMs.toFixed(1) + " ms");
    });
  }

  function p2Snapshot() {
    const endedAt = p2Measurement.observationEndAt === null ? performance.now() : p2Measurement.observationEndAt;
    const pendingRebufferMs = p2Measurement.rebufferStartAt === null
      ? 0 : Math.max(0, endedAt - p2Measurement.rebufferStartAt);
    const totalRebufferMs = p2Measurement.rebufferMs + pendingRebufferMs;
    const observationWindowMs = p2Measurement.firstFrameAt === null
      ? 0 : Math.max(0, endedAt - p2Measurement.firstFrameAt);
    return {
      time_to_playing_ms: p2Measurement.timeToPlayingMs,
      time_to_first_frame_ms: p2Measurement.timeToFirstFrameMs,
      first_frame_metadata: p2Measurement.firstFrameMetadata,
      frame_callback_supported: p2Measurement.frameCallbackSupported,
      rebuffer_count: p2Measurement.rebufferCount,
      rebuffer_ms: totalRebufferMs,
      observation_window_ms: observationWindowMs,
      rebuffer_ratio_pct: observationWindowMs > 0 ? totalRebufferMs / observationWindowMs * 100 : 0,
      video_width: video.videoWidth,
      video_height: video.videoHeight,
      ready_state: video.readyState,
      current_time: Number.isFinite(video.currentTime) ? video.currentTime : 0,
      paused: video.paused
    };
  }

  window.__p2Metrics = { snapshot: p2Snapshot };

  function log(message) {
    const item = document.createElement("li");
    item.textContent = new Date().toISOString() + "  " + message;
    eventLog.prepend(item);
    while (eventLog.children.length > 14) eventLog.lastElementChild.remove();
  }

  function setState(state, label) {
    telemetry.state = state;
    statusElement.dataset.state = state;
    statusElement.textContent = label || state;
    stopButton.disabled = state === "idle";
    playButton.disabled = state === "connecting";
    emptyState.hidden = state === "playing" || state === "buffering";
  }

  function setError(message) {
    telemetry.lastError = message;
    errorElement.textContent = message;
    errorElement.hidden = false;
    setState("error", "Playback error");
    log("ERROR: " + message);
  }

  function buildUrls() {
    const path = streamPathInput.value.trim().replace(/^\/+|\/+$/g, "");
    if (!path || !path.includes("/")) {
      throw new Error("Stream 路径格式应为 app/stream，例如 live/livestream。");
    }
    return {
      flv: window.location.origin + "/" + path + ".flv",
      hls: window.location.origin + "/" + path + ".m3u8"
    };
  }

  function updateTelemetry() {
    let bufferedEnd = 0;
    if (video.buffered && video.buffered.length) {
      bufferedEnd = video.buffered.end(video.buffered.length - 1);
    }
    telemetry.currentTime = Number.isFinite(video.currentTime) ? video.currentTime : 0;
    telemetry.videoWidth = video.videoWidth;
    telemetry.videoHeight = video.videoHeight;
    telemetry.readyState = video.readyState;
    telemetry.paused = video.paused;
    telemetry.bufferedEnd = bufferedEnd;

    document.querySelector("#resolution").textContent =
      video.videoWidth > 0 ? video.videoWidth + " × " + video.videoHeight : "-";
    document.querySelector("#current-time").textContent = telemetry.currentTime.toFixed(2) + " s";
    document.querySelector("#ready-state").textContent = String(video.readyState);
    document.querySelector("#buffered-end").textContent = bufferedEnd.toFixed(2) + " s";
    document.querySelector("#paused").textContent = String(video.paused);
    document.querySelector("#network-state").textContent =
      ["EMPTY", "IDLE", "LOADING", "NO_SOURCE"][video.networkState] || String(video.networkState);
  }

  video.addEventListener("playing", () => {
    if (p2Measurement.startedAt !== null && p2Measurement.timeToPlayingMs === null) {
      p2Measurement.timeToPlayingMs = performance.now() - p2Measurement.startedAt;
    }
    if (p2Measurement.firstFrameAt !== null) closeRebuffer(performance.now(), true);
    setState("playing", "Playing");
    log("VIDEO: playing");
  });
  video.addEventListener("waiting", () => {
    if (telemetry.state !== "idle" && telemetry.state !== "error") {
      if (p2Measurement.firstFrameAt !== null && p2Measurement.rebufferStartAt === null) {
        p2Measurement.rebufferStartAt = performance.now();
      }
      setState("buffering", "Buffering");
      log("VIDEO: waiting");
    }
  });
  video.addEventListener("stalled", () => log("VIDEO: stalled"));
  video.addEventListener("loadedmetadata", () => log("VIDEO: metadata " + video.videoWidth + "x" + video.videoHeight));
  video.addEventListener("error", () => {
    if (telemetry.state !== "idle") {
      const mediaError = video.error;
      setError("HTMLMediaElement error: " + (mediaError ? mediaError.code : "unknown"));
    }
  });

  async function stopPlayback() {
    const stoppedAt = performance.now();
    closeRebuffer(stoppedAt, false);
    if (p2Measurement.firstFrameAt !== null && p2Measurement.observationEndAt === null) {
      p2Measurement.observationEndAt = stoppedAt;
    }
    if (p2Measurement.frameCallbackId !== null && typeof video.cancelVideoFrameCallback === "function") {
      video.cancelVideoFrameCallback(p2Measurement.frameCallbackId);
      p2Measurement.frameCallbackId = null;
    }
    playerGeneration += 1;
    if (telemetryTimer !== null) {
      clearInterval(telemetryTimer);
      telemetryTimer = null;
    }
    if (activePlayer) {
      try {
        activePlayer.pause();
        activePlayer.unload();
        activePlayer.detachMediaElement();
        activePlayer.destroy();
      } catch (error) {
        log("FLV teardown warning: " + error.message);
      }
      activePlayer = null;
    }
    if (activeHls) {
      try {
        activeHls.stopLoad();
        activeHls.detachMedia();
        activeHls.destroy();
      } catch (error) {
        log("HLS teardown warning: " + error.message);
      }
      activeHls = null;
    }
    video.pause();
    video.removeAttribute("src");
    video.load();
    telemetry.protocol = null;
    telemetry.lastError = null;
    errorElement.hidden = true;
    urlElement.textContent = "-";
    setState("idle", "Idle");
    updateTelemetry();
  }

  async function startFlv(url, generation) {
    if (!window.flvjs || !window.flvjs.isSupported()) {
      throw new Error("当前浏览器不支持 flv.js 所需的 Media Source Extensions / FLV codec。");
    }
    const player = window.flvjs.createPlayer(
      { type: "flv", url: url, isLive: true },
      { enableStashBuffer: true, stashInitialSize: 384, lazyLoad: false }
    );
    activePlayer = player;
    player.on(window.flvjs.Events.ERROR, (type, detail, info) => {
      const parts = ["flv.js", type, detail, info && info.msg].filter(Boolean);
      if (generation === playerGeneration) setError(parts.join(" / "));
    });
    player.on(window.flvjs.Events.LOADING_COMPLETE, () => log("FLV: loading complete"));
    player.on(window.flvjs.Events.MEDIA_INFO, (info) => log("FLV: media info " + info.width + "x" + info.height));
    player.attachMediaElement(video);
    player.load();
    await video.play();
  }

  async function startHls(url, generation) {
    const nativeSupported = video.canPlayType("application/vnd.apple.mpegurl") !== "";
    if (nativeSupported) {
      video.src = url;
      await video.play();
      return;
    }
    if (!window.Hls || !window.Hls.isSupported()) {
      throw new Error("当前浏览器不支持原生 HLS，也不支持 hls.js 所需的 MSE。");
    }
    const hls = new window.Hls({
      enableWorker: true,
      lowLatencyMode: false,
      liveSyncDurationCount: 3,
      maxLiveSyncPlaybackRate: 1
    });
    activeHls = hls;
    hls.on(window.Hls.Events.ERROR, (_event, data) => {
      const message = "hls.js " + data.type + " / " + data.details;
      log(message + (data.fatal ? " (fatal)" : ""));
      if (data.fatal && generation === playerGeneration) setError(message);
    });
    hls.on(window.Hls.Events.MEDIA_ATTACHED, () => {
      if (generation === playerGeneration) hls.loadSource(url);
    });
    hls.on(window.Hls.Events.MANIFEST_PARSED, async (_event, data) => {
      if (generation !== playerGeneration) return;
      log("HLS: manifest parsed; levels=" + data.levels.length);
      try {
        await video.play();
      } catch (error) {
        setError("HLS playback start rejected: " + error.message);
      }
    });
    hls.attachMedia(video);
  }

  async function startPlayback() {
    const playRequestedAt = performance.now();
    await stopPlayback();
    const generation = playerGeneration;
    resetP2Measurement(playRequestedAt);
    scheduleFirstFrame(generation);
    const protocol = protocolSelect.value;
    const urls = buildUrls();
    const url = urls[protocol];
    video.muted = true;
    telemetry.protocol = protocol;
    urlElement.textContent = url;
    errorElement.hidden = true;
    setState("connecting", "Connecting");
    log("START: " + protocol.toUpperCase() + " " + url);
    telemetryTimer = window.setInterval(updateTelemetry, 200);
    try {
      if (protocol === "flv") await startFlv(url, generation);
      else await startHls(url, generation);
    } catch (error) {
      if (generation === playerGeneration) {
        await stopPlayback();
        setError(error.message);
      }
    }
  }

  playButton.addEventListener("click", () => startPlayback().catch((error) => setError(error.message)));
  stopButton.addEventListener("click", () => {
    stopPlayback().catch((error) => setError(error.message));
    log("STOP: playback stopped");
  });
  protocolSelect.addEventListener("change", () => {
    stopPlayback().catch((error) => setError(error.message));
    log("PROTOCOL: selected " + protocolSelect.value);
  });
  document.querySelector("#clear-log").addEventListener("click", () => eventLog.replaceChildren());
  window.addEventListener("pagehide", () => {
    if (activePlayer) activePlayer.destroy();
    if (activeHls) activeHls.destroy();
  });

  updateTelemetry();
  setState("idle", "Idle");
  log("Libraries: flv.js=" + Boolean(window.flvjs) + ", hls.js=" + Boolean(window.Hls));
})();
