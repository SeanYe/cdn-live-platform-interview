# 05 Linux 系统

## 学习目标

能够解释 Linux 进程、内存、文件描述符、网络 IO 和常见性能指标，并形成可执行的故障排查路径。

## 模块边界

本模块关注 Linux 主机与内核层面的进程调度、内存管理、文件系统、资源限制、块设备 IO、网卡驱动收发路径、NAPI、softirq、队列分流和系统级性能排障。TCP/IP、HTTP、TLS、QUIC、Socket API、非阻塞 IO 与 epoll 就绪通知归入 [03 网络协议](../03-network/README.md)；本模块不重复协议语义和 Socket 编程，而是分析 NIC、驱动、DMA、IRQ/NAPI、softirq 到内核协议栈入口的主机侧处理路径。Kubernetes Pod、容器资源治理和集群网络行为归入 [11 云原生](../11-cloud-native/README.md)。

## 核心知识
- 进程、线程、上下文切换、信号和 IPC。
- 用户态/内核态、系统调用。
- 虚拟内存、页表、缺页、Page Cache、mmap。
- 文件描述符、软硬限制、资源耗尽。
- 文件系统与块设备 IO：Buffered/Direct IO、writeback、fsync、块层队列与持久性边界。
- Linux 主机侧数据路径：NIC RX/TX Queue、DMA、IRQ/NAPI、softirq、RSS/RPS/RFS/XPS、offload 与高 PPS 排障。
- 内核调度与资源治理：run queue、CPU affinity、NUMA、cgroup、PSI、reclaim/compaction。
- sendfile、splice 等 Linux 数据传输接口的内核路径与拷贝边界（Socket/epoll 就绪模型见 [03 网络协议](../03-network/README.md)）。

**IO 模型边界：**阻塞/非阻塞 Socket、select/poll/epoll、LT/ET、Reactor/Proactor 和 Go netpoll 的网络服务语义统一由 [03 网络协议](../03-network/README.md)负责。本模块只在需要时读取对应状态或计数器，重点解释网卡、驱动、内核资源和 CPU 调度路径，不重复讲解 Socket API 与事件通知模型。

## 常用工具
| 工具 | 用途 |
|---|---|
| top / htop | CPU、内存、进程 |
| free | 内存与 Swap |
| vmstat | 运行队列、上下文切换、内存 |
| iostat | 磁盘 IO |
| pidstat | 进程级资源 |
| sar | 历史系统指标 |
| perf | CPU 性能分析 |
| strace | 系统调用跟踪 |
| lsof | 文件和 Socket 占用 |
| ss | Socket 状态 |
| dmesg | 内核日志 |

## 排障顺序

1. 明确故障时间、影响范围和症状。
2. 看 CPU、Load、运行队列和上下文切换。
3. 看内存、Swap、OOM 和 Page Cache。
4. 看磁盘延迟、吞吐和 IO wait。
5. 看网卡吞吐、丢包、错误和 TCP 重传。
6. 看 FD、Socket 状态、连接队列。
7. 结合日志、strace、perf 或抓包缩小根因。

## 自测问题

1. 如何从 NIC RX Queue、DMA、NAPI 到 NET_RX softirq 解释接收路径？
2. softirq CPU 高但带宽不高时，如何验证 PPS、队列分布和单核热点？
3. sendfile / splice 在 Linux 文件与 Socket 路径中能减少哪些数据搬运？有哪些路径边界？
4. 如何定位 FD 泄漏，并区分进程 FD 上限与系统级文件句柄资源？
5. Load Average 高但 CPU 不高可能是什么原因？如何结合 D 状态和 PSI 判断？

## 课程
- [第二十八课：Linux 性能分析与故障排查实战](lesson-28-linux-performance-analysis-troubleshooting.md)：掌握 CPU、Load Average、内存、Page Cache、磁盘 IO、perf 与 cgroup 指标，定位 CPU 飙高、内存增长、IO wait 和 CDN 节点性能瓶颈。
- [第五十三课：Linux 进程生命周期、信号与资源限制实战](lesson-53-linux-process-signals-resource-limits.md)：掌握 fork/exec/wait、僵尸与孤儿进程、信号安全、FD 继承与泄漏、RLIMIT、systemd、cgroup v2、OOM 和 PSI。
- [第五十四课：Linux 虚拟内存、Page Cache 与内存回收](lesson-54-linux-virtual-memory-page-cache-reclaim.md)：掌握页表与 TLB、缺页、mmap、Page Cache、脏页回写、kswapd/direct reclaim、THP、NUMA 与 cgroup 内存限制。
- [第五十五课：Linux 文件系统与块设备 IO 路径](lesson-55-linux-filesystem-block-io-storage-path.md)：掌握 VFS、dentry/inode/FD、Buffered/Direct IO、fsync/rename 持久性、blk-mq 与磁盘空间故障排查。
- [第五十六课：Linux 网卡收发路径、NAPI 与高 PPS 排障](lesson-56-linux-nic-rx-tx-napi-softirq-rss-high-pps.md)：掌握 NIC RX/TX Ring、DMA、中断、NAPI、softirq、RSS/RPS/RFS/XPS、offload 与高 PPS 丢包定位。
- [第五十七课：Linux CPU 调度器、多核负载均衡与 CPU 隔离](lesson-57-linux-cpu-scheduler-cfs-eevdf-affinity-numa-cgroup.md)：掌握 CFS/EEVDF、run queue、CPU affinity、NUMA、cgroup CPU quota/throttling、PSI 与 Go/Java 服务调优。
- [第五十八课：Linux Buddy Allocator、Slab/SLUB 与内存碎片治理](lesson-58-linux-buddy-slab-slub-fragmentation.md)：掌握页级与对象级分配、Buddy order、per-CPU cache、GFP 上下文、reclaim/compaction、NUMA 与内核内存排障。
- [第五十九课：Linux 主机内存与性能诊断实战](lesson-59-linux-host-memory-performance-diagnostics.md)：串联 CPU、PSI、cgroup、虚拟内存、Page Cache、Buddy/SLUB、存储 IO、网卡软中断与业务 P99，建立可验证、可回滚的排障流程。
- [第六十课：Linux 线上故障案例库与综合模拟面试](lesson-60-linux-production-incident-casebook-mock-interview.md)：通过十类典型故障训练影响界定、指标采集、假设验证、风险控制与面试表达。
- [第六十一课：Linux 与 Go/Java 服务性能联动排障](lesson-61-linux-go-java-runtime-performance-diagnostics.md)：串联 Go GMP、JVM、GC、线程、堆外内存、cgroup、CPU/内存/网络指标与业务 P99。
- [第六十二课：Go/Java 高并发服务容量建模与性能压测](lesson-62-go-java-capacity-modeling-load-testing.md)：掌握 Little's Law、单机资源预算、Go/Java 并发边界、开环/闭环压测、容量拐点与 N+1 集群容量推导。


## 网络深度专项补充

- [Linux 网络深度专项补充索引](network-deep-dive/README.md)：独立于正式 Linux 课程编号，串联发送路径/接收路径时延归因、分层丢包、eBPF 事件关联、网络性能基准测试和 CDN Edge 综合故障演练。该系列专项编号 54–58，不覆盖本模块正式第 54–58 课。
