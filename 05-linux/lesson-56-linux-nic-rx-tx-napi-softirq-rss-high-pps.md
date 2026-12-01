# 第五十六课：Linux 网卡收发路径、NAPI 与高 PPS 排障

> 学习目标：从 NIC 硬件队列追踪到 Linux 内核协议栈和应用 Socket，理解 DMA、Ring Buffer、中断、NAPI、软中断、RSS/RPS/RFS/XPS、GRO/GSO/TSO 等机制；能够定位高 PPS、软中断 CPU 不均、网卡丢包和队列拥塞。

## 1. 本课范围与边界

本课关注 Linux 主机侧网卡数据路径和 CPU/队列资源调度：

- NIC RX/TX Queue、Descriptor Ring、DMA 与中断。
- NAPI poll、硬中断与 NET_RX/NET_TX softirq。
- RSS、RPS、RFS、XPS 的分流目标和差异。
- GRO、GSO、TSO、checksum offload 的作用边界。
- qdisc、网卡队列、驱动队列与 Socket 缓冲区的关系。
- /proc/net/softnet_stat、ethtool、sar、perf 等观测方法。
- 高 PPS、突发流量、单核热点、队列丢包与网卡错误排查。

与 [03 网络协议](../03-network/README.md) 的边界：TCP/IP、拥塞控制、重传、Socket API 和协议语义仍由网络模块负责；本课解释包在主机 NIC、驱动、内核收发路径中的调度、排队、CPU 消耗和丢包位置。与 [11 云原生](../11-cloud-native/README.md) 的边界：Pod veth、CNI、Service 转发和集群网络策略归云原生模块。

## 2. 先建立端到端数据路径

### 2.1 RX 接收路径

典型硬件网卡接收路径可以抽象为：

1. 驱动为 RX Ring 准备接收 Descriptor，并将可用缓冲区地址交给设备。
2. 网卡收到帧后，通过 DMA 将数据写入主机内存中的接收缓冲区。
3. 网卡更新 Descriptor 状态，并触发中断或按中断合并策略通知 CPU。
4. 驱动中断处理程序通常调度 NAPI poll，避免每个包都执行完整中断处理。
5. NAPI poll 批量回收 Descriptor、构造或组织 skb，并交给协议栈后续处理。
6. 数据经过 Ethernet/IP/TCP 等内核处理路径，最终进入目标 Socket 接收队列。
7. 应用通过 read/recv 等接口读取数据，或由就绪通知机制获知 Socket 可读。

实际路径会因驱动、硬件卸载、XDP、虚拟化、内核版本和配置而变化。不要把上述抽象步骤理解为所有网卡完全相同的函数调用顺序。

### 2.2 TX 发送路径

1. 应用通过 send/write 等接口提交数据。
2. 内核 TCP/IP 路径组织 skb，并选择路由和输出设备。
3. 数据进入 qdisc（具体是否经过、使用何种 qdisc 取决于设备和配置）。
4. 驱动将待发送数据映射为 DMA 可访问的缓冲区，并填充 TX Descriptor。
5. 网卡 DMA 读取数据并发送。
6. 设备完成发送后更新队列状态，驱动回收 Descriptor 和相关资源。

发送系统调用返回不代表数据已从物理链路发送成功，更不代表对端已经收到或处理；协议确认语义由 TCP 等协议层负责。

## 3. NIC Queue、Ring Buffer 与 DMA

### 3.1 RX/TX Queue

现代网卡通常支持多个硬件队列。每个队列具有自己的 Descriptor Ring 和处理上下文，驱动将接收/发送工作分散到多个队列，以提高并行度。

- RX Queue：接收数据帧并将其交给主机处理。
- TX Queue：接收内核提交的待发送数据。
- Descriptor：描述缓冲区地址、长度、状态及设备所需控制信息。
- Ring：通常以环形结构管理可用和已完成的 Descriptor。

队列数量、Ring 深度、RSS 能力和中断向量数量由网卡型号、固件、驱动和系统配置共同决定。

### 3.2 DMA

DMA 允许设备在驱动管理下直接访问主机内存，减少 CPU 逐字节搬运。DMA 不等于零成本：仍有 Descriptor 管理、内存映射、缓存一致性、skb 组织和协议栈处理等开销。

### 3.3 Ring 深度的取舍

增加 Ring 深度可能缓解短时突发导致的队列耗尽，但也可能增加排队延迟和内存占用，且不能解决持续处理能力不足。应同时观察丢包、队列占用、延迟、PPS 和 CPU，而不是简单地把 Ring 调到最大。

常用查询：

~~~bash
ethtool -g <IFACE>
ethtool -l <IFACE>
ethtool -i <IFACE>
ip -s link show dev <IFACE>
~~~

是否支持调整及可用范围以驱动返回结果为准。

## 4. 中断、NAPI 与 SoftIRQ

### 4.1 为什么不采用每包一次中断

在高 PPS 场景下，如果每个包都触发一次硬中断，CPU 会花费大量时间处理中断入口/退出和调度开销，影响应用线程与系统整体吞吐。因此 Linux 网络驱动通常结合中断抑制和 NAPI 轮询处理。

### 4.2 NAPI 工作模型

NAPI 将中断驱动与轮询结合：

1. 网卡有数据时触发中断。
2. 驱动在中断上下文中屏蔽或抑制该队列后续中断，并调度 NAPI。
3. 内核在 softirq 上下文调用 poll 方法，按预算（budget）批量处理数据包。
4. 若仍有数据未处理，后续继续 poll；队列处理完毕后重新允许中断。

这样可在低负载时保持事件驱动，在高负载时批量处理，减少中断风暴。

### 4.3 NET_RX 与 NET_TX softirq

Linux 网络收发大量工作在软中断上下文中完成。NET_RX 主要处理接收方向工作，NET_TX 处理发送方向相关工作。软中断可能在硬中断返回路径执行，也可能由 ksoftirqd 内核线程承接部分工作。

当 softirq 处理压力过大时，可能出现：
- 单核 CPU 长时间处于 softirq。
- ksoftirqd/N CPU 使用率升高。
- softnet backlog 来不及处理，出现丢包或时间预算耗尽。
- 应用线程可获得的 CPU 时间减少，P99 延迟上升。

注意：softirq 指标升高不自动说明网卡故障；它也可能是 PPS 增长、包处理成本增加、队列分布不均或 CPU 资源竞争的结果。

### 4.4 观测命令

~~~bash
cat /proc/softirqs
cat /proc/interrupts
grep . /proc/net/softnet_stat
mpstat -P ALL 1
top -H
ps -eLo pid,tid,psr,pcpu,comm | grep -E 'ksoftirqd|<APP>'
~~~

/proc/net/softnet_stat 是按 CPU 展示的内核 softnet 统计，字段布局和含义应以当前内核文档/源码为准。常见关注项包括 processed、dropped、time_squeeze 等；不要在没有确认字段布局的情况下直接套用脚本解析结果。

## 5. RSS、RPS、RFS 与 XPS

这些机制都与数据包处理 CPU 分布有关，但作用层次不同。

| 机制 | 方向/位置 | 核心作用 |
|---|---|---|
| RSS | NIC 硬件接收侧 | 按流哈希把包分配到不同 RX Queue，并通过 indirection table 选择队列 |
| RPS | 软件接收侧 | 在内核中把接收包处理分散到目标 CPU |
| RFS | 软件接收侧 | 在 RPS 基础上尽量把流处理调度到消费该流的应用 CPU，改善缓存局部性 |
| XPS | 发送侧 | 选择发送队列/CPU 映射，减少发送路径队列竞争 |

### 5.1 RSS

RSS 通常根据包头字段计算哈希，再通过 indirection table 将流映射到 RX Queue。它通常在硬件侧完成，依赖网卡支持和驱动配置。

优点是多队列并行；局限是同一流通常保持在相同队列，单条超大流不一定能仅靠 RSS 自动拆分到多个 CPU。

~~~bash
ethtool -n <IFACE>
ethtool -x <IFACE>
ethtool -l <IFACE>
~~~

### 5.2 RPS 与 RFS

RPS 在软件侧选择处理 CPU，适用于硬件 RSS 队列不足或需要进一步分散接收处理的情况。它可能带来跨 CPU IPI 和缓存迁移成本，因此并非开启 CPU 越多越好。

RFS 试图让包处理 CPU 更贴近消费该流的应用 CPU，减少缓存 miss 和跨 CPU 访问。其效果依赖应用线程位置、流量分布和系统配置。

~~~bash
cat /sys/class/net/<IFACE>/queues/rx-0/rps_cpus
cat /sys/class/net/<IFACE>/queues/rx-0/rps_flow_cnt
~~~

### 5.3 XPS

XPS 控制发送队列与 CPU 的映射，帮助减少多个 CPU 争用同一 TX Queue 的情况。配置文件通常位于每个 TX Queue 的 xps_cpus。

~~~bash
cat /sys/class/net/<IFACE>/queues/tx-0/xps_cpus
~~~

RSS/RPS/RFS/XPS 的实际收益要通过队列分布、CPU 利用率、缓存局部性、吞吐和尾延迟验证。

## 6. Offload：GRO、GSO、TSO 与 Checksum

### 6.1 为什么需要 Offload

网络协议栈处理每个包都有固定成本。Offload 将部分工作合并或交给网卡完成，降低 CPU 消耗。

- GRO（Generic Receive Offload）：接收路径合并符合条件的多个包，减少上层协议栈逐包处理次数。
- GSO（Generic Segmentation Offload）：内核允许较大的逻辑 skb 在较晚阶段分段。
- TSO（TCP Segmentation Offload）：由网卡执行 TCP 大包分段。
- Checksum Offload：由硬件计算或校验部分协议校验和。

GRO/GSO/TSO 并不意味着线上出现超出 MTU 的以太网帧；它们改变的是主机内部处理粒度或将分段工作卸载到硬件。

### 6.2 观测与风险

~~~bash
ethtool -k <IFACE>
~~~

抓包时可能看到 checksum 未完成或大于 MTU 的聚合包，这是卸载和抓包位置导致的观察差异，不一定表示线上报文异常。诊断时应结合抓包点、网卡 offload 配置和对端观测。

临时关闭 offload 可能帮助隔离驱动或抓包问题，但会显著增加 CPU 消耗。生产环境调整前应评估吞吐、PPS 和回滚方案。

## 7. qdisc、驱动队列与 Socket 缓冲区

发送路径中存在多个不同层次的队列：

- Socket send buffer：应用与内核协议栈之间的发送缓冲。
- qdisc：网络设备发送排队与调度层。
- Driver TX Queue：驱动向网卡提交 Descriptor 的队列。
- NIC TX Ring：网卡硬件消费的发送 Descriptor 环。

接收方向也有 RX Ring、驱动/NAPI poll、softnet backlog、协议栈和 Socket receive queue 等不同队列或缓存。

排障时必须定位“哪个队列满了/丢了”，不能把所有丢包都归因于 socket buffer。可使用：

~~~bash
tc -s qdisc show dev <IFACE>
ip -s link show dev <IFACE>
ss -s
ss -tin
ethtool -S <IFACE>
~~~

ethtool -S 的统计项名称由驱动决定，跨网卡型号不能直接比较同名或相似字段。

## 8. 高 PPS 的 CPU 成本模型

吞吐（bit/s）与包速率（packet/s）不是同一指标。相同带宽下，小包 PPS 更高，逐包处理成本更容易成为瓶颈。

可用粗略模型估算单包 CPU 预算：

~~~text
每包可用 CPU 时间（ns）
  ≈ 可用于收包的 CPU 核数 × 1e9 / PPS
~~~

例如仅作量级估算：4 个 CPU 核承担 2 Mpps，平均每包可用预算约 2000 ns。真实可用预算还要扣除调度、应用、协议栈其他工作和系统开销；多队列并行也不意味着负载一定均匀。

关注指标：
- RX/TX PPS 与 bit/s。
- 每队列包数、丢包和错误。
- 每 CPU softirq 占比及分布。
- softnet dropped/time_squeeze。
- NAPI poll、IRQ 分布与 CPU affinity。
- qdisc backlog/drop、Socket drops。
- 应用吞吐、CPU 和 P99/P999。

## 9. 生产排障：从症状定位层次

### 场景 A：带宽不高但 CPU 很高

可能是小包 PPS 高、单包处理成本高、连接/包数量增长或卸载未生效。

排查：
1. 同时观察 bit/s 和 PPS，不只看带宽。
2. 查看 mpstat -P ALL 1，判断是否集中在少数 CPU。
3. 查看 /proc/softirqs、/proc/interrupts。
4. 检查 RSS 队列分布与 offload 状态。
5. 用 perf 采样定位内核热点，再判断是否为协议栈、驱动、Netfilter、隧道或应用成本。

### 场景 B：单个 CPU softirq 100%，其他 CPU 较空闲

可能原因：
- RSS indirection table 将大量流集中到少数 RX Queue。
- IRQ affinity 与队列映射不合理。
- 单条热点流无法被 RSS 按流拆分。
- RPS/RFS 配置与应用 CPU 亲和性不匹配。

排查：
1. 对照 /proc/interrupts 中各队列 IRQ 增量。
2. 检查 ethtool -x、ethtool -l 和 IRQ affinity。
3. 对照每 CPU softirq 增量。
4. 检查 RX Queue 统计和热点流分布。
5. 调整前先记录配置，逐项验证，不要同时修改 RSS、RPS 和 IRQ affinity。

### 场景 C：网卡 RX dropped 增长

需要区分：
- NIC/RX Ring 或驱动层接收丢包。
- softnet backlog 处理不及时。
- 协议栈、Netfilter 或 Socket 层丢包。
- 应用读取不及时导致接收队列压力。

结合 ethtool -S、ip -s link、/proc/net/softnet_stat、ss -m 和应用消费速率定位。不同驱动统计口径不同，先确认字段定义。

### 场景 D：突发流量时延抖动

可能是 Ring、softnet backlog、qdisc 或 Socket 队列形成排队，也可能是 CPU 争用和 IRQ 处理延迟。增加队列深度可能减少瞬时丢包，却可能放大排队时延。应结合队列长度、drop、P99 和负载持续时间判断，而不是只追求零丢包。

## 10. 推荐观测命令清单

~~~bash
# 链路、统计、驱动和队列
ip -s link show dev <IFACE>
ethtool -i <IFACE>
ethtool -S <IFACE>
ethtool -l <IFACE>
ethtool -g <IFACE>
ethtool -k <IFACE>
ethtool -x <IFACE>

# IRQ、softirq 与 CPU
cat /proc/interrupts
cat /proc/softirqs
cat /proc/net/softnet_stat
mpstat -P ALL 1
sar -n DEV 1
sar -n EDEV 1

# qdisc、Socket 与内核热点
tc -s qdisc show dev <IFACE>
ss -s
ss -tin
perf top
~~~

生产排障时优先使用只读观测；修改队列、IRQ affinity、offload 或 sysctl 前记录当前配置，明确回滚方式，并在可控流量下逐项验证。

## 11. 实验设计

实验应在测试主机或隔离环境中完成，避免未经评估的压测影响线上服务。

### 实验 A：观察 NIC Queue 与 IRQ 分布
1. 记录 ethtool -l、ethtool -x 和 /proc/interrupts。
2. 运行受控流量，观察各 RX Queue 和 IRQ 计数增量。
3. 对照每 CPU softirq，确认队列与 CPU 分布。
4. 记录驱动型号、队列数、CPU 亲和性和测试流数量。

### 实验 B：比较 PPS 与带宽
1. 在隔离环境生成不同包长、相近带宽的测试流。
2. 记录 PPS、bit/s、CPU softirq 和应用吞吐。
3. 比较小包与大包时每核 CPU 消耗。
4. 不将单机测试结果直接外推到不同网卡和驱动。

### 实验 C：观察 Offload
1. 记录 ethtool -k。
2. 在测试环境观察 GRO/TSO/checksum offload 开启时的吞吐和 CPU。
3. 在允许的情况下单项关闭某个 offload，再重复相同负载。
4. 比较抓包视图与接收端实际报文，理解抓包位置和卸载造成的差异。
5. 完成后恢复原配置。

### 实验 D：队列与软中断压力
1. 在测试环境逐步提高 PPS。
2. 同时采集 /proc/net/softnet_stat、/proc/softirqs、/proc/interrupts 和网卡统计。
3. 观察 dropped、time_squeeze、IRQ 和 softirq 是否出现集中。
4. 结合 CPU、队列和延迟定位瓶颈层次。

## 12. 高频面试问题

1. Linux 网卡接收数据从 DMA 到应用 recv 的主要路径是什么？
2. RX Ring、Descriptor 和 DMA 分别解决什么问题？
3. 为什么高 PPS 场景不能简单采用每包一次硬中断？
4. NAPI 如何结合中断与轮询？budget 有什么作用？
5. NET_RX softirq 与 ksoftirqd 有什么关系？
6. RSS、RPS、RFS、XPS 的区别是什么？
7. RSS 为什么不一定能把单条热点流分散到多个 CPU？
8. GRO、GSO、TSO 和 checksum offload 分别做什么？
9. 抓包看到 checksum incorrect 或超 MTU 大包，是否一定是线上异常？
10. RX dropped、softnet dropped、qdisc dropped 和 Socket drop 如何区分？
11. 为什么带宽不高但 PPS 很高时 CPU 仍可能打满？
12. 如何定位单核 softirq 100% 而其他 CPU 较空闲？
13. 增大 RX Ring 是否一定能解决丢包？为什么可能增加延迟？
14. CDN 边缘节点如何建立网卡队列、CPU、PPS 和业务 P99 的关联监控？

## 13. 2 分钟面试表达

Linux 网卡接收方向可以从 NIC RX Ring 讲起：驱动预先准备 Descriptor，网卡收到帧后通过 DMA 写入内存并更新 Descriptor，随后通过中断通知 CPU。驱动调度 NAPI poll，在 softirq 上下文批量处理数据，再进入内核协议栈并最终排入目标 Socket 接收队列。发送方向则由内核组织 skb，经 qdisc 和驱动 TX Queue 提交给网卡 DMA 发送。

高 PPS 下关键是减少逐包处理和合理分摊 CPU。RSS 在硬件接收侧按流哈希分配 RX Queue；RPS/RFS 在软件侧影响接收处理 CPU；XPS 优化发送队列映射。GRO/GSO/TSO 和 checksum offload 可降低逐包成本，但会影响主机抓包视图。排障时同时看 bit/s、PPS、每队列统计、IRQ/softirq 分布、softnet drops、qdisc 和 Socket 队列，先定位丢包或排队发生在哪一层，再调整队列、亲和性或 offload，避免盲目增大 Ring 或一次性改多个参数。

## 14. 掌握检查表

- [ ] 能画出 RX 从 NIC DMA、Ring、IRQ/NAPI 到 Socket 的路径。
- [ ] 能解释 TX 从应用、协议栈、qdisc 到 TX Ring 的路径。
- [ ] 能解释 Descriptor、Ring、DMA 和中断合并。
- [ ] 能说明 NAPI 与 NET_RX/NET_TX softirq 的关系。
- [ ] 能区分 RSS、RPS、RFS 和 XPS。
- [ ] 能解释 GRO、GSO、TSO 与 checksum offload。
- [ ] 能区分 RX Ring、softnet backlog、qdisc 和 Socket 队列。
- [ ] 能用观测数据定位单核 softirq 热点。
- [ ] 能区分带宽瓶颈与 PPS/逐包 CPU 瓶颈。
- [ ] 能提出有回滚方案的网卡参数调优步骤。

## 参考资料

- Linux Kernel Documentation：NAPI、Scaling in the Linux Networking Stack、Networking Core APIs。
- Linux man-pages 与 iproute2 文档：ip-link、tc、ss。
- ethtool 文档：驱动、队列、Ring、RSS、统计和 offload 查询。
- Brendan Gregg：Systems Performance、Linux Performance。
- 具体驱动与 NIC 厂商编程手册；队列和统计语义以目标设备及驱动版本为准。
