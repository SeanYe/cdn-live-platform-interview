# 03 网络协议

## 模块边界

本模块聚焦网络协议与端到端通信机制：TCP/IP、HTTP、TLS、QUIC、DNS、Socket API、网络 IO 模型及抓包诊断。Socket 生命周期、非阻塞 IO、epoll 就绪通知和 TCP 收发路径，仅从网络服务开发与连接处理角度讲解；Linux 进程调度、内存管理、文件系统、cgroup 和主机级性能分析归入 [05 Linux](../05-linux/README.md)。Kubernetes CNI、Service、Ingress/Gateway 与 NetworkPolicy 的集群平台语义归入 [11 云原生](../11-cloud-native/README.md)。

## 学习目标

能够解释 TCP 可靠传输、HTTP 协议演进、QUIC 机制，并使用抓包和系统工具定位连接、丢包、延迟及吞吐问题。

## TCP/IP
- TCP/IP 分层与封装。
- 三次握手、四次挥手、连接状态机。
- SYN backlog、accept backlog。
- 序列号、确认号、重传、乱序和 SACK。
- 滑动窗口、接收窗口、拥塞窗口。
- 慢启动、拥塞避免、快速重传/恢复。
- RTT、RTO、MSS、MTU、PMTUD。
- TIME_WAIT、CLOSE_WAIT、Keepalive。
- NAT、端口耗尽、连接跟踪。

## HTTP 与 TLS
- HTTP/1.1 持久连接、管线化、分块传输。
- HTTP/2 二进制分帧、流、多路复用、HPACK。
- HTTP/3 与 QUIC 的关系。
- TLS 1.2/1.3 握手、证书验证、会话恢复。
- Range、缓存语义、状态码和代理行为。

## QUIC
- UDP 上的可靠传输。
- Stream 与 Connection ID。
- Packet Number、ACK、丢包检测。
- 拥塞控制与流量控制。
- TLS 1.3 集成、连接建立与 0-RTT 风险。
- 连接迁移与 NAT rebinding。
- QUIC 解决的队头阻塞范围及其边界。

## 网络诊断
- ping、traceroute/mtr、dig、curl。
- ss、ip、tcpdump、Wireshark。
- ethtool、iperf3。
- 丢包、重传、RTT、带宽和 MTU 排查。

## 自测问题

1. TCP 如何保证可靠、有序传输？
2. 流量控制和拥塞控制的区别是什么？
3. TIME_WAIT 为什么存在？CLOSE_WAIT 持续增长通常意味着什么？
4. HTTP/2 为什么仍可能出现队头阻塞？
5. QUIC 的多路复用与连接迁移如何实现？

## 课程

- [第二十课：网络基础与 TCP/IP 协议栈](lesson-20-network-fundamentals-tcp-ip.md)：建立网络分层、封装解封装、MAC/IP/端口、交换路由、TCP/UDP、MTU/MSS、NAT 和基础网络诊断的完整模型。
- [第二十一课：TCP 连接管理与可靠传输](lesson-21-tcp-connection-management-reliable-transport.md)：三次握手、连接队列、SYN Flood、四次挥手、TCP 状态机、TIME_WAIT、序列号、ACK、重传、SACK、RST 与高并发连接治理。
- [第二十二课：TCP 流量控制、拥塞控制与性能](lesson-22-tcp-flow-control-congestion-control-performance.md)：接收窗口、滑动窗口、零窗口、BDP、慢启动、拥塞避免、Reno/CUBIC/BBR、Linux 观测与链路性能诊断。
- [第二十三课：HTTP/1.1、HTTP/2 与代理缓存](lesson-23-http1-http2-proxy-cache.md)：HTTP/1.1 持久连接与队头阻塞、HTTP/2 二进制分帧/多路复用/HPACK、代理转发、缓存语义、Cache Key、Vary 与 CDN 回源治理。
- [第二十四课：TLS 握手、证书与 HTTPS](lesson-24-tls-handshake-certificates-https.md)：TLS 1.2/1.3 握手、ECDHE 与前向保密、证书链验证、0-RTT、会话恢复、SNI/ALPN、CDN 证书生命周期与故障排查。
- [第二十五课：HTTP/3 与 QUIC](lesson-25-http3-quic-transport-and-deployment.md)：QUIC 可靠传输、流级多路复用、TLS 1.3、连接迁移、QPACK、拥塞控制、CDN 部署与弱网诊断。
- [第二十六课：Linux 网络 IO 与 Socket 编程](lesson-26-linux-network-io-and-socket-programming.md)：掌握 Socket 生命周期、五种 IO 模型、select/poll/epoll、LT/ET、Reactor/Proactor、Linux TCP 收发路径、Go netpoll 与高并发连接治理。
- [第二十七课：Linux 网络诊断、抓包与性能实战](lesson-27-linux-network-diagnostics-packet-capture-performance.md)：掌握分层排障、ip/ss/nstat/tcpdump/Wireshark/ethtool/iperf3，定位建连超时、重传、吞吐低、MTU 和 CDN 回源问题。
