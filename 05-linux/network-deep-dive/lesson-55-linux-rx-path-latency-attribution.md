# 网络深度专项第 55 课：Linux 网络接收路径与端到端时延归因

> 专项编号 55；独立于 05-linux 正式课程编号。

## 1. 目标与已有课程边界

核心问题：数据包已经到达网卡，为什么 Go 服务仍然迟迟没有读取或处理请求？

已有内容复用：
- 正式 Linux 第 56 课：NIC、DMA、NAPI、softirq、RSS/RPS/RFS、GRO。
- 正式 Linux 第 57 课：CPU 调度、Run Queue、NUMA、Affinity。
- 网络第 26 课：Socket、epoll、IO 模型。
- Go 第 29 课：GMP、Netpoller。
- 网络第 27 课：ss、tcpdump 与常规网络诊断。

本课只研究各层等待、CPU 迁移、队列积压，以及“数据到达”与“应用读取”之间的时间差。

## 2. 接收路径

`NIC RX → DMA → IRQ/MSI-X → NAPI poll → XDP/GRO → IP/TCP → Socket Receive Queue → epoll → Go Netpoller → Goroutine → Read`

网卡接收、内核协议处理、Socket 可读和 Goroutine 运行是不同时间节点。

| 层次 | 可能的等待或延迟 | 典型证据 |
|---|---|---|
| NIC RX Ring | descriptor 未及时回收、设备缓冲不足 | 驱动 RX missed/no-buffer 统计 |
| IRQ/NAPI | 中断合并、poll 调度延迟 | IRQ/NAPI 事件和 CPU 分布 |
| NET_RX softirq | CPU 忙、单轮 budget 用尽 | softnet_stat、softirq、time_squeeze |
| RPS backlog | 跨 CPU 转发、目标 CPU 排队 | CPU/队列分布、IPI 和 backlog |
| TCP | 乱序、缺失、重组等待 | 重传、乱序与 TCP 统计 |
| Socket Receive Queue | 应用未及时 Read | ss Recv-Q、skmem |
| epoll/Netpoller | 可读通知和任务唤醒延迟 | 内核事件与 Runtime Trace |
| Go Scheduler | Goroutine 可运行但未获得 CPU | sched_wakeup/sched_switch、Go trace |
| 应用 | 锁竞争、业务队列或慢解析 | pprof、应用埋点 |

## 3. RSS、RPS、RFS 与应用局部性

| 机制 | 决策位置 | 主要目的 |
|---|---|---|
| RSS | NIC 硬件 | 将不同 flow 分配到不同 RX Queue |
| RPS | Linux 软件 | 将协议处理分配到目标 CPU |
| RFS | Linux 软件 | 尽量让协议处理 CPU 靠近消费该连接的应用线程 |
| aRFS | NIC + 内核 | 将流量硬件分配与应用消费 CPU 关联 |

RSS 队列均衡不意味着应用 CPU 均衡。IRQ Affinity 可能将多个 RX Queue 的处理集中在一个 CPU；RPS/RFS 又会改变后续处理位置。

RFS 不是简单的绑核机制。内核需要考虑 backlog 处理进度，避免旧 CPU 未处理的数据与新 CPU 的处理发生顺序问题。

Linux 还提供 `SO_INCOMING_NAPI_ID`，可用于获得最近接收数据对应的 NAPI ID，帮助应用按接收队列局部性组织工作线程。

参考：
- <https://docs.kernel.org/networking/scaling.html>
- <https://man7.org/linux/man-pages/man7/socket.7.html>

## 4. TCP ACK 不代表应用读取

接收过程可能是：

1. NIC 收到数据。
2. Linux 完成 IP/TCP 处理。
3. 连续可交付的 TCP 数据进入 Socket 接收队列。
4. TCP 发送 ACK。
5. Go Netpoller 获得可读事件。
6. Goroutine 被标记为 runnable。
7. Scheduler 选择任务执行。
8. Goroutine 调用 Read，数据复制/交付到用户态。
9. 应用解析并处理请求。

因此，TCP ACK 不表示 Go 已经 Read，也不表示 HTTP 请求已经被处理。

### Recv-Q 与 skmem

```bash
ss -tinm
```

对于已建立 TCP Socket：
- Recv-Q：已进入接收路径但尚未被应用读取的数据量。
- skmem：Socket 内存占用状态。
- rcv_space：TCP 接收空间相关状态，不等同于当前 Recv-Q。
- rwin：接收窗口相关状态，不等同于应用队列长度。

Recv-Q 持续增长，通常先提示应用读取或消费速度不足，不应直接认定网络丢包。

## 5. 接收缓存调优边界

TCP 接收缓存涉及：
- `tcp_rmem`：最小、默认和自动调优上限。
- `tcp_moderate_rcvbuf`：TCP 接收缓存自动调优。
- `SO_RCVBUF`：应用设置单个 Socket 的接收缓冲区。

应用通过 `SO_RCVBUF` 显式设置时，会影响 TCP 自动调优行为。不要看到 Recv-Q 增长就直接增大 Socket 缓冲区；缓冲区可以吸收短突发，但不能修复持续消费能力不足。

参考：
- <https://docs.kernel.org/networking/ip-sysctl.html>
- <https://man7.org/linux/man-pages/man7/socket.7.html>

## 6. Go Netpoller 与调度延迟

Go 网络读取在非阻塞 Socket 上与 Runtime Netpoller 协作。概念流程：
1. Goroutine 调用 Read。
2. Socket 暂时不可读时，Goroutine 被挂起并等待 FD 就绪。
3. epoll 报告可读。
4. Runtime 将相应 Goroutine 标记为 runnable。
5. Scheduler 选择 P/M 执行该 Goroutine。
6. Goroutine 恢复并继续 Read。

定义：

[
D_{	ext{scheduler}}=T_{	ext{G开始运行}}-T_{	ext{G被标记可运行}}
]

CPU 竞争、CPU quota throttling、Run Queue 积压都会使这一时间增大。

因此 Socket 已经可读，不代表 Goroutine 会立即执行。

参考：
- Go runtime netpoll：<https://github.com/golang/go/tree/master/src/runtime>
- Go diagnostics：<https://go.dev/doc/diagnostics>

## 7. 时延分解模型

| 时间点 | 事件 |
|---|---|
| T0 | NIC RX Hardware Timestamp |
| T1 | 驱动/NAPI 处理 |
| T2 | 网络栈接收处理 |
| T3 | TCP 数据进入 Socket 接收路径 |
| T4 | Socket 可读通知 |
| T5 | Goroutine 被标记 runnable |
| T6 | Goroutine 获得 CPU |
| T7 | Go 开始 Read |
| T8 | 应用解析完成 |

[
D_{	ext{RX}}=T_1-T_0
]

[
D_{	ext{kernel}}=T_3-T_1
]

[
D_{	ext{wakeup}}=T_5-T_3
]

[
D_{	ext{scheduler}}=T_6-T_5
]

[
D_{	ext{read}}=T_7-T_6
]

[
D_{	ext{parse}}=T_8-T_7
]

这是诊断模型，不是每个内核默认都会提供的统一时间戳序列。必须组合硬件时间戳、Tracepoint/eBPF、Runtime Trace 和应用埋点。

GRO 可能把多个线上包聚合为一个 skb，TCP 又是字节流；不能强行将一个网卡帧、一个 skb、一次 Socket Read 和一个 HTTP 请求一一对应。

## 8. 诊断命令

```bash
# 网卡统计和队列
ethtool -S eth0
ethtool -l eth0
ethtool -x eth0

# 中断和软中断
cat /proc/interrupts
cat /proc/softirqs
cat /proc/net/softnet_stat

# Socket 队列和内存
ss -tinm

# TCP/UDP 统计
nstat -az
```

重点区分：
- processed：处理的网络包统计。
- dropped：软件网络处理路径丢包统计。
- time_squeeze：单轮处理受预算/时间限制的次数，不等于丢包数。

具体字段需核对目标内核版本。

## 9. Busy Polling

Linux 支持 `SO_BUSY_POLL`、`net.core.busy_poll`、`net.core.busy_read` 等 Busy Polling 机制。

它让应用或 epoll 等待路径主动进行网络轮询，有机会减少等待中断和常规调度的延迟，但会消耗额外 CPU。

适用前提：
- 已证明接收调度等待是主要瓶颈。
- NIC/NAPI 能力满足要求。
- CPU 资源充足。
- 有隔离环境和对照实验。

普通 CDN HTTP 服务不应默认开启全局 Busy Polling。

参考：<https://docs.kernel.org/networking/napi.html>

## 10. 综合案例

模拟观测：

| 指标 | 正常 | 异常 |
|---|---:|---:|
| TCP RTT | 18ms | 19ms |
| Socket Recv-Q P99 | 8KB | 1.8MB |
| 请求 P99 | 25ms | 180ms |
| CPU 总使用率 | 55% | 62% |
| CPU 7 使用率 | 60% | 99% |

定位顺序：
1. RTT 稳定，暂不优先归因外部链路。
2. Recv-Q 增长，说明应用消费不够及时。
3. 查看 RX Queue、IRQ、RPS/RFS 和 CPU 亲和性。
4. 检查 Go Runtime Trace，区分 Goroutine 阻塞与 runnable 等待 CPU。
5. 检查锁竞争和业务队列。
6. 在同流量条件下做单变量调优。

## 11. 面试验收

1. TCP ACK 是否表示应用已经读取数据？
2. RSS、RPS 和 RFS 的区别是什么？
3. 为什么 CPU 越多不一定意味着接收时延越低？
4. Recv-Q 增长但 CPU 总利用率不高，如何排查？
5. epoll 已经可读，为什么请求 P99 仍然可能很高？
6. 为什么不能仅通过增大 tcp_rmem 或 SO_RCVBUF 解决延迟？

