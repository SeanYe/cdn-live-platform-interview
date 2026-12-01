# 第六十课：Linux 线上故障案例库与综合模拟面试

> 目标：把进程、CPU 调度、内存、文件系统、块设备 IO、网卡收发路径和 cgroup 知识，转化为可复现的证据链与可执行的线上处置方案。本文是案例推演，不代表这些故障曾发生于任何特定生产环境。

## 1. 使用方法与排障纪律

每个案例按同一顺序回答：

1. **界定影响**：开始时间、持续时间、影响实例/租户/请求类型、错误率与延迟分位数。
2. **建立时间线**：把业务 P50/P95/P99、吞吐、错误率与主机/容器指标放在同一时间轴。
3. **提出可证伪假设**：每个假设都写出支持证据、反证和下一条观测。
4. **先采证再变更**：保留原始输出、采样窗口、命令参数、主机与容器标识。
5. **小范围验证**：单实例或小流量灰度，设置停止条件和回滚动作。
6. **确认因果**：修复后指标按预期恢复；必要时通过可控复现或对照组排除巧合。

不要把单个指标直接当根因：
- Load Average 不是 CPU 利用率；它还会受到不可中断睡眠任务影响。
- iowait 不是磁盘设备饱和的充分证据。
- RSS 不等于进程全部物理内存，也不能与 Page Cache、Slab 简单相加。
- 网卡硬件计数器、softnet、qdisc、Socket 和应用层丢弃属于不同层次。
- 时间相关不等于因果；要结合事件顺序、范围一致性和干预结果。

## 2. 通用现场采集清单

### 2.1 先记录上下文

```bash
date -Is
uname -a
uptime
hostname
cat /proc/pressure/{cpu,memory,io} 2>/dev/null
cat /proc/meminfo
cat /proc/loadavg
```

容器环境同时记录 cgroup 版本、容器边界和限制值。cgroup v2 常见位置：

```bash
cat /proc/self/cgroup
cat /sys/fs/cgroup/cpu.max 2>/dev/null
cat /sys/fs/cgroup/cpu.stat 2>/dev/null
cat /sys/fs/cgroup/memory.current 2>/dev/null
cat /sys/fs/cgroup/memory.events 2>/dev/null
cat /sys/fs/cgroup/memory.stat 2>/dev/null
```

### 2.2 分层观测

| 层次 | 重点指标/命令 | 主要问题 |
|---|---|---|
| 业务 | QPS、错误率、P50/P95/P99、超时、队列长度 | 用户实际受到什么影响 |
| 进程/线程 | `pidstat`、`top -H`、线程状态、FD 数 | 哪个进程/线程消耗或阻塞 |
| CPU | `mpstat`、`vmstat`、PSI、`perf` | 饱和、调度等待、软中断还是 throttling |
| 内存 | `/proc/meminfo`、smaps、cgroup memory.stat、PSI | 匿名页、文件页、Slab、回收压力 |
| 存储 | `iostat -xz`、`pidstat -d`、块设备延迟 | 设备队列、回写、进程 IO |
| 网络 | `ip -s link`、`ethtool -S`、`/proc/net/softnet_stat` | NIC、协议栈、队列或 Socket 丢弃 |
| 内核事件 | `dmesg`、journal、OOM 日志 | OOM、驱动重置、文件系统与设备错误 |

采集应遵循最小权限、低频率和低侵入原则。高开销的 perf、全量抓包、逐进程 smaps 扫描不应在未评估成本时直接铺到所有实例。

## 3. 案例一：P99 周期性尖峰，CPU 总利用率却不高

### 现象
服务 P99 每隔一段时间出现尖峰，吞吐未明显下降；宿主机 CPU 总利用率看起来不高，部分容器实例更明显。

### 假设树
- 容器 CPU quota 被周期性耗尽，发生 throttling。
- 单核热点或线程绑核造成局部饱和，总体平均值掩盖问题。
- 锁竞争、GC、调度迁移或下游依赖延迟。
- 采样窗口太粗，短时尖峰被平均掉。

### 证据与验证
```bash
cat /sys/fs/cgroup/cpu.max
cat /sys/fs/cgroup/cpu.stat
cat /proc/pressure/cpu
mpstat -P ALL 1
pidstat -u -w -t 1
```

重点观察 `nr_throttled`、`throttled_usec` 的增量，而不是只看累计值；对齐尖峰发生窗口。若容器 throttling 与 P99 同步增加，再通过临时提高 quota 或降低并发做受控对照。若 throttling 不变，则转向线程级 CPU、锁、GC 和下游时延。

### 处置与复盘
- 临时措施：按变更流程小幅调整 quota 或削减非关键并发，设置回滚阈值。
- 长期措施：按真实 CPU 使用曲线设置 requests/limits；为突发流量预留余量；监控 throttling 比例和 CPU PSI。
- 风险：提高 quota 可能把压力转移到宿主机，不能只看单容器恢复。

## 4. 案例二：进程 RSS 稳定，宿主机可用内存持续下降

### 现象
业务进程 RSS 和堆指标基本稳定，宿主机 MemAvailable 持续下降，部分实例出现 reclaim 或 OOM 风险。

### 假设树
- Page Cache 增长或脏页积压。
- 内核 Slab / SUnreclaim 增长，例如 dentry、inode、网络对象。
- 其他进程、共享内存或容器未纳入当前进程视角。
- cgroup 统计口径与宿主机口径不同。

### 证据与验证
```bash
grep -E 'MemAvailable|Cached|Buffers|Dirty|Writeback|Slab|SReclaimable|SUnreclaim|AnonPages|Mapped' /proc/meminfo
slabtop -o
cat /sys/fs/cgroup/memory.stat
cat /proc/pressure/memory
```

比较多个时间点的增量，检查具体 slab 类别和 cgroup 的 file、anon、kernel 等统计。若某个对象缓存持续增长，进一步结合内核版本、工作负载和可用 tracing 工具确认分配来源；不要仅凭 slab 名称推断泄漏。

### 处置与复盘
- 识别并限制异常缓存/对象增长来源；必要时在维护窗口评估内核升级或参数调整。
- 不要把 `drop_caches` 当作生产修复，它会破坏缓存并制造额外 IO。
- 建立宿主机与 cgroup 双视角的内存面板，关注增长速率而非单次快照。

## 5. 案例三：写入流量上升后，磁盘延迟和请求 P99 同时升高

### 现象
写入高峰后设备延迟增加，应用请求变慢；CPU 并未持续打满。

### 假设树
- 脏页累积触发 writeback，写线程或回写线程受设备延迟影响。
- 存储设备队列拥塞或云盘限额。
- 文件系统日志、元数据更新或同步写放大。
- 应用同步调用 fsync，等待持久化完成。

### 证据与验证
```bash
iostat -xz 1
pidstat -d 1
grep -E 'Dirty|Writeback|WritebackTmp' /proc/meminfo
cat /proc/pressure/io
cat /proc/diskstats
```

把设备 await、队列深度、吞吐、IO PSI、Dirty/Writeback 和应用 fsync 耗时对齐。确认设备类型及云厂商吞吐/IOPS 限额；区分 buffered write 的前台返回与后台回写，不要把 write() 成功解释为数据已持久化。

### 处置与复盘
- 限制写入突发、批量合并、合理安排同步点；评估设备容量和 IOPS/吞吐配额。
- 对持久性要求做明确分级，不能为了降低延迟随意移除 fsync。
- 记录写入速率、回写延迟和应用同步写耗时。

## 6. 案例四：df 显示磁盘已满，du 汇总却明显偏小

### 现象
文件系统使用率接近 100%，目录文件大小汇总明显较小，应用创建文件失败。

### 假设树
- 文件已 unlink，但仍被进程 FD 打开。
- inode 耗尽而非数据块耗尽。
- 保留块、快照、挂载点遮蔽或统计范围不同。
- 文件系统元数据或日志空间占用。

### 证据与验证
```bash
df -hT
df -i
du -xhd1 /目标挂载点 2>/dev/null | sort -h
lsof +L1
findmnt
```

确认 df 与 du 统计同一文件系统；检查 inode 使用率；通过 lsof 定位 deleted-open 文件及持有进程。释放空间前先确认文件用途、进程状态和重启影响。

### 处置与复盘
- 在确认后让应用安全地关闭/轮转文件，避免直接杀进程。
- 建立日志轮转、文件生命周期、磁盘与 inode 双告警。
- 对容量告警保留增长速率和剩余时间估算。

## 7. 案例五：带宽不高，但单核 softirq 很高且出现丢包

### 现象
网卡总带宽未达到链路上限，单个 CPU 的 softirq 很高，业务出现丢包或延迟。

### 假设树
- PPS 很高，小包处理成本主导。
- RSS 队列分布不均或单条热点流无法跨队列分散。
- IRQ affinity、RPS/XPS 配置与 CPU/NUMA 布局不合理。
- RX ring、softnet backlog、qdisc 或 Socket 队列在不同层次丢包。

### 证据与验证
```bash
ip -s link
ethtool -S eth0
cat /proc/interrupts
cat /proc/net/softnet_stat
mpstat -P ALL 1
tc -s qdisc show dev eth0
ss -s
```

观察各队列包数与丢弃增量、IRQ 分布、softnet 统计、qdisc 和 Socket 层数据。结合流量大小分布判断是带宽瓶颈还是 PPS/每包处理瓶颈。网卡驱动计数器命名依驱动而异，需先确认字段语义。

### 处置与复盘
- 调整队列数、IRQ affinity、RSS/RPS 等前先建立当前分布基线。
- 变更后比较每队列负载、CPU、丢包和 P99；避免所有队列压到同一 NUMA 节点。
- 增大 ring 只能吸收短时突发，不能解决持续处理能力不足，且可能增加排队延迟。

## 8. 案例六：MemAvailable 不低，但高阶页分配失败

### 现象
内核日志或相关指标显示高阶页分配失败，THP 分配/压缩受影响，但系统仍显示一定 MemAvailable。

### 假设树
- 外部碎片导致连续物理页不足。
- 对应 zone、迁移类型或 NUMA 节点资源不足。
- 分配上下文 GFP flags 不允许睡眠或回收。
- reclaim/compaction 尚未成功，或业务突发增加分配需求。

### 证据与验证
```bash
cat /proc/buddyinfo
cat /proc/pagetypeinfo
grep -E 'compact|allocstall|pgscan|pgsteal' /proc/vmstat
numactl --hardware 2>/dev/null
dmesg -T | tail -n 200
```

对比目标 order 在各 zone 的空闲块分布、迁移类型、NUMA 节点和 compaction/reclaim 计数增量。MemAvailable 是估算可用量，不承诺存在指定阶数的连续物理块。

### 处置与复盘
- 判断业务是否确实需要高阶连续页；评估 THP 策略和分配模式。
- 不要把手工触发 compaction 或修改内存参数作为无证据的第一步。
- 对高阶分配失败、compaction stall 和业务延迟建立关联观测。

## 9. 案例七：CPU 使用率不高，但 NUMA 机器上吞吐下降

### 现象
扩容或调整线程亲和性后，吞吐下降；CPU 看起来有余量，部分线程延迟增加。

### 假设树
- 线程运行在一个 NUMA 节点，却频繁访问远端内存。
- 内存分配策略与 CPU affinity 不匹配。
- IRQ、网卡队列和业务线程跨 NUMA，增加数据搬运。
- 线程迁移、缓存失效或锁竞争。

### 证据与验证
```bash
numactl --hardware
numastat -p <PID>
taskset -cp <PID>
cat /proc/<PID>/numa_maps
```

结合线程 CPU 运行位置、内存页分布、远端访问指标（平台支持时）、网卡队列所在 NUMA 节点和业务延迟分析。先做单节点/单实例对照，不要只凭 numa_maps 一项判定远端访问是根因。

### 处置与复盘
- 让 CPU、内存分配和 IO/IRQ 布局匹配真实拓扑。
- 绑定策略必须配合负载均衡与容量评估，避免局部节点过载。
- 将 NUMA 拓扑和实例规格纳入部署验证。

## 10. 案例八：Load Average 很高，CPU 利用率却不高

### 现象
Load Average 持续升高，但 CPU idle 比例仍较高，服务响应变慢。

### 假设树
- 大量任务处于不可中断睡眠（常见于 IO 等待）。
- 任务阻塞在 NFS、块设备、驱动或内核锁相关路径。
- 采样时间和负载变化错位。
- 任务处于可运行状态但 CPU 亲和性/配额限制导致等待。

### 证据与验证
```bash
vmstat 1
ps -eo state,pid,ppid,wchan:32,comm --sort=state
pidstat -d -w 1
iostat -xz 1
cat /proc/pressure/{cpu,io} 2>/dev/null
```

找出 D 状态任务及等待点，关联设备延迟和 IO PSI；同时检查 CPU PSI、cgroup throttling。Load Average 包含可运行任务与不可中断睡眠任务，不能直接解释为 CPU 已饱和。

### 处置与复盘
- 优先处理阻塞源或下游设备/挂载异常；避免盲目增加 CPU。
- 对 D 状态持续时间、IO PSI 和依赖服务建立告警。
- 对远程文件系统和块设备增加超时、隔离与降级策略。

## 11. 案例九：容器 OOM，但宿主机还有可用内存

### 现象
容器内进程被 OOM Kill，宿主机 MemAvailable 看起来仍充足。

### 假设树
- cgroup memory.max 达到上限。
- memory.high 引发持续回收与延迟恶化，随后达到硬限制。
- 容器内匿名页、文件页或内核内存增长。
- 观察了错误的 cgroup 层级或采样时点。

### 证据与验证
```bash
cat /proc/<PID>/cgroup
cat /sys/fs/cgroup/<路径>/memory.current
cat /sys/fs/cgroup/<路径>/memory.max
cat /sys/fs/cgroup/<路径>/memory.high
cat /sys/fs/cgroup/<路径>/memory.events
cat /sys/fs/cgroup/<路径>/memory.stat
```

检查 `oom`、`oom_kill`、`high` 等事件计数增量，核实进程所属层级与父级限制。将 memory.current 分解为 anon、file、kernel 等类别，并对齐业务内存曲线。

### 处置与复盘
- 先确认内存增长类型，再决定限流、缓存上限、堆参数或容器规格调整。
- memory.high 是回收压力边界，不等同于 memory.max 的硬限制。
- 不能只提高 memory.max；还需核算节点可承载容量和同机邻居影响。

## 12. 案例十：缓存文件更新后偶发读到旧内容或半成品

### 现象
缓存文件更新期间，部分读者读到不完整内容，或旧请求覆盖新版本。

### 假设树
- 直接在正式路径 truncate/write，读者观察到中间态。
- 临时文件与正式文件不在同一文件系统，rename 语义不满足预期。
- rename 提供原子命名空间切换，但数据/目录项未按持久性要求同步。
- 并发回源缺少版本栅栏，旧请求晚到覆盖新版本。
- 淘汰时仍有进程持有旧文件 FD。

### 验证与设计
1. 在同一文件系统的临时路径完整写入文件。
2. 校验长度、摘要和版本号。
3. 按业务持久性要求执行文件 `fsync`，再 rename 到正式路径。
4. 对需要崩溃后持久化目录项的场景，按文件系统语义同步父目录。
5. 更新元数据时使用单调版本或 CAS/原子脚本，拒绝低版本覆盖高版本。
6. 删除路径不代表已打开 FD 立即释放空间；观察者可继续读取旧 inode。

### 处置与复盘
- 区分原子可见性、数据持久性、并发版本正确性和文件生命周期四个问题。
- 用故障注入验证进程崩溃、主机重启、并发回源乱序和淘汰竞态。
- 设计读者可安全切换的版本目录或不可变文件名，避免原地覆盖。

## 13. 综合模拟面试：从报警到根因

### 场景题

某边缘服务在晚高峰出现 P99 上升和少量请求超时。宿主机 CPU 总利用率约中等，容器 CPU quota 有限制；磁盘写入量增加，内存可用量下降；网卡总带宽未满，但一颗 CPU 的 softirq 明显偏高。请给出前 15 分钟排查方案。

### 推荐答题结构

**第 0–3 分钟：确认影响和保护现场**
- 确认故障开始时间、影响实例比例、请求类型、错误率和 P99。
- 暂停非必要发布/扩容变更，保留最近 10–15 分钟指标和日志。
- 对照正常实例、同机其他容器和上游依赖。

**第 3–7 分钟：并行判断资源压力**
- CPU：看每核利用率、CPU PSI、cgroup throttling 增量、线程级热点。
- IO/内存：看 IO PSI、设备 await/队列、Dirty/Writeback、memory PSI 和 cgroup memory.stat。
- 网络：看每队列包数、IRQ、softnet、qdisc 与驱动丢弃计数增量。

**第 7–12 分钟：建立优先级与证据链**
- 将各类指标按同一时间轴对齐，识别最早出现且与受影响实例一致的异常。
- 每次只验证一个主要假设；选择单实例或小流量对照。
- 若同时存在多个瓶颈，先处理对用户影响最大且证据最强的一项，避免多变量同时变更。

**第 12–15 分钟：缓解与回滚**
- 采取最小风险缓解措施，如限制非关键写入/并发、摘除明确异常实例或按容量评估调整资源。
- 写清成功指标、观察窗口、停止条件和回滚动作。
- 修复后继续观察至少一个业务周期，确认无反弹和副作用。

### 评分标准（每项 0–4 分）

| 维度 | 0 分 | 2 分 | 4 分 |
|---|---|---|---|
| 影响界定 | 直接猜根因 | 能描述部分影响 | 有范围、时间线和业务指标 |
| 指标选择 | 只看 top | 能覆盖主要资源 | 能按层次选择增量指标与对照组 |
| 机制理解 | 混淆概念 | 解释部分机制 | 能讲清内核路径与限制边界 |
| 假设验证 | 结论先行 | 有验证命令 | 每个假设可证伪且有反证 |
| 风险控制 | 直接改配置/重启 | 知道回滚 | 有灰度、停止条件、回滚和副作用评估 |
| 表达结构 | 零散罗列 | 有基本顺序 | 结论、证据、验证、处置、复盘闭环 |

建议总分 18 分以上视为具备较好的排障表达基础；评分仅用于训练，不等同于真实岗位录用标准。

## 14. 面试题（165–180）

165. 线上排障时，为什么必须先界定影响范围和时间线？
166. CPU 总利用率不高但 P99 升高，如何区分 throttling、单核热点和下游阻塞？
167. 如何使用 cgroup v2 的 cpu.stat 证明容器发生了 CPU throttling？
168. 进程 RSS 稳定但宿主机 MemAvailable 下降，如何区分 Page Cache 与 Slab 增长？
169. 如何判断 Dirty/Writeback 增长是否与应用 P99 有因果关系？
170. df 与 du 不一致时，为什么要同时检查 deleted-open 文件和 inode 使用率？
171. 带宽未满但 softirq 很高，如何证明瓶颈来自 PPS 而非吞吐？
172. NIC drop、softnet drop、qdisc drop 和 Socket drop 的观测位置分别是什么？
173. MemAvailable 充足为什么仍可能出现高阶页分配失败？
174. Load Average 高而 CPU 不高时，如何定位 D 状态任务及其等待源？
175. 容器 OOM 但宿主机仍有内存，如何通过 memory.events 和 memory.stat 建立证据链？
176. NUMA 远端内存访问如何影响吞吐和尾延迟？如何验证？
177. rename 的原子可见性为什么不等于崩溃后的持久性？
178. 并发回源时如何防止低版本响应覆盖高版本缓存？
179. 线上排障为什么不能同时修改多个参数？如何设计灰度和回滚？
180. 如何把业务 P99、CPU、内存、IO、网络指标组织成一条可验证的因果链？

## 15. 2 分钟面试表达

Linux 线上排障我会先从业务影响出发，明确故障时间、实例范围、请求类型和延迟/错误率变化，再把业务指标与主机、容器指标放到同一时间线。资源层面按 CPU、内存、存储、网络分层：CPU 不只看总利用率，还看每核热点、CPU PSI 和 cgroup throttling；内存区分匿名页、Page Cache、Slab，并结合 cgroup 事件；存储看设备延迟、队列、脏页回写和 IO PSI；网络则区分网卡、softnet、qdisc、Socket 等不同层次的丢弃。每个根因假设都要有支持证据、反证和下一步验证，优先通过单实例或小流量对照验证。缓解措施必须有成功指标、停止条件和回滚方案。最后通过修复前后对照、持续观察和复盘，确认不是指标巧合，并把监控、容量边界和故障演练补齐。

## 16. 掌握检查表

- [ ] 能在 3 分钟内说明影响范围、时间线和当前保护措施。
- [ ] 能区分 CPU 饱和、CPU throttling、调度等待和 IO 阻塞。
- [ ] 能区分 RSS、Page Cache、Slab、cgroup 内存与宿主机可用内存。
- [ ] 能用增量指标判断磁盘、回写和网络丢弃发生在哪一层。
- [ ] 能解释 MemAvailable 与高阶连续页分配能力的区别。
- [ ] 能识别 NUMA、IRQ、softirq 和业务线程布局之间的关系。
- [ ] 能区分 rename 原子可见性、fsync 持久性和缓存版本正确性。
- [ ] 能为每个假设设计可证伪的验证步骤。
- [ ] 能给出灰度、回滚、停止条件和复盘动作。
- [ ] 能在 2 分钟内形成结构清晰、证据驱动的面试回答。

## 17. 参考资料与版本边界

- Linux kernel documentation：内存管理、虚拟内存、块层、网络、PSI、cgroup v2 文档。
- `proc(5)`、`proc_meminfo(5)`、`proc_pid_smaps(5)`、`cgroups(7)`、`systemd.resource-control(5)`。
- `iostat(1)`、`pidstat(1)`、`vmstat(8)`、`ethtool(8)`、`numastat(8)`、`perf(1)` 手册页。

注意：内核计数器、驱动统计字段、调度器实现、cgroup 文件和发行版工具版本可能不同。以目标机器实际内核版本及其文档为准；本课命令用于建立排查方向，不保证所有发行版都具备相同字段或工具。
