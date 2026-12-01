# 第五十九课：Linux 主机内存与性能诊断实战

> 目标：把 CPU 调度、虚拟内存、Page Cache、文件系统 IO、Buddy/SLUB 和 cgroup 指标串成一套可复现的诊断方法；从症状出发建立假设、采集证据、验证根因并评估修复风险。

## 1. 诊断原则：先定义症状，再选择指标

Linux 性能问题不能靠单个指标定性。排障第一步应明确：
- **影响范围**：单进程、单容器、单节点、同机多个服务，还是跨节点。
- **时间范围**：开始时间、持续时间、是否周期性、是否与发布/流量/定时任务相关。
- **用户症状**：错误率、吞吐、P50/P95/P99、超时、连接失败。
- **资源症状**：CPU、内存、IO、网络、调度等待、资源限额。
- **变化基线**：与同一节点历史、同角色节点和正常时段比较。

建议使用“症状 → 假设 → 证据 → 排除/确认 → 变更 → 回归验证”的闭环。每次只改变一个主要变量，保留变更前后的原始指标和时间戳。

## 2. 先建立主机快照

在不改变系统状态的前提下，先采集一组低侵入信息：
```bash
date -Is
uname -a
uptime
lscpu
free -h
vmstat 1 5
cat /proc/pressure/cpu
cat /proc/pressure/memory
cat /proc/pressure/io
cat /proc/meminfo
df -hT
df -i
lsblk
ip -s link
ss -s
dmesg -T | tail -n 100
```

补充进程视角：
```bash
ps -eo pid,ppid,stat,ni,psr,pcpu,pmem,rss,vsz,comm --sort=-pcpu | head
pidstat -durwt 1
top -H -p <PID>
cat /proc/<PID>/status
cat /proc/<PID>/smaps_rollup
```

注意：采样工具自身有开销；高频采样、全量 strace、全系统 perf 或 eBPF 跟踪都需要评估影响。先用低成本指标缩小范围，再针对性深入。

## 3. CPU：区分算力饱和、调度等待与配额节流

### 关键指标
- CPU utilization：CPU 时间在 user/system/idle/iowait/steal 等状态的分布。
- Load Average：可运行任务与不可中断睡眠任务等统计的指数平均，不等于 CPU 使用率。
- run queue：等待运行的任务数量，需结合 CPU 数量和调度延迟分析。
- context switches：上下文切换频率，升高可能来自线程过多、锁竞争或 IO 唤醒。
- CPU PSI：任务因 CPU 资源竞争而等待的时间比例。
- cgroup throttling：容器达到 CPU quota 后被限流，即使宿主机整体 CPU 仍空闲也可能发生。

### 排查命令
```bash
mpstat -P ALL 1
vmstat 1
pidstat -u -w -t 1
cat /proc/pressure/cpu
# cgroup v2
cat /sys/fs/cgroup/<group>/cpu.stat
cat /sys/fs/cgroup/<group>/cpu.max
```

### 判断路径
1. user 高：检查热点函数、算法复杂度、加密/压缩、序列化和忙循环。
2. system 高：检查系统调用密度、网络包处理、内存管理、锁和内核路径。
3. iowait 高：结合设备延迟与任务状态判断，不能简单解释为 CPU 正在“等待磁盘”。
4. steal 高：检查虚拟化宿主机争用。
5. Load 高但 CPU 不高：检查 D 状态任务、IO 阻塞、锁等待和不可运行任务。
6. 容器 P99 高而宿主机 CPU 空闲：检查 cpu.max、cpu.stat 的 nr_throttled/throttled_usec、CPU PSI 与 cpuset。

定位到热点后再使用 perf：
```bash
perf top -p <PID>
perf record -F 99 -g -p <PID> -- sleep 30
perf report
```
采样频率和持续时间应控制在可接受范围；符号缺失、内联和采样偏差都会影响解释。

## 4. 内存：区分进程匿名内存、文件缓存与内核内存

### 主机与进程指标
```bash
free -h
grep -E '^(MemAvailable|Cached|Buffers|Dirty|Writeback|AnonPages|Mapped|Slab|SReclaimable|SUnreclaim|PageTables|KernelStack|SwapTotal|SwapFree)' /proc/meminfo
cat /proc/<PID>/status
cat /proc/<PID>/smaps_rollup
```

- RSS 增长：进一步拆分匿名页、文件映射和共享页；优先比较 PSS 与映射明细。
- Page Cache 增长：不自动等于泄漏；关注可回收性、Dirty/Writeback 和内存压力。
- Slab 增长：用 slabtop 定位 cache；区分 SReclaimable 与 SUnreclaim。
- Swap in/out 持续增长：结合 PSI、major fault、设备延迟和业务延迟判断是否发生 thrashing。
- MemAvailable 下降：同时检查匿名内存、文件缓存、内核内存和 cgroup 限制。

### cgroup v2 容器内存
```bash
cat /sys/fs/cgroup/<group>/memory.current
cat /sys/fs/cgroup/<group>/memory.high
cat /sys/fs/cgroup/<group>/memory.max
cat /sys/fs/cgroup/<group>/memory.events
cat /sys/fs/cgroup/<group>/memory.stat
cat /sys/fs/cgroup/<group>/memory.pressure
```

容器 OOM 的首要证据是对应 cgroup 的 memory.events、内核日志和进程退出记录；宿主机 free 输出不能替代容器限额分析。

## 5. 内存分配与碎片：总空闲量不是全部答案

当高阶页申请失败或分配延迟异常时，采集：
```bash
cat /proc/buddyinfo
cat /proc/pagetypeinfo
slabtop -o
grep -E '^(Slab|SReclaimable|SUnreclaim|Compact|Allocstall|PageAlloc)' /proc/vmstat /proc/meminfo 2>/dev/null
dmesg -T | grep -Ei 'page allocation failure|compact|oom'
```

分析顺序：
1. 确认申请 order、GFP flags、NUMA node/zone 和分配上下文（通常需要日志、trace 或代码证据）。
2. 检查 buddyinfo 对应 zone 的高阶空闲块，而不是只看 MemFree。
3. 检查 pagetypeinfo 的迁移类型分布，判断外部碎片可能性。
4. 检查 compaction/reclaim 活动及其 CPU、延迟成本。
5. 若主机内存增长而进程 RSS 稳定，检查 slab、页表、内核栈和其他内核内存类别。
6. 对 slab cache 增长，追踪对象计数与生命周期，不要将缓存保留直接认定为泄漏。

## 6. 存储 IO：区分缓存命中、回写压力与设备瓶颈

```bash
iostat -xz 1
pidstat -d 1
vmstat 1
cat /proc/pressure/io
grep -E '^(Dirty|Writeback|Cached|Buffers)' /proc/meminfo
lsblk -o NAME,TYPE,SIZE,FSTYPE,MOUNTPOINTS
lsof +L1
```

观察：
- await 与请求延迟：按设备和读写类型拆分。
- IOPS、吞吐、队列深度：判断是否达到设备或应用并发上限。
- %util：在多队列 NVMe 等设备上不能单独作为饱和结论。
- Dirty/Writeback：大量脏页可能造成写回节流，业务写入线程也可能被阻塞。
- IO PSI：衡量任务因 IO 资源停顿的时间。
- deleted-open 文件：解释 df 与 du 不一致的重要线索。

进一步确认文件路径、文件系统和设备映射；避免在生产环境执行 drop_caches、全盘扫描或破坏性 IO 测试。

## 7. 网络与软中断：带宽不高也可能 PPS 饱和

```bash
ip -s link
ethtool -S <NIC>
mpstat -P ALL 1
cat /proc/softirqs
cat /proc/net/softnet_stat
sar -n DEV,EDEV,TCP,ETCP 1
ss -s
```

检查 NIC RX/TX errors/drops、各队列分布、NET_RX softirq、softnet dropped、socket backlog 和 TCP 重传。区分网卡驱动丢包、softnet backlog 丢包、qdisc 丢包和 socket 层丢包；计数器通常是累计值，应计算采样区间增量。具体字段含义需以驱动和内核版本为准。

若单核 softirq 高，检查 RSS 队列到 IRQ/CPU 的映射、RPS/RFS/XPS、IRQ affinity 和 NUMA 局部性；不要仅通过增加 ring 大小掩盖处理能力不足。

## 8. 统一时间线与关联分析

生产问题经常跨越多个子系统：
- CPU throttling 造成应用消费变慢，队列积压后增加内存占用。
- Page Cache 脏页回写与设备延迟升高共同造成 IO PSI 上升。
- 高 PPS 触发 softirq 单核热点，业务线程获得 CPU 时间减少。
- NUMA 远端访问与线程迁移叠加，造成吞吐下降和尾延迟抖动。
- 内存回收/compaction 增加 system CPU 与调度等待，最终表现为 P99 上升。

建立同一时间轴，将业务 P99、吞吐、错误率与 CPU、PSI、cgroup、内存、IO、网络计数器对齐。相关性只能提出假设；需要通过线程栈、perf、tracepoint、日志或受控实验验证因果关系。

## 9. 故障演练：四类典型症状

### 演练 A：P99 周期性尖峰，宿主机 CPU 不高
- 先看容器 cpu.stat 的 throttling 增量、CPU PSI、cpuset 和调度延迟。
- 排除 quota 节流后，再检查锁等待、线程池排队和 IO 阻塞。
- 修复后验证 P99、吞吐和 throttling 同时改善，而不是只观察 CPU 使用率。

### 演练 B：进程 RSS 稳定，主机可用内存持续下降
- 对比 Slab、SUnreclaim、PageTables、KernelStack、Page Cache。
- 使用 slabtop 找到增长 cache，结合对象数量和工作负载定位来源。
- 检查内核日志与相关子系统计数；不要直接归因于用户态内存泄漏。

### 演练 C：磁盘空间耗尽，但目录统计不大
- 对比 df -hT、df -i、du -x 和 lsof +L1。
- 检查保留块、inode 耗尽、挂载命名空间和快照。
- 释放空间前确认打开文件所属进程及影响范围。

### 演练 D：网络流量未达带宽上限但丢包和 P99 上升
- 对比 PPS、每队列包速率、IRQ 分布和每 CPU NET_RX softirq。
- 检查 NIC、softnet、qdisc、socket 各层 drop 增量。
- 结合 RSS/RPS/RFS、CPU affinity 和 NUMA 布局验证热点位置。

## 10. 变更与风险控制

排障建议按风险分层：
1. **只读观测**：读取 procfs/sysfs、日志、统计工具。
2. **低风险在线调整**：需有回滚命令、作用范围和监控窗口，例如调整单个服务资源配置。
3. **高风险系统变更**：内核参数、IRQ 亲和性、THP、IO scheduler、drop_caches、内存压力实验等，先在隔离环境验证。
4. **破坏性验证**：OOM、磁盘打满、网络丢包注入，只允许在专用测试环境执行。

每次变更记录：变更前基线、假设、操作、预期指标、实际结果、回滚条件和回滚结果。没有对照实验，不应将“指标同时变化”表述为已确认根因。

## 11. 面试题（149–164）

149. Linux 生产故障排查为什么不能只看 top 和 free？
150. Load Average 高但 CPU 利用率低，可能有哪些原因？
151. CPU PSI、CPU utilization 和 Load Average 分别描述什么？
152. 如何识别容器 CPU quota throttling 对 P99 的影响？
153. RSS 增长、Page Cache 增长和 Slab 增长应如何区分？
154. 宿主机内存充足但容器 OOM，如何形成证据链？
155. MemAvailable 充足为什么仍可能发生高阶页分配失败？
156. buddyinfo 与 pagetypeinfo 分别帮助判断什么？
157. 如何区分 reclaim、compaction 和 swap thrashing？
158. iowait 高是否一定说明磁盘是根因？还需要哪些证据？
159. 为什么 NVMe 设备不能仅凭 %util 判断饱和？
160. df 与 du 不一致时如何建立排查顺序？
161. 网络带宽不高但 softirq CPU 高，如何定位？
162. NIC drop、softnet drop、qdisc drop 与 socket drop 有什么区别？
163. 如何把业务 P99 与 CPU、内存、IO、网络指标关联到同一时间线？
164. 如何设计低风险、可回滚、可验证的线上排障流程？

## 12. 两分钟面试表达

Linux 主机性能排障先明确影响范围、时间窗口和业务症状，再按 CPU、内存、IO、网络和资源限制建立证据链。CPU 侧不能只看利用率，要结合 Load、run queue、PSI 和 cgroup throttling；内存侧要区分进程 RSS/PSS、Page Cache、Slab 和 cgroup memory.events；高阶页分配问题要看 buddyinfo、pagetypeinfo 与 NUMA/zone 约束；存储侧结合 iostat、IO PSI、Dirty/Writeback 和 deleted-open 文件；网络侧把 NIC、softnet、qdisc、socket drop 分层，并检查 PPS、softirq 和队列 CPU 映射。所有指标必须按时间窗口计算增量，并与业务 P99、吞吐、错误率对齐。最后通过 perf、trace、日志或受控实验验证因果关系，变更要有基线、回滚条件和回归验证，避免把相关性当根因。

## 13. 掌握检查表

- [ ] 能在 5 分钟内采集一份低侵入主机快照。
- [ ] 能区分 CPU 饱和、调度等待、配额节流和 IO 阻塞。
- [ ] 能区分匿名内存、Page Cache、Slab 与 cgroup 内存限制。
- [ ] 能使用 buddyinfo/pagetypeinfo 分析高阶页与碎片问题。
- [ ] 能从 iostat、IO PSI、Dirty/Writeback 判断存储压力。
- [ ] 能分层定位 NIC、softnet、qdisc、socket 丢包。
- [ ] 能将系统指标与业务 P99 建立统一时间线。
- [ ] 能提出可验证假设，并执行带回滚的安全变更。

## 14. 参考资料

- Linux kernel documentation：Pressure Stall Information、cgroup v2、MM、SLUB、Networking、Block layer。
- Brendan Gregg：Systems Performance（USE Method、CPU、Memory、Disk、Network 分析）。
- `man 1 vmstat`、`man 1 pidstat`、`man 1 iostat`、`man 1 perf`、`man 5 proc`。
- 目标发行版、内核版本、网卡驱动和存储设备的官方文档。

> 指标名称、统计口径和可用 tracepoint 会随内核、发行版、驱动及 cgroup 版本变化。采样结果必须结合目标环境解释；本课程不以静态指标替代实际压测和故障演练。
