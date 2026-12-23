# 网络深度专项第 54 课：Linux TCP 发送路径与排队时延归因

> 专项编号 54；本系列独立于 05-linux 的正式课程编号。正式 Linux 第 54 课仍是虚拟内存与 Page Cache。

## 1. 目标与边界

本课解决 CDN Edge 出现 RTT、首包延迟或 P99 抖动时，如何判断时间消耗在应用、TCP/IP 协议栈、qdisc、驱动、网卡还是外部链路。

已有知识复用：
- 03-network 第 22 课：TCP 流量控制、拥塞控制、BDP。
- 05-linux 第 56 课：NIC TX、qdisc、驱动队列。
- 网络深度专项第 53 课：TCP Pacing、FQ、FQ-CoDel、TBF/HTB。
- eBPF 基础复用第 45 课。

本课不重复协议定义，而关注跨层时间点、时间戳语义和关联边界。

## 2. 发送路径时间模型

典型发送路径：

`应用 sendmsg → TCP/IP → qdisc → netdev/driver → NIC TX ring → 物理链路`

可用以下时间点建立诊断模型：

| 时间点 | 观测点 | 说明 |
|---|---|---|
| T0 | 应用调用 sendmsg 前 | 应用开始提交数据 |
| T1 | TX_SCHED | 数据进入设备调度前的时间戳 |
| T2 | TX_SOFTWARE | 软件发送时间戳，位于驱动交给设备前的发送路径位置 |
| T3 | TX_HARDWARE | 网卡硬件发送时间戳 |
| T4 | 对端 RX_HARDWARE | 对端网卡硬件接收时间戳 |
| T5 | 对端 RX_SOFTWARE | 对端软件接收时间戳 |
| T6 | 对端应用读取 | 用户态真正消费数据 |

常见差值：

[
D_{	ext{stack}}=T_1-T_0
]

[
D_{	ext{qdisc/path-to-driver}}=T_2-T_1
]

[
D_{	ext{driver/NIC}}=T_3-T_2
]

[
D_{	ext{network}}=T_4-T_3
]

这是一种诊断分解，不意味着每个内核都在同一层级提供全部时间戳，也不意味着各时间差都能无条件相减。

### 关键边界

- TX_SCHED 与 TX_SOFTWARE 的间隔可以帮助观察发送调度阶段的等待。
- TX_COMPLETION 是设备完成报告相关事件，不等于精确的线上发送时刻；设备可能批量报告完成。
- TX_ACK 反映 TCP 数据被累计确认覆盖，不表示对端应用已经处理。
- 一个 send() 不等于一个 skb 或一个线上帧；GSO/TSO、Nagle、重传和分段都会改变映射关系。
- 跨机器单向时延要求可靠的时钟同步；PHC 与系统时钟不能未经转换直接相减。

参考：
- Linux Timestamping：<https://docs.kernel.org/networking/timestamping.html>
- Linux PTP Hardware Clock：<https://docs.kernel.org/driver-api/ptp.html>

## 3. 使用 SO_TIMESTAMPING

Linux 提供 SO_TIMESTAMPING socket option，可按位请求不同时间戳：

| Flag | 作用 |
|---|---|
| SOF_TIMESTAMPING_TX_SCHED | 请求发送调度阶段时间戳 |
| SOF_TIMESTAMPING_TX_SOFTWARE | 请求软件发送时间戳 |
| SOF_TIMESTAMPING_TX_HARDWARE | 请求硬件发送时间戳 |
| SOF_TIMESTAMPING_RX_HARDWARE | 请求硬件接收时间戳 |
| SOF_TIMESTAMPING_RX_SOFTWARE | 请求软件接收时间戳 |
| SOF_TIMESTAMPING_TX_ACK | 请求 TCP 累计 ACK 相关时间戳 |

发送端时间戳通常通过 `recvmsg(..., MSG_ERRQUEUE)` 从 socket error queue 读取，控制消息使用 SCM_TIMESTAMPING。

重要实现注意：
1. 需要区分请求时间戳的标志与配置实际时间戳报告类型的标志。
2. 硬件时间戳依赖 NIC、驱动和时间戳配置支持，可用能力先用 `ethtool -T eth0` 检查。
3. 时间戳可能对应字节范围，不应以 send 调用次数直接关联报文。
4. 必须处理 error queue 消费和时间戳关联，避免将普通 socket 错误与时间戳消息混淆。

参考：
- <https://docs.kernel.org/networking/timestamping.html>
- <https://man7.org/linux/man-pages/man7/socket.7.html>

## 4. TCP_INFO：连接状态，不是逐包时间线

`getsockopt(fd, IPPROTO_TCP, TCP_INFO, ...)` 可以读取连接级 TCP 状态。也可先用：

```bash
ss -tinp
```

重点观察：
- rtt / rttvar：TCP RTT 估算及其变化程度。
- rto：重传超时状态。
- cwnd：拥塞窗口。
- bytes_acked：确认进度。
- pacing_rate / max_pacing_rate：发送 pacing 状态。
- retrans / total_retrans：重传相关统计，具体字段受内核和 iproute2 版本影响。

TCP RTT 不是纯物理传播时延。它包含发送端、网络路径、对端协议栈和 ACK 路径等因素。

因此不能仅凭 RTT 上升就归因运营商链路。

建议联合分析：
1. TCP_INFO / ss 的连接状态。
2. qdisc backlog 和 drop。
3. TX_SCHED 到 TX_SOFTWARE 的延迟分布。
4. NIC 硬件时间戳（若支持）。
5. 双端抓包与对端观测。

参考：
- <https://man7.org/linux/man-pages/man7/tcp.7.html>
- <https://man7.org/linux/man-pages/man8/ss.8.html>

## 5. qdisc 等待与 pacing 等待

qdisc enqueue 到 dequeue 的时间可帮助判断本机发送等待，但不应把全部等待都解释为拥塞。

特别是 `sch_fq`：
- 可按 Socket 组织 flow。
- 能尊重 TCP pacing。
- 使用 EDT（Earliest Departure Time）安排未来发送时刻。
- pacing 主动安排的等待时间不等于异常拥塞。

因此需要同时观察：
- TCP pacing_rate / max_pacing_rate。
- qdisc backlog、drops、overlimits。
- 实际出口吞吐与 PPS。
- 发送队列和 NIC 统计。
- TX_SCHED 到 TX_SOFTWARE 的延迟分布。

FQ 的公平性主要在其识别的 flow 层面，不等同于租户或 HTTP/2 Stream 级公平。多个 HTTP/2 Stream 共享一个 TCP Socket 时，不能期待 FQ 自动识别每个 Stream。

参考：
- <https://man7.org/linux/man-pages/man8/tc-fq.8.html>
- <https://man7.org/linux/man-pages/man8/tc.8.html>

## 6. eBPF 关联 qdisc 时间

可先确认事件存在：

```bash
cat /sys/kernel/tracing/available_events | grep -E 'qdisc|net_dev'
```

然后检查实际字段：

```bash
cat /sys/kernel/tracing/events/qdisc/qdisc_enqueue/format
cat /sys/kernel/tracing/events/qdisc/qdisc_dequeue/format
```

概念流程：

1. enqueue 时记录 skb 地址、ifindex、qdisc 标识和单调时钟时间。
2. dequeue 时用相同的局部关联键查找开始时间。
3. 计算差值并更新 Histogram。
4. 清理 Inflight Map 条目。
5. 对找不到配对事件、过期条目和 Map 满分别计数。

skb 地址仅适用于局部生命周期。clone、GSO/GRO、重定向和多设备路径可能导致对象身份变化，因此关联失败必须显式记录。

## 7. 队列积压与排队时延估算

稳定服务速率条件下，可粗估队列消化时间：

[
D_{	ext{queue}}approxrac{Q_{	ext{bytes}}	imes8}{R_{	ext{bit/s}}}
]

例如 1Gbps 出口积压 4MiB：

[
Dapproxrac{4	imes1024	imes1024	imes8}{10^9}approx33.6ms
]

这是近似值，不是请求级 P99。突发、优先级、GSO、多个 TX Queue 和 pacing 都会改变实际等待。

## 8. 生产诊断命令

```bash
# qdisc 状态和统计
tc -s -d qdisc show dev eth0

# 网卡时间戳能力
ethtool -T eth0

# 驱动统计
ethtool -S eth0

# TCP 连接状态
ss -tinm

# 主机接口统计
ip -s -s link show dev eth0
```

不要在未确认现有 qdisc 层级和生产流量影响前直接执行 `tc qdisc replace root`。

## 9. 诊断案例

假设 RTT 从 20ms 增加到 48ms，同时：
- 应用到 TX_SCHED 基本不变。
- TX_SCHED 到 TX_SOFTWARE 从 0.5ms 增长到 22ms。
- TX_SOFTWARE 到 TX_HARDWARE 基本不变。
- qdisc backlog 持续增长。

优先检查发送调度、出口竞争、pacing、带宽整形和流量突发。进一步确认 22ms 是预期 pacing 等待还是额外排队，不能直接将全部 qdisc 等待解释为拥塞。

## 10. 面试验收

1. TCP RTT 为什么不等于物理链路传播时延？
2. TX_COMPLETION 为什么不等于精确线上发送时间？
3. 如何通过 TX_SCHED 与 TX_SOFTWARE 分析本机发送排队？
4. 为什么 fq 的等待时间不一定代表拥塞？
5. 为什么跨机器硬件时间戳需要时钟同步？
6. 为什么一个 send 调用不一定对应一个线上报文？

## 11. 掌握标准

- 能解释各个 TX/RX timestamp 的位置与局限。
- 能正确使用 TCP_INFO 与 qdisc 统计。
- 能区分主动 pacing 等待与异常队列积压。
- 能设计局部 skb 关联，并处理关联失败。
- 能基于同一时间窗口组织端到端证据。

