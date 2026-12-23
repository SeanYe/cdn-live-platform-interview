# 网络深度专项第 58 课：CDN Edge 网络性能基准测试与瓶颈验证

> 专项编号 58；独立于 05-linux 正式课程编号。

## 1. 目标与边界

本课回答：如何证明网卡、内核、TCP、qdisc 或 Go 服务调优真的有效？

与既有课程边界：
- 网络第 27 课已有基础 iperf3。
- Linux 正式第 56 课已有 NIC 队列和高 PPS 实验。
- Linux 正式第 62 课已有通用 Go/Java 容量建模与压测。
- 本课聚焦网络数据面流量模型、负载下延迟、测量误差与性能验收。

## 2. 不同测试目标

| 目标 | 指标 | 回答问题 |
|---|---|---|
| 带宽吞吐 | Gbps | 最大传输速率 |
| 包处理能力 | Mpps | 每秒处理包数 |
| 连接能力 | 建连速率、并发连接 | 连接生命周期容量 |
| 单流性能 | 单连接 Goodput、RTT | 单 Flow 性能 |
| 时延 | P50/P95/P99/P99.9、Jitter | 负载下尾延迟 |
| 稳定性 | Drop、Retransmit、错误率 | 长时间是否稳定 |

不能只测峰值带宽。相同 Gbps 下，小包需要更多包处理次数，可能先触发 CPU/PPS 瓶颈。

## 3. PPS 估算

以 10Gbps Ethernet 为例：

[
PPS=rac{R}{8	imes(L+H)}
]

其中 R 是链路 bit/s，L 是帧长度，H 是线上额外开销。按帧含 FCS、不含 8B Preamble/SFD 和 12B IFG 估算：

| 帧大小 | 10Gbps 线速 PPS（约） |
|---|---:|
| 64B | 14.88 Mpps |
| 128B | 8.45 Mpps |
| 256B | 4.53 Mpps |
| 512B | 2.35 Mpps |
| 1024B | 1.20 Mpps |
| 1518B | 0.81 Mpps |

实际还受 VLAN、隧道封装和帧定义影响。测试报告必须写明包长口径。

## 4. 推荐拓扑

`Traffic Generator → DUT（CDN Edge）→ Receiver/Origin`

旁路采集：
- 交换机端口统计。
- NIC 硬件计数器。
- CPU/NUMA。
- eBPF。
- TCP/Socket 统计。
- Go 服务指标。

尽量让 Generator 与 DUT 分离。若发生器自身 CPU 已饱和，则测试不能代表 DUT 的最大性能。双机测试时也需要隔离发送/接收 CPU、核实网卡队列和 NUMA 位置。

环境采集：

```bash
lscpu
numactl --hardware
ethtool -i eth0
ethtool -l eth0
ethtool -x eth0
cat /sys/class/net/eth0/device/numa_node
cat /proc/interrupts
```

## 5. 流量测试矩阵

| 维度 | 推荐组合 |
|---|---|
| 包大小 | 64、128、256、512、1024、1518B |
| Flow 数 | 1、8、32、128、1024 |
| 协议 | TCP、UDP |
| 方向 | RX、TX、双向 |
| 负载 | 30%、50%、70%、85%、95%、接近饱和 |
| 模式 | 恒定、突发、阶梯、长稳 |
| 连接 | 长连接、短连接、高建连速率 |
| 故障条件 | 延迟、抖动、丢包、限速 |

无需穷举所有组合，按业务流量画像选出代表性矩阵。

## 6. 工具选型

| 工具 | 适用问题 |
|---|---|
| iperf3 | TCP/UDP 吞吐、单流/多流、反向测试 |
| pktgen | Linux 内核侧包发送和 PPS |
| TRex | 高性能、多 Stream、Stateless/Stateful 流量生成 |
| sockperf | 低延迟与负载下延迟 |
| tc netem | 延迟、抖动、丢包、重复、损坏、乱序 |
| wrk/vegeta | HTTP 应用层请求负载 |
| perf/eBPF | CPU 周期、内核处理和排队分析 |

参考：
- iperf3：<https://software.es.net/iperf/>
- pktgen：<https://docs.kernel.org/networking/pktgen.html>
- TRex：<https://trex-tgn.cisco.com/>
- sockperf：<https://github.com/Mellanox/sockperf>
- tc-netem：<https://man7.org/linux/man-pages/man8/tc-netem.8.html>

## 7. 实验 A：TCP 单流、多流和方向

接收端：

```bash
iperf3 -s
```

发送端：

```bash
# 单流
iperf3 -c 192.0.2.20 -P 1 -t 60 -J

# 8 个并行流
iperf3 -c 192.0.2.20 -P 8 -t 60 -J

# 反向测试
iperf3 -c 192.0.2.20 -P 8 -t 60 -R -J
```

如果单流明显低于多流，检查：
- 单流 cwnd/BDP。
- Flow 的 RSS/CPU 位置。
- 单连接协议栈成本。
- 发生器/接收器单核瓶颈。
- 应用供数能力。

iperf3 新版本可能为并行 Stream 使用多个线程，发生器资源消耗会随测试配置变化。必须记录工具版本和发生器 CPU。

## 8. 实验 B：高 PPS

pktgen 适合构造内核侧发送流量，但不是完整的 TCP/HTTP 应用测试。TRex 可以生成多 Stream 流量，适合更复杂的网络测试。

测试：
- 64B 小包。
- 256B 中小包。
- 1518B 大包。
- 单 Flow 与多 Flow。
- 双向负载。
- 突发流量。

每包 CPU 成本：

[
Cycles/Packet=rac{	ext{CPU Cycles}}{	ext{Processed Packets}}
]

分子与分母必须来自相同 CPU 范围和时间窗口。不能用整机所有 CPU cycles 除以单网卡接收包数。

## 9. 实验 C：负载下 P99

必须同时测量：
- P50/P95/P99/P99.9（样本足够时）。
- Maximum。
- Jitter。
- Drop。
- Goodput。

不要只测空载 RTT。持续流量下的 P99 才能暴露 Bufferbloat、qdisc 积压、调度延迟等问题。

单向时延需要时钟同步；RTT/2 仅在路径对称等条件下作为近似，不是精确单向时延。

## 10. 实验 D：网络故障模拟

```bash
# 固定延迟
sudo tc qdisc add dev eth0 root netem delay 20ms

# 延迟和抖动
sudo tc qdisc change dev eth0 root netem \
  delay 20ms 5ms distribution normal

# 随机丢包
sudo tc qdisc change dev eth0 root netem loss 0.1%

# 清理
sudo tc qdisc del dev eth0 root
```

上述 root qdisc 会影响指定接口的出口流量，只能在隔离实验环境执行。

TCP 测试中，netem 施加位置影响测量结果。要模拟对端到本机的接收路径，可评估通过 IFB 将 ingress 流量重定向到 netem 的方式。不要将发送端出口模拟结果无条件当成接收端所见延迟。

## 11. 容量拐点

典型表现：
- 吞吐随 offered load 增长。
- 达到某个点后吞吐趋于平台期。
- P99 随负载继续上升。
- 可能伴随 Drop、Retransmit、队列积压或 CPU 饱和。

生产容量不等于峰值吞吐。应选择 P99、错误率、丢包和资源仍满足 SLO 时的安全运行区间，并保留故障冗余。

## 12. 结果判断

| 现象 | 优先排查 |
|---|---|
| 单流低、多流高 | 单流窗口、单核、单队列、应用供数 |
| 小包 PPS 低、大包吞吐正常 | 每包 CPU、IRQ、NAPI、协议栈 |
| 吞吐正常、P99 急升 | qdisc、Socket 队列、调度 |
| 单 RX Queue 热点 | RSS Hash、IRQ、RPS |
| Generator CPU 100% | 发生器瓶颈，测试无效 |
| DUT CPU 饱和、吞吐平台期 | DUT 处理能力边界 |
| UDP Drop 和 TCP Retransmit 增长 | 需要双端和分层证据确定位置 |

关闭 GRO/TSO 可以作为独立对照组，但它改变 CPU 成本和包处理粒度，不能代表生产默认配置。

## 13. 报告模板

记录：
- CPU、NUMA、NIC、驱动、内核版本。
- 链路速率、MTU、拓扑、交换机。
- RSS、IRQ、RPS、GRO/GSO/TSO、qdisc。
- 流量协议、包长、Flow 数、方向和 offered load。
- TX/RX Gbps、PPS、Goodput、Drop。
- P50/P95/P99/P99.9、Jitter。
- CPU、Cycles/Packet、softirq、重传和队列。
- 容量拐点、瓶颈假设、实验结果和局限。

每组测试需记录环境快照、预热、持续时间、重复次数、原始数据和测试端自身 CPU。优化前后必须固定流量模型，采用单变量 A/B 对照。

## 14. 面试验收

1. 为什么 10Gbps 不代表 14.88Mpps 的小包处理能力一定可达？
2. 为什么单流与多流 iperf3 结果可能差异很大？
3. 如何证明流量发生器没有成为瓶颈？
4. 如何同时测吞吐、丢包与 P99？
5. 为什么 netem 的施加位置会影响 TCP 实验？
6. 为什么增大 TX Ring 可能提高测试吞吐，却恶化 P99？
7. 如何定义安全容量而非峰值容量？

