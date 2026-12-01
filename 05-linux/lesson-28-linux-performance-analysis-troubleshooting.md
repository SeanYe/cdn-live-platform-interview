# 第二十八课：Linux 性能分析与故障排查实战

> 目标：建立 CPU、内存、磁盘 IO、进程调度和系统负载的统一分析框架；能从症状出发，使用标准工具定位瓶颈，并把系统指标与 CDN/Go 服务的业务表现关联起来。

## 1. 本课知识地图

- CPU：使用率、运行队列、Load Average、上下文切换、软中断。
- 进程与线程：状态、线程数、调度、系统调用和资源限制。
- 内存：RSS、VSZ、Page Cache、Swap、缺页、OOM。
- 磁盘 IO：IOPS、吞吐、await、队列深度、util。
- 性能工具：top、vmstat、mpstat、pidstat、iostat、sar、free、ps、pmap、perf。
- 诊断方法：基线、时间窗口、指标关联、分层验证、变更回归。
- 常见故障：CPU 飙高、Load 高但 CPU 不高、内存增长、Swap 抖动、IO wait 高、系统卡顿。
- CDN 场景：边缘节点高负载、缓存盘 IO 瓶颈、日志写入放大、Go 服务资源泄漏。

## 2. 性能排查的基本原则

性能问题不是“哪个指标高就调哪个参数”。先确认业务症状，再判断资源瓶颈。

推荐顺序：

1. 确认影响面：单进程、单机、单机房还是全局。
2. 确认时间窗口：从何时开始，是否与发布、流量变化、定时任务或机器变更相关。
3. 建立基线：正常时的 CPU、内存、IO、网络、QPS、延迟和错误率。
4. 判断资源维度：CPU、内存、磁盘 IO、网络、锁竞争、下游等待。
5. 定位到进程/线程/调用栈/文件或设备。
6. 验证根因：通过可控实验、对照组或指标变化验证。
7. 处置并回归：先止损，再修复；观察指标是否恢复且业务是否改善。

**核心原则：指标相关不等于因果。** CPU 高可能是流量增长，也可能是循环、锁竞争、软中断或 GC；Load 高可能是 CPU 排队，也可能是不可中断 IO 等待。

## 3. CPU 使用率与运行队列

### 3.1 CPU 时间分类

Linux 常见 CPU 时间字段：

- user：用户态执行时间。
- system：内核态执行时间。
- nice：调整过 nice 值的用户进程时间。
- idle：空闲时间。
- iowait：CPU 空闲且系统存在未完成磁盘 IO 等待时统计的时间。
- irq / softirq：硬中断 / 软中断处理时间。
- steal：虚拟化环境中被宿主机或其他虚拟 CPU 抢占的时间。

注意：iowait 不是某个进程“占用 CPU 等待磁盘”的时间；它是 CPU 统计口径，不能直接作为单进程 IO 延迟。

### 3.2 常用命令

```bash
# 总体与进程级 CPU、内存
top
top -H -p <PID>

# 每 CPU 利用率
mpstat -P ALL 1

# 进程级 CPU、缺页、上下文切换等
pidstat -u -r -w -p <PID> 1

# 进程与线程信息
ps -eo pid,ppid,stat,psr,pcpu,pmem,nlwp,comm --sort=-pcpu | head
```

重点观察：

- 单核打满还是所有 CPU 都忙。
- user 高还是 system / softirq 高。
- 是否存在某个线程持续占用 CPU。
- 运行队列是否长期大于可用 CPU 数。
- CPU 使用率升高是否与 QPS、连接数、包速率同步。

### 3.3 上下文切换

上下文切换是 CPU 从一个执行上下文切换到另一个执行上下文，涉及寄存器、调度状态等保存/恢复。过多切换可能来自：

- 线程/进程数量过多。
- 锁竞争导致线程频繁阻塞和唤醒。
- 短任务粒度过小。
- IO 模型或线程池配置不合理。
- 中断和软中断压力。

```bash
vmstat 1
pidstat -w -p <PID> 1
```

关注 cs（系统上下文切换速率）、运行队列和进程级 voluntary / nonvoluntary context switch。上下文切换高不必然是问题，要结合 CPU、吞吐和延迟判断。

## 4. Load Average：不要把它等同于 CPU 使用率

Linux Load Average 反映一段时间内处于可运行状态（R）以及不可中断睡眠状态（通常 D）的任务数量的指数衰减平均值。

- R：可运行或正在运行，等待 CPU 也属于可运行队列。
- D：不可中断睡眠，常见于等待某些 IO 或内核资源。
- Load Average 是 1、5、15 分钟窗口的平均值，不是 CPU 百分比。
- 多核机器需要结合 CPU 数量和任务状态解释；不能简单用固定阈值判断健康。

```bash
uptime
cat /proc/loadavg
vmstat 1
ps -eo state,pid,ppid,wchan:32,comm | awk '$1 ~ /D/'
```

典型判断：

| 现象 | 可能方向 | 下一步 |
|---|---|---|
| Load 高、CPU 高 | CPU 竞争或计算密集 | mpstat、pidstat、perf |
| Load 高、CPU 不高 | D 状态任务、IO 等待、锁或资源等待 | vmstat、iostat、进程状态/wchan |
| CPU 高、Load 不高 | 少数线程/单核热点 | top -H、pidstat、perf |
| Load 和 CPU 都正常但接口慢 | 网络、下游、锁、应用排队 | APM、ss、应用 profile |

## 5. 内存：RSS、虚拟内存与 Page Cache

### 5.1 常见概念

- **VSZ / VIRT**：进程虚拟地址空间大小，不代表实际占用的物理内存。
- **RSS**：当前驻留在物理内存中的进程页面，包含匿名页和文件映射页等。
- **PSS**：共享页面按共享进程数分摊后的比例内存，适合分析共享库等场景。
- **Page Cache**：内核用于缓存文件数据的内存，可在需要时回收；不能简单视为“内存泄漏”。
- **匿名内存**：堆、栈等不直接对应文件的内存。
- **Swap**：将部分内存页换出到交换空间；持续换入换出会显著影响延迟。

### 5.2 观察命令

```bash
free -h
cat /proc/meminfo
ps -eo pid,comm,rss,vsz,pmem --sort=-rss | head
pmap -x <PID> | tail -n 1
cat /proc/<PID>/smaps_rollup
vmstat 1
```

关注：

- MemAvailable，而不只是 free。
- anon 与 file（缓存）内存变化。
- Swap 使用量及 si/so 是否持续增长。
- 进程 RSS/PSS 与业务流量、连接数、缓存容量的关系。
- 是否存在持续增长且无法回落的匿名内存。

### 5.3 缺页与 OOM

- Minor Fault：不需要从磁盘读取页面即可完成映射或访问的缺页处理。
- Major Fault：需要从存储设备读取页面，通常代价更高。
- OOM Killer：系统在内存压力下可能选择进程终止以释放内存。

```bash
pidstat -r -p <PID> 1
vmstat 1
dmesg -T | grep -i -E 'oom|out of memory|killed process'
journalctl -k | grep -i -E 'oom|out of memory'
```

排查 OOM 时要区分系统全局内存不足、cgroup/container 内存上限触发、进程自身限制以及瞬时峰值。容器内看到的内存视图可能与宿主机不同。

### 5.4 内存增长排查

1. 观察 RSS、PSS、匿名内存是否持续增长。
2. 对齐连接数、请求量、缓存条目、队列长度和定时器数量。
3. 检查堆 profile、对象生命周期、缓存淘汰和 goroutine/线程泄漏。
4. 区分应用堆、运行时管理内存、mmap、Page Cache 和内核 slab。
5. 在相同负载下复测，确认修复后增长曲线是否改变。

对于 Go 服务，可结合 pprof heap、goroutine、allocs profile；RSS 不一定等于 Go heap，不能只凭 RSS 判断 Go 对象泄漏。

## 6. 磁盘 IO：吞吐、IOPS、延迟与队列

### 6.1 核心指标

- IOPS：每秒 IO 操作次数。
- 吞吐：每秒读写字节数。
- await：IO 请求从提交到完成的平均时间（包含队列等待和设备处理时间，具体统计口径依工具/设备）。
- aqu-sz：平均队列长度。
- util：设备繁忙时间比例；在多队列 SSD/NVMe 等设备上，不能简单将 100% 等同于设备达到绝对性能上限。

### 6.2 常用命令

```bash
iostat -xz 1
pidstat -d -p <PID> 1
iotop -oPa
lsblk
df -h
df -i
```

判断时同时看：

- 设备读写吞吐和 IOPS。
- await、队列长度和 util。
- 进程级读写速率。
- 文件系统空间、inode 是否耗尽。
- IO 是否集中在日志、缓存、临时文件或数据库文件。

**区分容量问题和延迟问题：** 磁盘空间满与设备 IO 延迟高是两类故障；df 正常也不代表 IO 性能正常。

## 7. perf：从指标走向调用栈

### 7.1 常用采样

```bash
# 系统级 CPU 热点采样
sudo perf top

# 记录指定进程一段时间的 CPU 事件
sudo perf record -F 99 -g -p <PID> -- sleep 30

# 查看报告
sudo perf report

# 统计进程常见硬件/软件事件（事件支持情况依平台而定）
sudo perf stat -p <PID> -- sleep 10
```

用途：

- 找到 CPU 时间主要消耗在哪些函数。
- 判断热点来自业务计算、加解密、压缩、内存分配、锁或内核路径。
- 结合符号表、调试信息和 frame pointer 提高调用栈可读性。

注意：

- 生产采样需控制频率、时长和权限。
- 容器、内核版本、权限策略和硬件可能影响 perf 可用性。
- 符号缺失、编译优化和栈展开配置可能导致调用栈不完整。
- perf 采样结果是统计画像，不是每次请求的精确耗时。

## 8. 常见性能故障场景

### 场景 A：CPU 使用率突然升高

1. top/mpstat 判断全机还是单核。
2. pidstat 定位进程，top -H 定位线程。
3. perf record/report 找热点调用栈。
4. 对照 QPS、请求类型、流量、发布和定时任务。
5. 修复热点或限流止损，复测 CPU、吞吐和 P99。

可能原因：流量突增、死循环、热点 key、加解密/压缩开销、锁自旋、GC、软中断。

### 场景 B：Load 很高但 CPU 利用率不高

1. vmstat 看 r、b、wa、阻塞情况。
2. 查 D 状态任务及 wchan。
3. iostat 看设备 await、队列和吞吐。
4. pidstat -d 定位进程 IO。
5. 检查 NFS、块设备、容器存储或内核资源等待。

不要通过盲目增加 CPU 核数处理 IO 等待型 Load。

### 场景 C：内存持续增长

1. free、/proc/meminfo 判断全机可用内存与匿名页。
2. ps、smaps_rollup 定位进程 RSS/PSS。
3. 区分堆、mmap、共享内存、Page Cache 和 slab。
4. 对应用做 heap/profile，检查缓存、队列、连接和对象引用。
5. 检查 cgroup memory.current、memory.max、memory.events（cgroup v2 环境）。

### 场景 D：磁盘 IO wait 高

1. iostat -xz 判断具体设备和延迟。
2. pidstat -d / iotop 定位读写进程。
3. 区分随机小 IO、顺序大 IO、同步写和日志刷盘。
4. 检查设备队列、文件系统、云盘限额和宿主机共享资源。
5. 优化写入批量、缓存、异步化或存储配置，并验证数据一致性与恢复策略。

### 场景 E：系统卡顿但 CPU、内存看起来正常

检查 IO 延迟、D 状态、锁等待、FD 耗尽、网络等待、软中断、线程池排队和下游依赖。系统平均指标可能掩盖单核、单设备或单进程热点。

## 9. CDN 边缘节点的性能分析

边缘节点常见资源链路：

- CPU：TLS 握手、加解密、缓存校验、压缩、协议处理。
- 内存：连接状态、缓存元数据、发送/接收缓冲、用户态缓存。
- 磁盘：缓存文件读写、索引、日志和临时文件。
- 网络：高 PPS、软中断、网卡队列、TCP 重传与出口带宽。

建议建立关联指标：

| 业务指标 | 系统指标 | 可能关联 |
|---|---|---|
| QPS 增长、P99 上升 | CPU、运行队列、线程热点 | 计算饱和或调度竞争 |
| 缓存命中率下降 | 磁盘读、回源 QPS、网络出口 | 回源放大或缓存策略变化 |
| 下载速度下降 | 网卡吞吐、重传、softirq | 链路/网卡或协议栈瓶颈 |
| 节点内存增长 | RSS、PSS、Page Cache、连接数 | 缓存、连接或内存生命周期 |
| 日志延迟/请求抖动 | 磁盘 await、队列 | 同步日志或磁盘争用 |

容量评估不能只看 CPU。应结合带宽、PPS、连接数、缓存盘性能、内存预算和业务 SLO。

## 10. 生产环境操作安全

- 先观测，再变更；采集基线和时间窗口。
- perf、strace、全量抓包等工具可能带来额外开销，限制采样时长和范围。
- 不在未确认影响的情况下清理 Page Cache、杀进程或修改内核参数。
- 修改 sysctl、ulimit、cgroup 或磁盘调度参数前，记录原值、评估影响并准备回滚。
- 压测必须在授权环境进行，限制并发、速率和持续时间。
- 对线上数据和 profile 文件执行权限控制与脱敏。

## 11. 面试高频问题

### Q1：Load Average 高是否说明 CPU 不够？

不一定。Load 包含可运行任务和不可中断睡眠任务。需要结合 CPU 利用率、运行队列、D 状态、iowait 和设备延迟判断。如果 Load 高但 CPU 不高，优先排查 IO 或不可中断等待。

### Q2：RSS、VSZ、Page Cache 有什么区别？

VSZ 是虚拟地址空间大小；RSS 是当前驻留物理内存页；Page Cache 是内核缓存文件数据的内存，通常可在压力下回收。分析进程实际内存和系统内存压力时，还要考虑共享页、PSS、匿名页和 cgroup 口径。

### Q3：CPU 高如何定位到代码？

先用 top/mpstat/pidstat 定位主机、进程和线程，再用 perf record -g 采样调用栈，通过 perf report 找热点函数，结合代码、请求类型和业务指标验证。不能仅凭 CPU 百分比猜测代码问题。

### Q4：如何定位 Linux 内存泄漏？

看进程 RSS/PSS 和匿名内存趋势，排除 Page Cache 和共享内存影响；再用应用 heap profile、对象引用、缓存/队列长度、goroutine/线程数量定位未释放对象或资源。Go 中 RSS 不等于 Go heap。

### Q5：iowait 高代表磁盘一定有问题吗？

不一定。iowait 是 CPU 时间统计口径，可能与块设备、网络文件系统或其他 IO 路径有关。要结合 iostat 的设备延迟和队列、进程级 IO、D 状态及存储后端指标确认。

### Q6：perf 和 strace 分别适合什么问题？

perf 适合统计采样 CPU 热点、调用栈和硬件/软件事件；strace 适合观察系统调用及其耗时、错误和阻塞行为。strace 对高频系统调用程序可能有明显开销，不宜无控制地长期运行。

### Q7：CDN 节点 CPU 不高但 P99 很高，怎么排查？

从请求阶段拆分延迟，检查网络 RTT/重传、连接队列、磁盘缓存读取、锁等待、线程池/协程队列、下游回源和软中断。CPU 平均值可能掩盖单核热点或大量等待，必须按节点、线程、请求类型和时间窗口分析。

## 12. 实验建议

### 实验 A：CPU 压力与热点定位

1. 在测试机运行可控 CPU 计算程序。
2. 用 top、mpstat、pidstat 观察进程和线程。
3. 用 perf record/report 找到热点函数。
4. 调整线程数或算法后复测吞吐和 CPU。

### 实验 B：Load 与 IO 等待

1. 在可控测试环境生成受限磁盘 IO。
2. 同时观察 uptime、vmstat、iostat。
3. 对照 CPU 使用率、D 状态和设备 await。
4. 解释 Load 上升但 CPU 未打满的原因。

### 实验 C：内存与 Page Cache

1. 在测试机读取一个大文件。
2. 观察 free、/proc/meminfo 和进程 RSS。
3. 对比匿名内存与 file/cache 变化。
4. 不要在生产环境执行 drop_caches；实验清理缓存也需明确其系统影响。

### 实验 D：Go 服务资源画像

1. 启动一个可控 Go HTTP 服务并施加稳定负载。
2. 采集 pprof heap、goroutine、CPU profile。
3. 同时记录 RSS、QPS、P99、连接数和队列长度。
4. 引入受控缓存增长或慢请求，再验证指标如何变化。

## 13. 2 分钟面试表达

Linux 性能排查我会从业务症状和影响范围开始，先建立 CPU、内存、磁盘 IO、网络和应用延迟的时间序列，再定位到进程、线程和具体资源。CPU 方向用 top、mpstat、pidstat 看整体和线程分布，用 perf 找调用栈热点；Load 要结合运行队列和 D 状态理解，不能等同于 CPU 使用率。内存方向结合 free、meminfo、RSS/PSS、smaps 和 cgroup 指标，区分匿名内存、Page Cache、共享页和容器限制；磁盘方向用 iostat、pidstat、iotop 观察吞吐、IOPS、await 和队列。

在 CDN 节点上，还要把 CPU、内存、磁盘、网卡和业务 QPS、命中率、回源量、P99 关联起来。比如 P99 升高但 CPU 不高，可能是磁盘延迟、网络重传、队列积压或下游等待。最终需要通过调用栈、系统计数器、日志和对照实验验证根因，并在修复后观察业务指标是否真正恢复。

## 14. 本课掌握检查表

- [ ] 能解释 user/system/idle/iowait/irq/softirq/steal。
- [ ] 能区分 CPU 使用率、运行队列和 Load Average。
- [ ] 能定位单核热点和高上下文切换。
- [ ] 能区分 VSZ、RSS、PSS、匿名内存与 Page Cache。
- [ ] 能解释 Minor/Major Fault、Swap 和 OOM。
- [ ] 能使用 iostat、pidstat、iotop 定位磁盘 IO 瓶颈。
- [ ] 能使用 perf 采样并阅读调用栈。
- [ ] 能排查 CPU 高、Load 高但 CPU 不高、内存增长和 IO wait 高。
- [ ] 能解释容器 cgroup 内存限制与宿主机内存视图差异。
- [ ] 能将系统资源指标与 CDN 业务 SLO 关联分析。

## 参考资料

- Linux man-pages：proc(5)、proc_pid_status(5)、getrusage(2)。
- Linux Kernel Documentation：Pressure Stall Information（PSI）、cgroup v2、memory management、block layer。
- Brendan Gregg：Linux Performance、USE Method。
- perf 官方文档与 Linux perf wiki。
- Go 官方文档：runtime/pprof、net/http/pprof。
