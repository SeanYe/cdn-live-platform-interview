# 学习进度跟踪

状态定义：
- `未开始`：尚未学习。
- `学习中`：正在阅读或实验。
- `待复述`：看过资料，但还不能脱稿讲清。
- `已掌握`：能够解释原理、流程、边界，并回答常见追问。
- `需复习`：曾掌握但复述不稳定。

| 模块 | 状态 | 自评（1–5） | 最近复习 | 薄弱点 / 下一步 |
|---|---|---:|---|---|
| CDN 架构与缓存 | 未开始 | 0 | — | |
| CDN 节点管理 | 未开始 | 0 | — | |
| 直播整体链路 | 未开始 | 0 | — | |
| RTMP / HTTP-FLV / HLS | 未开始 | 0 | — | |
| WebRTC / 音视频基础 | 未开始 | 0 | — | |
| TCP/IP | 未开始 | 0 | — | |
| HTTP / QUIC | 未开始 | 0 | — | |
| Go GMP / 并发 | 未开始 | 0 | — | |
| Go 网络编程 | 未开始 | 0 | — | |
| Linux IO / Epoll | 未开始 | 0 | — | |
| Linux 进程与资源治理 | 未开始 | 0 | — | fork/exec/wait、信号、FD、RLIMIT、cgroup 与 OOM |
| Linux 主机性能诊断实战 | 未开始 | 0 | — | CPU/PSI、cgroup、RSS/Page Cache/Slab、Buddy、存储 IO、网络丢包与统一时间线 |
| Linux 线上故障案例与综合模拟面试 | 未开始 | 0 | — | 影响界定、时间线、假设树、CPU/内存/IO/网络证据链、灰度回滚与综合表达 |
| Linux 与 Go/Java 运行时联动排障 | 未开始 | 0 | — | GMP/JVM 线程、GC、堆外内存、RSS/PSS、cgroup、CPU/网络与业务 P99 证据链 |
| Go/Java 容量建模与性能压测 | 未开始 | 0 | — | Little's Law、CPU/内存/网络预算、并发边界、开环/闭环压测、容量拐点与 N+1 集群估算 |
| 高并发服务过载保护与背压 | 未开始 | 0 | — | 令牌桶、并发限制、有界队列、背压、负载削减、隔离舱、熔断、重试预算与分布式配额 |
| 分布式熔断与故障恢复 | 未开始 | 0 | — | Closed/Open/Half-Open、失败分类、慢调用熔断、Bulkhead、Deadline、重试预算、半开探测与渐进恢复 |
| 分布式幂等与去重 | 未开始 | 0 | — | 幂等键、请求摘要、唯一约束、状态机、事务边界、Outbox、消息去重、租约与对账 |
| 分布式事务与 Saga | 未开始 | 0 | — | 本地事务边界、Saga 编排/协同、补偿、TCC、Outbox、事务消息、2PC、流程恢复与对账 |
| 分布式任务调度与可靠执行 | 未开始 | 0 | — | 任务状态机、原子领取、租约与 fencing token、延迟队列、分片、重试预算、misfire、死信与恢复 |
| Linux 虚拟内存与回收 | 未开始 | 0 | — | 页表、缺页、Page Cache、writeback、reclaim、swap、cgroup memory |
| Linux 文件系统与存储 IO | 未开始 | 0 | — | VFS、inode/dentry、extent、fsync、rename、块层、inode 与 deleted-open 排障 |
| Linux 网卡数据路径与高 PPS | 未开始 | 0 | — | NIC RX/TX Queue、DMA、NAPI、softirq、RSS/RPS/RFS/XPS、offload 与丢包定位 |
| Linux CPU 调度与隔离 | 未开始 | 0 | — | CFS/EEVDF、run queue、CPU affinity、NUMA、cpu.max、throttling、PSI |
| Linux 内存分配器与碎片 | 未开始 | 0 | — | Buddy order、Slab/SLUB、per-CPU cache、GFP、reclaim/compaction、NUMA 与内核内存增长 |
| CDN 调度 | 未开始 | 0 | — | |
| 监控与可观测性 | 未开始 | 0 | — | |
| 高可用与稳定性 | 未开始 | 0 | — | |
| 系统设计 | 未开始 | 0 | — | |
| Kubernetes 基础与资源治理 | 未开始 | 0 | — | Pod、Service、存储、调度、资源与安全 |
| 云原生交付与生产治理 | 未开始 | 0 | — | GitOps、渐进式发布、故障诊断、多集群与按需扩展 |
| 端到端实战项目 | 未开始 | 0 | — | 选择一个项目完成代码、测试、实验记录与复盘 |
| 项目经历表达 | 未开始 | 0 | — | |

## 模拟面试记录

| 日期 | 主题 | 表现 | 暴露问题 | 后续动作 |
|---|---|---|---|---|
| — | — | — | — | — |

## 复习规则

1. 不能只按阅读完成度标记“已掌握”。
2. 每个 P0 知识点至少完成一次脱稿讲解。
3. 每个关键系统设计题至少画一次架构图并做容量估算。
4. 对错误答案记录“错误原因”，而不只是保存正确答案。
