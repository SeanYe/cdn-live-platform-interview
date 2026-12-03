# 第三十七课：Go 数据库工程实战——database/sql、事务、连接池与 SQL 性能

## 一、学习目标

本课围绕 Go 服务访问关系型数据库的生产工程能力，重点掌握：
- database/sql 的核心抽象、连接池行为和资源生命周期。
- SQL 参数化、扫描、NULL、Rows 关闭和错误处理。
- 事务边界、隔离级别、锁、死锁与并发更新。
- 索引、执行计划、分页、批量写入和慢查询治理。
- Context 超时、连接池容量、重试边界与故障隔离。
- Repository 层设计、测试策略和迁移发布。
- CDN 控制面中配置、任务、节点状态等数据访问场景。

## 二、Go database/sql 核心模型

### 2.1 主要抽象

- sql.DB：并发安全的数据库句柄和连接池管理器，不是单条数据库连接。
- sql.Conn：从连接池获取的专用连接，可用于需要固定连接的场景。
- sql.Tx：绑定到单个连接上的事务。
- sql.Rows：查询结果游标，需要及时关闭。
- sql.Stmt：预编译语句抽象；具体驱动是否以及如何缓存计划，取决于驱动和数据库。

sql.DB 通常在进程生命周期内复用。不要为每个 HTTP 请求创建一个 DB，也不要把 DB 当成单连接使用。

### 2.2 连接池配置

常见配置：
- SetMaxOpenConns：最大打开连接数。
- SetMaxIdleConns：最大空闲连接数。
- SetConnMaxLifetime：连接最大存活时间。
- SetConnMaxIdleTime：连接最大空闲时间。

设计原则：
1. MaxOpenConns 受数据库容量、服务实例数和其他客户端共同约束。
2. MaxIdleConns 应结合流量波动与连接建立成本设置。
3. Lifetime 可帮助连接轮换，避免长期连接带来的中间网络设备或服务端问题；应避免所有实例同时到期造成连接抖动。
4. IdleTime 控制空闲连接保留时长。
5. 连接池参数必须通过 DB.Stats 和数据库端指标验证，不应只凭经验配置。

`DB.Stats()` 指标需要区分瞬时值与累计值：`OpenConnections`、`InUse`、`Idle` 是当前状态快照；`WaitCount` 与 `WaitDuration` 是自进程启动以来的累计等待次数和累计等待时长。监控应按采样区间计算增量/速率（例如 ΔWaitCount、ΔWaitDuration），再结合 `InUse`、请求延迟和数据库端活动会话判断是否存在池等待，不能把累计总量直接当作当前压力。`MaxOpenConnections` 为 0 表示不设上限，不代表数据库可以承受无限并发。

`SetConnMaxLifetime` 和 `SetConnMaxIdleTime` 是连接回收策略，不是精确的定时断开器；达到期限的连接通常在后续归还或被连接池检查时回收。不要依赖它们作为请求超时或数据库会话硬截止时间。

### 2.3 连接池容量估算

假设服务有 N 个实例，每实例最大连接数为 C，则理论最大连接数约为 N × C。还要为迁移任务、运维工具、其他服务和数据库管理连接预留容量。

连接池不是越大越好：
- 太小：请求等待连接，出现 pool wait 和请求延迟。
- 太大：数据库并发压力过高，可能导致锁竞争、上下文切换和吞吐下降。
- 应联合观察 InUse、Idle、WaitCount、WaitDuration、数据库 CPU、活跃会话和锁等待。

### 2.4 连接池排队与请求超时

请求等待连接也是延迟的一部分。必须将请求 Context 传给 QueryContext、ExecContext、BeginTx 等 API，让排队、执行和取消处于统一 deadline 约束下。

如果 DB 连接等待时间持续增加：
- 检查慢 SQL 和事务持有连接时间。
- 检查连接泄漏、Rows 未关闭和事务未结束。
- 检查 MaxOpenConns 是否与数据库容量匹配。
- 不要仅通过无限增大连接数掩盖问题。

**连接池自我等待/死锁风险：** `SetMaxOpenConns` 会把连接获取变成有界资源等待。典型错误是连接池上限为 1，事务 `tx` 已占用唯一连接，事务代码却调用 `db.QueryContext` 而不是 `tx.QueryContext`；该 DB 操作只能等待连接归还，而事务又在等待该 DB 操作完成，形成永久等待直到 Context 超时。事务内所有属于该事务的 SQL 必须走同一个 `tx`；跨 Repository 共享事务时，应显式传递事务执行器，而不是让 Repository 私自回到 `*sql.DB`。

## 三、查询与资源生命周期

### 3.1 参数化查询

始终使用占位符传递用户输入，避免拼接 SQL 值。占位符形式由数据库驱动决定，例如问号或 $1。

动态表名、列名和排序方向通常不能作为普通参数绑定。此类标识符必须从代码维护的白名单中选择，不能直接拼接用户输入。

### 3.2 QueryRow、Query 与 Exec

- QueryRowContext：预期读取一行；真正的查询错误通常在 Scan 时返回。
- QueryContext：返回 Rows，适用于多行结果。
- ExecContext：用于不需要读取结果集的写操作。
- RowsAffected、LastInsertId 是否可用及其语义取决于驱动和数据库。

### 3.3 Rows 必须关闭

多行查询应确保 Rows.Close 被调用，并检查 Rows.Err。典型模式：

```go
rows, err := db.QueryContext(ctx, query, args...)
if err != nil {
    return err
}
defer rows.Close()

for rows.Next() {
    var id int64
    if err := rows.Scan(&id); err != nil {
        return err
    }
}
if err := rows.Err(); err != nil {
    return err
}
```

Rows 未关闭可能导致连接无法及时归还连接池。即使遍历结束，也应保持明确的关闭逻辑。

### 3.4 NULL 处理

数据库 NULL 不等于 Go 零值。可使用 sql.NullString、sql.NullInt64、sql.NullTime 等 nullable 类型，或在适当场景使用指针/自定义 Scanner。

不要把 NULL 静默映射为 0、空字符串或零时间，除非业务语义明确允许。

### 3.5 错误分类

将错误按语义区分：
- 参数或约束错误：通常是调用方或业务冲突，不应盲目重试。
- 唯一键冲突：可能代表幂等请求重复，也可能是业务冲突。
- Deadlock / Serialization Failure：在事务可安全重放时，可有限重试整个事务。
- Timeout / Cancellation：先判断操作是否已在数据库端提交，不能仅凭客户端超时断言未执行。
- 连接错误：结合操作幂等性和提交状态决定是否重试。

驱动错误码应在 Repository 或数据库适配层转换为稳定的领域错误，不要让业务层依赖脆弱的错误字符串匹配。

## 四、事务设计

### 4.1 事务边界

事务应覆盖一个完整、短小的原子业务操作：
1. BeginTx。
2. 在同一 Tx 上执行所有相关 SQL。
3. 任一步骤失败则 Rollback。
4. 所有步骤成功后 Commit。

不要在事务中执行 HTTP/RPC 调用、长时间计算、等待用户输入或无界队列等待，否则会长期占用连接和锁。

### 4.2 Go 事务示例

```go
tx, err := db.BeginTx(ctx, nil)
if err != nil {
    return err
}
defer tx.Rollback()

if _, err := tx.ExecContext(ctx, updateSQL, args...); err != nil {
    return err
}
if _, err := tx.ExecContext(ctx, insertSQL, args...); err != nil {
    return err
}
if err := tx.Commit(); err != nil {
    return err
}
return nil
```

defer Rollback 用于覆盖提前返回路径；事务已经成功 Commit 后，后续 Rollback 不会撤销已提交事务。关键是事务内所有 SQL 必须通过 tx 执行，而不是混用 db。

### 4.3 隔离级别与异常

常见隔离级别：
- Read Uncommitted
- Read Committed
- Repeatable Read
- Serializable

具体可见性和锁行为依数据库实现而异。需要理解：
- Dirty Read：读取未提交数据。
- Non-repeatable Read：同一事务重复读取同一行得到不同结果。
- Phantom Read：同一条件范围查询出现新增或消失的行。
- Serialization Anomaly：并发事务组合结果不符合某个串行执行顺序。

不要仅凭隔离级别名称推断数据库所有行为，应结合目标数据库文档、执行计划和并发测试。

**以 PostgreSQL 为例（不要泛化为所有数据库）：**

| 隔离级别 | PostgreSQL 的关键语义 | 工程含义 |
|---|---|---|
| Read Uncommitted | 实际按 Read Committed 执行 | 不提供独立的脏读级别 |
| Read Committed | 每条语句开始时取得新的快照 | 同一事务两次 SELECT 可能看到其他事务新提交的数据 |
| Repeatable Read | 事务级快照；实现为 Snapshot Isolation，并阻止 PostgreSQL 所定义的幻读 | 仍可能出现 write skew 等 Serialization Anomaly，不能等同 Serializable |
| Serializable | 在 Repeatable Read 基础上检测可能破坏可串行化的读写依赖 | 事务可能以 SQLSTATE `40001` 失败，应用必须准备重跑整个事务 |

PostgreSQL 的 Repeatable Read 并不等于严格可串行化；例如两个事务分别读取共同约束涉及的不同记录，再更新各自记录，可能同时提交并破坏跨行不变量（write skew）。若业务不变量必须在并发下保持，应评估 Serializable，或使用明确的锁/约束/条件更新设计。即使使用 Serializable，也必须处理序列化失败并重试完整事务。`sql.LevelRepeatableRead`、`sql.LevelSerializable` 等请求最终是否受支持以及具体行为，仍取决于数据库和驱动；不要假设 `database/sql` 会跨数据库统一实现隔离语义。

### 4.4 乐观锁与条件更新

使用版本号进行并发控制时，可执行条件更新：

```sql
UPDATE resource
SET value = ?, version = version + 1
WHERE id = ? AND version = ?
```

检查影响行数：
- 1 行：更新成功。
- 0 行：记录不存在或版本已变化，需要按业务区分并发冲突与不存在。

条件更新可以避免先读后写之间的竞争窗口，但具体原子性仍依赖数据库事务和语句语义。

### 4.5 悲观锁与死锁

SELECT ... FOR UPDATE 等悲观锁机制可用于需要串行化访问特定记录的场景，但要注意：
- 锁持有时间越长，竞争越严重。
- 多行锁顺序应保持一致，降低死锁概率。
- 索引是否命中会影响锁范围和执行成本。
- 不要在持锁期间调用外部服务。
- 死锁发生后通常需要回滚事务；重试应针对完整事务并设置次数上限、退避和 deadline。

PostgreSQL 常见可重试 SQLSTATE 包括 `40001`（`serialization_failure`）和 `40P01`（`deadlock_detected`）。应通过驱动提供的结构化错误字段识别 SQLSTATE，而不是匹配错误消息文本。是否重试仍需结合业务语义；不要把所有 `40` 类错误、唯一键冲突或网络错误一概纳入自动重试。

### 4.6 Commit 超时与结果不确定

客户端在 Commit 时发生网络超时，不代表数据库一定没有提交。可能出现数据库已提交但响应丢失的情况。

处理原则：
- 不要把不确定结果简单当作失败并重复执行非幂等操作。
- 为业务操作设计唯一业务键或幂等记录。
- 重试前通过业务状态查询确认结果。
- 事务提交结果不确定时，需要应用层具备对账和恢复能力。

## 五、SQL 性能工程

### 5.1 索引设计

索引应服务于真实查询模式：
- 过滤条件、JOIN 键、排序字段和唯一性约束。
- 复合索引要关注最左前缀等数据库特定规则。
- 区分高选择性和低选择性字段。
- 覆盖索引可减少回表，但会增加索引空间和写入成本。
- 避免过多冗余索引。

索引不是越多越好：每次 INSERT/UPDATE/DELETE 都可能维护相关索引。

### 5.2 执行计划

使用目标数据库提供的 EXPLAIN / EXPLAIN ANALYZE 检查：
- 是否全表扫描。
- 是否命中预期索引。
- 估算行数与实际行数是否偏差明显。
- JOIN 顺序、扫描方式和排序是否昂贵。
- 是否发生临时表、磁盘排序或大量回表。

EXPLAIN ANALYZE 可能实际执行语句；对写操作或高负载生产环境应谨慎使用。

### 5.3 N+1 查询

N+1 常见于先查一批主记录，再为每条记录执行一次关联查询。可考虑：
- JOIN。
- 批量 IN 查询。
- 分批预加载。
- 适当的数据模型调整。

避免用一个过大的 JOIN 造成重复数据膨胀；应基于数据量、索引和执行计划比较。

### 5.4 分页

Offset Pagination：
- 实现简单，适合浅分页。
- 深分页可能扫描并丢弃大量记录。
- 数据变化时，跨页结果可能重复或遗漏。

Keyset Pagination：
- 使用上一页最后一条记录的排序键作为游标。
- 适合大数据量连续翻页。
- 排序必须稳定，通常需要唯一键作为 tie-breaker。
- 需要明确升序/降序及复合游标条件。

### 5.5 批量写入

批量写入可减少网络往返和事务开销，但应控制：
- 每批记录数和 SQL 参数数量。
- 单批事务时长。
- 锁竞争和日志压力。
- 部分失败后的重试粒度。
- 数据库包大小限制。

批次大小应通过压测测量，不应无限增大。

## 六、Context、超时与重试

### 6.1 超时预算

请求总 deadline 应覆盖：
- 等待连接池。
- SQL 执行。
- 事务提交。
- 必要的应用处理时间。

数据库语句超时、驱动超时和请求 Context 应协调设置，避免底层操作长期运行而上游已经超时。

Context 取消是取消请求，不是所有驱动都能即时中断服务器端 SQL。`database/sql` 会调用驱动支持的 Context 接口；若驱动未实现相应取消能力，调用可能要等底层操作结束才返回。必须核对所用驱动版本与取消实现，并在目标数据库上做超时/断网集成测试。Context 超时也不能证明写操作没有在数据库端生效，尤其不能据此直接重放非幂等操作。

### 6.2 重试规则

可考虑重试：
- 明确可重试的死锁或序列化失败。
- 临时连接故障，且操作语义允许安全重试。

谨慎或禁止直接重试：
- 非幂等写操作结果不确定。
- 唯一键、外键、参数等确定性错误。
- 用户请求已取消或总 deadline 已到期。
- 已经执行部分外部副作用的事务流程。

重试策略必须有最大次数、指数退避、随机抖动和总时间预算。事务失败时通常重试整个事务，而不是只重放中间一条 SQL。

**事务重试函数必须可安全重放：** 每次尝试都重新 BeginTx，并在失败时结束旧 Tx；不能复用已失败事务。事务回调中不得直接发送邮件、调用 RPC、发布消息或执行其他不可回滚副作用。需要跨数据库与外部系统协调时，将意图写入同一事务的 Outbox，再由事务外的 Relay 发布。重试还必须受请求 Context/deadline 约束，避免请求已取消后继续创建新事务。

## 七、Repository 与数据访问层设计

推荐职责划分：
- Handler：协议解析、认证授权、输入校验。
- Service：业务规则、事务边界和跨 Repository 编排。
- Repository：SQL、数据库错误转换和数据映射。
- Model/DTO：持久化模型与 API 对象按需要分离。

设计原则：
- 不要让 Repository 隐式开启多个不透明事务。
- 需要跨多个 Repository 原子操作时，由 Service 显式管理事务并将 Tx 传入数据访问层。
- 避免为每张表机械创建大量无业务价值的抽象。
- 领域错误应稳定，不暴露数据库驱动细节。
- 重要查询要有可观测性，但日志不要打印敏感参数。

## 八、测试策略

### 8.1 单元测试与集成测试

- 纯业务规则可通过接口和测试替身验证。
- SQL 语义、事务、锁、索引和驱动行为必须使用真实目标数据库集成测试验证。
- Mock SQL 只能验证调用路径，不能证明 SQL 正确或事务隔离符合预期。

### 8.2 必测场景

- Query/Scan 错误、Rows 关闭和 NULL 映射。
- 唯一键冲突、外键约束和并发更新。
- 事务中途失败时回滚。
- Commit 结果不确定时的幂等恢复策略。
- Context 超时、取消和连接池耗尽。
- 死锁/序列化失败时有限重试。
- 慢查询和分页性能。
- 数据库重启、网络断开和连接恢复。

### 8.3 测试数据隔离

- 每个测试使用独立 schema、事务或唯一数据前缀。
- 避免测试依赖执行顺序。
- 并行测试要确认数据隔离和连接资源足够。
- 清理逻辑应在失败路径也能执行。

## 九、迁移与数据变更发布

生产数据库 Schema 变更要考虑新旧版本应用共存。

推荐 Expand-and-Contract：
1. Expand：先增加兼容的新字段、表或索引。
2. Deploy：发布同时兼容旧、新结构的代码。
3. Backfill：分批回填历史数据，控制负载并支持断点续跑。
4. Switch：切换读写路径并观察。
5. Contract：确认旧版本不再访问后，再删除旧字段或结构。

避免一次发布同时执行破坏性 Schema 变更和应用切换。大表索引创建、字段变更和回填需评估锁表、复制延迟、磁盘和事务日志影响。

## 十、CDN 控制面数据访问案例

以资源配置发布为例，可能涉及：
- resource：资源当前版本和配置元数据。
- publish_job：发布任务和状态。
- publish_target：本次目标节点集合或分组。
- publish_ack：节点确认结果。
- audit_log：关键操作审计。

工程关注点：
- 发布任务创建和业务状态变更应在合理事务边界内完成。
- 通过唯一业务键防止重复创建同一发布请求。
- 大规模节点状态更新采用批量写入，避免单个超大事务。
- 节点 ACK 高频写入需要评估索引、批次和热点行竞争。
- 统计覆盖率时避免每次请求都扫描海量明细，可考虑汇总表或异步聚合。
- 查询发布详情采用分页或按时间游标，避免一次返回所有节点记录。
- 对账任务应可重复执行，并有明确的状态转换约束。

本案例讨论数据访问和事务工程，不展开此前暂缓的缓存一致性代码实现。

## 十一、常见故障与排查顺序

| 现象 | 优先检查 |
|---|---|
| 请求延迟升高，DB CPU 不高 | 连接池等待、慢网络、锁等待、事务持有时间 |
| DB CPU 高 | 慢 SQL、执行计划、索引、并发量和扫描行数 |
| 连接数持续上涨 | DB 实例重复创建、连接未释放、池配置和实例扩容 |
| 偶发超时 | Context deadline、数据库锁、网络抖动、连接池等待 |
| 死锁增多 | 事务范围、锁顺序、索引和并发写入模式 |
| 写入吞吐下降 | 索引维护、热点行、批次大小、日志和磁盘瓶颈 |
| 深分页越来越慢 | Offset 扫描成本，评估 Keyset Pagination |

排查时先确认影响范围，再结合应用 DB.Stats、数据库活动会话、慢查询、锁等待和执行计划定位，不要只看应用侧错误日志。

## 十二、面试高频问题

### Q1：sql.DB 是连接吗？

不是。sql.DB 是并发安全的连接池管理器；sql.Conn 才表示从池中获取的专用连接。

### Q2：为什么连接池不能无限增大？

数据库并发执行能力有限。过多连接会增加调度、内存、锁竞争和上下文切换，可能降低吞吐。应根据数据库容量和服务实例数统一预算。

### Q3：Rows 为什么必须关闭？

Rows 持有查询结果和底层连接资源。未关闭可能导致连接无法及时归还池，进而造成连接池等待和请求堆积。

### Q4：事务里为什么不能调用外部 RPC？

外部调用延迟不可控，会延长事务和锁持有时间，并占用连接；同时数据库回滚无法撤销外部副作用。应拆分流程，使用 Outbox/Saga 等模式处理跨系统一致性需求。

### Q5：事务里混用 DB 和 Tx 有什么风险？

`sql.Tx` 已占用一条专用连接；若事务内通过 `db.*` 再取连接，可能读写到事务外连接，破坏原子性。在连接池上限较小时，还可能因等待另一条连接而自我死锁。事务内 SQL 应统一使用 `tx.*`。

### Q6：如何处理死锁？

先通过数据库诊断确认死锁语句和锁关系；缩短事务、统一锁顺序、优化索引和并发访问模式。对可重放事务进行有限退避重试，不能只重试单条语句。

### Q7：客户端 Commit 超时是否代表事务失败？

不代表。数据库可能已提交但响应丢失。应使用业务幂等键、状态查询和对账机制处理不确定结果。

### Q8：Offset 分页和 Keyset 分页如何选择？

浅分页和低变更场景可用 Offset；深分页或大表连续遍历更适合 Keyset。Keyset 需要稳定排序键和唯一 tie-breaker。

### Q9：如何排查连接池耗尽？

查看 DB.Stats 中 InUse、Idle、WaitCount、WaitDuration，检查 Rows/Tx 是否释放、慢 SQL、事务时间、MaxOpenConns，以及数据库端活跃连接和锁等待。

### Q10：如何测试 SQL 和事务？

使用真实目标数据库进行集成测试，验证约束、隔离、锁和驱动行为。Mock 适合验证业务调用路径，不能替代数据库集成测试。

### Q11：如何安全发布数据库 Schema 变更？

采用 Expand-and-Contract：先扩展兼容结构，再发布兼容代码，分批回填和切换，最后确认旧代码退出后收缩结构。

### Q12：PostgreSQL 的 40001 和 40P01 应如何重试？

`40001` 表示 serialization failure，`40P01` 表示 deadlock detected。若业务操作可安全重放，应结束失败事务、创建新的 `sql.Tx`，在有限次数和退避预算内重跑完整事务，而不是只重试失败 SQL。事务回调中不能直接执行无法回滚的外部副作用；需要跨系统发布时可使用 Outbox。

## 十三、两分钟面试表达

我会把 Go 数据库访问看成连接池、查询资源、事务边界和 SQL 性能的整体工程。服务进程复用 sql.DB，通过连接池参数和 DB.Stats 监控连接等待；所有查询传递 Context，Rows 和 Tx 都确保及时释放。事务由业务 Service 定义边界，保持短小，不在事务内调用外部 RPC。并发更新根据场景使用条件更新、乐观锁或行锁，死锁只对可安全重放的完整事务有限重试。性能问题结合慢查询、执行计划、索引、批量写入和分页策略分析。测试方面，Mock 验证业务路径，真实数据库集成测试验证 SQL、事务和隔离行为。Schema 变更采用 Expand-and-Contract，确保新旧版本共存期间兼容。

## 十四、自测清单

- [ ] 能解释 sql.DB、sql.Conn、sql.Tx、sql.Rows 的关系。
- [ ] 能说明连接池四项主要配置及容量预算。
- [ ] 能正确使用 QueryContext、ExecContext、QueryRowContext。
- [ ] 能解释 Rows.Close、Rows.Err 和 NULL 映射。
- [ ] 能设计短事务并处理回滚路径。
- [ ] 能解释隔离级别、乐观锁、悲观锁和死锁，并说明 PostgreSQL Repeatable Read 与 Serializable 的差异。
- [ ] 能识别事务内混用 DB/Tx 导致的连接池等待和事务原子性破坏。
- [ ] 能设计可安全重放的完整事务重试，并说明数据库驱动的 Context 取消边界。
- [ ] 能处理 Commit 结果不确定和幂等恢复。
- [ ] 能通过执行计划分析索引和慢 SQL。
- [ ] 能比较 Offset 与 Keyset 分页。
- [ ] 能设计批量写入和重试预算。
- [ ] 能设计数据库集成测试。
- [ ] 能用 Expand-and-Contract 安全发布 Schema 变更。

## 十五、参考资料

- Go database/sql：https://pkg.go.dev/database/sql
- Go database/sql 示例：https://go.dev/doc/database/
- Go Querying：https://go.dev/doc/database/querying
- Go Executing Transactions：https://go.dev/doc/database/execute-transactions
- Go Managing Connections：https://go.dev/doc/database/manage-connections
- PostgreSQL 事务隔离：https://www.postgresql.org/docs/current/transaction-iso.html
- PostgreSQL 序列化失败处理：https://www.postgresql.org/docs/current/mvcc-serialization-failure-handling.html
- PostgreSQL 错误码：https://www.postgresql.org/docs/current/errcodes-appendix.html
- PostgreSQL 文档：https://www.postgresql.org/docs/
- MySQL 文档：https://dev.mysql.com/doc/
