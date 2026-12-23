# Linux 网络深度专项补充

本目录是网络专项连续补充课，**独立于 05-linux 正式课程编号**。例如，正式 Linux 第 54–58 课仍分别对应虚拟内存、文件系统、网卡、CPU 调度和 Buddy/SLUB；本目录的第 54–58 课不能替换或覆盖正式课程。

## 学习顺序

1. [第54课：Linux TCP 发送路径与排队时延归因](lesson-54-tcp-egress-queueing-delay-attribution.md)：SO_TIMESTAMPING、TCP_INFO、qdisc、pacing 和跨时钟域边界。
2. [第55课：Linux 网络接收路径与端到端时延归因](lesson-55-linux-rx-path-latency-attribution.md)：NIC/NAPI、Softnet、TCP Receive Queue、epoll、Go Netpoller 与 Goroutine 调度。
3. [第56课：Linux 网络丢包定位与队列故障归因](lesson-56-linux-network-drop-queue-attribution.md)：NIC、softnet、XDP/TC、协议栈、Socket 丢弃口径和 Drop Reason。
4. [第57课：eBPF 网络全链路追踪实战](lesson-57-ebpf-network-end-to-end-tracing.md)：Socket Cookie、Flow Key、skb 生命周期、Hook、Map、Ring Buffer 和应用关联。
5. [第58课：CDN Edge 网络性能基准测试与瓶颈验证](lesson-58-cdn-edge-network-benchmarking.md)：PPS、带宽、单流/多流、负载下 P99、netem 和可复现测试报告。

## 综合演练

- [CDN Edge 综合演练：网络 P99 从 30ms 飙升到 210ms](cdn-edge-network-p99-incident-drill.md)：从 IRQ Affinity 配置异常出发，完成 NIC、Softirq、Softnet、业务 P99 证据链、修复和 A/B 验收。

## 与已有课程的边界

- 正式 Linux 第 56 课负责 NIC、NAPI、RSS/RPS/RFS 和高 PPS 基础机制；本专项深入发送/接收时延、丢包原因和跨层关联。
- 正式 Linux 第 59–61 课负责主机综合诊断、事故案例与 Go/Java 联动排障；本专项聚焦网络数据面时间线和观测技术。
- 正式 Linux 第 62 课负责通用容量建模与压测；本专项聚焦网络流量发生、PPS、队列与负载下时延基准。
- 面试题库已有的通用丢包题仍然有效，本专项补充更细粒度的时间戳、事件关联和网络性能测量问题。

## 学习验收

完成后应能够：
- 把 TX/RX 路径拆分为可观测阶段，并说明时间戳语义。
- 区分主动 pacing 等待、队列积压、网络传播和应用调度等待。
- 按 NIC、Softnet、过滤器、协议栈、Socket 和应用层定位丢包/积压。
- 设计不依赖单一 skb 指针或五元组的事件关联方法。
- 在可控环境中测量带宽、PPS、Goodput、P99 和容量拐点。
- 对生产调优进行单变量 Canary、同负载 A/B、长稳测试和可回滚验收。

> 所有综合演练数字均为教学模拟数据；不能将其表述为真实生产测量结果。
