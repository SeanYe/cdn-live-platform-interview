# 网络深度专项第 57 课：eBPF 网络全链路追踪实战

> 专项编号 57；eBPF 基础复用 Linux 正式课程与既有专项，不重复介绍 Verifier、Map 和 CO-RE 入门。

## 1. 目标

把一条网络流量经过 NIC、内核协议栈、Socket、qdisc 和应用的多个事件关联起来，形成可解释的时间线。

本课重点：
- 选择追踪对象和标识。
- 探针布置。
- 事件关联与生命周期。
- Map / Ring Buffer 数据设计。
- 内核与 Go Trace 关联。
- 生产性能与数据质量控制。

## 2. 为什么全链路关联困难

1. skb 并非始终不变：可能被 clone、分段、聚合、重定向或释放。
2. XDP 发生在普通 skb 路径之前。
3. TCP 是字节流：一次 send 不等于一个 packet，一个 packet 也不等于一个应用 request。
4. 五元组可能受 NAT、端口复用和 network namespace 影响。
5. PID/TID 在 softirq 等上下文中不一定是网络流量所属应用。

因此不能期待一个 Packet ID 贯穿所有层。

## 3. 多层追踪标识

| 标识 | 生命周期 | 作用 | 限制 |
|---|---|---|---|
| Workload ID | 工作负载生命周期 | cgroup、容器或服务归属 | 事件上下文不一定有应用 PID |
| Socket Cookie | Socket 生命周期 | 连接级关联 | 无 Socket 的早期包可能没有 |
| Flow Key | 观察窗口 | 五元组、协议、网络命名空间 | NAT、端口复用会改变身份 |
| skb Address | skb 对象生命周期 | 局部事件关联 | 释放后可复用，GRO/GSO 会改变对象关系 |
| Trace ID | 业务请求生命周期 | HTTP/RPC/消息级请求 | 内核网络层通常不可直接识别 |

推荐 Flow Key：

```c
struct flow_key {
    __u64 netns_cookie;
    __u8  src_ip[16];
    __u8  dst_ip[16];
    __u16 src_port;
    __u16 dst_port;
    __u8  protocol;
    __u8  family;
};
```

IPv4 可映射到固定长度地址字段，并通过 family 区分。需要记录方向。NAT 前后要分别记录映射，不应假设五元组全程不变。

Linux 提供 `bpf_get_socket_cookie()`，可在支持该 helper 的程序类型和上下文中获取 Socket Cookie。无关联 Socket 时可能返回 0，不能强行建立连接映射。

参考：
- <https://docs.ebpf.io/linux/helper-function/bpf_get_socket_cookie/>
- <https://docs.kernel.org/bpf/>

## 4. Hook 选择

| 位置 | Hook | 目标 |
|---|---|---|
| XDP | XDP Program | 早期 RX、Drop、Redirect |
| TC | TC/TCX BPF | skb 入口/出口路径观察 |
| NAPI | Tracepoint | poll 工作量与 CPU |
| GRO | Tracepoint | 接收聚合路径 |
| TCP | TCP Tracepoint | 重传、状态、TCP 处理 |
| Socket | Socket/cgroup Hook | 连接与工作负载关联 |
| qdisc | qdisc Tracepoint | enqueue/dequeue |
| skb 释放 | skb:kfree_skb | Drop Location/Reason |
| 调度 | sched Tracepoint | wakeup 到 switch 延迟 |
| Go 用户态 | Uprobe、USDT 或应用埋点 | 请求处理阶段 |

优先 Tracepoint；需要函数入口/出口语义可评估 Fentry/Fexit；缺少适合 Hook 时再评估 Kprobe。

检查目标系统：

```bash
uname -r
ls -l /sys/kernel/btf/vmlinux

cat /sys/kernel/tracing/available_events   | grep -E 'napi|net|tcp|sock|skb|qdisc|sched'

cat /sys/kernel/tracing/events/skb/kfree_skb/format
sudo bpftool feature probe kernel
```

实际字段和支持能力必须检查运行内核，不能硬编码其他版本的 Tracepoint 字段。

参考：
- <https://docs.kernel.org/bpf/libbpf/program_types.html>
- <https://docs.kernel.org/trace/events.html>

## 5. 事件模型

统一事件可包含：

```c
struct net_event {
    __u64 ts_ns;
    __u64 socket_cookie;
    __u64 netns_cookie;
    __u64 cgroup_id;
    __u64 skb_addr;

    __u32 pid;
    __u32 tid;
    __u32 ifindex;
    __u32 cpu;
    __u32 queue_id;
    __u32 event_type;
    __u32 drop_reason;
    __u32 packet_len;

    __u8 protocol;
    __u8 direction;
};
```

这是逻辑数据模型，不代表每个 Hook 都能提供全部字段。每个程序只应填写当前上下文真实可获得的数据。

对 TCP 可在支持的 Hook 记录 seq/end_seq 辅助关联字节范围，但这不是永久 Packet ID。重传、GSO 和 GRO 会改变报文组织形式。

## 6. Map 与 Ring Buffer

建议结构：

1. Connection Map：Socket Cookie → 五元组、cgroup、状态和连接时间。
2. Inflight Map：skb 地址 + stage → 时间戳和设备信息，仅作短生命周期关联。
3. Per-CPU Stats：包数、字节数、Drop、重传、延迟直方图。
4. Anomaly Ring Buffer：仅传输异常明细事件。

不要把所有网络事件都送到用户态。高频路径尽量在内核完成聚合，只输出异常或采样事件。

Ring Buffer 预留失败时可能丢事件，必须有 lost counter；用户态也要监控消费滞后。

参考：
- <https://docs.kernel.org/bpf/ringbuf.html>
- <https://docs.kernel.org/bpf/map_array.html>

## 7. skb 关联生命周期

qdisc enqueue → 记录 skbaddr、时间戳 → qdisc dequeue → 查找开始时间 → 计算延迟 → 删除记录。

必须处理：
- 配对事件缺失。
- skb 被释放或地址复用。
- clone、GRO/GSO 和设备重定向。
- Map 满、过期清理和更新失败。

skb 地址只能在短时间局部阶段使用，不应成为持久追踪身份。

## 8. Go 应用关联

Kernel Plane 可观察：
- Socket Cookie、五元组、TCP 状态、重传、Socket 队列、调度事件。

Application Plane 可观察：
- Trace ID、Span ID、HTTP Route、HTTP/2 Stream ID、业务阶段。

连接级关联：

`Socket Cookie → Connection Metadata`

请求级关联：

`Trace ID / Span ID / Stream ID → Application Processing`

HTTP/1.1 Keep-Alive 可以在同一连接上先后处理多个请求；HTTP/2 多个 Stream 共享一个 TCP Socket；QUIC 多个 Stream 共享一个 QUIC Connection。Socket Cookie 不能替代 Request/Stream ID。

TLS/HTTP2/QUIC 的应用语义通常不能只靠网络层 eBPF 还原。

### 时钟域

eBPF 内核时间、Go 日志墙上时间、跨节点 Trace 时间戳不能未经校准直接相减。优先在同一时钟域测量；跨时钟域应校准并记录误差。无法可靠对齐时只做顺序或统计关联，不伪造单向时延。

## 9. 生产 Agent 架构

```text
Feature Discovery
       |
eBPF Loader / Programs
       |
Maps + Ring Buffer
       |
User-space Collector
       |
Correlation / Aggregation
       |
Metrics + Logs + Traces
       |
CDN Control Plane
```

常驻轻量观测：
- 每 CPU 统计。
- 连接级计数。
- 低基数延迟直方图。

异常追踪：
- 指定设备、cgroup、Socket 或流量范围。
- 限时打开详细事件。

临时深度诊断：
- 短时间启用更多 Tracepoint/Fentry/Kprobe。
- 明确采样率和停止条件。

## 10. 自监控

至少记录：
- BPF Map 更新失败。
- Map 容量、淘汰与过期清理数。
- Ring Buffer reserve 失败。
- 用户态消费积压。
- 事件解码失败。
- 关联成功/失败/过期数量。
- Hook 调用频率。
- Agent CPU/内存开销。

指标避免把五元组、Socket Cookie、Trace ID 作为 Prometheus Label。高基数信息留在受控日志或 Trace 明细。

## 11. 最小实验路线

### 实验 A：能力发现

```bash
uname -r
bpftool feature probe kernel
cat /sys/kernel/tracing/available_events | grep -E 'skb|tcp|sock|qdisc|sched'
```

验收：记录可用 Hook 和字段，不假设所有生产内核一致。

### 实验 B：Drop Reason 采集

在确认 format 字段存在后，短时间观察：

```bash
sudo perf record -a -e skb:kfree_skb -- sleep 10
sudo perf script
```

验收：按 reason/location 聚合；记录覆盖范围和事件开销。

### 实验 C：Socket 关联

连接建立时创建 Socket Cookie 元数据，状态变化时更新，连接关闭后清理。验收：
- 不同 network namespace 不误关联。
- 生命周期结束可清理。
- 关联失败有计数。
- Map 容量有上限。

### 实验 D：qdisc 局部关联

用 skb 地址关联 enqueue/dequeue，形成 Histogram；对未配对事件和过期条目计数。

## 12. 面试验收

1. skb 地址为什么不是全链路唯一标识？
2. Socket Cookie 与五元组的差异是什么？
3. 为什么不能用 PID 作为 softirq 网络流量归属？
4. 为什么不能仅靠 eBPF 识别每个 HTTP Request？
5. 为什么不能将所有事件写入 Ring Buffer？
6. 如何判断追踪 Agent 自身丢数据？
7. 如何处理 BTF/Tracepoint 在不同内核版本上的能力差异？

## 13. 掌握标准

能解释追踪标识生命周期、Hook 选择、事件关联边界、Map/Ring Buffer 设计、内核与应用关联，以及追踪系统自身的丢失和开销控制。

