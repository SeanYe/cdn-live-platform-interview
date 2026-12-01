# 02 直播流媒体

## 模块边界

本模块聚焦直播业务端到端链路：推流接入、媒体处理、转码/转封装、直播分发和播放器 QoE。CDN 缓存、边缘节点与分发基础归入 [01 CDN](../01-cdn/README.md)；通用传输协议与网络诊断归入 [03 网络协议](../03-network/README.md)；Linux 主机和内核资源排障归入 [05 Linux](../05-linux/README.md)。本模块只保留直播场景下的协议选型与端到端质量分析。

## 学习目标

能够画出主播推流、流媒体接入、转码/转封装、源站、CDN 分发和播放器播放的链路，并解释协议和时延之间的关系。

## 知识清单

### 端到端链路
- 推流端、接入层、流媒体服务器、转码集群、源站、CDN、播放器。
- 推流鉴权、流名称、应用名、会话生命周期。
- 转码与转封装的区别。
- 直播分发与点播分发的差异。
- 多码率、自适应码率与 GOP 对齐。

### 协议
- RTMP：握手、Chunk、消息类型、推流场景。
- HTTP-FLV：FLV Tag、HTTP 长连接、播放场景。
- HLS：M3U8、TS/fMP4 分片、目标时长、播放列表。
- WebRTC：ICE、STUN、TURN、DTLS、SRTP、拥塞控制。
- SRT、LL-HLS、CMAF：定位和适用场景。

### 音视频基础
- H.264/H.265、编码与解码。
- I/P/B 帧、GOP、关键帧间隔。
- 分辨率、FPS、码率、CBR/VBR。
- AAC、PCM、采样率、声道。
- PTS/DTS、音视频同步。
- FLV、TS、MP4、fMP4 容器与封装。

### 质量指标与问题
- 首屏时间、端到端延迟、卡顿率、播放成功率、断流率。
- 弱网、丢包、抖动、缓冲区与重传。
- 播放器缓冲策略和追帧策略。
- 热门直播间的边缘分发与回源保护。

## 课程

- [第十一课：直播（Live Streaming）平台整体架构](lesson-11-live-platform-overall-architecture.md)：掌握推流接入、媒体处理、转码、CDN 分发、播放器、互动链路和直播高可用。
- [第十二课：直播推流接入与流媒体协议深入](lesson-12-ingest-and-streaming-protocols.md)：掌握 RTMP、SRT、WebRTC、推流鉴权、连接生命周期、断流重连、流状态机和接入层高并发设计。
- [第十三课：直播媒体处理——解复用、转封装、转码、录制与任务调度](lesson-13-media-processing-transcoding-recording.md)：掌握媒体处理流水线、Demux/Remux/Transcode、多码率、GOP、录制状态机、转码任务调度和容量治理。
- [第十四课：直播分发与播放链路——HLS、HTTP-FLV、低延迟直播与播放器优化](lesson-14-delivery-and-player-optimization.md)：掌握直播分发架构、HLS/HTTP-FLV/LL-HLS、播放器缓冲、ABR、首屏时间、卡顿率和 CDN 回源优化。
- [第十五课：直播互动系统设计——弹幕、礼物、在线人数与实时消息架构](lesson-15-interactive-system-design.md)：掌握 WebSocket 长连接、消息路由、弹幕/礼物/点赞、在线人数、热点房间扇出、消息可靠性和过载治理。
- [第十六课：直播平台高可用、容灾与全链路压测](lesson-16-high-availability-disaster-recovery-load-testing.md)：掌握直播端到端 SLO、故障域隔离、主备/多活、故障切换、RTO/RPO、容量压测、故障注入和恢复演练。
- [第十七课：直播系统容量评估与架构设计实战](lesson-17-capacity-planning-and-architecture-practice.md)：容量专项课，深入推导并发、带宽、QPS、转码、CDN、互动 Fanout、存储、成本与多区域故障承接模型。
- [第十八课：CDN + 直播综合系统设计面试题](lesson-18-cdn-live-integrated-system-design-interview.md)：综合面试演练，整合推流、转码、CDN 分发、播放器 QoE、互动、高可用与故障排查；容量部分复用第十七课的详细模型，只保留端到端设计所需的数量级校验。
- [第十九课：项目经验梳理、面试表达与模拟面试](lesson-19-project-experience-interview-expression-mock-interview.md)：将真实 CDN/Go 项目经验转化为结构化面试表达，覆盖项目深挖、技术追问、经验边界、模拟面试和评分复盘。

## 自测问题

1. 直播推流到观众播放的完整链路是什么？
2. RTMP、HTTP-FLV、HLS、WebRTC 的设计目标有何不同？
3. 直播延迟由哪些环节叠加产生？
4. GOP 长度如何影响首屏、随机接入和延迟？
5. 直播卡顿如何分层定位？

## 推荐实验

使用 SRS + FFmpeg + 播放器完成推流和拉流；分别验证 RTMP、HTTP-FLV、HLS，记录启动时间、播放延迟、断流恢复和 CPU/带宽占用。所有结果注明实验环境。
