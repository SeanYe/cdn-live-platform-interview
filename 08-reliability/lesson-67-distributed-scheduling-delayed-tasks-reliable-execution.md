# 第六十七课：分布式任务调度、延迟任务与可靠执行

> 目标：设计可恢复、可观测、可扩缩的任务执行系统，理解调度触发与业务执行是两个不同的可靠性边界。
> 适用范围：定时任务、延迟任务、异步后台任务、批处理和长流程。

## 1. 任务类型与边界

| 类型 | 触发方式 | 关键要求 |
|---|---|---|
| 定时任务 | 按日历或固定周期触发 | 时区、错过触发、重叠策略 |
| 延迟任务 | 指定时刻或延迟一段时间后触发 | 到期精度、持久化、取消 |
| 异步任务 | 事件或请求提交后尽快执行 | 排队、背压、重试 |
| 长任务/工作流 | 多步骤、持续较长时间 | 状态持久化、步骤恢复、补偿 |

不要把 cron 触发器等同于任务执行器。触发器负责产生“应该执行”的任务实例；执行器负责竞争任务、执行逻辑、保存结果并处理失败。

## 2. 参考架构

~~~mermaid
flowchart LR
    A[API / Cron Trigger] --> B[Task Registry]
    B --> C[Scheduler / Due Scanner]
    C --> D[Persistent Queue / Task Table]
    D --> E[Worker Claim]
    E --> F[Handler]
    F --> G[Business DB / External API]
    E --> H[Lease / Heartbeat]
    F --> I[Result & Retry State]
    I --> D
    J[Reconciler] --> D
    K[Metrics / Logs / Traces] --- C
    K --- E
    K --- F
~~~

- 提交入口：校验任务类型、payload schema、幂等键和授权；快速持久化，不在 API 请求线程里执行长任务。
- 调度器：把到期定义转换为可执行任务实例；重复触发应可安全去重。
- 任务存储：保存状态、执行时间、重试信息、租约和结果引用。
- Worker：原子抢占任务，执行 handler，定期续租，按结果推进状态。
- Reconciler：扫描过期租约、长期未完成任务、错过的周期实例和状态不一致。
- 业务处理器：必须考虑重复执行、超时和结果未知，不能依赖调度器“只投递一次”。

调度控制面可以集中管理，执行面通常横向扩展。控制面故障不应导致已经持久化的任务丢失。

## 3. 至少一次执行与业务幂等

Worker 可能在业务操作完成后、确认任务成功前崩溃。任务随后会被重新领取，因此常见语义是 **at-least-once（至少一次尝试）**。

不要承诺端到端 exactly-once。更准确的目标是：
1. 任务记录可靠持久化；
2. 在依赖恢复且重试策略允许的前提下，任务最终至少被尝试执行一次；
3. handler 对同一业务操作具备幂等性，或通过业务唯一约束避免重复副作用；
4. 结果未知时可查询业务事实、对账或人工恢复。

任务 ID 只标识一次任务实例，不自动保证业务幂等。应把业务幂等键传递到数据库写入、消息消费或外部 API；优先使用外部系统提供的幂等接口，并保存请求标识和结果。

## 4. 任务状态机

~~~mermaid
stateDiagram-v2
    [*] --> PENDING
    PENDING --> SCHEDULED
    SCHEDULED --> RUNNING
    RUNNING --> SUCCEEDED
    RUNNING --> RETRY_WAIT
    RUNNING --> FAILED
    RUNNING --> CANCELLED
    RETRY_WAIT --> SCHEDULED
    SCHEDULED --> CANCELLED
    RETRY_WAIT --> CANCELLED
    FAILED --> DEAD
    RUNNING --> SCHEDULED: lease expired and reclaimed
~~~

- PENDING：已接收，尚未完成调度确认。
- SCHEDULED：具备执行资格，等待到期或 Worker 领取。
- RUNNING：某个 Worker 持有有效租约。
- SUCCEEDED：业务处理成功且结果已持久化。
- RETRY_WAIT：可重试失败，等待 next_retry_at。
- FAILED：不可自动重试的终态失败。
- CANCELLED：取消已被系统接受；正在执行的副作用不会自动撤销。
- DEAD：超过重试预算，进入死信或人工处理流程。

状态迁移应通过条件更新或事务完成，拒绝非法回退。只有持有当前 lease token 的 Worker 才能把 RUNNING 更新为 SUCCEEDED。

## 5. 任务持久化模型

| 字段 | 用途 |
|---|---|
| task_id | 全局唯一任务实例 ID |
| task_type | handler 类型，不直接执行任意用户输入 |
| payload / payload_version | 任务参数及 schema 版本 |
| status | 当前状态 |
| run_at | 计划执行时间，统一 UTC |
| created_at / updated_at | 生命周期时间 |
| attempt / max_attempts | 已尝试次数与最大次数 |
| next_retry_at | 下次重试时间 |
| lease_owner / lease_until | 当前租约持有者及到期时间 |
| lease_token / fencing_token | 每次领取递增的执行世代 |
| idempotency_key | 业务去重键 |
| last_error_code | 可分类错误码，避免只存不稳定异常文本 |
| result_ref | 结果引用，避免大结果直接塞入任务表 |

索引围绕实际查询设计，例如 (status, run_at)、(status, next_retry_at) 和租约到期扫描索引。高写入量场景还要评估分区、冷热归档和索引膨胀。

payload 应有 schema version 和大小限制。执行代码需要兼容仍在队列中的旧版本 payload；不要把任意类名、脚本或未经校验的反序列化对象直接交给 Worker。

## 6. 原子领取：不要先查再改

“SELECT 出一批待执行任务，再逐条 UPDATE 为 RUNNING”存在多个 Worker 同时读到同一批任务的竞态。领取必须是原子操作。

以支持行锁跳过的关系型数据库为例，典型模式是在短事务中：
1. 选择到期且可执行的记录；
2. 使用 FOR UPDATE SKIP LOCKED 锁定候选行；
3. 更新状态、lease_owner、lease_until 和递增 fencing_token；
4. 提交事务；
5. 在事务外执行任务。

伪 SQL（需按数据库版本调整）：

~~~sql
BEGIN;

SELECT task_id
FROM task
WHERE status IN ('SCHEDULED', 'RETRY_WAIT')
  AND run_at <= CURRENT_TIMESTAMP
  AND (next_retry_at IS NULL OR next_retry_at <= CURRENT_TIMESTAMP)
ORDER BY run_at
FOR UPDATE SKIP LOCKED
LIMIT 50;

-- 对本事务选中的 task_id 批量更新
UPDATE task
SET status = 'RUNNING',
    lease_owner = :worker_id,
    lease_until = :lease_until,
    fencing_token = fencing_token + 1,
    attempt = attempt + 1,
    updated_at = CURRENT_TIMESTAMP
WHERE task_id IN (...);

COMMIT;
~~~

这是模式示意，不是可跨数据库直接复制的完整 SQL：不同数据库对 LIMIT、锁语法、UPDATE RETURNING 和隔离级别的支持不同。务必确认数据库版本与执行计划。

**不要在执行 handler 的整个过程中持有数据库行锁。**长事务会放大锁竞争、连接占用和故障恢复成本。短事务抢占 + 租约 + fencing token 更适合长任务。

## 7. 租约、心跳与 fencing token

Worker 领取任务时获得有限期租约。执行期间定期续租；如果 Worker 崩溃，租约到期后其他 Worker 可重新领取。

租约本身不能阻止旧 Worker 在暂停后恢复执行：
1. Worker A 获得 token=41，随后长时间 GC 或网络隔离；
2. 租约到期，Worker B 获得 token=42 并执行；
3. Worker A 恢复，仍试图写入旧结果。

所有关键状态更新都应校验 token：

~~~sql
UPDATE task
SET status = 'SUCCEEDED', updated_at = CURRENT_TIMESTAMP
WHERE task_id = :task_id
  AND status = 'RUNNING'
  AND lease_owner = :worker_id
  AND fencing_token = :token;
~~~

若更新行数为 0，说明执行者已失去所有权，不能再提交任务状态。对于外部资源写入，fencing token 还必须由资源端校验；只在任务表里校验，无法阻止旧 Worker 调用外部系统产生副作用。

心跳间隔、租约时长和任务超时应联动配置。租约过短会造成误抢占，过长会延迟故障恢复。心跳失败时 Worker 应停止发起新的副作用，并尽可能取消当前上下文。

## 8. 延迟任务实现选型

| 方案 | 优点 | 风险 / 适用边界 |
|---|---|---|
| DB polling | 持久化和状态查询简单；事务边界清楚 | 轮询带来 DB 负载；需索引、分批和退避 |
| Redis ZSET | 到期排序查询高效，适合高频短延迟 | 必须处理持久化、故障切换、原子领取与任务数据一致性 |
| MQ 延迟消息 | 生产消费解耦，适合事件驱动 | 延迟精度、最大延迟、重投递和死信语义依赖具体产品 |
| 时间轮 | 内存调度开销低，适合大量近期开启的定时器 | 进程重启后需恢复持久化；超长延迟和集群协调更复杂 |
| 优先队列 / 堆 | 单进程实现简单，调度效率高 | 多实例竞争和持久化需额外设计 |

选型维度：
- 可靠性：进程重启后任务是否仍存在？主从切换是否丢失已确认数据？
- 精度：允许延迟几百毫秒、几秒还是分钟？轮询间隔不是硬实时保证。
- 吞吐：到期任务是否会在整点形成突发？是否支持批量领取？
- 恢复：积压任务如何追赶？是否会压垮数据库或下游？
- 运维：监控、扩缩容、备份、死信回放和故障演练是否成熟？

常见组合是：数据库保存任务事实，消息队列负责唤醒 Worker；即使消息重复或丢失，也通过数据库扫描和 reconciler 恢复。消息只是通知，不是唯一事实来源。

## 9. 分片与水平扩展

任务量增加时可按任务类型、租户、时间桶或 hash 分片：
- 固定分片：实现简单，但扩缩容时可能需要迁移。
- 哈希取模：hash(task_id) % N，均匀性较好，但 N 改变会导致大量任务重新映射。
- 一致性哈希 / 虚拟节点：减少扩缩容迁移量，但需处理节点成员变更和分片所有权。
- 范围分片：适合按租户、时间或业务范围隔离，需防止热点范围。

每个分片都要有明确 owner/epoch。成员变化时先完成租约切换，再允许新 Worker 领取；旧 Worker 的写入由 fencing token 拒绝。不要仅依赖本地配置判断分片归属。

分片迁移要考虑在途任务、租约、重试队列、周期任务游标和历史数据。扩容不是简单地把 Worker 数量翻倍，还要确认数据库连接、下游配额和热点分片容量。

## 10. 重试、退避与死信

先分类，再重试：
- 瞬时错误：连接重置、限时资源不足、短暂依赖不可用，可有限重试。
- 永久错误：参数非法、资源不存在且不可恢复、权限拒绝，通常直接失败。
- 结果未知：调用超时但对端可能已成功，应先按业务幂等键查询结果，不可盲目重做。
- 系统性错误：版本不兼容、配置错误，持续重试只会扩大故障，应熔断或暂停任务类型。

指数退避示意：

~~~text
delay = min(max_delay, base_delay * 2^attempt) + random_jitter
next_retry_at = now + delay
~~~

实现时限制指数溢出，并对最终 delay 做上限裁剪。随机抖动用于避免大量任务同时重试。重试还应有最大次数、最大总时长、全局/租户级预算和下游限流。

达到预算后进入 DEAD 或人工处理队列。死信回放必须保留原 task_id 或稳定业务幂等键，并记录操作者、原因、时间和回放次数；不能通过批量清空失败状态来“恢复”。

## 11. 超时、取消与结果未知

- 执行超时：限制 handler 的执行时间；超时只说明本地不再等待，不代表远端副作用已停止。
- 取消：阻止尚未开始的任务；正在执行的任务通过 context/interruption 协作取消。不可取消的外部操作需查询结果并对账。
- 租约超时：意味着所有权可被重新分配，不等于旧进程已经死亡。
- 结果未知：先查询业务记录、外部 API 状态或幂等键结果，再决定重试、补偿或人工接管。
- 优雅关闭：停止领取新任务；给在途任务有限排空时间；未完成任务在租约过期后可恢复。

任务状态和业务状态不是同一个状态机。应分别记录，必要时通过对账器修复不一致。

## 12. 时钟、时区与 misfire

持久化时间建议统一使用 UTC 时间戳；周期规则保留 IANA 时区名称（例如 Asia/Taipei），不要只存固定 UTC offset。

必须明确：
- 夏令时切换时不存在或重复的本地时间如何处理；
- “每 24 小时”与“每天本地 09:00”是不同规则；
- Worker 主机时钟漂移会影响租约和到期判断；
- 调度计划时间、实际领取时间、handler 开始时间和完成时间要分别记录。

常见 misfire（错过触发）策略：
- Skip：跳过错过的周期，只执行下一次；
- Fire once now：补触发一次，不追赶所有历史周期；
- Catch up：逐个补跑，必须限制追赶速率和最大积压；
- Coalesce：将多个错过的周期合并为一次执行。

对账时区、NTP 状态和时钟跳变；关键系统使用数据库时间或有明确时钟同步策略的时间源。不要依赖单机墙上时钟作为跨节点唯一仲裁依据。

## 13. 周期任务重叠、依赖与补跑

周期任务必须定义重叠策略：
- 允许并行：每个周期生成独立实例，适合互不冲突的分区任务。
- 禁止重叠：同一 job 同时最多一个运行实例，需分布式锁或唯一运行记录。
- 跳过本轮：上一轮未完成则跳过本轮，并记录 missed run。
- 排队串行：按计划时间顺序执行，需设置最大积压和过期策略。

任务依赖可通过 DAG、前置条件或工作流引擎表达。依赖完成事件必须幂等；循环依赖应在提交时校验。补跑应指定时间范围、业务分区和速率上限，避免把历史任务瞬间灌入生产下游。

## 14. Go / Java Worker 设计要点

### Go

~~~go
func runTask(ctx context.Context, task Task, handler Handler) error {
    taskCtx, cancel := context.WithTimeout(ctx, task.Timeout)
    defer cancel()

    // Handler 必须使用稳定的业务幂等键，并将取消信号传递给下游。
    return handler.Handle(taskCtx, task.Payload, task.IdempotencyKey)
}
~~~

Worker 主循环应使用有界并发、可取消 context 和有界领取批次；不要为每个任务无上限地启动 goroutine。任务状态提交必须校验 fencing token。Go context 取消是协作式的，不能强制终止忽略 context 的代码。

### Java

~~~java
try {
    var future = executor.submit(() ->
        handler.handle(task.payload(), task.idempotencyKey())
    );
    future.get(task.timeout().toMillis(), TimeUnit.MILLISECONDS);
} catch (TimeoutException e) {
    // cancel(true) 只是中断请求；handler 和下游必须协作响应中断。
    // 先按业务幂等键核对结果，再决定是否重试。
    throw e;
}
~~~

线程池必须有界队列和明确拒绝策略；不要把无界队列当作削峰方案。虚拟线程（JDK 21+）降低阻塞任务的线程成本，但不会消除数据库连接、下游并发、CPU 和内存约束。示例为结构示意，异常映射、事务和资源关闭需按项目框架补齐。

## 15. 观测指标与告警

至少区分调度延迟和执行耗时：
- schedule_lag：实际领取/开始时间减计划触发时间；
- queue_depth：待执行任务数量；
- oldest_task_age：最老待处理任务年龄；
- execution_duration：handler 执行耗时分布；
- success_rate、failure_rate、retry_rate；
- lease_expired_total、reclaim_total；
- dead_task_count；
- Worker 活跃数、领取速率、完成速率、拒绝数和资源饱和度。

按 task_type、租户等级、分片等低基数维度聚合。不要把 task_id、用户 ID 或幂等键作为 Prometheus label。日志和 trace 可带 task_id 作为关联字段，但应做好敏感信息脱敏。

告警应关注用户影响：最老任务年龄持续增长、调度延迟超过 SLO、关键任务死信、重试率异常、租约反复过期和完成速率低于到达速率。

## 16. 生产排障 Runbook

1. 确认影响：哪些任务类型、租户、分片和时间范围受影响？业务侧是否已产生副作用？
2. 看积压：比较提交速率、到期速率、领取速率和完成速率；检查最老任务年龄。
3. 看调度：检查调度器心跳、扫描游标、时钟同步、misfire 和分片 owner。
4. 看 Worker：线程/goroutine、CPU、内存、连接池、拒绝、GC、心跳和租约过期。
5. 看依赖：数据库锁等待、慢查询、Redis/MQ 延迟、下游限流和超时。
6. 保护系统：暂停非关键任务、限制补跑速度、降低并发、隔离故障任务类型。
7. 恢复验证：先小批量回放，核对业务幂等和结果，再逐步恢复吞吐。
8. 复盘：记录丢失/重复/延迟数量、根因、恢复时间、告警缺口和防复发措施。

任何批量重放或故障注入都必须在获得授权的隔离环境或明确批准的生产变更窗口中执行。

## 17. 故障演练

| 演练 | 预期现象 | 验收标准 |
|---|---|---|
| Worker 执行中崩溃 | 租约到期后任务重新领取 | 无任务永久卡在 RUNNING；业务副作用幂等 |
| 两个 Worker 同时抢占 | 只有一个有效 token | 旧 token 状态更新被拒绝 |
| DB 暂时不可用 | 无法领取/确认，积压增加 | 不丢任务；恢复后限速追赶 |
| Redis / MQ 故障 | 通知延迟或丢失 | 持久化任务扫描可补偿唤醒 |
| Worker 长暂停后恢复 | 旧 Worker 仍尝试提交 | fencing token 阻止过期执行者写入 |
| 时钟跳变 | 触发时间或租约判断偏移 | 监控可发现漂移，恢复策略明确 |
| 扩缩容与分片迁移 | owner/epoch 变化 | 无长期双主；在途任务可恢复 |

## 18. 实验设计

建议在本地 Docker Compose 或隔离测试环境完成：
1. 用关系型数据库实现任务表、到期扫描、短事务抢占和状态更新。
2. 启动多个 Worker，验证同一任务不会同时拥有两个有效租约。
3. 在 handler 成功后、状态确认前强制终止 Worker，观察重复执行并验证业务幂等。
4. 模拟租约过期与旧 Worker 恢复，验证 fencing token。
5. 分别实现 DB polling 和 Redis ZSET 到期队列，对比调度延迟、数据库负载和恢复行为。
6. 注入瞬时错误、永久错误和结果未知，验证退避、预算、死信和对账流程。
7. 修改时区、模拟错过周期，验证 misfire 策略。
8. 记录任务到达率、完成率、P95/P99 调度延迟、最老任务年龄和重试率。

实验报告需记录数据库/Redis 版本、配置、数据规模和测试条件；不要把本地结果外推为生产容量结论。

## 19. 面试题（297–316）

297. 定时任务、延迟任务、异步任务和长流程分别有什么差异？
298. 为什么调度触发器与任务执行器应该解耦？
299. 分布式任务系统为什么通常只能承诺至少一次执行，而不能轻易承诺端到端 exactly-once？
300. 任务状态机应包含哪些状态？如何避免非法状态迁移？
301. 为什么不能先 SELECT 待执行任务、再无条件 UPDATE 为 RUNNING？
302. 数据库行锁、SKIP LOCKED、CAS 和租约分别适合解决什么问题？
303. 租约过期后旧 Worker 恢复执行，如何用 fencing token 防止旧结果覆盖新结果？
304. DB polling、Redis ZSET、MQ 延迟消息和时间轮如何选择？
305. 如何设计任务分片，避免扩缩容时大量任务重新映射或出现双主执行？
306. 如何区分瞬时错误、永久错误、系统性错误和结果未知，并制定重试策略？
307. 指数退避为什么需要随机抖动、最大次数和重试预算？
308. 任务超时或取消为什么不代表外部副作用已经停止？
309. UTC、IANA 时区、夏令时和时钟漂移分别会给周期任务带来什么问题？
310. misfire 的 Skip、Fire once、Catch up 和 Coalesce 有什么区别？
311. 周期任务如何定义重叠策略、补跑范围和最大追赶速率？
312. 为什么数据库事实表加消息通知通常比只依赖消息队列更容易恢复？
313. 如何设计任务系统的调度延迟、积压、租约过期和死信监控？
314. Worker 优雅关闭时，如何处理正在执行和尚未领取的任务？
315. 如何演练 Worker 崩溃、数据库故障、时钟跳变和分片迁移？
316. 请设计一个支持延迟执行、周期调度、失败重试、水平扩展和人工回放的可靠任务平台？

## 20. 2 分钟面试表达

我会把任务平台拆成提交、调度、持久化、领取、执行和恢复几个边界。任务先持久化，调度器只负责把到期任务变成可领取状态；Worker 通过短事务和原子条件更新抢占任务，执行期间使用租约与心跳维护所有权。由于 Worker 可能在业务成功后、任务确认前崩溃，系统按至少一次执行设计，handler 通过业务幂等键和唯一约束保证重复执行安全。租约过期后重新领取时递增 fencing token，旧 Worker 即使恢复也不能提交过期结果。延迟任务可按规模和可靠性要求选择数据库扫描、Redis 有序集合或消息队列通知，但持久化记录应作为可恢复事实来源。重试采用错误分类、指数退避、抖动和预算，超限进入死信及人工对账。最后用调度延迟、最老任务年龄、完成速率、重试率和租约过期等指标监控系统，并通过 Worker 崩溃、依赖故障和时钟异常演练验证恢复能力。

## 21. 掌握检查表

- [ ] 能画出提交、调度、存储、领取、执行和恢复架构。
- [ ] 能解释至少一次执行、幂等与 exactly-once 的边界。
- [ ] 能设计任务状态机和持久化字段。
- [ ] 能说明原子领取、租约、心跳和 fencing token 的作用。
- [ ] 能比较 DB polling、Redis ZSET、MQ 延迟消息和时间轮。
- [ ] 能设计分片、扩缩容、重试预算和死信回放。
- [ ] 能处理时区、misfire、周期重叠和补跑。
- [ ] 能定义核心指标并完成至少一次故障恢复实验。

## 22. 参考资料与版本边界

- PostgreSQL 文档：Explicit Locking、SELECT、事务隔离与 SKIP LOCKED（以部署的 PostgreSQL 主版本为准）。
- Redis 文档：Sorted Sets、持久化与复制；故障切换下的实际保证需结合部署模式和版本验证。
- Kubernetes CronJob 文档：并发策略、startingDeadlineSeconds 和 missed schedule 行为；具体字段语义以集群版本为准。
- Go 官方文档：context、database/sql；取消是协作式语义。
- Java API 文档：ExecutorService、Future、TimeUnit；虚拟线程需 JDK 21+，仍需评估下游资源约束。
- 具体 MQ 的延迟消息、重投递、顺序和死信能力必须查阅当前部署版本文档，不能跨产品类推。

版本提醒：SQL 锁语法、Redis 持久化/复制语义、Kubernetes CronJob 行为、JDK 虚拟线程和 Go runtime 实现均可能随版本变化。本文中的 SQL 与代码片段用于说明设计，不替代目标版本验证。
