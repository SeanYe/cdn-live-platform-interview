# 第六十一课：Linux 与 Go/Java 服务性能联动排障

> 目标：从业务请求出发，沿着应用运行时、线程调度、内存管理、网络 IO 和 Linux 内核建立端到端证据链。重点不是背 JVM/Go 参数，而是判断延迟与资源异常究竟发生在哪一层。

## 1. 课程边界与总模型

本课聚焦 Go、Java 服务在 Linux 上运行时的联动诊断。语言运行时与内核不是两个独立世界：应用创建的 Goroutine/线程最终由 OS 线程承载；堆内存最终映射到虚拟内存页；Socket 收发最终经过内核协议栈、网卡队列和调度器。

```mermaid
flowchart TD
    A[业务请求与 P99] --> B[应用代码与依赖调用]
    B --> C[运行时调度]
    C --> D[Go GMP / JVM 线程与 GC]
    D --> E[Linux 进程线程与系统调用]
    E --> F[CPU 调度 / cgroup]
    E --> G[虚拟内存 / Page Cache]
    E --> H[Socket / TCP / epoll]
    H --> I[NIC / IRQ / NAPI / softirq]
    F --> J[CPU PSI 与 throttling]
    G --> K[memory PSI / reclaim / OOM]
    I --> L[网络队列与丢包]
    J --> M[统一时间线与根因验证]
    K --> M
    L --> M
    B --> M
```

**本课不重复** Go 语法、JVM 字节码、TCP 协议细节或 Linux 子系统完整原理；这些分别属于 Go、Java、网络和 Linux 专题。本课训练跨层定位方法。

## 2. 第一原则：先从业务症状分类

| 症状 | 第一批检查 | 不要直接下的结论 |
|---|---|---|
| P99 突增，CPU 高 | 每核 CPU、线程热点、GC、锁、quota | “代码算法一定有问题” |
| P99 突增，CPU 不高 | CPU/IO PSI、线程状态、下游等待、throttling | “机器资源很空闲” |
| 吞吐下降、GC 变频繁 | 分配速率、存活堆、对象生命周期、容器内存 | “调大堆就能解决” |
| RSS 增长，堆稳定 | native/direct/mmap、线程栈、cgo、共享库、Page Cache 口径 | “一定是堆泄漏” |
| 连接数高、CPU 高 | accept/read/write、TLS、PPS、softirq、连接复用 | “只要加线程就行” |
| 请求卡住、线程数增长 | goroutine/thread dump、阻塞调用、连接池、FD | “线程越多吞吐越高” |

统一记录：请求量、错误率、P50/P95/P99、队列长度、超时数、实例范围、部署版本、配置变更时间。所有运行时和 OS 指标尽量使用同一采样周期并标注时间戳。

## 3. Go 运行时与 Linux 的映射

### 3.1 GMP 到 OS 线程

- **G（Goroutine）**：运行时管理的轻量执行单元，不等于 Linux 线程。
- **M（Machine）**：承载 Go 代码执行的 OS 线程。
- **P（Processor）**：执行 Go 代码所需的逻辑处理器资源，数量受 GOMAXPROCS 控制。
- 网络 poller、系统调用、GC worker 等路径会影响 G/M/P 的调度关系。
- Goroutine 数量增长不等于 OS 线程数等比例增长；阻塞在 syscall 的 M、cgo 和运行时线程会影响线程规模。

### 3.2 Go 排查入口

```bash
# 进程和线程概览
ps -o pid,nlwp,stat,%cpu,%mem,rss,vsz,cmd -p <PID>
top -H -p <PID>
pidstat -t -p <PID> 1

# Go pprof（仅在已安全启用且访问受控时）
go tool pprof http://127.0.0.1:6060/debug/pprof/profile?seconds=30
go tool pprof http://127.0.0.1:6060/debug/pprof/heap
go tool pprof http://127.0.0.1:6060/debug/pprof/goroutine
```

pprof 采样会带来开销；CPU profile 与 heap profile 的采样语义不同。不要在未授权的公网接口暴露 pprof。

### 3.3 Go 常见跨层问题

| 应用侧信号 | Linux 侧交叉验证 | 可能方向 |
|---|---|---|
| Goroutine 数量持续增长 | 线程数、FD、Socket、进程状态 | channel/锁/网络读取阻塞、缺少退出路径 |
| M 数量或线程数异常 | `/proc/<PID>/status`、`ps -L`、`pidstat -w` | 大量阻塞 syscall、cgo、线程创建压力 |
| CPU profile 显示 runtime.mallocgc | RSS、分配速率、GC trace | 高频短命对象、逃逸、分配热点 |
| GC 后 HeapAlloc 降低但 RSS 不降 | smaps、madvise、匿名页与映射 | Go runtime 保留页、碎片、其他 native 映射 |
| 网络 goroutine 阻塞 | `ss -tinp`、Socket 队列、网络重传 | 对端慢、连接池耗尽、内核缓冲区/网络路径问题 |

注意：Go runtime 的内存归还策略随 Go 版本和平台变化；HeapSys、HeapIdle、HeapReleased、RSS 不是同一口径。应结合 runtime/metrics、pprof、进程 smaps 与 cgroup 统计判断。

## 4. Java/JVM 与 Linux 的映射

### 4.1 JVM 内存不是只有 Heap

常见内存区域及 OS 观察角度：

| JVM/进程区域 | 说明 | 可能的 OS 侧表现 |
|---|---|---|
| Java Heap | 对象分配与 GC 管理 | 匿名映射、RSS |
| Metaspace | 类元数据，通常 native 管理 | native 匿名映射 |
| Code Cache | JIT 编译代码 | 可执行映射 |
| Thread Stack | Java/VM 线程栈 | 线程数与虚拟地址空间、部分驻留页 |
| Direct Buffer | 堆外直接缓冲区 | native/direct 内存 |
| JNI/native library | 本地库分配与映射 | 匿名映射、文件映射 |
| mmap 文件 | 文件映射 | RSS/PSS 与 Page Cache 相关口径 |

不要把 `-Xmx` 当成进程内存上限。容器还需要为 Metaspace、Code Cache、线程栈、Direct Buffer、JNI、GC 辅助结构和其他 native 开销留出空间。

### 4.2 JVM 排查入口

```bash
# JVM 线程与进程信息（工具需与 JDK 版本匹配）
jcmd <PID> VM.version
jcmd <PID> VM.flags
jcmd <PID> Thread.print
jcmd <PID> GC.heap_info
jcmd <PID> VM.native_memory summary

# Linux 线程、映射与资源
ps -o pid,nlwp,%cpu,%mem,rss,vsz,cmd -p <PID>
top -H -p <PID>
cat /proc/<PID>/status
cat /proc/<PID>/smaps_rollup
```

Native Memory Tracking（NMT）需要在 JVM 启动时按需启用；未启用时不能期待事后完整还原历史 native 分配。不同 JDK 版本的命令和可用字段可能不同。

### 4.3 Java 常见跨层问题

- **GC pause 与 P99 同步**：核对 GC 日志中的暂停类型、停顿时长、分配速率和请求时间线；再看 CPU throttling、宿主机调度和内存回收是否同时发生。
- **线程数上升**：结合线程 dump、线程池队列、阻塞栈、`nlwp`、上下文切换和 FD 数；区分业务线程池、GC/JIT/VM 线程。
- **Heap 稳定但 RSS 上升**：检查 Direct Buffer、Metaspace、线程栈、JNI/native、mmap 与 allocator 行为。
- **Direct Buffer OOM**：检查 direct memory 上限、池化/释放路径、Cleaner/引用生命周期和容器限制，不能只调大 Heap。
- **容器 CPU 受限**：GC worker 或业务线程即使 runnable，也可能被 quota throttling；暂停时间与应用线程等待要分开观察。

## 5. Linux 侧统一采集

### 5.1 进程与线程

```bash
ps -o pid,ppid,nlwp,stat,%cpu,%mem,rss,vsz,etime,cmd -p <PID>
ps -L -p <PID> -o pid,tid,psr,stat,pcpu,comm --sort=-pcpu | head
pidstat -u -r -w -d -t -p <PID> 1
cat /proc/<PID>/status
cat /proc/<PID>/limits
```

### 5.2 CPU、调度和 cgroup

```bash
mpstat -P ALL 1
vmstat 1
cat /proc/pressure/cpu
cat /sys/fs/cgroup/cpu.max 2>/dev/null
cat /sys/fs/cgroup/cpu.stat 2>/dev/null
```

检查 `nr_throttled`、`throttled_usec` 的窗口增量。容器可能位于嵌套 cgroup，必须根据 `/proc/<PID>/cgroup` 找到实际路径，不能假设当前 shell 所在目录就是目标进程的限制层级。

### 5.3 内存

```bash
cat /proc/<PID>/smaps_rollup
grep -E 'VmRSS|VmSize|VmSwap|Threads' /proc/<PID>/status
cat /proc/pressure/memory
cat /sys/fs/cgroup/memory.current 2>/dev/null
cat /sys/fs/cgroup/memory.stat 2>/dev/null
cat /sys/fs/cgroup/memory.events 2>/dev/null
```

解释口径：
- Heap 指标描述运行时管理的特定内存区域。
- RSS 是进程当前驻留页的统计，PSS 按共享页比例分摊。
- cgroup memory.current 是该 cgroup 计费的内存口径，具体字段随内核版本和配置变化。
- Page Cache 可能被 cgroup 计费，但不属于语言堆。
- 不要把 Heap、RSS、PSS、memory.current 直接相加。

### 5.4 网络与文件描述符

```bash
ss -s
ss -tinp
lsof -nP -p <PID> | wc -l
ls /proc/<PID>/fd | wc -l
cat /proc/net/softnet_stat
ip -s link
```

将连接状态、Send-Q/Recv-Q、重传、FD 使用量与应用连接池、请求队列、超时和重试次数对齐。高连接数本身不一定是故障；持续增长且无法回落、队列堆积或错误率同步变化才更有诊断价值。

## 6. 跨层故障场景

### 场景 A：GC pause 与 CPU throttling 同时上升

**现象：** Java/Go 服务 P99 上升，运行时显示 GC 活跃，容器 CPU throttling 计数也增加。

**验证顺序：**
1. 对齐 GC pause、分配速率、请求 P99 与 cpu.stat 增量。
2. 看每核 CPU 和 CPU PSI，判断是节点饱和还是容器 quota 限制。
3. 比较受限实例与未受限实例，检查负载和堆配置是否相同。
4. 在单实例小流量条件下调整并发或 quota，观察 GC 与尾延迟是否按假设变化。

**判断边界：** GC 与 throttling 同时增加不自动证明前者或后者是根因。可能是分配压力导致 CPU 消耗，也可能是 CPU 受限使 GC/业务处理无法及时完成。

### 场景 B：Heap 稳定，容器 memory.current 持续增长

**现象：** 堆曲线平稳，但容器内存持续增长并接近 memory.max。

**验证顺序：**
1. Go 检查 runtime/metrics、HeapSys/HeapReleased；Java 检查 NMT（若启动时启用）、Direct Buffer、Metaspace 和线程栈。
2. 检查 smaps_rollup、线程数、匿名页与文件映射。
3. 检查 cgroup memory.stat 的 anon、file、kernel 等字段和 memory.events。
4. 对比同版本、同流量实例，确认增长是否与特定请求或 native 路径相关。

**处置：** 找到增长类别后再选择对象生命周期修复、Direct Buffer 限制、线程池上限、映射释放或容器容量调整。不要先把 memory.max 调高掩盖增长。

### 场景 C：Go/Java 线程数增长，CPU 不高但请求排队

**现象：** 线程数上升，CPU 使用率不高，服务队列和 P99 增长。

**验证顺序：**
1. Go 获取 goroutine profile；Java 获取线程 dump，识别重复阻塞栈。
2. 查看 OS 线程数、线程状态、上下文切换和 FD 数。
3. 检查连接池、下游响应时间、锁等待、队列长度和超时重试。
4. 判断是否存在无界线程池、无界 goroutine 创建或阻塞调用缺少超时。

**处置：** 建立并发上限、请求超时、队列容量和拒绝/降级策略；修复阻塞源。不要用无限增加线程的方式掩盖下游容量不足。

### 场景 D：网络连接很多，CPU 主要消耗在 softirq

**现象：** 应用 CPU profile 不能解释全部 CPU 消耗，主机某些 CPU 的 softirq 偏高，PPS 高或丢包。

**验证顺序：**
1. 对比业务 QPS、PPS、包大小分布和连接复用率。
2. 检查每队列 NIC 统计、IRQ 分布、softnet、qdisc 和 Socket 计数。
3. 查看应用是否存在短连接、频繁握手、TLS 建连或小包高频发送。
4. 对比队列/CPU/NUMA 布局与受影响实例。

**处置：** 优化连接复用和批处理；按实测调整队列与 CPU 亲和性；验证驱动 offload。应用 profile 不覆盖内核 softirq CPU，不能因 profile 中没有热点就排除网络处理成本。

### 场景 E：GC 后 RSS 不降，服务仍可稳定运行

**现象：** GC 后 Heap 使用下降，但 RSS 维持高位。

**验证顺序：**
1. 明确运行时指标的定义和 GC 后 Heap 曲线。
2. 检查 HeapIdle/HeapReleased（Go）或 JVM native/heap 统计（Java）。
3. 检查 smaps_rollup 的匿名页、文件映射和共享页。
4. 对比 cgroup memory.current 与进程 RSS，确认是否还有其他进程或内核计费。

**判断边界：** 运行时保留已申请内存以减少后续分配成本，不一定代表泄漏。只有持续增长、无法回落且与负载/对象生命周期不符，才进一步怀疑泄漏或碎片。

## 7. 统一时间线与诊断记录模板

每次采样至少记录：

| 字段 | 示例/说明 |
|---|---|
| timestamp | 带时区的时间戳 |
| service/version | 服务名、构建版本、部署批次 |
| instance/container | 主机、Pod、容器与 cgroup 路径 |
| workload | QPS、PPS、请求大小、连接数 |
| latency | P50/P95/P99、超时、错误率 |
| runtime | Go GC/heap/goroutine；JVM GC/heap/thread/native |
| cpu | 每核利用率、CPU PSI、throttling 增量 |
| memory | RSS/PSS、运行时内存、memory.current、memory.events |
| io/network | IO PSI、设备延迟、NIC/softnet/qdisc/socket 计数 |
| change | 发布、配置、流量切换、扩缩容和人工操作 |

### 根因分析记录

- **现象：** 用户可感知的症状与范围。
- **时间线：** 最早异常、业务症状出现、缓解和恢复时间。
- **假设：** 至少列出两个可竞争解释。
- **证据：** 指标、日志、profile、dump 和对照实例。
- **反证：** 哪些观察结果会推翻当前假设。
- **验证：** 单变量实验或对照组及预期结果。
- **处置：** 灰度范围、停止条件、回滚步骤。
- **复盘：** 监控缺口、容量边界、自动化和演练改进。

## 8. 实验设计

以下实验建议在本地或隔离测试环境执行，不要直接在生产实例制造资源压力。

### 实验一：Go goroutine 阻塞与线程观察
1. 写一个测试服务，创建有限数量的 goroutine，分别模拟 channel 等待、网络等待和 CPU 计算。
2. 启用受访问控制的 pprof，采集 goroutine、CPU profile。
3. 使用 `ps -L`、`pidstat -w` 观察 OS 线程和上下文切换。
4. 为等待路径增加退出信号和超时，再比较 goroutine 数量能否回落。

### 实验二：Java Heap 与 native 内存口径
1. 在测试 JVM 中分别分配普通对象和 DirectByteBuffer。
2. 记录 Heap 使用、NMT（启动时启用）、RSS、smaps_rollup 和 cgroup memory.current。
3. 释放引用并触发正常 GC 观察各指标变化。
4. 解释为什么 Heap 使用下降不意味着 RSS 或 cgroup 计费同步下降。

### 实验三：容器 CPU quota 与尾延迟
1. 在隔离容器中运行可控 CPU 工作负载和简单 HTTP 压测。
2. 采集 cpu.stat、CPU PSI、每核 CPU 和 P99。
3. 改变 quota 或并发度，每次只调整一个变量。
4. 比较 throttling 增量与 P99 变化；记录环境、内核、运行时和容器配置。

### 实验四：短连接与网络处理开销
1. 对比短连接和连接复用两种测试客户端模式。
2. 记录 QPS、PPS、包大小、握手次数、softirq、NIC 队列和应用 CPU profile。
3. 在固定流量与请求大小下对照，避免把负载变化误认为连接策略效果。
4. 仅在本地/隔离环境压测，明确网卡、内核、TLS 和客户端限制。

## 9. Go 与 Java 调优的共同原则

1. **先定位再调参**：先确定 CPU、内存、IO、网络或下游等待的主导因素。
2. **先限制无界增长**：线程、goroutine、队列、连接池、缓存和重试都需要容量边界。
3. **避免放大故障**：重试风暴、线程膨胀、无界队列和过量日志会让局部故障扩散。
4. **关注尾延迟**：平均 CPU/平均 GC 时间无法代表请求尾部体验。
5. **容器视角优先**：主机空闲不意味着容器没有 quota 或 memory limit 压力。
6. **版本化调优**：Go runtime、JDK、GC、Linux kernel、容器运行时升级都可能改变行为。
7. **用对照实验验收**：同版本、同负载、同资源边界下比较；记录回滚方案。

## 10. 常见误区

- **把 Goroutine 当 OS 线程**：Goroutine 由 Go runtime 调度，只有 M 对应 OS 线程。
- **把 JVM Heap 当进程总内存**：Metaspace、Direct Buffer、线程栈和 JNI 等不由 `-Xmx` 完整覆盖。
- **把 RSS 当真实私有内存**：共享页、文件映射和 PSS 口径需要区分。
- **把 GC pause 当唯一延迟来源**：CPU throttling、调度等待、内存回收和下游依赖都可能叠加。
- **把 CPU profile 当整机 CPU 账本**：用户态 profile 可能看不到内核 softirq、系统时间或其他进程开销。
- **只看主机指标不看 cgroup**：容器有独立的资源限制和计费口径。
- **同时改多个参数**：无法归因，也容易造成容量风险。

## 11. 面试题（181–196）

181. Go 的 G、M、P 分别是什么？它们与 Linux 线程的关系是什么？
182. Goroutine 数量增长为什么不一定意味着 OS 线程数同比增长？
183. Go Heap 使用下降但 RSS 不下降，应该检查哪些指标和内存类别？
184. 如何区分 Go goroutine 泄漏、线程阻塞和下游连接池耗尽？
185. JVM 的 `-Xmx` 为什么不能代表 Java 进程的总内存上限？
186. Java Heap 稳定但 RSS 增长，如何排查 Direct Buffer、Metaspace、线程栈和 JNI？
187. Native Memory Tracking 能提供什么信息？为什么必须在启动时启用？
188. 如何判断 GC pause 与 P99 上升是否存在因果关系？
189. CPU profile 没有明显热点，但主机 CPU 很高，可能是什么原因？
190. 如何通过 cgroup v2 的 cpu.stat 识别 Go/Java 容器 throttling？
191. 如何把线程 dump / goroutine profile 与 Linux 线程状态关联起来？
192. 为什么线程数增长、CPU 不高仍可能造成请求排队？
193. 如何区分应用层连接池等待、Socket 队列堆积和网络 softirq 瓶颈？
194. Direct IO、Direct Buffer 和 Go runtime 内存释放是同一个概念吗？
195. 如何设计一个能区分运行时 GC、CPU quota 和内核回收影响的对照实验？
196. Go/Java 服务线上排障时，如何构建从业务 P99 到 Linux 内核的统一证据链？

## 12. 2 分钟面试表达

我会从业务 P99、错误率和吞吐出发，先确认影响范围与时间线，再同时观察运行时和 Linux 两个视角。Go 服务关注 goroutine、GOMAXPROCS、GC、Heap 和 pprof；Java 服务关注线程 dump、GC 日志、Heap、Metaspace、Direct Buffer 和 native memory。操作系统侧检查线程数、每核 CPU、CPU PSI、cgroup throttling、RSS/PSS、memory.current、IO 和网络队列。关键是统一指标口径：运行时堆不等于进程 RSS，RSS 也不等于 cgroup 总计费；CPU profile 也不一定覆盖内核 softirq。对每个假设建立支持证据和反证，通过单变量对照验证，再做小流量灰度和回滚。最终把应用参数、并发边界、容器资源配置和内核指标一起复盘，避免只靠调大堆、增加线程或提高资源限制掩盖根因。

## 13. 掌握检查表

- [ ] 能解释 Go GMP 与 Linux OS thread 的映射。
- [ ] 能区分 goroutine、M、Java thread 和 Linux task。
- [ ] 能解释 JVM Heap 与 native/direct/thread stack 的区别。
- [ ] 能区分 Heap、RSS、PSS、smaps 和 cgroup memory.current。
- [ ] 能把 GC pause、运行时 profile 与请求 P99 对齐。
- [ ] 能把线程 dump / goroutine profile 与 Linux 线程状态关联。
- [ ] 能识别 CPU quota throttling 和 CPU PSI 对尾延迟的影响。
- [ ] 能区分应用 CPU profile 与内核 softirq CPU。
- [ ] 能设计单变量、可回滚的验证实验。
- [ ] 能用 2 分钟讲清从业务症状到内核证据的排障闭环。

## 14. 参考资料与版本边界

- Go 官方文档：Go runtime、runtime/metrics、pprof、GC guide。
- OpenJDK 文档：JVM Tool Interface、jcmd、Native Memory Tracking、GC logging。
- Linux man-pages：`proc(5)`、`proc_pid_status(5)`、`proc_pid_smaps(5)`、`cgroups(7)`。
- Linux kernel documentation：PSI、cgroup v2、memory management、networking。
- Brendan Gregg 的 USE Method 与性能分析方法论可作为指标组织参考。

Go runtime、JDK/GC、Linux 内核、cgroup 和发行版工具版本会改变字段、默认行为和诊断能力。执行命令前先确认目标版本与权限；profile、dump、NMT 和 tracing 均可能有开销或包含敏感信息，采集、存储和分享必须遵循访问控制与数据脱敏要求。
