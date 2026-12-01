# 面试高频题库

> 题库用于训练解释能力。每道题后续补充：答案提纲、架构图/代码、追问、个人薄弱点和复习状态。

## 一、CDN 基础
1. CDN 的整体架构是什么？
2. 一次 CDN 请求从 DNS 到内容返回经过哪些组件？
3. CDN 缓存命中和回源流程是什么？
4. 缓存穿透、击穿、雪崩分别是什么，如何处理？
5. 如何设计缓存刷新和预热？
6. CDN 节点如何注册、发现和管理？
7. 节点故障如何检测、摘除和恢复？

## 二、直播流媒体
8. 直播推流和拉流的完整流程是什么？
9. RTMP、HTTP-FLV、HLS、WebRTC 有什么区别？
10. 直播延迟由哪些环节决定？
11. GOP、I/P/B 帧分别是什么？
12. 转码和转封装有什么区别？
13. 如何定位直播卡顿、断流和首屏慢？

## 三、网络协议
14. TCP 三次握手和四次挥手分别解决什么问题？
15. TCP 如何实现可靠传输？
16. 流量控制和拥塞控制有什么区别？
17. TIME_WAIT 和 CLOSE_WAIT 的区别是什么？
18. HTTP/1.1、HTTP/2、HTTP/3 有什么区别？
19. QUIC 如何实现可靠传输、多路复用和连接迁移？
20. 如何使用 tcpdump、ss、mtr 定位网络问题？

## 四、Go 与 Linux
21. Go GMP 调度模型是什么？
22. Go 网络 IO 如何与 runtime netpoller 配合？
23. 如何定位 Goroutine 泄漏和数据竞争？
24. Channel、Mutex、Atomic 如何选择？
25. Go GC 的基本流程是什么？
26. 如何使用 pprof 定位 CPU、内存和锁竞争问题？
27. Epoll LT 与 ET 有什么区别？
28. Linux 零拷贝是什么，解决什么开销？
29. 如何排查 FD 耗尽、端口耗尽和连接队列溢出？

## 五、调度、监控与稳定性
30. 如何设计 CDN 智能调度系统？
31. 调度系统如何构建候选节点集合？
32. 如何判断节点健康，如何避免误摘除？
33. DNS TTL 对故障切换有什么影响？
34. 如何监控几千个边缘节点？
35. 如何控制 Prometheus 指标基数？
36. 如何设计告警去重、抑制和收敛？
37. 如何设计配置灰度发布、确认和回滚？
38. 热点直播流量突增时如何保障服务？
39. 如何防止节点故障导致流量雪崩？

## 六、系统设计
40. 设计一个 CDN 节点管理平台。
41. 设计一个直播 CDN 调度系统。
42. 设计一个 CDN 监控平台。
43. 设计一个百万级长连接服务。
44. 设计一个直播流分发和回源保护系统。

## 七、Linux 进程与资源治理
45. fork、exec 和 wait 分别负责什么？为什么常见服务启动流程会组合使用它们？
46. 僵尸进程和孤儿进程有什么区别？如何正确处理 Zombie？
47. SIGTERM、SIGKILL、SIGCHLD 的语义和使用边界是什么？
48. 为什么信号处理函数不能随意调用日志、内存分配和加锁函数？
49. fork/exec 对文件描述符继承有什么影响？CLOEXEC 解决什么问题？
50. 如何定位 FD 泄漏？RLIMIT_NOFILE 与系统 file-max 有什么区别？
51. ulimit、systemd LimitNOFILE/TasksMax 和 cgroup v2 分别限制什么？
52. 如何区分主机全局 OOM 与 cgroup 内存上限触发？
53. 线程数持续增长可能触发哪些资源限制？如何建立有界并发？
54. PSI 的 CPU、memory、IO pressure 分别能说明什么问题？
55. pipe、共享内存、消息队列和 Unix Domain Socket 如何选择？

## 八、Linux 内存管理与虚拟内存
56. 虚拟地址、物理地址、页表和 TLB 分别解决什么问题？
57. TLB miss 与 page fault 有什么区别？
58. Minor Fault 和 Major Fault 分别可能由哪些场景触发？
59. mmap、MAP_SHARED 和 MAP_PRIVATE 的语义是什么？
60. Buffered IO 与 Page Cache 是什么关系？Direct IO 一定更快吗？
61. 脏页为什么需要 writeback？write() 成功是否代表数据已经持久化？
62. kswapd 与 direct reclaim 有什么区别？为什么会影响请求 P99？
63. 匿名页、干净文件页和脏文件页分别如何回收？
64. Swap、memory pressure 与 thrashing 有什么关系？
65. Buddy allocator 与 Slab/SLUB 分别管理什么？
66. overcommit、THP 和 NUMA 会带来哪些性能影响？
67. cgroup v2 的 memory.high 与 memory.max 有什么区别？
68. 为什么宿主机仍有可用内存，容器也可能触发 OOM？
69. Go Heap 稳定但 RSS 增长，应该从哪些映射和内存类别排查？

## 九、Linux 文件系统与存储 IO
70. VFS、dentry、inode、struct file 和 FD 分别是什么？
71. unlink 后为什么文件仍可能占用磁盘空间？
72. Buffered IO、mmap 与 Direct IO 的路径和适用边界是什么？
73. Journaling、fsync 与应用数据持久性之间有什么区别？
74. rename 的原子可见性与崩溃持久性有什么区别？
75. df 显示磁盘满但 du 汇总不大，如何排查？
76. inode 耗尽与数据块耗尽有什么区别？
77. Linux Block Layer、BIO 和 blk-mq 分别处于什么位置？
78. 如何设计 CDN 缓存文件的安全发布、淘汰与恢复？

## 十、Linux 网卡数据路径与高 PPS
79. Linux 网卡接收数据从 DMA 到应用 recv 的主要路径是什么？
80. RX Ring、Descriptor 和 DMA 分别解决什么问题？
81. 为什么高 PPS 场景不能简单采用每包一次硬中断？NAPI 如何工作？
82. NET_RX softirq 与 ksoftirqd 有什么关系？
83. RSS、RPS、RFS、XPS 的区别是什么？
84. RSS 为什么不一定能把单条热点流分散到多个 CPU？
85. GRO、GSO、TSO 和 checksum offload 分别做什么？
86. RX dropped、softnet dropped、qdisc dropped 和 Socket drop 如何区分？
87. 为什么带宽不高但 PPS 很高时 CPU 仍可能打满？
88. 如何定位单核 softirq 100% 而其他 CPU 较空闲？
89. 增大 RX Ring 是否一定能解决丢包？为什么可能增加延迟？
90. CDN 边缘节点如何建立网卡队列、CPU、PPS 和业务 P99 的关联监控？

## 十一、Linux CPU 调度、多核与隔离
91. Linux 调度器的调度对象是什么？进程和线程如何参与调度？
92. Linux 常见调度类有哪些？SCHED_OTHER、SCHED_FIFO、SCHED_RR 有何区别？
93. CFS 的 vruntime 和权重分别表达什么？
94. EEVDF 相比传统 CFS 公平调度思路有什么演进？
95. per-CPU run queue 有什么好处？任务为什么会迁移？
96. 上下文切换为什么可能损害缓存局部性？
97. CPU affinity、cpuset 和 IRQ affinity 有什么区别？
98. 为什么绑核不一定提高性能？
99. NUMA 的本地内存和远端内存访问有什么差异？
100. cgroup v2 的 cpu.max 与 cpu.weight 有什么区别？
101. CPU throttling 为什么会造成周期性 P99 延迟尖峰？
102. CPU PSI 与 CPU 利用率、Load Average 有什么区别？
103. 如何定位主机 CPU 不高但容器业务延迟很高？
104. Go 的 GOMAXPROCS 与容器 CPU quota 有什么关系？
105. Java 线程池并发度过高为什么可能降低吞吐？
106. CDN 边缘节点如何设计 IRQ、softirq、业务线程和 NUMA 的 CPU 布局？

 
## 十二、Linux 虚拟内存、Page Cache 与内存回收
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

## 十三、Linux 文件系统与块设备 IO
121. VFS 为什么存在？dentry、inode、struct file 与 FD 分别是什么？
122. 文件名为什么不等于 inode？硬链接和打开 FD 有什么关系？
123. unlink 后为什么文件仍可能占用磁盘空间？
124. Buffered IO、mmap 与 Direct IO 的主要路径和取舍是什么？
125. 文件系统 journaling 保护什么？为什么不等于应用数据持久化？
126. write、fdatasync 与 fsync 的语义有何区别？
127. rename 在什么条件下具备原子可见性？它是否保证断电持久性？
128. 为什么安全替换文件时还需要考虑父目录 fsync？
129. Linux Block Layer、bio 与 blk-mq 分别处于什么位置？
130. df 显示磁盘满而 du 不大，如何定位？
131. inode 耗尽和数据块耗尽的表现有何不同？
132. 为什么现代 NVMe 设备不能只用单一队列深度或 %util 判断饱和？
133. CDN 缓存文件如何避免读者读到半成品？
134. 并发回源时如何避免旧版本覆盖新版本，并安全淘汰仍被打开的文件？

 
## 十四、Linux Buddy Allocator、Slab/SLUB 与内存碎片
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

 
## 十五、Linux 主机内存与性能诊断实战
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

## 十六、Linux 线上故障案例与综合排障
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

## 十七、Linux 与 Go/Java 运行时联动排障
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

## 十八、Go/Java 容量建模与性能压测
197. QPS、Throughput、Arrival Rate 和并发数分别是什么？为什么不能混用？
198. Little's Law 的公式是什么？适用条件和统计口径有哪些？
199. 为什么不能将 P99 延迟直接代入 Little's Law 计算并发？
200. 如何从单请求 CPU 时间和目标 RPS 粗估 CPU 核数？该估算遗漏了什么？
201. CPU-bound、IO-bound 和 Mixed 服务的容量瓶颈有何区别？
202. 单实例容量为什么应由 CPU、内存、网络、FD、连接池和下游中的最小边界决定？
203. Go 的 Goroutine、GOMAXPROCS 与 OS Thread 分别是什么关系？如何做有界并发？
204. Go HTTP Transport 的连接复用和连接上限会如何影响容量？
205. Java 线程池的核心线程数、最大线程数、队列和拒绝策略如何协同设计？
206. JDK 21 虚拟线程能解决什么问题？为什么不能消除数据库连接池瓶颈？
207. 为什么 JVM 的 Xmx 不等于 Java 进程总内存上限？
208. Closed-loop 与 Open-loop 压测模型有什么区别？各自适合什么场景？
209. Coordinated Omission 是什么？它如何导致尾延迟被低估？
210. 如何设计阶梯压测？如何判断服务到达容量拐点？
211. 压测时为什么必须监控压测机自身资源？
212. 如何区分应用服务饱和与数据库/缓存等下游先饱和？
213. 为什么无界队列和无限重试会放大过载故障？
214. 如何从单实例安全容量推导满足 N+1 冗余的集群实例数？
215. 单机容量乘实例数为什么不一定等于集群容量？
216. 一份可信的容量压测报告必须包含哪些环境、负载、SLO 和资源信息？

## 十九、高并发服务过载保护与背压
217. 服务过载的本质是什么？为什么持续供需失衡会导致队列增长？
218. CPU 不高但服务已经过载，可能有哪些原因？
219. 固定窗口、滑动窗口、令牌桶和漏桶分别有什么优缺点？
220. 令牌桶的补充速率和桶容量分别控制什么？如何设置突发额度？
221. QPS 限流与并发限制有什么区别？为什么通常需要组合使用？
222. 为什么无界队列不能解决长期过载？队列长度和排队时间如何关联？
223. 背压是什么？同步 API、消息消费和流式处理分别如何实施背压？
224. 什么是负载削减？如何设计请求优先级并保护核心流量？
225. Bulkhead 隔离舱解决什么问题？隔离过细有什么代价？
226. Deadline 与逐层固定 timeout 有什么区别？如何传播剩余时间预算？
227. 限流、熔断、降级和隔离分别保护什么边界？
228. 重试为什么可能形成流量放大？如何设计重试预算？
229. 实例本地限流和集中式全局限流各有什么优缺点？
230. 如何使用配额租约降低全局限流中心的请求压力？需要处理哪些一致性边界？
231. 限流服务不可用时，什么场景应该 fail-open，什么场景应该 fail-closed？
232. Go 服务如何通过信号量和有界 Channel 实现有界并发？
233. Java 线程池的有界队列和拒绝策略如何与 HTTP 过载响应配合？
234. 如何从 offered RPS、completed RPS、P99、队列和拒绝率判断过载位置？
235. 实例健康检查超时导致级联摘除时，如何保护剩余实例？
236. 如何设计一套从入口限流到下游隔离、降级和恢复的完整过载保护方案？

## 答题记录模板

### 题目
待填写。

### 结论（30 秒）
待填写。

### 原理与流程（2 分钟）
待填写。

### 架构图 / 代码
待填写。

### 关键取舍与边界
待填写。

### 追问
待填写。

### 自评
- 原理准确：
- 能独立表达：
- 能联系实际：
- 需要复习：


## 二十、分布式熔断、服务隔离与故障恢复

237. Circuit Breaker 的 Closed、Open、Half-Open 三种状态分别是什么？状态如何转换？
238. 为什么熔断器需要 minimum number of calls？低流量服务应如何处理采样不足？
239. Failure Rate 与 Slow Call Rate 分别捕获什么问题？二者如何配合？
240. 哪些错误应该计入熔断失败率？为什么业务 4xx、本地限流和主动取消通常需要排除？
241. 为什么只根据 HTTP 状态码配置熔断规则可能产生误判？
242. 实例本地熔断与集中式全局熔断有什么优缺点？为什么通常采用集中配置、本地执行？
243. 全局同时 Open 或同时 Half-Open 可能带来什么问题？如何错峰和限速？
244. Bulkhead 解决什么问题？线程池隔离、连接池隔离和并发额度隔离分别保护什么资源？
245. Bulkhead 隔离过粗或过细分别有什么风险？如何确定隔离粒度？
246. Bulkhead 已满时的本地拒绝是否应计入下游熔断失败率？为什么？
247. Timeout、Deadline 和取消传播有什么区别？为什么连接池等待也必须纳入预算？
248. 重试与熔断器的组合顺序如何影响失败统计？每次尝试计数和最终结果计数有何差异？
249. 为什么重试可能放大级联故障？如何通过预算、退避、抖动和幂等控制风险？
250. Half-Open 阶段为什么不能立即恢复全部流量？如何设计探测和渐进放量？
251. 如何避免熔断器在 Closed、Open、Half-Open 之间频繁抖动？
252. 依赖恢复后，除了端口健康，还应验证哪些真实业务路径和容量指标？
253. 如何设计指标区分熔断拒绝、Bulkhead 拒绝、下游超时和业务降级？
254. 一个依赖故障但其他依赖正常，如何证明隔离舱真正阻断了故障传播？
255. Go/Java 服务使用熔断库时，哪些配置、异常分类、装饰器顺序和线程模型需要做版本验证？
256. 请设计一套多依赖服务的过载保护与故障恢复方案，说明限流、超时、重试、熔断、隔离、降级和恢复之间的协作关系？

## 二十一、分布式幂等、去重与重试安全

257. 为什么网络超时后客户端无法判断服务端是否已经执行成功？
258. 幂等的业务定义是什么？为什么幂等不等于代码只执行一次？
259. 幂等键应该由谁生成？如何保证重试时保持不变？
260. 为什么需要将幂等键与调用方、业务类型和请求摘要绑定？
261. 相同幂等键、不同请求参数时应该如何处理？为什么不能直接返回首次结果？
262. 为什么“先 SELECT 再 INSERT”无法保证并发幂等？数据库唯一约束如何兜底？
263. PROCESSING、SUCCEEDED、FAILED_FINAL 和 RETRYABLE 状态分别代表什么？
264. 业务写入与幂等记录如何放在同一事务中？事务外副作用怎么办？
265. 为什么本地数据库事务不能保证远端 HTTP 调用只执行一次？
266. Outbox 模式解决什么问题？为什么消费端仍然需要去重？
267. 消息消费去重记录与业务变更为什么必须保持原子性？
268. 如何设计幂等记录 TTL？过早清理会导致什么问题？
269. 长时间 PROCESSING 如何恢复？为什么不能简单删除后重新执行？
270. 租约与 fencing token 分别解决什么问题？旧执行者如何被阻止？
271. Exactly-once 与 at-least-once 有什么区别？如何准确描述端到端业务效果？
272. 外部支付、短信或第三方 API 不支持幂等键时，如何降低重复副作用风险？
273. 如何处理“业务已提交但响应丢失”的请求重试？
274. 多实例服务为什么不能只用进程内 map 做幂等去重？
275. 如何设计幂等、重试、熔断、Outbox 和对账之间的协作关系？
276. 请设计一个支持并发重试、消息重复投递和结果未知恢复的可靠订单创建流程。

## 二十二、分布式事务、Saga 与补偿机制

277. 为什么单个数据库事务无法自然覆盖跨服务 HTTP 调用和多个数据库？
278. 分布式事务设计前应先明确哪些业务不变量、一致性目标和恢复时限？
279. Saga 的基本思想是什么？为什么补偿不等于数据库回滚？
280. 编排式 Saga 与协同式 Saga 的区别、优缺点和适用场景是什么？
281. Saga 为什么必须持久化流程状态？服务重启后如何恢复？
282. 正向步骤 A、B、C 中 C 失败，为什么通常按逆序补偿？并行分支如何处理？
283. 补偿操作为什么也必须幂等？补偿失败时流程应进入什么状态？
284. 哪些业务动作无法真正补偿？如何设计人工处理和业务兜底？
285. TCC 的 Try、Confirm、Cancel 分别负责什么？与 Saga 有什么区别？
286. 什么是 TCC 空回滚、悬挂和幂等问题？如何通过参与者状态表解决？
287. TCC 资源预留超时如何处理，才能避免误释放已经确认的资源？
288. Outbox 如何解决业务数据与事件发布的双写问题？它为什么仍然需要消费端去重？
289. 事务消息与 Outbox 的核心差异是什么？哪些语义必须依赖具体消息中间件版本？
290. 两阶段提交的 Prepare 与 Commit/Abort 阶段分别做什么？主要故障和资源代价是什么？
291. 什么时候应优先使用本地事务，而不是引入 Saga 或 XA？
292. Saga 步骤超时但结果未知时，为什么应先查询 command_id 对应的业务事实？
293. 如何处理多个 Saga 并发修改同一订单、账户或库存资源？
294. 如何设计 Saga 的监控指标、对账任务和人工恢复入口？
295. 一个 Saga 编排器宕机后，如何安全恢复流程并避免重复执行步骤？
296. 请设计订单、库存、账户和履约跨服务流程，说明正向步骤、补偿、幂等、超时、对账和人工接管策略？
