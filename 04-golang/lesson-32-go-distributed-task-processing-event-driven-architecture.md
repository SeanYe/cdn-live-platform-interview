# 第三十二课：Go 分布式任务处理与事件驱动架构实战

> 目标：掌握异步任务与事件驱动系统的可靠性设计，能够解释消息投递语义、幂等消费、顺序性、重试、Outbox、Saga、分布式任务调度和可观测性，并将其应用于 CDN 控制面任务编排。

## 1. 先区分命令、事件、消息与任务

- **命令（Command）**：要求某个服务执行动作，通常有明确目标，例如 `PublishConfig`。
- **事件（Event）**：描述已经发生的事实，例如 `ConfigPublishRequested`、`EdgeNodeReported`。
- **消息（Message）**：事件或命令在系统间传递的载体，包含标识、类型、时间、Schema 版本和业务载荷。
- **任务（Task）**：需要被调度和执行的工作单元，通常有状态、租约、重试次数和截止时间。

同步调用适合需要立即返回结果、链路短且依赖可控的场景；异步消息适合削峰、解耦、长耗时工作和故障隔离。异步并不自动带来可靠性，必须补齐持久化、重试、幂等、监控和补偿。

## 2. 消息投递语义：不要轻易承诺 Exactly Once

| 语义 | 含义 | 主要风险 |
|---|---|---|
| At-most-once | 最多投递一次 | 失败时可能丢失 |
| At-least-once | 至少投递一次 | 可能重复处理 |
| Effectively-once | 通过幂等和状态约束获得业务上的一次效果 | 需要业务侧设计和验证 |
| Exactly-once | 特定系统边界内的原子处理语义 | 跨数据库、消息系统和外部副作用通常无法简单保证 |

典型故障窗口：消费者完成业务写入后、提交 offset 前崩溃，消息会再次投递。因此生产系统通常选择 at-least-once，再通过幂等消费实现 effectively-once 的业务效果。

## 3. 幂等消费设计

### 3.1 幂等键

优先使用稳定的业务唯一键，例如：

- `event_id`：消息唯一标识，适合识别同一事件重投。
- `aggregate_id + version`：适合实体状态变更事件。
- `task_id + operation`：适合任务步骤执行。

不要用消息到达时间或随机生成的消费端 ID 作为去重键。

### 3.2 数据库事务内去重

常见做法是在业务事务中写入消费记录，并依赖唯一约束：

1. 开启数据库事务。
2. 插入 `consumer_inbox(event_id)`，唯一键冲突表示已处理。
3. 执行业务状态更新。
4. 一起提交事务。
5. 事务成功后再确认消息。

去重记录和业务更新必须处于同一原子事务边界，否则可能出现“记录已去重但业务未完成”或“业务完成但去重记录未写入”。

### 3.3 幂等不是忽略所有重复

- 相同事件重复到达：应返回已处理结果。
- 同一实体不同版本到达：需要业务状态规则判断是否接受。
- 同一任务重试：应识别上次执行是否已产生外部副作用。
- 外部 API 不支持幂等键：需要本地状态机、查询对账或补偿方案。

## 4. 顺序性与分区

消息系统的顺序保证通常有边界：

- 全局顺序：吞吐和可用性成本高，通常不作为默认选择。
- 分区内顺序：同一分区内按写入顺序处理。
- Key 顺序：将相同业务 Key 路由到同一分区，获得实体级顺序。

分区键应对应业务上必须保持顺序的聚合根，例如 `config_id` 或 `tenant_id`。选择过粗会形成热点分区；选择过细则可能破坏同一实体的顺序要求。

即使分区内有序，消费者并发处理、异步提交和失败重试也可能改变业务完成顺序。需要明确：顺序是指投递顺序、开始处理顺序，还是业务提交顺序。

## 5. 消费者组、并发与 Offset

- 消费者组通过分区分配实现水平扩展；同一分区在同一消费组内通常由一个消费者实例持有。
- 消费并发不能超过分区并行度而期待线性扩展。
- 单分区内部若并行处理多条消息，必须额外维护提交水位，避免较早消息未完成却提交了较后 offset。
- 自动提交可能在业务处理完成前推进 offset，造成丢失风险。
- 手动提交应在业务处理成功后进行；但提交失败会导致重复消费，因此仍需要幂等。
- Rebalance 期间应停止接收新任务、处理或取消在途任务，并谨慎提交已完成的 offset。

以 Kafka 为例（具体提交 API 与行为仍取决于客户端库和配置）：
- Kafka 提交的 offset 表示“下一条要消费的位置”，通常应提交已连续完成的最大消息 offset 加 1；不要把“当前消息 offset”与“下一条消费位置”混为一谈。
- 若同一分区并发处理 offset 100、101、102，且 100 尚未完成、101 和 102 已完成，提交位置最多只能推进到 100；只有 100 也完成后，连续完成水位才能推进到 103。不能因较后的消息先完成就越过未完成消息，否则进程崩溃后可能跳过它。
- 自动提交的具体时机由客户端实现和配置决定；若提交位置可能领先于业务处理完成位置，就存在丢失风险。手动提交也必须按分区维护连续完成水位，而不只是“某条消息成功就提交它的 offset”。
- Rebalance 撤销分区时，旧消费者应停止为该分区派发新工作，并在允许的撤销期限内排空或取消在途任务；只提交该分区已连续完成的水位。超过撤销期限或提交失败时，应接受重放并依靠幂等处理。
- 分区重新分配后，旧 Worker 可能仍在执行（例如暂停后恢复），不能仅凭本地“仍持有分区”的标记保护外部写入。对数据库或其他共享资源的写入，可用业务侧 owner epoch / fencing token 或条件更新拒绝旧 owner；Kafka offset 提交的 generation/member 校验与业务存储的 fencing 是不同保护边界。

## 6. 重试、退避与死信队列

推荐将失败分类：

| 失败类型 | 处理策略 |
|---|---|
| 临时网络错误、限流、依赖短暂不可用 | 有限重试，指数退避并加入随机抖动 |
| 参数非法、Schema 不兼容 | 不重试或进入隔离队列 |
| 业务前置条件暂不满足 | 延迟重试，设置总截止时间 |
| 持续失败或超过预算 | DLQ，告警并支持人工排查、修复和重放 |

重试设计必须包含：
- 最大次数和总时间预算。
- 指数退避与 jitter，避免所有消费者同时重试。
- 重试消息保留原始 `event_id` 和失败上下文。
- DLQ 的告警、保留周期、访问权限和重放审计。
- 重放前确认幂等性和 Schema 兼容性。

不要无限立即重试；这会把局部故障放大为重试风暴。

## 7. Outbox Pattern：解决数据库写入与消息发布双写

问题：业务事务提交成功，但消息发布失败；或者消息已发布，数据库事务回滚。

Outbox 做法：

1. 在同一个本地数据库事务中更新业务数据并插入 Outbox 记录。
2. 独立 Publisher 扫描未发布记录，或通过 CDC 读取变更。
3. 发布到消息系统后标记已发布或记录发布位点。
4. Publisher 崩溃可能导致重复发布，因此消费者仍必须幂等。
5. 对积压、发布延迟和失败次数建立监控。

Outbox 解决的是“业务状态与待发布事件原子落库”，不是跨数据库和消息系统的全局 exactly-once。

## 8. Saga 与补偿事务

适用于跨服务、持续时间较长、无法使用单一数据库事务的业务流程。

- 正向步骤：依次执行多个服务操作。
- 补偿动作：某一步失败时，对已完成步骤执行业务补偿。
- 状态机：持久化当前步骤、执行结果、重试次数和流程截止时间。
- 超时处理：识别执行结果未知的步骤，先查询或对账，再决定重试或补偿。
- 人工介入：对不可自动补偿的状态提供可审计的人工处理入口。

补偿不等于回滚。比如已发送的通知无法撤回，只能发送更正通知；已产生的外部副作用可能需要退款或冲正。

## 9. 分布式任务调度：租约、心跳与超时回收

任务表可包含：

- `task_id`、`task_type`、`payload`
- `status`：pending、running、succeeded、failed、cancelled
- `attempt`、`next_run_at`、`deadline_at`
- `lease_owner`、`lease_until`、`heartbeat_at`
- `created_at`、`updated_at`、`last_error`

基本流程：

1. Worker 原子领取到期的 pending 任务，设置 owner 和 lease_until。
2. 执行期间定期续租或发送心跳。
3. 成功后以条件更新将状态置为 succeeded。
4. Worker 崩溃或租约过期，其他 Worker 可重新领取。
5. 超过重试预算后进入 failed 或人工处理队列。

租约只能降低并发重复执行概率，不能消除“旧 Worker 暂停后恢复并继续写入”的风险。对共享资源写入，必要时使用 fencing token 或下游幂等约束；本课只讲设计原则，不展开此前暂缓的 CDN 缓存一致性代码专项。

## 10. 事件 Schema 演进

- 每个事件具有明确的类型名和 Schema 版本。
- 新增可选字段通常比删除、改名或改变字段语义更容易兼容。
- 消费者应忽略未知字段，并对缺失字段提供明确默认语义。
- 采用 Expand-and-Contract：先让消费者兼容新旧格式，再切换生产者，最后移除旧字段。
- 对关键事件保留 Schema 注册、兼容性检查和样例测试。
- 不要复用旧字段表达新含义，即使字段类型相同。

## 11. Go 消费者实现要点

- 使用 `context.Context` 传播取消和 deadline；不要把请求级 Context 存入长期运行的结构体。
- Worker Pool 必须有界，队列必须有容量上限。
- 关闭流程：停止拉取新消息，等待在途任务在 deadline 内结束，再提交已完成位点并关闭客户端。
- 对并发消费，关闭和 Rebalance 都应先停止向 Worker 派发新消息，再等待或取消在途任务；只提交每个分区连续完成的 offset 水位。不要把“任务已从队列取出”视为业务已完成。
- ACK / offset 提交与业务副作用若不在同一事务边界，仍存在“业务成功但提交失败导致重放”或“先提交后业务失败导致丢失”的窗口；通常采用先完成幂等业务写入、再提交位点的 at-least-once 路径。
- 若业务写入在外部系统且无法参与 Kafka 事务，使用 Inbox/幂等键、状态机或 Outbox 等模式约束重复副作用；Kafka 事务的 exactly-once 语义不能自动覆盖任意外部数据库或 HTTP API。
- 对每条消息设置处理超时，但超时不代表下游副作用一定没有发生。
- 共享状态使用 Mutex、Atomic 或单线程 owner 模型保护；不要假设消息客户端回调天然串行。
- 用 `errgroup` 管理相关并发任务时，明确错误传播和取消语义。

### 11.1 WaitGroup 与 errgroup 的职责边界

| 工具 | 主要职责 | 不负责的事情 |
|---|---|---|
| `sync.WaitGroup` | 等待一组 goroutine 完成 | 不传播任务错误、不自动取消其他 goroutine、不提供并发上限 |
| `errgroup.Group` | 等待任务、返回首个非 nil 错误 | 普通 `Group` 不提供派生 Context；需要取消联动时使用 `WithContext` |
| `errgroup.WithContext` | 首个任务返回非 nil 错误时取消派生 Context，并由 `Wait` 汇总错误 | 取消仍是协作式的；不会强制终止不检查 Context 的任务 |

使用时注意：

- `WaitGroup.Add` 应在启动对应 goroutine 前完成；当计数器为 0 时，正数 `Add` 必须先于 `Wait`。不要让 goroutine 在主流程已经进入 `Wait` 后才决定是否追加任务。
- `WaitGroup` 只负责 join。若任务需要错误传播、取消其他任务或限制并发，应显式组合 Context、错误通道或 `errgroup`。
- `errgroup.WithContext` 返回的派生 Context 会在首个任务返回非 nil 错误时取消，也会在 `Wait` 返回时取消；即使所有任务成功，也不要在 `Wait` 之后继续使用它执行后续工作。
- `Group.SetLimit(n)` 限制组内活动 goroutine 数；达到上限时 `Go` 会阻塞调用方等待名额，不会因为派生 Context 被取消而自动中断这次等待。需要非阻塞尝试时可评估 `TryGo`，或使用显式的 Context 感知信号量/Worker Pool。
- `SetLimit` 不应在组内任务仍运行时并发修改。无论使用哪种工具，任务本身都必须尊重 Context 取消并设置外部 IO deadline。
- 对批量消费，明确批次部分成功时的重试和 offset 提交规则。

## 12. 可观测性与告警

至少监控：

| 指标 | 价值 |
|---|---|
| Consumer Lag / Queue Age | 判断积压规模和最老消息等待时间 |
| Consume Duration | 判断处理性能和尾延迟 |
| Success / Failure Rate | 判断消费质量 |
| Retry Rate / DLQ Count | 判断依赖故障和毒消息 |
| Rebalance Count / Duration | 判断消费组稳定性 |
| Outbox Pending / Publish Delay | 判断双写发布链路健康度 |
| Task Lease Expired | 判断 Worker 崩溃或任务执行超时 |

日志和 Trace 应贯穿 `trace_id`、`event_id`、`task_id`、`aggregate_id`。不要把 tenant_id、event_id 等高基数字段无约束地作为 Prometheus 指标标签；高基数关联放在日志或 Trace 中。

## 13. CDN 控制面案例：配置发布任务

一个配置发布流程可以拆成：

1. 控制面校验配置并持久化发布单。
2. 同一事务写入 `ConfigPublishRequested` Outbox 事件。
3. Publisher 将事件发送到消息系统。
4. 调度服务按租户、配置或区域拆分发布任务。
5. Worker 向目标边缘节点分发配置，并记录节点 ACK。
6. 对暂时离线节点按有限预算重试，超时后进入待处理状态。
7. 汇总成功率、失败原因和任务状态，支持人工重试与审计。

关键设计：
- 发布单、任务和节点 ACK 使用稳定业务 ID，确保重复事件不会重复创建有效任务。
- 对同一配置的任务定义清楚的并发和顺序策略。
- 节点 ACK 需要关联发布单 ID 和配置版本，避免把旧 ACK 误认为本次成功。
- 任务状态与实际节点状态可能短暂不一致，应提供对账机制。
- 发布成功率、节点覆盖率和端到端耗时是核心业务指标。

本案例不声称用户已经实现上述完整架构，也不展开资源版本栅栏、乱序 PURGE、多实例 singleflight 和旧回源覆盖等已暂缓代码专项。

## 14. 故障演练

| 故障注入 | 预期验证 |
|---|---|
| 消费者处理成功后、提交 offset 前崩溃 | 重复投递不会产生重复业务效果 |
| Publisher 发布成功后、标记 Outbox 前崩溃 | 重复发布可被消费者幂等处理 |
| 下游依赖持续超时 | 重试有上限，队列不被无限放大 |
| 单条毒消息反复失败 | 隔离到 DLQ，不阻塞整个分区或队列 |
| Worker 执行中被杀死 | 租约过期后任务可恢复 |
| 消费组频繁 Rebalance | 在途任务和 offset 不发生错误提交 |
| 节点 ACK 丢失 | 对账可以识别状态未知并安全恢复 |

## 15. 高频面试题

**Q1：为什么消息系统通常选择 At-least-once？**

因为消费者处理结果和 offset 提交通常不在同一个原子事务中。先提交可能丢消息，后提交可能重复。工程上常选择至少一次投递，再通过幂等消费保证业务效果。

**Q2：如何实现幂等消费？**

使用稳定业务唯一键，在同一数据库事务内写入 Inbox 去重记录并更新业务状态；外部副作用还要使用下游幂等键、查询对账或补偿。

**Q3：为什么不能直接开很多 Goroutine 并行消费？**

无界并发会耗尽内存、连接和下游容量；并行处理还可能破坏业务顺序和 offset 提交水位。应使用有界 Worker Pool，并明确分区内并发模型。

**Q4：Outbox 解决什么问题？**

解决业务数据库事务与消息发布之间的双写不一致：业务数据和 Outbox 记录在同一事务提交，之后异步发布。发布可能重复，消费者仍需幂等。

**Q5：DLQ 是不是失败消息的垃圾桶？**

不是。DLQ 是隔离和治理机制，需要告警、保留策略、失败上下文、修复流程和受控重放。

**Q6：租约为什么不能保证任务只执行一次？**

Worker 可能暂停、租约过期后被其他 Worker 接管，旧 Worker 恢复后仍继续执行。需要 fencing token、幂等操作或下游条件写入约束副作用。

**Q7：如何保证同一配置的事件顺序？**

先在业务事务中为同一配置分配单调递增的 `aggregate_version`，并将事件写入 Outbox；Relay 必须按该实体的版本顺序发布，避免多个发布者并发或旧请求迟到造成倒序。Broker 以配置 ID 作为分区键，只能保证其实际接收记录的分区追加顺序，不能替代生产端顺序控制。消费者还要按版本做幂等、拒绝倒退，并对缺失版本进行缓冲、重放或对账；若要求严格物理顺序，还需要 Broker 提供的 producer fencing/epoch 等机制。

**Q8：Saga 的补偿和数据库回滚有什么区别？**

数据库回滚撤销同一事务内尚未提交的变更；Saga 补偿是新的业务动作，可能不完全可逆，且自身也可能失败，需要持久化状态和重试。

**Q9：如何处理消息积压？**

先判断生产速率、消费速率、消息年龄和下游瓶颈；再有界扩容消费者、批量化或优化慢操作。不能只增加并发而忽略分区数和下游容量。

**Q10：如何设计可靠的 Go Worker？**

持久化任务状态、有界并发、Context deadline、租约心跳、幂等执行、有限重试、优雅关闭、任务状态指标和故障恢复演练缺一不可。

## 16. 两分钟面试表达

分布式异步任务的核心不是把同步调用改成发消息，而是把可靠性边界设计清楚。我会先定义事件身份、业务状态和投递语义，通常采用至少一次投递，通过 Inbox 唯一键和业务事务实现幂等。数据库与消息系统之间用 Outbox 消除双写窗口；消费者使用有界并发、明确 offset 提交时机，并对失败做分类、有限退避重试和 DLQ 隔离。长流程使用持久化状态机或 Saga，分布式 Worker 通过租约和心跳恢复任务，但对外部副作用仍要依赖幂等或 fencing 约束。最后用 Lag、消息年龄、重试率、DLQ、任务租约过期和端到端 Trace 观测系统，并通过故障注入验证恢复路径。

## 17. 自测清单

- [ ] 能解释 at-most-once、at-least-once 和 effectively-once 的差异。
- [ ] 能画出 Inbox 幂等消费和 Outbox 发布流程。
- [ ] 能解释分区顺序与并行消费对 offset 的影响。
- [ ] 能设计有限重试、退避抖动和 DLQ 重放流程。
- [ ] 能说明 Saga 补偿不是数据库回滚。
- [ ] 能设计包含租约、心跳和超时回收的 Worker。
- [ ] 能说明事件 Schema 的兼容演进方式。
- [ ] 能结合 CDN 配置发布描述任务状态、节点 ACK 和对账。
- [ ] 能列出消息积压与任务执行的核心可观测指标。

## 18. 参考资料

- Go Blog: [Go Concurrency Patterns](https://go.dev/blog/pipelines)
- Go Blog: [Context](https://go.dev/blog/context)
- Apache Kafka Documentation: [Design](https://kafka.apache.org/documentation/#design)
- microservices.io: [Transactional Outbox](https://microservices.io/patterns/data/transactional-outbox.html)
- microservices.io: [Idempotent Consumer](https://microservices.io/patterns/communication-style/idempotent-consumer.html)
- PostgreSQL: [INSERT / ON CONFLICT](https://www.postgresql.org/docs/current/sql-insert.html)
- Go x/sync: [errgroup](https://pkg.go.dev/golang.org/x/sync/errgroup)
- AWS Prescriptive Guidance: [Saga pattern](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/saga.html)


## 19. Inbox 去重的数据库事务细节

“唯一键冲突表示已处理”是逻辑描述，落到数据库时必须处理数据库对事务错误的具体语义。以 PostgreSQL 为例，普通 INSERT 遇到唯一约束冲突会报错；在默认事务行为下，当前事务进入失败状态，不能简单捕获错误后继续执行后续业务 SQL。

推荐使用数据库原生冲突处理语法，例如：

~~~sql
INSERT INTO consumer_inbox (consumer_name, event_id, processed_at)
VALUES ($1, $2, now())
ON CONFLICT (consumer_name, event_id) DO NOTHING;
~~~

再根据受影响行数判断本次是否成功取得处理权：
- 插入 1 行：当前事务首次取得该事件的处理权，可以继续执行业务更新。
- 插入 0 行：该 consumer/event 组合已存在，按幂等成功路径结束，不重复执行副作用。
- 其他数据库应使用其等价的原子 insert-if-absent 机制，不要假设所有 SQL 方言和隔离级别行为相同。

Inbox 插入与业务状态更新必须在同一个事务内。若业务更新失败，整个事务回滚，Inbox 记录也必须回滚，消息之后才可安全重试。若业务副作用发生在事务外（HTTP API、邮件、对象存储等），数据库 Inbox 无法单独保证外部副作用 exactly-once；仍需下游幂等键、外部状态查询或补偿。

建议去重键至少明确 consumer/subscriber 范围，避免不同逻辑消费者意外共享去重空间。Inbox 保留周期必须覆盖消息最大重放窗口；过早清理记录会使历史消息重放重新触发副作用。

## 20. 租约领取与 Fencing Token：让状态转换拒绝旧 Worker

租约到期只是允许其他 Worker 尝试接管，不会杀死旧 Worker。旧 Worker 可能经历长时间 STW、网络分区或进程暂停，在租约过期后恢复执行。因此，不能只依赖 `lease_owner` 字符串或本地 Context 判断自己仍拥有任务。

建议任务每次成功领取时生成严格递增的 `lease_epoch`（也可称 fencing token）：

1. **原子领取**：在数据库事务或条件更新中确认任务可领取，设置新 owner、lease_until，并将 epoch 单调递增。
2. **心跳续租**：更新必须带上 task_id、owner 和本次 epoch；旧 Worker 的续租条件不再匹配。
3. **完成提交**：状态转为 succeeded 时同样校验 owner 与 epoch，避免旧 Worker 覆盖新 Worker 的任务状态。
4. **外部写入**：如果 Worker 会修改共享外部资源，下游也必须校验 epoch，只接受不小于当前已接受 epoch 的写入；否则 fencing token 只保护任务表，不能保护外部副作用。
5. **幂等兜底**：对不支持 fencing 的第三方 API，仍需幂等键、结果查询、对账或补偿。

注意：
- fencing token 必须对同一受保护资源单调递增；随机 UUID 可识别 owner，但不能表达新旧顺序。
- token 的比较和资源写入必须由资源所有者原子执行。仅把 epoch 放进请求日志，不会自动阻止旧请求写入。
- 若任务可被取消或重新调度，状态转换也应使用条件更新，防止迟到的完成回执覆盖 cancelled / superseded 状态。
- 任务表的条件更新与下游 fencing 属于不同原子边界；不能把两者描述成一个跨系统事务。

这部分聚焦任务系统中的使用方式；分布式锁、租约安全模型和 fencing 的理论边界放在分布式系统课程深入展开。

## 21. Outbox Relay 的顺序、并发与积压治理

Outbox 不只是“定时扫描未发布行”。Relay 本身也是一个分布式消费者，需要定义领取、并发、顺序、重试和清理策略。

### 21.1 Relay 并发领取

多 Relay 实例不能无协调地反复扫描并发布同一批记录。数据库轮询模式可以使用短租约 + 行锁领取；**领取事务只负责持久化领取权，不能在持有数据库事务和行锁时等待 Broker 网络调用**。典型流程是：

1. 在短事务中选择可领取记录，使用 `FOR UPDATE SKIP LOCKED` 避免多个 Relay 同时领取同一行。
2. 原子写入 `lease_owner`、递增的 `lease_epoch` 和 `lease_until`，返回记录及本次 epoch。
3. 提交事务后发布消息。
4. Broker 确认后，使用 `outbox_id + lease_owner + lease_epoch` 条件更新 `published_at`；若更新 0 行，说明领取权已变化，不能覆盖新 Relay 的状态。
5. 发布失败或结果未知时，等待租约过期后重试；同一事件可能重复发布，消费者必须幂等。

以下是 PostgreSQL 领取结构示例，假设表包含 `id`、`created_at`、`published_at`、`lease_owner`、`lease_epoch`、`lease_until` 字段：

~~~sql
BEGIN;

WITH candidates AS (
    SELECT id
    FROM outbox
    WHERE published_at IS NULL
      AND (lease_until IS NULL OR lease_until <= now())
    ORDER BY created_at, id
    LIMIT 100
    FOR UPDATE SKIP LOCKED
)
UPDATE outbox AS o
SET lease_owner = $1,
    lease_epoch = o.lease_epoch + 1,
    lease_until = now() + interval '30 seconds'
FROM candidates AS c
WHERE o.id = c.id
RETURNING o.id, o.aggregate_id, o.aggregate_version,
          o.event_type, o.payload, o.lease_epoch;

COMMIT;
~~~

发布完成后再执行条件确认：

~~~sql
UPDATE outbox
SET published_at = now(),
    lease_owner = NULL,
    lease_until = NULL
WHERE id = $1
  AND published_at IS NULL
  AND lease_owner = $2
  AND lease_epoch = $3;
~~~

必须检查受影响行数。若发布请求超时，Broker 可能已经接收消息；不能因此把事件标记为未发布后假设重试不会重复。若租约在 Broker 调用期间过期，新 Relay 可能再次发布同一事件；epoch 条件只能保护 Outbox 行状态，不能撤销已发出的 Broker 请求。消息 ID 应稳定，消费者仍需 Inbox 幂等。

以上 SQL 是结构示例，生产 Schema 应为 `lease_epoch` 设置非空初始值，并为待发布扫描建立合适索引；批量大小、租约时长和重试策略需按发布延迟与 Broker SLA 调整。

### 21.2 同一业务实体的事件顺序

如果同一 aggregate 的事件必须有序：
- 在 Outbox 记录中保存 aggregate_id 和单调 aggregate_version / sequence，并对 `(aggregate_id, aggregate_version)` 建立唯一约束，防止同一实体版本重复。
- Relay 领取版本 N 时，必须确认该 aggregate 不存在更早的未发布事件；不能仅依赖 `ORDER BY created_at`，也不能让 `SKIP LOCKED` 跳过被其他 Relay 锁定的旧版本后领取新版本。
- 一个可行策略是让“存在更早未发布事件”的检查包含已被租用但尚未确认发布的记录。这样旧版本被其他 Relay 领取时，新版本仍不可领取；旧版本确认发布后，新版本才变为候选。
- Broker 侧使用 aggregate_id 作为分区键，使同一实体进入同一分区。
- 消费端仍要校验版本，避免重试、并行处理或重放造成状态倒退。

PostgreSQL 候选条件的核心形态如下（省略与 21.1 相同的租约更新和返回字段）：

~~~sql
SELECT o.id
FROM outbox AS o
WHERE o.published_at IS NULL
  AND (o.lease_until IS NULL OR o.lease_until <= now())
  AND NOT EXISTS (
      SELECT 1
      FROM outbox AS older
      WHERE older.aggregate_id = o.aggregate_id
        AND older.aggregate_version < o.aggregate_version
        AND older.published_at IS NULL
  )
ORDER BY o.created_at, o.id
LIMIT 100
FOR UPDATE OF o SKIP LOCKED;
~~~

注意：`NOT EXISTS` 必须把“已领取但尚未发布”的旧事件也视为未完成，不能只检查 lease 是否为空。多个 Relay 并发执行时，旧事件行锁与未发布条件共同阻止后续版本越过它。该模式会让同一 aggregate 的发布串行化，不同 aggregate 仍可并行；需要在目标 PostgreSQL 版本和实际隔离级别下验证查询计划、锁行为与吞吐。若采用 CDC，则应依赖所选 CDC / Broker 方案明确提供的分区顺序语义，而不是套用轮询 SQL。

**重要边界：上述 SQL 只能约束数据库中的领取顺序，不能单独证明 Broker 中的最终到达顺序。**例如 Relay A 领取旧版本后发布请求卡住，租约到期；Relay B 接管并重发旧版本，确认后继续发布新版本；此时 A 的迟到请求仍可能在新版本之后到达 Broker。Outbox 的 lease_epoch 只能阻止 A 覆盖数据库行状态，不能撤销或 fencing 已发出的 Broker 请求。

若必须保证 Broker 追加顺序，需要进一步设计按 aggregate 串行的发布所有权，并使用 Broker 支持的生产者 fencing / epoch 或等价机制，确保失去所有权的旧生产者不能再追加消息。若所用 Broker/客户端不能提供这一保证，就不要宣称物理投递严格有序；应把 aggregate_version 作为消费者端的最终防线，拒绝版本倒退、对重复版本幂等处理，并对缺失版本进行缓冲或重放。分区键只保证同一分区内 Broker 已接收记录的顺序，不会自动解决多个 Relay 的迟到请求问题。

全局严格顺序会显著限制并行度；优先定义实体级顺序，不要为了“有序”把所有事件压进单一分区。

### 21.3 运行治理

至少监控：
- Outbox 未发布记录数与最老记录年龄。
- 创建到发布的延迟分布。
- Relay 领取失败、发布失败和重复发布次数。
- 单 aggregate 堵塞时间与热点分布。
- Outbox 表增长速度、索引膨胀和清理延迟。

清理前要确认消息已发布、保留期已满足、审计/重放需求已覆盖。不要在没有归档策略时无限保留，也不要只按 created_at 删除仍处于 pending 的事件。

## 22. errgroup 的并发限制陷阱

`errgroup` 来自 `golang.org/x/sync/errgroup`，不是 Go 标准库包；应由项目通过 Go Modules 锁定具体依赖版本。

`SetLimit(n)` 限制的是 Group 中当前活动的 goroutine 数量。达到上限后，`Group.Go` 会阻塞调用方直到出现空位；这个等待本身不会因为 `WithContext` 的派生 Context 被取消而自动中断。

需要特别避免：
- **嵌套提交导致自锁**：limit 已满时，组内任务再调用同一个 group 的 `Go`，可能等待自己释放名额而死锁。
- **提交方无法及时退出**：主 goroutine 在 `Go` 上阻塞时，即使业务 Context 已取消，也不能假设提交动作会立即返回。
- **动态改 limit**：活动任务仍在运行时修改 SetLimit 不安全。
- **把 SetLimit 当作完整队列**：它没有提供显式队列长度、拒绝策略、任务优先级或排队超时；需要这些语义时使用专门的有界 Worker Pool 或 Context 感知信号量。

若要在达到上限时立即拒绝，可评估 `TryGo` 并显式处理返回 false；若要等待名额但允许取消，应使用支持 Context 的获取机制。无论采用哪种方式，都要为任务内部 I/O 设置 deadline，并验证取消后 goroutine 最终能退出。

### Q11：PostgreSQL Inbox 为什么常用 ON CONFLICT DO NOTHING？

普通唯一键冲突会使当前事务失败，不能简单捕获后继续同一事务中的业务 SQL。使用 `ON CONFLICT DO NOTHING` 可以把“首次插入”与“已存在”变成可判断的原子结果，再在同一事务内执行或跳过业务更新。

### Q12：任务租约过期后，为什么旧 Worker 仍可能破坏数据？

租约到期不会终止旧进程或网络请求。旧 Worker 可能暂停后恢复，并继续写外部系统。需要递增 fencing token，并由真正持有共享状态的下游原子校验新旧 token；仅更新任务表状态不够。

### Q13：Outbox Relay 为什么通常接受重复发布？

数据库提交和 Broker 发布通常不处于同一个原子事务。发布后标记可能失败，重试就会重复；若先标记再发，崩溃则可能丢消息。选择至少一次发布，再由消费者 Inbox 幂等处理，是更可控的故障语义。

### Q14：errgroup.SetLimit 是否等价于有界 Worker Pool？

不等价。它限制活动 goroutine 数，但提交方可能阻塞在 Go 调用上，没有独立的有界任务队列、拒绝策略和排队超时；嵌套提交还可能死锁。复杂消费场景应显式设计 Worker Pool。



### Q15：Outbox Relay 的数据库领取顺序能保证 Broker 中的物理消息顺序吗？

不能。数据库租约和 `lease_epoch` 只能约束数据库中的领取与确认，不能撤销已经发出的 Broker 请求。旧 Relay 的发布请求可能延迟到新版本之后才抵达；分区键只能保证 Broker 已接收记录的分区顺序。需要 Broker producer fencing/epoch 等机制约束旧生产者，或由消费者按 `aggregate_version` 拒绝倒退、检测缺口并缓冲或对账。

## 23. 故障时序推演：消费、业务提交与 Offset 提交

判断消息消费是否可靠，不能只看“处理成功后再提交 offset”，还要区分业务事务结果、Broker 提交结果和分区所有权三个独立状态。

### 23.1 业务事务提交成功，Offset 尚未提交

| 时序 | 消费者 / 数据库 / Kafka 状态 | 正确处理 |
|---|---|---|
| T1 | 消费者收到 event E，offset 为 100 | 开始处理 |
| T2 | Inbox 与业务更新在同一 DB 事务提交成功 | E 的业务效果已经落库 |
| T3 | 消费者在提交 offset 前崩溃 | Kafka 仍可能从 100 重投 |
| T4 | 新消费者再次收到 E | Inbox 唯一键冲突，跳过业务更新 |
| T5 | 新消费者提交连续完成水位 | 消费进度向前推进 |

这里的“重复”是预期故障路径，不是异常分支。前提是 Inbox 去重记录与业务状态处于同一事务，且去重记录没有在消息可能重放前被清理。

### 23.2 Offset 提交请求超时，结果未知

| 时序 | 可能发生的情况 | 正确处理 |
|---|---|---|
| T1 | 业务事务已提交，消费者发送 offset commit | 请求发往 Broker |
| T2 | Broker 已提交，但响应丢失 | 客户端观察到超时，Broker 进度已前移 |
| T3 | 或者 Broker 未提交，响应同样未到达 | 客户端观察到相同的超时 |
| T4 | 消费者恢复或发生重平衡 | 实际恢复位置由 Broker 已保存的 offset 和分配结果决定 |

不能把 commit 超时直接解释为“提交失败”，也不能在本地仅凭超时认定提交成功。应让客户端按其协议和 API 处理提交结果；无论最终是否重放，业务 Inbox 都必须能安全处理重复消息。不要通过盲目提交更大的 offset 来“修复”超时，否则可能越过尚未完成的消息。

### 23.3 数据库 Commit 超时，业务结果未知

数据库连接在 COMMIT 请求发出后断开，客户端可能无法判断事务究竟提交还是回滚。此时不能仅凭客户端 error 就把任务标记为失败并执行非幂等副作用。

建议：
1. 使用稳定的 event_id / 业务幂等键作为事务内可查询的结果标识。
2. 重新建立连接后，查询 Inbox 记录及对应业务状态，判断事务是否已提交。
3. 若记录存在，按已处理路径继续推进消息位点；若不存在，再按幂等事务路径重试。
4. 若查询结果仍不确定，保持可重试状态并继续对账，不要绕过幂等保护直接重复执行外部副作用。

### 23.4 Rebalance 与在途 Worker 交错

| 时序 | 事件 | 必须守住的边界 |
|---|---|---|
| T1 | Consumer A 持有分区 P，派发 offset 100 给 Worker | 任务已派发不代表业务已完成 |
| T2 | P 被撤销，A 停止向 P 派发新消息 | 不再扩大在途任务集合 |
| T3 | A 在撤销期限内等待任务，或取消未完成任务 | 只把真正完成的工作计入连续完成水位 |
| T4 | P 分配给 Consumer B，B 可能重放 offset 100 | Inbox / 业务幂等处理重复执行 |
| T5 | A 的旧 Worker 迟到完成 | 不能让它提交已失去所有权的 offset；若它会写共享业务资源，还需业务侧状态条件或 fencing |

Kafka 客户端的 generation/member 校验可以阻止过期消费组成员提交 offset，但不能撤销已经发出的数据库写入或 HTTP 请求。若旧 Worker 的迟到写入可能覆盖新 Worker 的结果，必须在业务存储端校验任务状态、版本或 fencing epoch。

### 23.5 故障推演结论

- **业务事务成功、Offset 未提交**：允许重放，由 Inbox 去重。
- **Offset Commit 超时**：结果未知，不能猜测；允许重放并保持幂等。
- **数据库 Commit 超时**：先按幂等键查询结果，再决定是否重试。
- **Rebalance**：停止派发，维护分区连续完成水位；旧 Worker 的外部写入另设保护。
- **外部 API 超时**：先查询幂等键或操作状态；没有查询能力时，使用持久化状态机、补偿或人工对账，不能把超时当成“副作用未发生”。


## 24. 任务状态机与数据库条件更新

任务状态不能只靠 Worker 的内存判断。多个 Worker、重试调度器、取消请求和超时回收器可能同时尝试改变同一任务，所有权和状态转换必须由数据库条件更新原子裁决。

### 24.1 明确允许的状态转换

| 当前状态 | 触发条件 | 目标状态 | 约束 |
|---|---|---|---|
| pending | 到达 next_run_at 且成功领取 | running | 原子分配 owner、lease_until，并递增 epoch |
| running | 当前 owner/epoch 续租成功 | running | 只延长当前租约，不改变 epoch |
| running | 当前 owner/epoch 执行成功 | succeeded | 必须匹配状态、owner、epoch |
| running | 当前 owner/epoch 可重试失败 | pending | 设置 next_run_at，清空租约字段 |
| running | 当前 owner/epoch 不可重试失败 | failed | 记录错误并清空租约字段 |
| running | 租约过期并被新 Worker 接管 | running | 新 owner，epoch 递增；旧 Worker 失去任务表写权限 |
| pending | 取消请求先于领取成功 | cancelled | 条件更新；尚未派发执行步骤 |
| running | 收到取消请求 | cancel_requested | 停止派发新步骤；不能假设在途副作用已撤销 |
| cancel_requested | 确认没有未决副作用，或所有在途操作均确认未执行 | cancelled | 只有结果已确认才能进入终态 |
| cancel_requested | 外部操作结果未知 | reconciling | 查询幂等键/操作状态并对账，不得直接标记 cancelled |
| reconciling | 确认副作用已完成且符合任务成功语义 | succeeded | 按业务定义收敛 |
| reconciling | 确认副作用未发生，且无需补偿 | cancelled | 结果确认后终结 |
| reconciling | 副作用已发生但取消策略要求撤销 | compensating | 执行可重试、可对账的补偿流程 |
| compensating | 补偿已确认完成 | cancelled | 记录补偿结果；补偿失败需保持可恢复状态 |

非法转换应更新 0 行或返回明确冲突，不能静默覆盖。例如 succeeded 不应由普通领取逻辑重新变为 running；若业务需要重新执行，应创建新任务或定义显式 requeue 操作及审计记录。

### 24.2 领取必须是原子操作

“先 SELECT 找任务，再 UPDATE 标记 running”存在竞争窗口：两个 Worker 可能读到同一条 pending 任务。应使用数据库事务、行锁或单条条件更新实现原子领取。以 PostgreSQL 为例，可采用 FOR UPDATE SKIP LOCKED 的领取模式；以下为说明结构的伪代码，具体字段、索引和事务边界需要按实际 Schema 调整：

~~~sql
BEGIN;

SELECT task_id
FROM tasks
WHERE (
        (status = 'pending' AND next_run_at <= now())
        OR
        (status = 'running' AND lease_until <= now())
      )
  AND (deadline_at IS NULL OR deadline_at > now())
ORDER BY CASE WHEN status = 'pending' THEN next_run_at ELSE lease_until END, created_at, task_id
LIMIT 1
FOR UPDATE SKIP LOCKED;

UPDATE tasks
SET status = 'running',
    lease_owner = $1,
    lease_until = now() + interval '30 seconds',
    heartbeat_at = now(),
    lease_epoch = lease_epoch + 1,
    attempt = attempt + 1,
    updated_at = now()
WHERE task_id = $2
  AND (deadline_at IS NULL OR deadline_at > now())
  AND (
        (status = 'pending' AND next_run_at <= now())
        OR
        (status = 'running' AND lease_until <= now())
      )
RETURNING task_id, lease_epoch;

COMMIT;
~~~

示例将 pending 任务领取与 lease 已过期的 running 任务接管放在同一候选集合中；排序使用状态对应的到期时间，避免 running 任务因 next_run_at 为 NULL 而在 PostgreSQL 升序排序中长期落后。生产实现还应根据索引和公平性需求优化扫描条件；若两类任务流量差异很大，可拆成两个有独立索引和配额的领取队列。SELECT 的行锁与后续 UPDATE 位于同一事务，UPDATE 使用相同的可领取条件作为防御性校验，并通过 RETURNING 返回数据库实际分配的 epoch。示例假设 lease_epoch 为 NOT NULL 且有初始值（例如 0），running 任务的 lease_until 非空，并省略错误处理、空结果和事务重试。Worker 不得自行猜测或本地递增 epoch。

### 24.3 续租、完成与失败必须校验所有权

续租示例：

~~~sql
UPDATE tasks
SET lease_until = now() + interval '30 seconds',
    heartbeat_at = now(),
    updated_at = now()
WHERE task_id = $1
  AND status = 'running'
  AND lease_owner = $2
  AND lease_epoch = $3
  AND lease_until > now();
~~~

完成、失败和取消也应使用同样的状态与 owner/epoch 条件。检查 RowsAffected：
- 1 行：本次状态转换成功。
- 0 行：任务已被接管、取消、完成或租约已失效；当前 Worker 不再拥有更新权，应停止后续工作并进入结果核对路径。

租约判断使用数据库时间可避免 Worker 主机时钟偏差直接决定是否过期；但数据库时间、事务等待和锁竞争仍需纳入时序设计。续租应留出足够余量，不能等到本地认为已经过期才尝试续租。

### 24.4 不要把任务表 CAS 误认为外部副作用 fencing

任务表的 WHERE owner = ? AND epoch = ? 只保护任务表中的状态更新。如果 Worker 在更新任务表之前已经调用第三方 API、写对象存储或发送通知，条件更新失败不能撤销该副作用。

- 数据库内副作用：尽量与任务状态转换放在同一数据库事务中。
- 外部系统支持幂等键：使用稳定 operation_id，并对重试返回同一业务结果。
- 外部系统支持 fencing：先在资源端建立新 epoch 屏障，再执行写入；资源端原子拒绝旧 epoch。
- 外部系统不支持幂等或 fencing：通过持久化步骤状态、结果查询、对账和补偿降低不确定性；不能承诺 exactly-once。

### 24.5 取消请求与外部副作用的竞态

取消是一个业务请求，不是对远端执行的强制撤回。Context.Cancel 只能通知本地协作方；已经发出的 HTTP 请求、消息发布或对象存储写入可能继续执行，也可能已经成功但响应丢失。

建议把“请求取消”和“取消完成”分开建模：

1. **取消先于领取 / 派发**：通过数据库条件更新将 pending 直接转为 cancelled。Worker 领取或派发步骤时必须检查状态，CAS 失败就不得启动该步骤。
2. **任务正在执行**：将 running 转为 cancel_requested。该转换阻止调度器派发新的步骤；Worker 收到信号后停止可安全停止的本地工作，但不能据此认定在途副作用已撤销。
3. **外部操作尚未发送**：为每个不可逆步骤持久化 operation_id，并先用条件更新把步骤从 prepared 转为 dispatching。取消若先赢得状态竞争，步骤不得发送；若 dispatching 先提交，取消流程必须把它视为可能已经发出。
4. **外部操作结果明确**：通过下游幂等键、操作状态查询或回执确认是否生效。确认未执行且没有其他未决步骤后，才能转为 cancelled；确认已执行则按业务语义转为 succeeded，或进入 compensating。
5. **外部操作结果未知**：转为 reconciling，使用相同 operation_id 查询或安全重试。没有幂等查询能力时，保持待核对状态并执行人工/自动对账，不能把超时或本地取消当作未发生。
6. **补偿不是回滚**：补偿动作本身也可能超时或重复，必须有独立 operation_id、幂等保护和可恢复状态；只有补偿结果确认后才能结束取消流程。

任务状态与步骤执行状态最好分开持久化。数据库 CAS 可以裁决“是否允许开始派发”，但数据库事务无法与外部 HTTP/API 副作用形成原子提交；因此 dispatching 之后的崩溃窗口仍必须通过幂等查询、对账或补偿解决。不要承诺跨数据库和第三方系统的 exactly-once。

### 24.6 任务状态机的并发测试

至少覆盖：
- 两个 Worker 同时领取同一 pending 任务，只能有一个取得当前 epoch。
- 旧 Worker 续租、完成或失败回执发生在新 Worker 接管之后，条件更新必须失败。
- pending 取消与领取并发时，只允许一个条件转换成功；若领取已成功，取消应进入 cancel_requested，而不是直接终结。
- cancel_requested 与步骤 dispatching 并发时，必须由数据库条件更新裁决是否允许派发；dispatching 已提交的步骤按“可能已发送”处理。
- 外部请求已发出后本地 Context 被取消，不得直接把任务标记为 cancelled。
- 外部副作用结果未知时进入 reconciling；确认未执行、确认已执行和需要补偿三种结果均有明确收敛路径。
- 补偿请求超时或重复执行时，仍能通过独立 operation_id 幂等恢复。
- 租约到期回收与续租并发时，数据库串行化结果必须符合定义的边界。
- 外部副作用成功但任务状态提交失败时，重试必须通过幂等键或查询对账收敛。
- 新 epoch 的资源端 fencing 屏障建立前后，旧 epoch 写入分别按资源端实际线性化顺序处理。

