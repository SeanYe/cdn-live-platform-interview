# Project 02：直播推拉流实验

> 当前阶段：P0 基础链路。目标是可重复启动 FFmpeg → SRS → HTTP-FLV/HLS 的单机实验，不代表生产直播平台。

## 1. 目标与边界

搭建最小直播链路，验证媒体如何从推流端进入媒体服务器，再通过不同协议交付给播放器。

**P0 范围**
- FFmpeg 生成合成音视频测试流，不依赖来源不明的版权素材。
- SRS 接收 RTMP 推流。
- 同一条流通过 HTTP-FLV 和 HLS 两种协议输出。
- 提供容器编排、启动/停止命令、端到端 smoke test 和 CI 证据。

**暂不包含**
- 转码集群、录制服务、鉴权平台、CDN 分发、生产级高可用和容量目标。
- 浏览器播放器 UI（计划在 P1 加入）。
- 弱网测试和延迟/首屏数据结论（计划在 P2/P3 完成）。

## 2. 架构

```mermaid
flowchart LR
    FFmpeg["FFmpeg lavfi 测试源<br/>H.264 + AAC"] -->|"RTMP / TCP 1935"| SRS["SRS 6.0-r3"]
    SRS -->|"HTTP-FLV / TCP 8080"| FLV["HTTP-FLV 播放端"]
    SRS -->|"HLS playlist + TS / TCP 8080"| HLS["HLS 播放端"]
```

流标识固定为：
- RTMP ingest：`rtmp://127.0.0.1:1935/live/livestream`
- HTTP-FLV：`http://127.0.0.1:8080/live/livestream.flv`
- HLS：`http://127.0.0.1:8080/live/livestream.m3u8`

## 3. 组件与版本

| 组件 | 版本/配置 | 用途 |
|---|---|---|
| SRS | `ossrs/srs:v6.0-r3` | RTMP ingest、HTTP-FLV remux、HLS muxing |
| FFmpeg | 本机可执行版本；需包含 `lavfi`、`libx264` 和 `ffprobe` | 生成合成媒体、推流和验证媒体轨道 |
| Docker Compose | Compose V2 | 启动/停止 SRS |

当前固定在 SRS 6.0 稳定维护线的 `v6.0-r3` 发布标签；不跟随浮动的 `latest`，也不使用 7.0 beta / 8.0 dev 作为本项目基线。版本来源：[SRS v6.0-r3 Release](https://github.com/ossrs/srs/releases/tag/v6.0-r3)。

## 4. 环境要求

- Docker Engine + Docker Compose V2（Windows 推荐 Docker Desktop + WSL2）。
- FFmpeg 与 ffprobe；FFmpeg 构建需要 `libx264` encoder 和 `lavfi` input device。
- Python 3.10+（标准库即可），curl。
- Bash 环境用于运行仓库内的自动化脚本。Windows 可在 WSL2 或 Git Bash 中运行；也可在 PowerShell 中直接执行下方 FFmpeg 命令。

检查环境：

```bash
docker compose version
ffmpeg -version
ffmpeg -hide_banner -encoders | grep libx264
ffmpeg -hide_banner -devices | grep lavfi
ffprobe -version
python3 --version
```

## 5. 启动 SRS

在本目录执行：

```bash
docker compose up -d srs
docker compose ps
docker compose logs -f srs
```

端口：
- `1935/tcp`：RTMP ingest。
- `8080/tcp`：HTTP-FLV、HLS playlist 和 TS segment。

SRS 使用项目内 `srs/srs.conf`，HLS 文件写入 `data/hls/`。目录内容是运行产物，不进入 Git。不要将 8080/1935 未经访问控制直接暴露到公网。

## 6. 生成测试流并推流

另开一个终端运行：

```bash
./scripts/publish-test-stream.sh
```

脚本使用 FFmpeg `lavfi` 生成 1280×720、25fps 测试视频和 48kHz 正弦音频，并编码为 H.264/AAC。固定 GOP 为 50 帧（约 2 秒），与 HLS 分片目标对齐。没有下载或复用第三方视频素材。

PowerShell 也可运行下面命令：

```powershell
ffmpeg -hide_banner -loglevel info -re -f lavfi -i "testsrc2=size=1280x720:rate=25" -re -f lavfi -i "sine=frequency=1000:sample_rate=48000" -map 0:v:0 -map 1:a:0 -c:v libx264 -preset veryfast -tune zerolatency -profile:v baseline -pix_fmt yuv420p -r 25 -g 50 -keyint_min 50 -sc_threshold 0 -b:v 1200k -maxrate 1200k -bufsize 2400k -c:a aac -b:a 96k -ar 48000 -ac 2 -f flv rtmp://127.0.0.1:1935/live/livestream
```

停止推流使用 Ctrl+C。RTMP 地址与端口可通过环境变量覆写。

## 7. 播放与链路验证

使用 FFplay 分别拉取两种输出：

```bash
ffplay http://127.0.0.1:8080/live/livestream.flv
ffplay http://127.0.0.1:8080/live/livestream.m3u8
```

自动验证：

```bash
python3 scripts/verify-stream.py
```

验证项：
1. HLS playlist 返回 HTTP 200，内容包含 `#EXTM3U` 和媒体 segment URI。
2. 能下载 HLS TS segment，且具备 MPEG-TS sync byte。
3. ffprobe 从 TS segment 识别出 H.264 视频与 AAC 音频轨道。
4. HTTP-FLV endpoint 返回有效 FLV header（`FLV` signature、version 1）。

SRS v6 默认启用 `hls_ctx` / `hls_ts_ctx`：首次 HLS 请求返回带会话 ID 的上下文 playlist，该 playlist 再指向同一 stream 的会话媒体 playlist，TS URI 也携带会话参数。验证器会跟随这两级 playlist，再读取最新可用 TS segment，不会把上下文 playlist 当作 TS 文件。HLS segment 需要等待分片边界和关键帧；脚本通过轮询等待 ready（默认最多 60 秒），不是用固定 sleep 假设输出已经可用。

## 8. 一键端到端实验

Linux 环境执行：

```bash
bash scripts/e2e.sh
```

脚本会启动 SRS、启动合成流发布器、验证 HTTP-FLV/HLS，并在退出时停止发布器与容器。验证输出和 SRS/FFmpeg 日志保存至 `artifacts/`。可通过 `ARTIFACT_DIR` 指定输出目录。

CI 使用相同脚本实际启动 SRS 容器并推送流；YAML 语法检查本身不算端到端验收。

## 9. P1 浏览器双协议播放验证

播放器地址：\`http://127.0.0.1:8080/player/\`。它由 SRS 同源 HTTP server 提供，媒体请求仍直接访问同一 SRS 实例。

- HTTP-FLV：使用 flv.js 1.6.2，通过 Media Source Extensions (MSE) 将 FLV demux 后的媒体片段交给浏览器解码。
- HLS：Safari 等原生 HLS 浏览器使用 HTMLVideoElement 原生播放；其他支持 MSE 的浏览器使用 hls.js 1.7.4。Chromium CI 走 hls.js 路径。
- 两种库使用固定版本的 jsDelivr URL；打开播放器时浏览器需要访问 CDN。版本与许可信息记录在 \`web/THIRD_PARTY_NOTICES.md\`。

准备浏览器测试环境：

\`\`\`bash
python3 -m pip install -r requirements-browser.txt
python3 -m playwright install chromium
\`\`\`

启动 SRS 后运行 FFmpeg 推流，再打开播放器页面。也可以一次运行完整的真实浏览器 E2E：

\`\`\`bash
bash scripts/browser-e2e.sh
\`\`\`

自动化测试启动 SRS 容器与 FFmpeg 合成流，在 Chromium 中分别播放 HTTP-FLV 和 HLS，并检查：
1. HTMLVideoElement 进入 playing 状态且未暂停。
2. 浏览器已经解码出非零 videoWidth / videoHeight。
3. currentTime 在观测窗口内持续增长。
4. Stop 后 video paused 且播放器状态复位，随后切换另一个协议继续播放。

CI Artifact 保存截图、Playwright trace、页面错误、协议 smoke test、SRS/FFmpeg 日志和 HLS 快照。

**兼容性边界：**HTTP-FLV 依赖 MSE 与浏览器支持的 H.264/AAC codec；不支持 MSE 或 codec 的浏览器会显示明确错误。HLS 使用原生 HLS 或 hls.js fallback。当前 CI 只证明 Chromium 的实际解码与播放，不等同于所有浏览器版本的兼容性认证。

**测量边界：**video.currentTime 是播放器媒体时间线，不是采集端到屏幕的玻璃到玻璃时延。P1 不报告端到端延迟、首屏指标、卡顿率或弱网恢复性能，这些留给 P2/P3 在定义测量协议后完成。

## 10. 参数与测量边界


- FFmpeg：1280×720@25fps，H.264 目标码率约 1.2Mbps，AAC 96kbps，GOP 50 帧。
- SRS：HLS `hls_fragment=2`、`hls_window=12`、等待关键帧切片。
- 2 秒是 HLS 目标分片参数，不等同于实际分片时长或端到端播放延迟。关键帧对齐、播放器缓冲、网络和调度都会影响实际结果。
- 当前 smoke test 只验证发布/封装/HTTP 输出和媒体轨道，不测首屏时延、真实播放时延、卡顿率或容量。
- HTTP-FLV 是持续 HTTP 流；HLS 是 playlist 引用的分片文件序列。二者的缓存与播放器缓冲行为不同，后续对比必须统一媒体源和测量起止点。

## 11. 故障排查

| 现象 | 检查方向 |
|---|---|
| SRS 容器无法启动 | 查看 `docker compose logs srs`；确认 1935/8080 未被占用，检查配置挂载路径 |
| FFmpeg 连接被拒绝 | 确认容器已 ready、RTMP 端口一致，检查本机防火墙 |
| HTTP-FLV 不是 FLV header | 确认 SRS 已收到 publisher，检查 `http_remux` 和 stream name |
| HLS playlist 无 segment | 确认持续推流；等待 GOP/分片边界；检查 `data/hls/live/` 和 SRS 日志 |
| ffprobe 不识别 H.264/AAC | 确认编码器、媒体映射和 HLS TS 是否包含完整媒体包 |

运行信息：

```bash
docker compose ps
docker compose logs --tail=200 srs
find data/hls -maxdepth 3 -type f -print
```

清理：

```bash
docker compose down --remove-orphans
rm -rf data/hls/*
```

## 12. 阶段路线

- **P0：**SRS + FFmpeg RTMP 发布、HTTP-FLV/HLS 输出与真实 CI smoke test。
- **P1：**浏览器双协议播放验证：HTTP-FLV（flv.js/MSE）与 HLS（原生 HLS/hls.js）；真实 Chromium CI 检查解码尺寸、播放时钟增长和协议切换/清理。
- **P2：**定义并测量首屏时间、端到端延迟、卡顿和恢复时间。
- **P3：**引入网络限速、时延和丢包，做可复现的弱网对比实验。

## 参考资料

- [SRS v6.0-r3 Release](https://github.com/ossrs/srs/releases/tag/v6.0-r3)
- [SRS RTMP](https://ossrs.io/lts/en-us/docs/v6/doc/rtmp)
- [SRS HTTP-FLV](https://ossrs.io/lts/en-us/docs/v6/doc/flv)
- [SRS HLS](https://ossrs.io/lts/en-us/docs/v6/doc/hls)
- [SRS Docker Getting Started](https://ossrs.io/lts/en-us/docs/v6/doc/getting-started)


## 14. P2 首帧与重缓冲测量

运行 5 组 HTTP-FLV / HLS 配对样本，每次播放在首帧出现后观测 10 秒：

~~~bash
P2_SAMPLE_COUNT=5 P2_OBSERVATION_WINDOW_MS=10000 bash scripts/p2-measurement-e2e.sh
~~~

指标定义：
- time_to_playing_ms：点击 Play 到首个 playing 事件的单调时钟耗时。
- time_to_first_frame_ms：点击 Play 到首个 requestVideoFrameCallback 回调的耗时，表示浏览器向渲染管线提交了首个视频帧。
- rebuffer_count：首帧之后出现 waiting、并随后恢复到 playing 的次数。
- rebuffer_ms：观测窗口内累计等待时间；若 Stop 时仍在 waiting，该段耗时计入总时间，但不计入“已恢复”次数。
- rebuffer_ratio_pct：rebuffer_ms / observation_window_ms × 100%。

测试按协议交替顺序进行，每种协议至少 5 个样本；CI 输出原始 JSON、p50/p95、均值、Markdown 报告、截图和 Playwright trace。

**解释限制：**该实验只描述指定 Linux/Chromium runner、固定 SRS/FFmpeg 配置和固定观测窗口下的浏览器体验。first-frame 是点击到浏览器首帧回调，不是玻璃到玻璃时延；expectedDisplayTime 是浏览器合成器时间元数据，不是采集时间戳。不得用这些值声称 source-to-display latency 或通用协议排名。
