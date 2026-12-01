# 第五十七课：Linux CPU 调度器、多核负载均衡与 CPU 隔离

> 学习目标：理解 Linux 调度类与公平调度、运行队列、抢占和负载均衡；掌握 CPU Affinity、NUMA、cgroup CPU quota/throttling、CPU pressure 的观测方法，能够分析高并发服务的 CPU 争用和尾延迟。

## 1. 本课范围与边界

本课讨论线程如何竞争 CPU、调度器如何选择可运行任务，以及 CPU 资源如何被亲和性和 cgroup 限制。

- 调度类、调度策略、优先级与抢占。
- CFS 的历史设计思想与现代 Linux EEVDF 演进。
- per-CPU run queue、唤醒、迁移和负载均衡。
- CPU Affinity、cpuset、IRQ/softirq 与应用线程的 CPU 分布。
- NUMA CPU/内存亲和性和远端内存访问。
- cgroup v2 cpu.max、cpu.weight、cpuset 与 throttling。
- PSI、run queue、上下文切换和调度延迟观测。
- Go/Java 服务的 CPU 隔离、线程池和尾延迟排查。

与第五十六课的边界：第五十六课关注网卡包处理如何消耗 CPU；本课关注应用线程、内核线程和软中断等 runnable task 如何竞争 CPU。容器编排层的 requests/limits 与 Kubernetes QoS 归 [11 云原生](../11-cloud-native/README.md)，本课解释其底层 cgroup CPU 机制。

## 2. 进程、线程与调度实体

Linux 内核调度的基本对象是 task（通常对应进程或线程）。一个多线程进程中的每个线程都可以独立被调度。

常见状态：
- Running：正在 CPU 上执行。
- Runnable：可以运行，正在等待 CPU。
- Sleeping：等待事件或资源，不参与当前 CPU 竞争。
- Stopped/Traced：被停止或跟踪。
- Zombie：已退出但尚未被父进程回收，不再执行。

关键区别：CPU 调度延迟主要发生在 runnable task 等待获得 CPU 的阶段；线程阻塞在 IO、锁或条件变量上，不能简单归因于 CPU 调度器。

## 3. 调度类与优先级

Linux 使用调度类组织不同调度策略。常见类别包括：
- Stop 类：内部高优先级用途。
- Deadline 类：基于 deadline、运行预算和周期的实时调度机制。
- Real-time 类：SCHED_FIFO、SCHED_RR。
- Fair 类：普通任务的公平调度路径，CFS 与 EEVDF 属于这一演进脉络。
- Idle 类：空闲调度策略。

普通服务线程通常使用 SCHED_OTHER（也称 SCHED_NORMAL），由公平调度类管理。实时策略可能抢占普通任务，配置不当可能让普通任务长期得不到 CPU。不要为了降低延迟就随意将业务线程改为实时优先级。

~~~bash
chrt -p <PID>
ps -eLo pid,tid,cls,rtprio,pri,ni,psr,stat,comm
~~~

nice 值影响普通公平调度任务的权重；它不是实时优先级，也不保证某个线程获得固定 CPU 时间。

## 4. CFS 与 EEVDF：公平调度的理解方式

### 4.1 CFS 的核心思想

CFS（Completely Fair Scheduler）长期以来是 Linux 普通任务公平调度的核心设计。它通过虚拟运行时间（vruntime）近似衡量任务相对于其权重应获得的 CPU 时间，并优先调度相对欠账较多的任务。

- 任务权重受 nice 值影响。
- 权重越高，获得的 CPU 份额通常越多。
- vruntime 并非墙钟时间；它会按任务权重进行归一化。
- 调度器在每 CPU 运行队列中管理可运行任务，并进行唤醒、抢占和迁移。

CFS 是理解公平调度的基础模型，但不能将其历史实现细节直接当作所有现代内核版本的精确行为。

### 4.2 EEVDF 的演进

较新的 Linux 内核在 fair scheduling 路径中引入 EEVDF（Earliest Eligible Virtual Deadline First）机制。它以虚拟时间、任务的 lag（相对公平份额的超前/落后）和虚拟 deadline 等概念选择合适任务，改善延迟敏感任务的调度响应。

面试时应把握：
- 公平调度不是简单轮流执行，也不是固定时间片轮转。
- nice/权重决定长期 CPU 份额倾向。
- 调度延迟还受到 runnable 数量、唤醒时机、CPU 亲和性、抢占、带宽限制和内核版本影响。
- 具体算法和调度特性随 Linux 版本演进，讨论实现细节时要注明目标内核版本。

## 5. Run Queue、上下文切换与负载均衡

### 5.1 Per-CPU Run Queue

Linux 通常采用 per-CPU run queue 组织调度任务，减少全局队列竞争。任务被唤醒后，内核需要选择目标 CPU；任务也可能因负载均衡或亲和性约束发生迁移。

### 5.2 上下文切换

上下文切换可能涉及：
- 保存当前任务寄存器和内核调度上下文。
- 切换到下一个任务。
- 地址空间切换（若切换到不同进程，具体成本受 PCID、架构和内核实现影响）。
- cache/TLB 局部性变化。

上下文切换次数高不必然代表故障；短任务、高并发、锁竞争和频繁唤醒都可能增加切换。应结合 CPU、运行队列、吞吐和延迟分析。

### 5.3 负载均衡与迁移

调度器会在满足亲和性和拓扑约束的前提下尝试平衡 CPU 负载。迁移任务可提高整体利用率，但也可能损失缓存局部性、增加跨 NUMA 访问。

因此，CPU 利用率均匀并非唯一目标；对缓存敏感或 NUMA 敏感的服务，局部性也很重要。

## 6. CPU Affinity、cpuset 与 IRQ 亲和性

### 6.1 CPU Affinity

CPU affinity 限制线程允许在哪些 CPU 上运行。它可减少迁移、提高缓存局部性，但也可能造成局部 CPU 过载、其他 CPU 空闲。

~~~bash
taskset -pc <PID>
taskset -cp 2-5 <PID>
grep Cpus_allowed_list /proc/<PID>/status
~~~

注意：taskset 针对进程 ID 时要确认目标线程集合；Linux 中线程可拥有各自的 affinity mask。排查多线程服务时应检查 TID，而不只看进程主线程。

### 6.2 cpuset

cpuset 是 cgroup 控制器之一，用于限制一组任务可使用的 CPU 和内存 NUMA 节点。它与 taskset 的作用层次不同：前者是 cgroup 资源边界，后者是任务 affinity 设置。

cgroup v2 常见文件包括：
- cpuset.cpus：允许使用的 CPU。
- cpuset.cpus.effective：实际生效的 CPU 集合。
- cpuset.mems：允许使用的 NUMA 节点。
- cpuset.mems.effective：实际生效的内存节点集合。

~~~bash
cat /sys/fs/cgroup/<GROUP>/cpuset.cpus
cat /sys/fs/cgroup/<GROUP>/cpuset.cpus.effective
cat /sys/fs/cgroup/<GROUP>/cpuset.mems.effective
~~~

### 6.3 IRQ affinity

网卡 IRQ 与应用线程如果落在不合理的 CPU 集合，可能造成 softirq 和业务线程争用同一核心，或产生跨核数据访问。应结合 /proc/interrupts、IRQ affinity、RSS 队列和应用线程 affinity 联合分析，而不是孤立调整其中一个。

## 7. NUMA 与 CPU/内存亲和性

NUMA（Non-Uniform Memory Access）系统中，不同 CPU socket/node 访问本地和远端内存的成本可能不同。

- CPU 运行在 Node A，但内存主要分配在 Node B，可能产生远端访问。
- 线程迁移到另一个 NUMA Node 后，原有内存页未必随之迁移。
- 过度绑定 CPU 却忽略内存节点，可能让服务性能变差。
- 网卡 PCIe 所属 NUMA Node、IRQ CPU、应用线程和内存分配位置都可能影响网络服务性能。

~~~bash
lscpu
numactl --hardware
numastat -p <PID>
numactl --show
~~~

NUMA 调优应基于实际拓扑、内存访问模式和测量结果。不要把 interleave=all 或强制绑核当成通用优化。

## 8. cgroup v2 CPU 控制

### 8.1 cpu.max：带宽上限

cpu.max 的格式为：

~~~text
$MAX $PERIOD
~~~

例如：

~~~bash
cat /sys/fs/cgroup/<GROUP>/cpu.max
# 示例：200000 100000
~~~

表示在 100000 微秒周期内，任务组最多可使用 200000 微秒 CPU 时间，约等于 2 个 CPU 的平均带宽额度。它不是只能在两个 CPU 上运行；任务仍可能在多个允许 CPU 上并行运行，但累计 CPU 时间受周期额度限制。

max 100000 表示该层级不设置该项带宽上限。实际限制还可能受到父 cgroup 层级约束。

### 8.2 cpu.weight：竞争时的相对权重

cpu.weight 表示同一层级 CPU 竞争时的相对权重，不是固定 CPU 配额。没有竞争时，低权重任务也可能使用空闲 CPU；存在竞争时，权重才影响份额分配。

### 8.3 Throttling 与尾延迟

当任务组在当前周期内耗尽 quota，可能被 throttle，直到配额周期恢复。表现可能包括：
- CPU 使用率看似有上限，但业务线程仍 runnable。
- 周期性延迟尖峰。
- 吞吐提升不明显，P99/P999 升高。
- 多线程任务在短时间并行消耗额度后，周期剩余时间被限流。

~~~bash
cat /sys/fs/cgroup/<GROUP>/cpu.stat
cat /sys/fs/cgroup/<GROUP>/cpu.max
cat /sys/fs/cgroup/<GROUP>/cpu.weight
~~~

重点关注 nr_periods、nr_throttled、throttled_usec 等字段（具体字段随内核版本可能变化）。

## 9. CPU Pressure 与调度诊断

PSI（Pressure Stall Information）可反映任务因资源争用而等待的时间比例。CPU pressure 关注 runnable task 因 CPU 不足而等待运行的压力；它不是 CPU 利用率的替代指标。

~~~bash
cat /proc/pressure/cpu
cat /sys/fs/cgroup/<GROUP>/cpu.pressure
vmstat 1
mpstat -P ALL 1
pidstat -u -w -t 1
~~~

组合判断：
- CPU 利用率高、CPU PSI 高：可能存在真实 CPU 饱和和 runnable 等待。
- CPU 利用率不高但延迟高：检查线程是否阻塞、锁等待、IO、配额 throttle、亲和性约束或单核热点。
- Load Average 高：Linux load 包含 runnable task 和不可中断睡眠任务，不能直接等同 CPU 忙。
- context switch 高：需要进一步判断是正常并发、锁竞争还是过度唤醒。

## 10. Go/Java 服务的 CPU 诊断思路

### Go 服务

- 检查 GOMAXPROCS 与容器 CPU quota 的匹配关系；现代 Go 版本对容器 CPU 限制的适配能力取决于版本和配置。
- 检查 goroutine 数、线程数、GC CPU、调度延迟和 syscall 阻塞。
- 使用 pprof CPU profile 区分业务计算、GC、锁竞争和 runtime 开销。
- 不能把 GOMAXPROCS 直接等同于进程可运行线程总数；它控制 Go 同时执行 Go 代码的 P 数量。

### Java 服务

- 使用线程 dump、JFR、async-profiler 等定位 runnable、blocked 和等待状态。
- 检查 GC worker、JIT 编译线程、业务线程池是否竞争 CPU。
- 结合容器 CPU quota 检查线程池并发度，避免线程数远超可用 CPU 造成过度竞争。
- 线程处于 RUNNABLE 不代表始终在 CPU 上执行；仍需结合 OS 调度和线程 CPU 时间判断。

## 11. 生产排障案例

### 场景 A：容器 CPU 使用率达到限制，P99 周期性升高

1. 查看容器实际 cgroup 路径和父级限制。
2. 检查 cpu.max、cpu.stat，确认是否发生 throttling。
3. 对照请求延迟尖峰与 quota 周期。
4. 检查并行度是否过高，导致短时间提前耗尽配额。
5. 在容量允许时调整 quota/requests/limits 或应用并行度，并验证吞吐与 P99。

### 场景 B：主机 CPU 总体不高，但单核 100%

1. 用 mpstat/pidstat 找出热点 CPU 和线程。
2. 检查 task affinity、cpuset 和 IRQ affinity。
3. 检查是否为单线程锁、单队列、单热点流或单分片造成。
4. 用 perf 或语言级 profiler 确认热点函数。
5. 避免简单扩大线程池；先确认瓶颈能否并行化。

### 场景 C：CPU 利用率高，吞吐没有同步增长

1. 查看 context switch、run queue 和 PSI。
2. 检查锁竞争、频繁唤醒和线程池排队。
3. 检查 GC、内存分配和 cache miss。
4. 检查是否跨 NUMA 访问或 CPU 迁移频繁。
5. 通过 profiling 验证主要 CPU 消耗，而不是凭单个指标判断。

### 场景 D：绑核后性能反而下降

可能是绑核造成热点集中、失去调度器负载均衡，或 CPU 与内存 NUMA 节点不匹配。回退 affinity，比较每核负载、远端内存访问、迁移、吞吐与尾延迟，再设计分组绑定。

## 12. 实验设计

所有实验在测试机或隔离环境执行。调整 cpuset、实时优先级或 cgroup 配额前记录原值和回滚方式。

### 实验 A：观察调度与运行队列
1. 使用受控 CPU workload 创建不同数量的 runnable worker。
2. 采集 vmstat 1、mpstat -P ALL 1、pidstat -w -t 1。
3. 对比 runnable 数、上下文切换、CPU 利用率与吞吐。
4. 改变 worker 数量，观察过量并发的收益和成本。

### 实验 B：CPU quota 与 throttling
1. 在测试 cgroup 中设置有限 cpu.max。
2. 运行多线程 CPU workload。
3. 观察 cpu.stat 中 throttling 相关计数和业务延迟。
4. 改变 worker 并发度或 quota，比较吞吐与 P99。
5. 实验结束恢复 cgroup 配置。

### 实验 C：CPU Affinity
1. 记录默认 CPU 分布和性能基线。
2. 将 workload 限制在少量 CPU，观察单核热点与吞吐。
3. 放宽 CPU mask，观察迁移、缓存局部性和负载均衡变化。
4. 不要只比较平均 CPU 利用率，应同时比较吞吐和尾延迟。

### 实验 D：NUMA
1. 使用 numactl --hardware 记录拓扑。
2. 对比默认分配、本地绑定和跨节点访问的受控内存 workload。
3. 用 numastat 观察本地/远端分配变化。
4. 记录硬件拓扑、内核版本和 workload，避免把单机结论外推。

## 13. 高频面试问题

1. Linux 调度器的调度对象是什么？进程和线程如何参与调度？
2. Linux 常见调度类有哪些？SCHED_OTHER、SCHED_FIFO、SCHED_RR 有何区别？
3. CFS 的 vruntime 和权重分别表达什么？
4. EEVDF 相比传统 CFS 公平调度思路有什么演进？
5. per-CPU run queue 有什么好处？任务为什么会迁移？
6. 上下文切换为什么可能损害缓存局部性？
7. CPU affinity、cpuset 和 IRQ affinity 有什么区别？
8. 为什么绑核不一定提高性能？
9. NUMA 的本地内存和远端内存访问有什么差异？
10. cgroup v2 的 cpu.max 与 cpu.weight 有什么区别？
11. CPU throttling 为什么会造成周期性 P99 延迟尖峰？
12. CPU PSI 与 CPU 利用率、Load Average 有什么区别？
13. 如何定位主机 CPU 不高但容器业务延迟很高？
14. Go 的 GOMAXPROCS 与容器 CPU quota 有什么关系？
15. Java 线程池并发度过高为什么可能降低吞吐？
16. CDN 边缘节点如何设计 IRQ、softirq、业务线程和 NUMA 的 CPU 布局？

## 14. 2 分钟面试表达

Linux 会为可运行任务选择合适的 CPU 和调度时机。普通业务线程通常走公平调度路径，传统 CFS 通过权重和 vruntime 体现长期 CPU 份额，较新的内核逐步引入 EEVDF 改进公平调度与延迟选择。调度器使用 per-CPU run queue，并在必要时进行任务迁移和负载均衡。

生产排障不能只看 CPU 百分比。需要结合 runnable 数、每核利用率、上下文切换、CPU PSI、线程 affinity、NUMA 拓扑和 cgroup 的 cpu.stat。尤其容器设置 cpu.max 后，即使宿主机还有空闲 CPU，容器也可能因 quota 耗尽被 throttling，造成周期性尾延迟。优化时先识别是 CPU 饱和、配额限流、线程竞争、NUMA 远端访问还是单线程热点，再调整并行度、配额或亲和性，并用吞吐和 P99 验证。

## 15. 掌握检查表

- [ ] 能区分进程/线程状态与 runnable 等待。
- [ ] 能解释调度类、nice、实时优先级和公平调度。
- [ ] 能说明 CFS vruntime/权重及 EEVDF 的基本演进。
- [ ] 能解释 per-CPU run queue、任务迁移和负载均衡。
- [ ] 能区分 CPU affinity、cpuset 和 IRQ affinity。
- [ ] 能解释 NUMA 本地/远端访问及其性能影响。
- [ ] 能解释 cpu.max、cpu.weight 和 throttling。
- [ ] 能结合 PSI、cpu.stat、mpstat、pidstat 定位 CPU 压力。
- [ ] 能分析 Go/Java 并发度与容器 CPU 配额的关系。
- [ ] 能提出有基线、有观测、有回滚的 CPU 调优方案。

## 参考资料

- Linux Kernel Documentation：Scheduler、EEVDF、CFS Scheduler、Scheduler Capacity。
- Linux Kernel Documentation：Control Group v2、CPU controller、cpuset controller、PSI。
- man-pages：sched(7)、sched_setaffinity(2)、taskset(1)、chrt(1)。
- Brendan Gregg：Systems Performance、Linux Performance。
- Go runtime 文档、Java Flight Recorder 与 async-profiler 文档；具体行为以运行时和内核版本为准。
