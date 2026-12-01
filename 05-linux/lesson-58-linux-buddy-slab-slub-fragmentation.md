# 第五十八课：Linux Buddy Allocator、Slab/SLUB 与内存碎片治理

> 目标：区分物理页分配与内核对象分配，理解 Buddy Allocator、Slab/SLUB、per-CPU cache、内存碎片与 compaction，并能从分配失败、内核内存增长和高阶页申请延迟等现象建立排障路径。

## 1. 范围与边界

Linux 内存分配并非单一分配器：
- **Buddy Allocator**：以页为基本单位管理物理内存页框，负责不同 order 的连续物理页分配。
- **Slab 分配器家族**：在页分配器之上，为内核常用对象提供缓存与复用，减少重复初始化和内部碎片。
- **SLUB**：当前主流 Linux 内核常见的 slab 分配器实现之一，强调较简化的数据结构与快速路径；具体默认实现依内核配置而定。
- **用户态分配器**：glibc malloc、jemalloc、tcmalloc 等管理进程虚拟内存，不等同于内核 SLUB。

本课不把所有“内存碎片”混为一谈，也不将某一内核版本的内部结构当作稳定 ABI。

## 2. Buddy Allocator：按 order 分配连续页

Buddy allocator 将物理内存按 2 的幂次页块组织：
- order 0：1 个基础页。
- order 1：2 个连续页。
- order 2：4 个连续页。
- order n：(2^n) 个连续页。

申请较高 order 时，若对应空闲链表没有合适块，分配器可从更高 order 拆分；释放时，如果伙伴块也空闲，则可合并为更高 order 块。

核心优势是拆分/合并规则相对简单；局限是外部碎片可能导致“总空闲页很多，但找不到足够大的连续物理块”。现代系统还会考虑迁移类型、NUMA node、水位和 GFP 分配标志等约束。

观察：
```bash
cat /proc/buddyinfo
cat /proc/pagetypeinfo
grep -E '^(MemFree|MemAvailable|HugePages|AnonPages|Slab|SReclaimable|SUnreclaim)' /proc/meminfo
```

不要只看 MemFree 判断高阶分配能力；应关注目标 NUMA node、order、迁移类型及实际分配约束。

## 3. 内部碎片与外部碎片

- **内部碎片**：分配块大于实际请求，块内未使用空间被浪费。例如对象缓存按固定 size class 分配。
- **外部碎片**：空闲内存总量足够，但被分割成不连续小块，无法满足连续物理页申请。
- **页级碎片**：高阶连续页申请更容易受到物理布局影响。
- **对象级碎片**：slab 中对象槽位未充分利用，或不同尺寸缓存导致局部空间浪费。

碎片治理不能只依靠“释放更多内存”；还要看分配阶数、迁移能力、页类型和生命周期。

## 4. Slab / SLUB：内核对象缓存

内核频繁创建/销毁许多固定或有限尺寸对象，例如 dentry、inode、task_struct、网络结构等。若每次都直接申请/释放页，会带来额外开销和初始化成本。

Slab 层通过对象缓存（kmem_cache）管理对象：
1. 为特定对象类型或尺寸建立 cache。
2. cache 持有一个或多个 slab；slab 由一个或多个物理页组成。
3. slab 内划分为多个对象槽位。
4. 对象释放后通常回到对应 cache 复用，而不是立刻归还物理页。
5. 当空闲 slab 达到回收条件时，底层页才可能归还页分配器。

因此，`free` 或 MemAvailable 的变化不能直接反映某类内核对象缓存的生命周期。

SLUB 是 slab 家族的一种实现，常见优化包括：
- per-CPU fast path，减少共享锁竞争。
- freelist 维护可分配对象。
- partial/full slab 管理，平衡局部性和空间利用。
- 调试配置可启用 red zoning、poisoning、sanity checks 等，但可能显著改变性能和内存布局。

## 5. per-CPU cache 与并发分配

多核系统若所有 CPU 都争用同一全局对象空闲链表，会产生锁竞争。SLUB 等实现通过 per-CPU 缓存和局部快速路径降低竞争：
- 当前 CPU 优先从本地 freelist 分配/释放。
- 本地资源不足时再访问共享 partial slab 或慢路径。
- CPU 热迁移、远端释放和缓存批量回收会影响局部性与统计表现。

per-CPU cache 提升常见路径吞吐，但也可能让对象短时间滞留在局部缓存，导致观察到的缓存占用不立即下降。具体机制随内核版本变化。

## 6. GFP flags 与分配上下文

内核分配不只是“申请多少字节”，还需要说明当前上下文允许做什么：
- 是否允许睡眠/直接回收。
- 是否允许 IO 或文件系统操作。
- 是否必须从特定 NUMA node 或 DMA zone 分配。
- 是否要求高阶连续页。
- 当前是否处于中断、原子上下文或持有自旋锁。

常见概念包括 `GFP_KERNEL`、`GFP_ATOMIC`、`__GFP_HIGHMEM`（架构相关）等。不能在不允许睡眠的上下文中调用可能阻塞的分配路径。GFP 标志集合和语义细节依内核版本演进，应查阅目标版本内核文档。

## 7. Compaction 与高阶页分配

当高阶连续页不足时，内核可尝试内存规整（compaction）：
1. 选择可迁移页面并将其迁移到其他位置。
2. 释放出连续的物理页范围。
3. 再尝试满足高阶分配。

规整可能消耗 CPU，并触发额外页迁移与缓存扰动。THP、HugeTLB 或驱动高阶页需求都可能受到碎片影响。回收（reclaim）与规整（compaction）不同：
- reclaim 通过回收页面增加空闲页数量。
- compaction 主要改变页面布局，形成更大的连续空闲区域。
二者可能在分配慢路径中协作，但不是同一操作。

## 8. NUMA、迁移类型与内存水位

Buddy 分配通常受 NUMA node、zone、水位和迁移类型约束。即使全机存在空闲页，某个 node/zone 仍可能无法满足当前约束。

迁移类型用于减少不同用途页面混杂带来的碎片问题。常见类别包括 Unmovable、Reclaimable、Movable，以及 CMA 等专用区域（实际分类和行为依内核版本与配置）。

排查高阶页失败时需要同时查看：
- `/proc/buddyinfo`：各 node/zone 各 order 空闲块数量。
- `/proc/pagetypeinfo`：迁移类型与页块分布。
- `numastat`、`numactl --hardware`：NUMA 分布。
- 内核日志：是否有 allocation failure、compaction 或 OOM 相关信息。

## 9. 观测 Slab 与内核内存

```bash
# 汇总 slab 使用
slabtop -o
grep -E '^(Slab|SReclaimable|SUnreclaim|KernelStack|PageTables)' /proc/meminfo
# 按缓存查看（字段随内核版本变化）
cat /proc/slabinfo
# 内核分配失败/回收相关日志
dmesg -T | grep -Ei 'page allocation failure|compact|oom|slab'
```

重点区分：
- **SReclaimable**：标记为可回收的 slab 内存；不代表在任何时刻都能无成本回收。
- **SUnreclaim**：不可通过普通 shrinker 路径回收的 slab 类别。
- slab cache 对象数量和对象大小可帮助定位增长来源，但需要结合对象创建/销毁速率和工作负载。

若内核启用了适当的 tracepoint，可用 tracefs/perf/eBPF 观察页分配、回收和 slab 分配热点。生产环境启用跟踪前评估开销与权限。

## 10. 常见排障场景

### 场景 A：MemAvailable 不低，但高阶分配失败
1. 确认申请 order、GFP flags、NUMA node 和 zone 约束。
2. 检查 `/proc/buddyinfo` 对应 node/zone 的高阶空闲块。
3. 查看 `/proc/pagetypeinfo` 是否存在迁移类型碎片。
4. 检查 compaction、CMA 或 HugeTLB 配置及内核日志。
5. 判断是否可以改为低阶分配后在软件层聚合，而不是盲目扩大连续页申请。

### 场景 B：主机内存持续增长，进程 RSS 不明显
1. 查看 /proc/meminfo 中 Slab、SReclaimable、SUnreclaim、PageTables、KernelStack。
2. 用 slabtop 定位增长最快的 cache。
3. 结合对象计数、业务连接/文件/网络对象数量分析生命周期。
4. 检查是否为可预期缓存增长、引用泄漏或内核子系统异常。
5. 不要直接执行 drop_caches 作为通用修复；它不能解决所有 slab 增长，也可能引发 IO 抖动。

### 场景 C：大量小对象分配导致内核 CPU 开销高
检查分配热点、对象尺寸、缓存命中和锁竞争；评估对象复用、批量分配、生命周期缩短以及减少跨 CPU 释放。必须通过 trace/perf 和压测确认优化效果。

## 11. 实验

### 实验一：观察 Buddy order 分布
在空闲测试主机采集 `/proc/buddyinfo` 与 `/proc/pagetypeinfo`，记录不同负载阶段各 order 变化。不要在生产环境人为制造内存碎片。

### 实验二：观察 Slab cache
运行 `slabtop`，记录 dentry、inode、网络相关缓存和其他增长明显的 cache；创建/删除大量测试文件或短连接后观察变化，注意缓存可能延迟回收。

### 实验三：区分 reclaim 与 compaction
在专用虚拟机/测试内核环境观察分配压力下的 reclaim/compaction tracepoint 和内核日志，比较只增加空闲页与形成连续页块的区别。此实验不应在共享生产节点执行。

### 实验四：用户态分配器边界
对比进程 RSS、匿名映射与内核 slab 指标，说明 malloc/free、内核页分配和 SLUB 对象缓存分别处于哪一层。避免将用户态 allocator 的 arena 碎片直接归因于 SLUB。

## 12. 面试题（135–148）

135. Buddy Allocator 管理的基本单位是什么？order 0 和 order 3 分别代表多少页？
136. Buddy allocator 如何拆分和合并伙伴块？
137. 什么是内部碎片与外部碎片？二者如何区分？
138. Slab/SLUB 解决什么问题？它与 Buddy Allocator 是什么关系？
139. 为什么内核需要 kmem_cache，而不是所有对象都直接申请页？
140. per-CPU freelist 如何降低分配竞争？可能带来什么观测偏差？
141. GFP_KERNEL 与 GFP_ATOMIC 的使用上下文有何区别？
142. 为什么高阶页申请可能在 MemAvailable 充足时失败？
143. reclaim 与 compaction 的目标有何不同？
144. THP 为什么可能受到外部碎片和 compaction 影响？
145. SReclaimable 与 SUnreclaim 分别代表什么？
146. 如何使用 buddyinfo、pagetypeinfo 和 slabtop 定位内存问题？
147. 进程 RSS 稳定但宿主机内核内存增长，应该如何排查？
148. 用户态 malloc 碎片与内核 SLUB 碎片有什么区别？

## 13. 两分钟面试表达

Linux 内存分配分为页级和对象级。Buddy Allocator 管理物理页框，以 2 的幂次 order 分配连续页，通过拆分和伙伴合并管理空闲块；高阶页申请可能因为外部碎片、NUMA/zone 约束或迁移类型而失败，即使系统总空闲内存不少。内核中的大量固定尺寸对象由 Slab/SLUB 缓存管理，底层 slab 由 Buddy 分配器提供物理页，per-CPU freelist 减少多核分配竞争。内存规整 compaction 通过迁移可移动页面形成连续空间，和 reclaim 回收页面不是同一概念。排障时要结合 buddyinfo、pagetypeinfo、slabtop、/proc/meminfo、NUMA 分布和内核日志，区分页级碎片、对象缓存增长和用户态 allocator 问题。

## 14. 掌握检查表

- [ ] 能解释 Buddy order、拆分与伙伴合并。
- [ ] 能区分内部碎片、外部碎片和对象缓存占用。
- [ ] 能画出 Buddy 与 Slab/SLUB 的层次关系。
- [ ] 能解释 per-CPU cache 和 GFP 分配上下文。
- [ ] 能区分 reclaim 与 compaction。
- [ ] 能使用 buddyinfo、pagetypeinfo、slabtop 和 /proc/meminfo。
- [ ] 能排查 RSS 稳定但内核内存增长的场景。

## 15. 参考资料

- Linux kernel documentation：Memory Management、Physical Memory、SLUB allocator、Compaction。
- `man 5 proc`（`/proc/buddyinfo`、`/proc/slabinfo` 等内核接口说明需结合内核文档）。
- 目标发行版对应版本的内核源码与配置。

> Buddy、SLUB、GFP、迁移类型和 tracepoint 均可能随内核版本及配置变化；本课给出的是概念模型，生产排障以目标内核源码和文档为准。
