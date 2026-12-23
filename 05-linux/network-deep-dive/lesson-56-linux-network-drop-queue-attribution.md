# 网络深度专项第 56 课：Linux 网络丢包定位与队列故障归因

> 专项编号 56；独立于 05-linux 正式课程编号。

## 1. 课程目标与边界

目标：判断网络数据究竟在 NIC、Driver/NAPI、Softnet、XDP/TC、IP/TCP、Socket，还是应用消费路径发生丢弃或积压。

已有内容复用：
- 正式 Linux 第 56 课：NIC/NAPI/softirq/队列基础。
- 网络第 27 课：常规网络诊断和抓包。
- 面试题 Q86、Q162、Q172：分层丢包与计数器关联。

本课深入计数器语义、丢弃原因、时间窗口和归因顺序，不重复基础定义。

## 2. 分层模型

`NIC/RX Ring → Driver/NAPI → Softnet Backlog → XDP/TC/Netfilter/IP → TCP/UDP → Socket → 应用`

另需单独识别出口 qdisc。默认 qdisc 是发送路径的调度机制；入口 TC filter 也可能主动丢弃入站数据，不能将两者混为一谈。

应用 Read 不及时通常首先表现为 Socket 队列积压；TCP 可以通过接收窗口反馈压力，UDP 没有 TCP 那样的端到端接收窗口机制，Socket 接收缓存不足时可能直接丢弃数据报。

## 3. NIC/RX Ring 层

采集：

```bash
ip -s -s link show dev eth0
ethtool -S eth0
ethtool -g eth0
ethtool -l eth0
ethtool -x eth0
```

常见统计：
- rx_packets：接口接收包统计。
- rx_errors：接收错误汇总。
- rx_crc_errors：CRC 错误。
- rx_missed_errors：设备未能将报文交给主机的统计之一，常与接收资源不足有关。
- rx_dropped：已接收但未处理等情况的汇总，细节依接口/驱动实现。
- rx_over_errors：接收 FIFO 溢出相关事件。

不同驱动统计名称和口径不完全一致，必须结合驱动文档及内核统计定义。不能仅凭相似字段名称认定口径相同。

## 4. Softnet Backlog 层

查看：

```bash
cat /proc/net/softnet_stat
cat /proc/softirqs
cat /proc/interrupts
mpstat -P ALL 1
```

常见 `/proc/net/softnet_stat` 字段：
- processed：该 CPU 处理网络包的统计。
- dropped：软件网络接收路径丢弃统计。
- time_squeeze：处理轮次受到时间或 budget 限制的次数，提示仍有工作待处理，不等于丢包数。

该文件字段布局与内核版本相关，脚本解析前应检查目标版本源码/文档。

关联观察：
- 每 CPU dropped 是否集中。
- NET_RX softirq 是否集中。
- RX IRQ 是否集中。
- RPS CPU Map 是否合理。
- CPU 是否饱和或存在 quota throttling。
- time_squeeze 与流量峰值是否同步。

不要一看到 time_squeeze 增长就增大 netdev_max_backlog。若处理速率长期低于到达速率，增大队列只是推迟丢包并增加等待时间。

## 5. XDP、TC、Netfilter 与协议栈主动丢弃

有些丢包是策略行为，不是性能过载：

| 路径 | 示例 |
|---|---|
| XDP | XDP_DROP |
| TC ingress | classifier/action drop |
| Netfilter | 防火墙规则 DROP |
| IP | 路由、协议或分片处理问题 |
| TCP/UDP | 校验、连接状态或协议约束 |

检查：

```bash
ip -details link show dev eth0
bpftool net

tc -s filter show dev eth0 ingress
tc -s filter show dev eth0 egress

nft list ruleset
```

这些组件的统计应和驱动统计分开解释。规则计数器增长可能是预期的安全策略执行。

## 6. TCP、UDP 与 Socket

### TCP

已连接 Socket 可查看：

```bash
ss -tinm
nstat -az
```

关注：
- Recv-Q：已到达 Socket 接收路径但应用尚未读取的数据。
- skmem 的接收内存与缓冲区上限。
- TCP 重传、接收窗口和 Zero Window 相关状态。
- Socket drop 统计（以当前 ss/iproute2 显示语义为准）。

Recv-Q 增长不等于已经丢包，它首先表示用户态消费不及时。

### UDP

UDP 没有 TCP 接收窗口流量控制。接收队列满时，数据报可能被丢弃。

检查：

```bash
nstat -az | grep -E 'Udp|Rcvbuf'
ss -u -a -m
```

可以考虑在应用 Socket 上启用 `SO_RXQ_OVFL`，通过接收 ancillary data 获取 Socket 自创建以来的 32 位丢包计数。应用需计算相邻样本增量，并处理计数回绕。

参考：
- <https://man7.org/linux/man-pages/man7/socket.7.html>
- <https://man7.org/linux/man-pages/man8/ss.8.html>

## 7. 不同层 dropped 为什么不能相加

假设同一时间窗口内：
- rx_dropped 增加 1000。
- softnet dropped 增加 800。
- UDP RcvbufErrors 增加 500。
- Socket drop 增加 300。

不能宣称总共丢了 2600 个包。原因：
1. 统计对象不同：接口级、CPU 级、协议级、Socket 级。
2. 统计时点不同。
3. 部分指标可能有包含或重叠关系。
4. 有些是事件计数，不是包计数。
5. 统计范围可能不完全匹配同一批流量。

正确方法是按统一时间窗口比较增量，再结合报文路径与丢弃位置确定归因，不能对累计值简单求和。

参考：<https://docs.kernel.org/networking/statistics.html>

## 8. skb Drop Reason

如果目标内核提供相应字段，可观察：

```bash
cat /sys/kernel/tracing/events/skb/kfree_skb/format
```

短时间采集：

```bash
sudo perf record -a -e skb:kfree_skb -- sleep 10
sudo perf script
```

也可考虑：

```bash
sudo dropwatch -l kas
```

Linux 的 `skb:kfree_skb` Tracepoint 能提供释放位置和丢弃原因等信息，但具体字段及覆盖范围取决于目标内核版本与具体调用路径。

注意：
- 并非所有丢包路径都有完善 Drop Reason。
- 事件高频时追踪成本可能很高。
- 需要限制时间、设备、流量或采样范围。
- 不能将没有捕获到事件解释成没有丢包。

参考：
- <https://docs.kernel.org/trace/events.html>
- <https://docs.kernel.org/networking/>

## 9. 生产排障顺序

```text
业务症状：超时、重传、P99、UDP 丢包
        |
        v
NIC / Driver 统计
        |
        +-- 增长：检查 RX Ring、队列、IRQ/NAPI
        |
        v
Softnet / NET_RX
        |
        +-- dropped：检查 backlog 与 CPU 分布
        +-- time_squeeze：检查 budget 与处理压力
        |
        v
XDP / TC / Netfilter / IP
        |
        v
TCP / UDP / Socket
        |
        +-- TCP：窗口、重传、Recv-Q
        +-- UDP：RcvbufErrors、SO_RXQ_OVFL
        |
        v
应用消费：Read、Worker Queue、锁、CPU 调度
```

采集命令：

```bash
ip -s -s link show dev eth0
ethtool -S eth0
cat /proc/interrupts
cat /proc/softirqs
cat /proc/net/softnet_stat
nstat -az
ss -tinm
tc -s -d qdisc show dev eth0
tc -s filter show dev eth0 ingress
tc -s filter show dev eth0 egress
```

必须采集故障前后快照比较增量，并记录接口重置、驱动重载和计数器清零等事件。

## 10. 面试验收

1. NIC RX missed 与 softnet dropped 有何区别？
2. time_squeeze 是否等于丢包？
3. 为什么不同层 dropped 不能相加？
4. TCP 与 UDP 接收队列满的行为有哪些差异？
5. 如何确认丢包是 XDP/TC 策略丢弃，而非硬件过载？
6. 如何用 skb:kfree_skb 帮助定位 Drop Reason？
7. qdisc dropped 为什么不能直接解释成 RX dropped？

## 11. 掌握标准

- 能解释 NIC、softnet、协议栈、Socket 丢弃的边界。
- 能按统一时间窗口分析计数器增量。
- 能区分丢包、排队和应用消费不足。
- 能用 Drop Reason 辅助定位并说明覆盖范围。
- 能提出单变量、可回滚的修复实验。

