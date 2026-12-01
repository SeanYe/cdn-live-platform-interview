# 第五十四课：Linux 虚拟内存、Page Cache 与内存回收

> 目标：从进程虚拟地址空间一路追踪到物理页、文件缓存和内存回收，能够解释缺页、脏页回写、内存压力与容器 OOM，并用指标建立可验证的排障路径。

## 1. 范围与边界

本课聚焦 Linux 内存管理和文件页缓存。页分配器、Slab/SLUB 对象分配细节另见内存分配器专题；文件系统元数据、块层与持久化语义见第五十五课；容器资源治理的 Kubernetes 视角见云原生模块。

先区分几个常被混用的量：
- **虚拟地址空间（VSZ）**：进程可见的地址映射范围，不等于实际占用的物理内存。
- **RSS**：当前驻留在物理内存中的映射页估算；共享页会在多个进程 RSS 中重复计数。
- **PSS**：按共享进程数分摊共享页，适合估算进程组的实际物理内存份额。
- **Page Cache**：文件内容在内存中的缓存，不是“无用内存”；内存压力下可回收的干净页可快速释放。
- **匿名内存**：不直接对应文件内容的映射，如堆、栈和匿名 mmap；其回收通常涉及 swap 或丢弃可重建内容。

## 2. 虚拟地址、页表与 TLB

每个进程拥有独立的虚拟地址空间视图。CPU 访问虚拟地址时，MMU 根据页表完成虚拟页到物理页框的转换；TLB 缓存近期地址转换，降低页表遍历成本。

典型层次（具体层级受架构与页大小影响）：
1. 用户态指令产生虚拟地址。
2. MMU 查询 TLB；命中则直接获得物理地址。
3. TLB 未命中时进行页表遍历；页表项有效时填充 TLB。
4. 若映射不存在、权限不允许或需要按需建立映射，则触发 page fault，由内核处理。
5. 内核建立/更新映射后返回用户态，或向进程发送异常信号（例如非法访问导致 SIGSEGV）。

**TLB miss 不等于 page fault**：前者通常只是地址转换缓存未命中，页表遍历仍可能成功；后者进入内核异常处理路径。

## 3. Minor Fault 与 Major Fault

- **Minor page fault**：不需要从存储设备读取页面即可完成映射或分配，例如首次触碰匿名页、已有 Page Cache 页建立进程映射、写时复制（COW）等。
- **Major page fault**：处理缺页需要等待存储 IO，例如所需文件页不在内存中而必须读取。统计口径和具体路径依内核版本、文件系统及映射类型而异。

排查时不要把 major fault 数直接等同于磁盘读吞吐：应结合进程级缺页计数、设备延迟、IOPS、Page Cache 命中和业务延迟判断。

常用观测：
```bash
# 进程缺页统计（字段名称依 procps 版本）
pidstat -r -p <PID> 1
cat /proc/<PID>/stat
# 主机内存与虚拟内存活动
vmstat 1
grep -E '^(pgfault|pgmajfault|pswpin|pswpout|pgscan|pgsteal)' /proc/vmstat
```

## 4. mmap 与共享语义

`mmap` 将文件或匿名对象映射进进程虚拟地址空间。映射建立本身通常不意味着全部数据立即读入 RAM；页面可能在首次访问时按需调入。

- `MAP_SHARED`：多个映射可观察共享页上的修改；对文件映射的修改会形成脏页，后续由内核回写。需要持久性保证时还要考虑 `msync` / `fsync` 等同步语义。
- `MAP_PRIVATE`：私有写时复制映射。初始内容可来自文件页缓存，写入时创建私有副本，不把该修改写回原文件。
- 匿名映射：常用于运行时堆、栈或显式内存区域，不对应普通文件内容。

不要把“MAP_SHARED 可见”误解为“写入立即落盘”；可见性、回写和崩溃持久性是不同问题。

## 5. Page Cache、Buffered IO 与 Direct IO

普通 buffered read/write 通常经过 Page Cache：
- 读：先查文件页缓存，命中则从内存复制到用户缓冲区；未命中时触发文件页读取并缓存。
- 写：通常先把数据复制到 Page Cache 并标记为 dirty，稍后异步 writeback；系统调用成功通常只说明数据已被内核接受，不代表稳定介质已持久化。
- Direct IO：尝试绕过 Page Cache，减少缓存污染或双重缓存，但对地址、长度、偏移对齐和文件系统支持有约束；并不保证更快，且可能与 buffered IO / mmap 混用时引入一致性和性能复杂度。

是否采用 Direct IO 应基于工作集、访问模式、缓存命中、IO 延迟和应用缓冲策略实测，不能仅凭“绕过缓存”判断。

## 6. 脏页与 writeback

写入 Page Cache 后，页面被标记为 dirty。内核根据脏页阈值、后台回写周期和内存压力启动 writeback；写入方在达到节流条件时也可能被迫参与等待。

常见参数（名称与默认值随内核版本、发行版和 cgroup 配置变化）：
- `vm.dirty_background_bytes` / `vm.dirty_background_ratio`：触发后台回写的阈值。
- `vm.dirty_bytes` / `vm.dirty_ratio`：写入方可能开始被节流的阈值。
- `vm.dirty_expire_centisecs`：脏数据达到一定年龄后可被回写。
- `vm.dirty_writeback_centisecs`：周期性唤醒回写线程的时间间隔。

`fsync(fd)` 请求同步文件数据及恢复该数据所需的元数据；具体持久性还依赖文件系统、设备缓存与硬件是否正确兑现 flush/FUA。文件名创建或替换的持久性还可能需要同步父目录，详见第五十五课。

## 7. 内存回收：kswapd、direct reclaim 与 swap

内存压力出现时，内核尝试回收可回收页面：
- **kswapd**：后台回收线程，通常在空闲页低于水位时被唤醒，尽量提前恢复空闲页。
- **direct reclaim**：分配路径上的任务同步参与回收；如果回收慢或需要等待 IO，分配请求及其上层业务线程可能被阻塞，导致尾延迟上升。
- **文件页回收**：干净文件页通常可直接丢弃，之后需要时再从文件读取；脏页通常要先回写。
- **匿名页回收**：若启用并适用 swap，匿名页可换出；否则回收空间有限，内存压力可能继续恶化。
- **slab 等内核对象**：部分可回收缓存也参与 shrinker 回收，但具体对象可回收性不同。

当系统不断换入换出同一批页面、CPU 时间大量花在回收且业务有效工作减少时，可能出现 thrashing。swap 并非天然有害，但高频 swap in/out 往往是内存工作集超过可用容量的信号。

## 8. THP、NUMA 与 cgroup v2

### Transparent Huge Pages（THP）
THP 尝试用更大的页降低 TLB 压力，但可能增加内存碎片、压缩/整理开销或分配延迟。应结合工作负载观察，不要把 THP 一概开启或关闭。查看：
```bash
cat /sys/kernel/mm/transparent_hugepage/enabled
cat /sys/kernel/mm/transparent_hugepage/defrag
grep -E 'AnonHugePages|HugePages' /proc/meminfo
```

### NUMA
多路服务器通常按 NUMA node 组织 CPU 与内存。远端内存访问可能增加延迟并消耗互联带宽。用 `numastat`、`numactl --hardware` 和进程内存分布检查局部性；绑 CPU 却不关注内存节点，可能造成 CPU 与内存远离。

### cgroup v2
- `memory.current`：当前 cgroup 及其后代的内存使用量。
- `memory.high`：软性高水位；超过后会施加回收压力/节流，不等同于立即 OOM。
- `memory.max`：硬上限；无法满足分配时可能触发该 cgroup 内 OOM。
- `memory.events`：记录 high、max、oom、oom_kill 等事件。
- `memory.stat`：拆分 anon、file、kernel 等内存类别。

```bash
cat /sys/fs/cgroup/<group>/memory.current
cat /sys/fs/cgroup/<group>/memory.high
cat /sys/fs/cgroup/<group>/memory.max
cat /sys/fs/cgroup/<group>/memory.events
cat /sys/fs/cgroup/<group>/memory.stat
```

容器触发 OOM 不要求宿主机整体内存耗尽：该 cgroup 可能先达到自己的 `memory.max`。

## 9. 生产排障路径

### 场景 A：进程 RSS 持续增长
1. 对比 RSS、PSS、匿名页和文件页，不要只看 VSZ。
2. 查看 `/proc/<pid>/smaps_rollup`，必要时按映射检查 `smaps`。
3. 区分堆增长、匿名 mmap、共享库、文件映射和 Page Cache 归属。
4. 对 Go 服务结合 heap profile、runtime 指标和 RSS；Heap 稳定不代表进程所有映射都稳定。
5. 记录采样窗口与负载，避免把短时缓存增长误判为泄漏。

### 场景 B：业务 P99 突增且内存压力上升
1. `vmstat 1` 看 si/so、r、b、wa。
2. `/proc/vmstat` 看 pgscan、pgsteal、pgmajfault、pswpin/out 的变化率。
3. `/proc/pressure/memory` 看 some/full stall 时间。
4. 检查 cgroup `memory.events`、`memory.stat` 与 `memory.current`。
5. 关联块设备延迟和应用 P99，区分 direct reclaim、swap IO、文件回写和真实存储瓶颈。

### 场景 C：宿主机内存看似充足但容器 OOM
检查容器 cgroup 的 memory.max、memory.current、memory.events；同时确认统计口径、父子 cgroup 限额和进程被杀记录。不要只看宿主机 `free`。

## 10. 实验

### 实验一：观察匿名页按需分配
编写小程序申请较大匿名内存，分别只分配不触碰、逐页写入，再观察 RSS、minor fault 与 `/proc/<pid>/smaps`。注意测试规模应受控，避免影响共享机器。

### 实验二：比较 mmap 的共享与私有写入
对临时文件分别使用 MAP_SHARED 和 MAP_PRIVATE 修改映射，检查另一个进程及文件内容的可见性；再比较同步调用前后的持久化行为。实验结果需记录文件系统和内核版本。

### 实验三：观察 Page Cache 与脏页回写
对测试文件执行 buffered write/read，观察 `Dirty`、`Writeback`、`Cached` 和设备写入指标。不要在生产主机执行 drop_caches 或制造大规模脏页。

### 实验四：观察 cgroup 内存高水位
在隔离测试 cgroup 中设置合理的 memory.high，逐步增加匿名内存，观察 memory.events、memory.pressure 与进程延迟；只有在专用环境中才测试 memory.max/OOM。

## 11. 面试题（107–120）

107. VSZ、RSS、PSS 分别表示什么？为什么 RSS 不能简单相加？
108. TLB miss 与 page fault 有什么区别？
109. Minor Fault 与 Major Fault 的区别是什么？如何验证？
110. mmap 建立映射时是否立即分配所有物理页？
111. MAP_SHARED 与 MAP_PRIVATE 的写入语义有何区别？
112. Page Cache 在 buffered read/write 中分别发挥什么作用？
113. Direct IO 为什么不一定比 buffered IO 快？
114. write() 成功是否代表数据已持久化？fsync 解决什么问题？
115. kswapd 与 direct reclaim 有何区别？为什么后者影响请求延迟？
116. 文件页与匿名页的回收路径有何不同？
117. 什么是 memory thrashing？如何通过指标识别？
118. THP 的收益和代价分别是什么？
119. cgroup v2 memory.high 与 memory.max 有什么区别？
120. 宿主机仍有可用内存，容器为什么可能被 OOM Kill？

## 12. 两分钟面试表达

Linux 内存管理要从虚拟地址、物理页和回收机制三个层次理解。进程通过页表建立虚拟地址到物理页的映射，TLB 缓存地址转换；TLB miss 不一定产生缺页异常。缺页处理又分 minor 和 major，后者通常需要存储 IO。文件读写通常经过 Page Cache，写入先变成脏页，再由后台 writeback；write() 成功不代表数据已经持久化，需要根据一致性要求使用 fsync 等接口。内存压力下，kswapd 后台回收，分配路径也可能进入 direct reclaim，后者会把回收等待传导到业务线程。匿名页可能换出，干净文件页可以丢弃，持续换入换出会造成 thrashing。生产排障需要结合 RSS/PSS、vmstat、/proc/vmstat、PSI、cgroup memory.events 和设备延迟，不能只看 free 输出。

## 13. 掌握检查表

- [ ] 能解释 TLB miss、minor fault、major fault 的差异。
- [ ] 能画出 buffered IO、Page Cache、writeback 的关系。
- [ ] 能说明 MAP_SHARED/MAP_PRIVATE 与持久化语义。
- [ ] 能区分 kswapd、direct reclaim、swap 与 thrashing。
- [ ] 能读取 memory.current/high/max/events/stat。
- [ ] 能结合 PSI、vmstat 和业务 P99 给出排障假设。
- [ ] 能解释容器 OOM 与宿主机剩余内存并存的原因。

## 14. 参考资料

- Linux kernel documentation：Memory Management、Transparent Hugepage Support、cgroup v2。
- `man 2 mmap`、`man 2 fsync`、`man 5 proc`、`man 7 cgroups`。
- Brendan Gregg：Systems Performance（内存、虚拟内存与性能分析章节）。

> 内核回收策略、THP 行为、统计字段和 cgroup 控制器能力存在版本差异；以目标发行版内核文档和实际配置为准。
