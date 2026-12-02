# 08 高可用与稳定性

> **内容状态：**本目录提供高可用与稳定性的知识框架、场景演练及专题课程索引。

## 课程归属与关联入口

本目录是跨技术栈的稳定性方法论索引，具体实现课程仍归属对应技术或业务模块：

- [CDN 高可用架构与容灾设计](../01-cdn/lesson-08-high-availability-and-disaster-recovery.md)：CDN 故障域、区域切流、数据面自治与容灾。
- [直播平台高可用、容灾与全链路压测](../02-live-streaming/lesson-16-high-availability-disaster-recovery-load-testing.md)：直播链路的 RTO/RPO、容量压测与恢复演练。
- [Go 服务工程化、可靠性与生产交付](../04-golang/lesson-31-go-production-engineering-reliability-delivery.md)：服务生命周期、依赖隔离、发布回滚与 Runbook。
- [Kubernetes 生产故障诊断](../11-cloud-native/lesson-49-go-kubernetes-production-troubleshooting-incident-response.md)：集群平台故障证据链与应急处置。
- [云原生持续交付与渐进式发布](../11-cloud-native/lesson-48-go-cloud-native-gitops-helm-kustomize-progressive-delivery.md)：Kubernetes 环境中的 Helm、Kustomize、GitOps、金丝雀发布和交付回滚实现。
- [Kubernetes 多集群故障切换与灾难恢复](../11-cloud-native/lesson-50-go-kubernetes-multi-cluster-disaster-recovery.md)：多集群流量切换、状态复制、RPO/RTO 与恢复回切。

本目录沉淀限流、熔断、降级、隔离、重试、幂等、容灾和恢复等跨领域原则，回答“何时采取什么稳定性策略、保护什么故障边界、如何判断恢复”。具体技术实现与平台操作步骤应留在相应模块，避免形成两份互相漂移的操作手册。

## 专题课程

- [第六十三课：高并发服务过载保护、限流、排队与负载削减](lesson-63-overload-protection-rate-limiting-backpressure.md)：掌握令牌桶、并发限制、有界队列、背压、负载削减、隔离舱、熔断、重试预算与分布式配额。
- [第六十四课：分布式熔断、服务隔离与故障恢复机制](lesson-64-distributed-circuit-breaker-bulkhead-failure-recovery.md)：掌握熔断状态机、错误分类、实例本地熔断、Bulkhead、Deadline、重试协作与渐进恢复。
- [第六十五课：分布式幂等、去重与重试安全](lesson-65-distributed-idempotency-deduplication-retry-safety.md)：掌握幂等键、请求摘要、并发去重、事务边界、Outbox、租约与结果对账。
- [第六十六课：分布式事务、Saga 与补偿机制](lesson-66-distributed-transactions-saga-compensation.md)：掌握 Saga 编排/协同、补偿、TCC、Outbox、事务消息、2PC 与流程恢复。
- [第六十七课：分布式任务调度、延迟任务与可靠执行](lesson-67-distributed-scheduling-delayed-tasks-reliable-execution.md)：掌握任务状态机、原子领取、租约与 fencing token、延迟队列、分片、重试、misfire 和故障恢复。
- [第六十八课：分布式配置管理、动态配置与安全变更发布](lesson-68-distributed-configuration-dynamic-config-safe-rollout.md)：掌握配置版本、Schema 校验、发布状态机、灰度门禁、原子加载、离线收敛、审计与回滚。
- [第六十九课：分布式事件驱动架构与可靠消息投递](lesson-69-distributed-event-driven-architecture-reliable-messaging.md)：掌握事件契约、Transactional Outbox、CDC、消息顺序、消费确认、死信、重放与 Schema 演进。
- [第七十课：分布式数据一致性、缓存一致性与失效传播](lesson-70-distributed-data-consistency-cache-consistency-invalidation.md)：掌握 Cache-Aside 竞态、版本门禁、可靠失效、多级缓存、读副本延迟、墓碑、缓存保护与一致性 SLO。
- [第七十一课：分布式存储架构、数据分片与在线扩缩容](lesson-71-distributed-storage-sharding-online-migration.md)：掌握分片键、逻辑桶、一致性哈希、路由 epoch、在线迁移、增量追平、数据校验、切流与安全回滚。
- [第七十二课：分布式数据库事务、全局索引与跨分片查询优化](lesson-72-distributed-transactions-global-indexes-cross-shard-query.md)：掌握跨分片事务取舍、全局二级索引、唯一键目录、Fan-out 查询、聚合归并、稳定分页与快照语义。
- [第七十三课：分布式数据库高可用、复制拓扑、故障切换与数据恢复](lesson-73-distributed-database-ha-replication-failover-recovery.md)：掌握 RPO/RTO、复制确认语义、WAL 位点、仲裁与 fencing、故障切换状态机、旧主重建、备份和 PITR。
- [第七十四课：分布式数据库性能诊断、容量建模与查询优化](lesson-74-distributed-database-performance-capacity-query-optimization.md)：掌握 SLO、工作负载建模、Little's Law、执行计划、锁与 IO 诊断、连接池容量、开环/闭环压测和性能优化闭环。
- [第七十五课：分布式数据库数据建模、Schema 演进与在线 DDL 安全变更](lesson-75-distributed-database-data-modeling-schema-evolution-online-ddl.md)：掌握访问模式建模、分布式约束边界、Expand-and-contract、大表分批回填、在线 DDL 锁风险、版本兼容、数据对账与安全切换。
- [第七十六课：分布式数据库备份策略、PITR 实战与恢复演练治理](lesson-76-distributed-database-backup-pitr-recovery-drills.md)：掌握逻辑/物理备份、全量/增量策略、跨故障域与不可变保护、WAL/binlog 连续归档、PITR、恢复验收和 RPO/RTO 演练。

## 模块边界

本模块沉淀跨技术栈的稳定性设计方法：限流、熔断、降级、重试、幂等、隔离、容灾、发布风险控制与恢复决策。监控指标、日志、追踪和告警平台的建设归入 [07 监控与可观测性](../07-monitoring/README.md)；Kubernetes 上的 Helm/GitOps 交付、渐进式发布、多集群切换，以及 Pod、节点和控制器的具体操作归入 [11 云原生](../11-cloud-native/README.md)。因此，08 负责定义发布安全条件、暂停/回滚判据、故障切换原则和恢复验收目标；11 负责对应平台机制与命令。

## 知识清单
- 多地域、多机房部署与故障域划分。
- 限流：令牌桶、漏桶、并发数限制。
- 熔断、降级、隔离舱。
- 超时、重试、指数退避和随机抖动。
- 幂等、去重、重复消息处理。
- 背压、有界队列和过载保护。
- 灰度发布、分批发布、暂停和回滚。
- 节点摘除、故障转移、恢复与回切。
- 热点预热、流量分散和源站保护。

## 场景演练

### 场景 A：一个区域节点集体异常
- 检测信号与判定门槛。
- 区域级流量迁移和容量校验。
- 防止相邻区域被流量压垮。
- 故障恢复后的逐步回切。

### 场景 B：热点直播流量突增
- 预测与预热。
- 边缘节点扩容与调度权重。
- 回源合并、缓存和限流。
- 播放质量指标反馈。

### 场景 C：配置发布引发节点异常
- 发布暂停。
- 影响范围识别。
- 版本回滚与结果核验。
- 防止错误配置再次扩散。

## 自测问题
1. 重试为什么可能放大故障？
2. 熔断、限流、降级分别解决什么问题？
3. 如何避免灰度发布过程中出现配置版本分裂？
4. 如何设计故障自动摘除，避免误摘除？
