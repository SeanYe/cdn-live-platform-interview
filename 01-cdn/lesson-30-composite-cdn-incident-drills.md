# 第30课：CDN 组合故障推演——PURGE 丢失、Redis Failover、Edge 离线与 Parent 旧缓存

> 本课是第26课（故障应急）、第27课（可观测性）和第29课（PURGE 一致性）的综合演练。
>
> 重点不是背故障处理清单，而是用时间线、指标、请求证据和状态版本区分：
> - 数据正确性故障：旧内容被重新服务。
> - 可用性故障：请求失败或延迟增加。
> - 容量故障：重复刷新/回源使源站过载。
> - 控制面状态错误：任务显示成功，但节点实际上未应用。
>
> 所有规模、时间和指标都是训练场景假设，不代表真实生产数据。

## 1. 场景拓扑与系统约束

### 1.1 系统拓扑

~~~text
                   Control Plane
                Resource DB + Outbox
                         |
                    Event Broker
                         |
             Regional PURGE Consumers
                         |
       +-----------------+-----------------+
       |                 |                 |
   Region R3         Region R7         Region R9
       |                 |                 |
   Parent P3         Parent P7         Parent P9
       |                 |                 |
     Edge              Edge              Edge
       |                 |                 |
       +-----------------+-----------------+
                         |
                 Origin Shield
                         |
             +-----------+-----------+
             |                       |
        Origin Primary         Async Replica
             |
       Redis Refresh Lock
       (coordination only)
~~~

注意：本场景中 Redis 只承担热点刷新协调和短期元数据，不是资源版本的唯一权威来源。资源期望版本保存在持久化控制面；节点本地保存已应用的 epoch。

### 1.2 基线配置

| 项目 | 假设 |
|---|---:|
| Edge 节点 | 1,200 |
| Parent 节点 | 48 |
| Shield | 6 |
| Region | 12 |
| CDN 用户请求 | 800,000 QPS |
| 源站安全处理能力 | 12,000 QPS |
| 资源旧版本 | origin_revision=410 |
| 资源旧失效代数 | purge_epoch=77 |
| 发布新版本 | origin_revision=411 |
| 新失效代数 | purge_epoch=78 |
| Redis | 单主 + 异步副本用于刷新协调 |

资源为公开静态配置文件 `/assets/app-config.json`。它允许短暂陈旧，但必须遵守最大 stale 窗口；本次发布要求在约定时间内让目标节点不再服务 revision=410。

### 1.3 必须区分的版本

- `purge_epoch`：缓存失效代数，77 → 78。
- `origin_revision`：源站内容版本，410 → 411。
- `ETag`：不透明的表示验证器，不能按字符串大小比较。
- Redis lock token：区分锁持有者，不等于资源版本。

**本次目标状态：**

~~~text
authoritative purge_epoch = 78
minimum origin_revision  = 411

目标缓存对象：
  purge_epoch = 78
  origin_revision >= 411
~~~

若某节点只更新 epoch，却从落后副本读取 revision=410，它仍可能把旧内容错误地写进新 epoch。因此两个版本都必须检查。

## 2. 第一组故障：PURGE 已发送，节点却没有真正应用

### 2.1 事故时间线

| 时间 | 事件 | 系统状态 |
|---|---|---|
| 09:59:58 | 正常服务 | revision=410，epoch=77 |
| 10:00:00 | 内容发布 V411 | Origin Primary 已有 revision=411 |
| 10:00:01 | 控制面事务提交 | resource state 推进到 epoch=78、min_revision=411；同事务写入 Outbox |
| 10:00:02 | Outbox Publisher 发布消息 | Broker 返回 ACK，Publisher 将消息标记为已发送 |
| 10:00:03 | Redis 主节点故障切换 | 一部分刷新锁写入未复制到新主 |
| 10:00:04 | Region R3 消费并应用事件 | Parent P3 持久化 epoch=78 |
| 10:00:05 | Region R7 消费事件 | Consumer 先提交 Broker offset / ACK，之后才写本地 epoch；进程在两步之间崩溃 |
| 10:00:06 | Region R7 Consumer 重启 | Broker 不再重放已确认消息，Parent P7 仍为 epoch=77 |
| 10:00:10 | Edge E17 恢复上线 | 节点离线期间租约已过期，但启动流程先启服务、后做版本对账 |
| 10:00:30 | Edge E42 收到用户请求 | Edge 已是 epoch=78，但向 P7 请求时拿到旧对象 revision=410 |
| 10:00:31 | E42 回填缓存 | 没有检查 Parent 的内部 epoch/revision 元数据，旧实体被写入当前缓存命名空间 |

### 2.2 关键故障不是 Outbox 丢消息

控制面 DB 和 Outbox 在一个事务中提交，Publisher 已经得到 Broker ACK，因此数据库到 Broker 的第一段消息投递已经完成。

真正的丢失点在消费者侧：

~~~text
Receive event
    |
Commit broker offset / ACK
    |
    X 进程崩溃
    |
Persist local epoch / apply cache barrier
~~~

Consumer 已经告诉 Broker“消息处理完成”，但本地并未持久化应用结果。Outbox 无法自动修复这个消费端确认顺序错误。

**正确原则：**

- 消费端先持久化应用状态，再 ACK。
- 或者把事件写入本地持久 inbox，确认写入成功后 ACK，再由本地 worker 幂等应用。
- 如果应用和 ACK 之间仍存在崩溃窗口，允许重复投递，并用 epoch / event_id 做幂等。
- 周期性对账必须独立于消息通知，发现实际 epoch 落后时拉取权威快照。

### 2.3 关键问题：为什么 E42 收到新 epoch 后还会缓存旧内容？

E42 的本地 epoch 已是 78，但 Parent P7 仍是 77，返回的是 revision=410。

如果 Edge 只验证“本地 epoch=78”，却不验证上游响应的版本元数据，就可能把旧内容写到新世代。

至少需要：

~~~text
incoming.observed_epoch == current_epoch
AND
upstream.purge_epoch >= required_epoch
AND
upstream.origin_revision >= min_origin_revision
~~~

如果 Parent 没有返回可信的内部版本元数据，Edge 就无法仅凭 HTTP 200 或一个旧 ETag 字符串证明内容来自新版本。必须走能够验证版本的上游路径，或绕过该 Parent 进行权威读取。

## 3. 第二组故障：Edge 离线恢复，绕过版本对账

E17 在 09:58 离线，磁盘缓存中仍有：

~~~text
local purge_epoch = 77
cached origin_revision = 410
lease expiry = 10:00:20
~~~

10:00:10 节点重启。它的启动代码先启动请求服务，过一段时间才拉取权威版本。

这是启动顺序错误。只要旧缓存读路径在新版本确认前开放，离线节点就可能继续服务旧内容。

**正确启动流程：**

1. 启动本地元数据和缓存索引。
2. 从权威控制面或可信版本服务读取期望 epoch / minimum revision。
3. 校验本地 lease 是否仍有效。
4. 持久化本地版本屏障。
5. 禁止读取低于屏障的旧对象。
6. 再开放服务流量。
7. 物理清理旧缓存可在屏障生效后异步完成。

如果权威版本服务不可用：

- 强一致性资源：版本未知时不应开放旧缓存读路径。
- 本场景可短暂陈旧的公开配置：只在有效 lease 和最大 stale 窗口内按策略降级。
- Lease 已过期且无法重新确认版本：必须进入定义好的降级状态，不能本地无限续期。

## 4. 第三组故障：Redis Failover 导致刷新锁短暂失去互斥

本次 Redis 只负责刷新协调，不是缓存内容版本的权威来源。

### 4.1 发生了什么？

简单的单主 + 异步副本方案可能出现：

~~~text
Worker A -> Redis Primary：成功获取 lock K
Redis Primary：锁尚未复制到 Replica
Redis Primary：故障
Replica：被提升为新 Primary
Worker B -> 新 Primary：看不到 K，成功获取 lock K
Worker A：仍在执行回源
Worker B：也开始执行回源
~~~

于是同一个热点对象出现两个刷新持有者。Redis 官方文档明确指出，异步复制场景下，主节点在锁复制前故障可能导致两个客户端同时持有看似有效的锁。<https://redis.io/docs/latest/develop/clients/patterns/distributed-locks/>

### 4.2 这会造成什么？

- 重复的 Origin 条件请求或完整回源。
- 重复写缓存的竞争。
- 如果写入端没有 fencing / epoch 校验，旧持有者可能覆盖新数据。
- 即使缓存写入端有版本栅栏，重复回源仍会浪费源站并发和网络带宽。

因此必须区分：

| 机制 | 解决什么问题 | 不能解决什么 |
|---|---|---|
| Redis lock | 正常情况下减少跨实例重复刷新 | 异步复制故障切换下不自动保证严格互斥 |
| Lock unique token | 防止释放其他持有者的锁 | 不阻止过期持有者继续执行 |
| Fencing / epoch 条件写 | 拒绝旧持有者或旧代数写入 | 不减少已经发起的重复回源 |
| Singleflight | 单进程内合并请求 | 不提供跨进程全局互斥 |
| 全局 Origin Budget | 限制源站总并发 / QPS | 不保证缓存内容正确 |

Redis 官方还建议关注 fencing token，尤其是持锁进程可能暂停很久、租约已经过期后又恢复执行的情况。<https://redis.io/docs/latest/develop/clients/patterns/distributed-locks/>

**核心结论：锁是协调优化，不是最后一道数据正确性边界；源站保护也不能只依赖锁。**

## 5. 综合观测数据：请先独立诊断

### 5.1 全局指标

| 指标 | 正常基线 | 10:02 当前值 |
|---|---:|---:|
| 用户请求 QPS | 800,000 | 810,000 |
| Request Hit Ratio | 96.5% | 88.2% |
| Origin QPS | 4,200 | 12,800 |
| Origin P99 | 90 ms | 620 ms |
| Origin 5xx | 0.2% | 2.8% |
| Edge CPU | 48% | 52% |
| Origin CPU | 45% | 91% |
| Redis Failover Count | 0 | 1 |
| Refresh owner overlap | 0 | 17 次/分钟 |
| Stale revision 410 served | 0 | 2,400 次/分钟 |

这些是全局聚合值，不能直接说明所有 Region 都有问题。

### 5.2 Region 下钻

| 维度 | Region R3 | Region R7 |
|---|---:|---:|
| Parent 当前 epoch | 78 | 77 |
| Parent revision | 411 | 410 |
| Edge epoch lag 节点数 | 0 | 37 |
| Lease expired but serving | 0 | 11 |
| Old revision response | 0 | 2,400 次/分钟 |
| PURGE event applied | 100% | 92% |
| Broker consumer lag | 低 | 0（但 applied 仍缺失） |

注意最后一行：Broker consumer lag 为 0 并不证明节点已经应用事件。它只说明消费游标已前进。

### 5.3 内部请求日志

一条来自 E42 的请求：

~~~text
request_id=abc-001
region=R7
edge=E42
edge_purge_epoch=78
parent=P7
parent_purge_epoch=77
parent_origin_revision=410
min_origin_revision=411
cache_status=MISS
write_result=ACCEPTED
~~~

这条日志直接暴露了一个写入校验缺陷：

- Edge 要求 revision 至少为 411。
- Parent 实际返回 410。
- 最终写入却被接受。

如果上述字段可信且同属一次请求，就不需要先猜 Redis，也不需要先调 TTL：数据正确性门禁显然没有生效，或写入决策读取的版本元数据并非同一请求上下文。

## 6. 第一轮诊断题：先回答，不要急着看答案

1. 这次事故中，哪一个环节真正丢失了 PURGE 应用？为什么 Outbox 没有自动修复它？
2. 为什么 Broker consumer lag 为 0，仍然可能有节点没有应用 epoch=78？
3. E42 的日志中，最直接的代码级缺陷是什么？
4. E17 为什么不能在启动时先提供本地缓存服务，再异步做版本对账？
5. Redis Failover 与旧内容泄露之间是否存在直接因果关系？请区分 correctness 与 load amplification。
6. 为什么即使 Redis 锁完全不可用，旧版本也必须无法写入？
7. 如果 Origin Replica 也落后于 revision=411，应该由哪一层阻止旧内容进入新 epoch？
8. 当前哪些指标能证明“事件已发送”，哪些才能证明“节点已应用”，哪些才能证明“旧内容没有再被服务”？

## 7. 5 分钟止损：按正确顺序行动

| 时间窗口 | 动作 | 目标 | 不要做什么 |
|---|---|---|---|
| 0–1 分钟 | 将 R7 的 P7 标记为不可信上游；隔离 lease 过期且未对账的 Edge | 阻止继续服务旧版本 | 不要全网摘除健康节点 |
| 1–2 分钟 | 对资源设置最低 revision=411；Edge/Parent 写入路径 fail closed | 建立内容版本屏障 | 不要仅仅执行 DEL |
| 2–3 分钟 | 绕过落后 Parent，走已验证 revision 的权威 Origin 路径；对回源设置全局并发预算 | 让正确内容恢复，同时保护源站 | 不要无上限并发重试 |
| 3–4 分钟 | 重放/补齐 R7 事件，先应用并持久化 epoch，再确认消息；执行节点快照对账 | 修复控制面与节点状态差异 | 不要只看 Broker ACK |
| 4–5 分钟 | 降低重复刷新任务并发，保留本地 Singleflight、Shield 合并和 Origin 限流 | 抑制 Redis 故障带来的流量放大 | 不要把 Redis 锁恢复等同于系统已安全 |

止损优先级：

1. **阻止错误内容继续被服务。**
2. **阻止旧内容写入新代数。**
3. **保护源站容量。**
4. **修复事件传播和节点收敛。**
5. **逐步恢复刷新与缓存预热。**

若业务允许短暂陈旧，可以仅对明确允许的资源开启有限 stale；不可为了可用性忽略 epoch、minimum revision 或已过期的租约。

## 8. 恢复流程：不能只重放消息

### 8.1 建立权威版本

从控制面持久化状态确认：

~~~text
resource_id = app-config
purge_epoch = 78
minimum_origin_revision = 411
~~~

确认 Origin Primary 已发布 revision=411，并验证读路径不会落到仍返回 410 的异步副本。

### 8.2 修复每层状态

- R7 Consumer：从持久化状态或快照对账，不只依赖原消息重放。
- Parent P7：持久化 epoch=78，建立读写屏障，清理或隔离 revision=410。
- Edge E17：启动时先对账，epoch=78 后再开放服务。
- Edge E42：修复上游响应版本验证，拒绝 Parent 旧 epoch / 旧 revision。
- 其他节点：按目标节点快照补齐，并追踪未确认节点。

### 8.3 控制预热和恢复流量

不能在所有节点刚应用 epoch=78 后立即同时预热全部资源。

建议：

1. 先预热高优先级、高访问量资源。
2. 按 Region、Parent、Edge 批次推进。
3. 对每层设置并发、QPS、带宽和等待队列上限。
4. 预热请求与用户 MISS 共用或协调全局 Origin Budget。
5. 观察 Origin P99、5xx、连接池、回源带宽和缓存命中率。
6. 达到稳定门槛后再扩批。

### 8.4 恢复完成标准

不能只看“PURGE API 返回成功”或“Broker 消息积压归零”。

至少同时验证：

- 权威 epoch 和 minimum revision 正确。
- 目标在线节点 applied epoch 已追平。
- 离线节点有明确隔离或租约到期策略。
- Parent / Shield 不再返回旧 epoch 或低于 minimum revision 的内容。
- 迟到旧任务的写入拒绝数符合预期。
- 旧 revision 实际服务量在明确观测窗口内为 0。
- Origin QPS、P99、5xx 和连接池恢复至安全范围。
- 版本未知的请求没有被默认放行。

## 9. 第二阶段演练：为什么故障修复后反而出现 Origin Storm？

现在给出恢复阶段的数据：

| 指标 | 正常基线 | 恢复操作后 |
|---|---:|---:|
| Origin QPS | 4,200 | 28,000 |
| Origin 安全能力 | 12,000 | 12,000 |
| Origin P99 | 90 ms | 2,800 ms |
| Origin 5xx | 0.2% | 11% |
| Shield refresh concurrency | 120 | 3,600 |
| Redis lock failover | 0 | 刚发生 |
| Edge 本地 Singleflight | 正常 | 正常 |
| 全局 Origin Budget | 应有 12,000 | 未生效 |

恢复人员一次性重放全量 PURGE / 预热任务。Redis 锁在 Failover 后短暂出现多个有效持有者，同一热点对象被多个 Shield 工作进程重复刷新。各 Go 实例的 Singleflight 工作正常，但只在各自进程内合并，无法阻止跨进程重复回源。

**诊断：**

- 数据正确性问题已经通过版本屏障修复，但刷新协调出现重复执行。
- Redis lock 分裂导致重复刷新；本地 Singleflight 不能跨进程合并。
- 最大问题是没有强制执行全局 Origin Budget，导致 28,000 QPS 超过 12,000 QPS 安全容量。
- 此时单纯恢复 Redis 锁不够。必须先把 Origin 请求量限制回安全范围，再逐步恢复预热。

**容量计算：**

~~~text
Origin offered load = 28,000 QPS
Origin safe capacity = 12,000 QPS

overload ratio = 28,000 / 12,000 ≈ 2.33
~~~

源站只能安全处理约 43% 的当前请求负载。若没有限流与排队边界，继续重试只会使拥塞加剧。

正确止损：

1. 暂停非必要预热和重复刷新任务。
2. 在真正共享的全局 / 源站出口执行 12,000 QPS 上限（实际可再预留安全余量）。
3. Region / Shield 按配额分配预算，避免各节点独立设置同一“全局阈值”后相加超限。
4. 对单 key 继续本地 Singleflight，并用 Shield 合并降低重复工作。
5. 重试使用 deadline、次数上限、指数退避和随机抖动。
6. Redis 锁恢复后仍要保留版本栅栏与 Origin Budget，不能移除最后一道保护。

## 10. 事故根因树

~~~text
旧内容继续被服务
|
+-- PURGE 应用缺失
|   +-- Consumer 先 ACK，后应用
|   +-- 缺少基于权威状态的周期性对账
|
+-- Edge 离线节点绕过启动屏障
|   +-- Lease 已过期仍开放流量
|   +-- 先启动服务、后读取权威版本
|
+-- Parent 旧对象进入 Edge 新 epoch
    +-- Parent 未应用新 epoch
    +-- Edge 未验证上游 epoch / origin revision

Origin Storm
|
+-- Redis Failover 后刷新锁出现重叠持有者
+-- 单进程 Singleflight 不能跨 Shield Worker 合并
+-- 全局 Origin Budget 未真正生效
+-- 一次性全量重放 / 预热造成同步流量峰值
~~~

## 11. 事后改进项：按系统层次安排

| 优先级 | 改进项 | 验收方式 |
|---|---|---|
| P0 | Edge 启动前必须完成版本对账或进入隔离态 | 注入离线恢复，验证旧缓存不可服务 |
| P0 | Edge 写缓存时校验 epoch + origin_revision | 注入 Parent 旧响应，写入必须拒绝 |
| P0 | Consumer 应用状态持久化后再 ACK | 应用前后杀进程，重启后可重放或对账 |
| P0 | 全局 / 源站级 Origin Budget | Redis 失效时仍能将总回源控制在预算内 |
| P1 | Outbox + Inbox / Consumer 去重 | 重复、乱序消息不导致状态回退 |
| P1 | Parent / Shield 内部版本元数据协议 | 上下游代数不一致时拒绝回填 |
| P1 | Lease 到期处理与节点接入门禁 | 隔离网络下达到最大陈旧时间约束 |
| P1 | PURGE 状态区分 dispatched / applied / verified | 仪表盘不把 Broker ACK 显示为全网完成 |
| P1 | 分批预热和动态并发 | 恢复期间源站 P99、5xx 保持在门槛内 |

## 12. 面试表达模板

> 这次事故我会拆成两个问题：一是旧内容被继续服务，二是恢复过程中源站被重复刷新打满。
>
> 旧内容问题不是简单的 Redis 故障。控制面 Outbox 已发布事件，但某 Region 的 Consumer 在应用本地 epoch 前就提交 offset，导致事件没有真正生效；离线 Edge 又在 Lease 过期后提前开放流量；另外 Edge 从落后的 Parent 取到旧 revision，却没有验证上游 epoch 和 origin revision。
>
> Redis Failover 则主要影响刷新锁的互斥能力，造成多个工作进程重复回源。它可能增加流量，但不能成为放宽版本校验的理由。
>
> 止损时先阻断旧 epoch / 旧 revision 的读写，再隔离未对账节点，随后恢复事件消费和版本对账。回源侧同时实施真正的全局 Origin Budget，保留本地 Singleflight、Shield 合并和 Retry Budget。恢复时分批预热，并通过旧版本实际服务次数、节点 applied epoch、Origin QPS 和 P99 验证收敛。

## 13. 自测与评分标准

每题按 0–2 分评分：

- 0 分：结论错误，或只说术语。
- 1 分：知道主要机制，但没有时间线、证据或边界。
- 2 分：能给出根因证据、止损顺序、失败边界和验证指标。

1. Outbox 已发布消息，为什么仍可能发生 PURGE 应用丢失？
2. 为什么 Consumer ACK 顺序必须和本地应用持久化关联？
3. Redis Failover 导致锁重叠时，哪些机制保护正确性，哪些机制保护容量？
4. Edge 收到 epoch=78，但 Parent 返回 revision=410，正确行为是什么？
5. 离线 Edge Lease 已过期，控制面暂时不可达，服务应如何降级？
6. 为什么全局 Origin Budget 不能由每台 Edge 各自独立设定同一个数值来代替？
7. Broker lag=0、PURGE API success、Node applied=100% 分别能证明什么？
8. 如何定义全网或目标范围内的真正收敛？

**验收标准：** 15 分以上且第 1、3、4、6 题必须得 2 分。若未达到，不建议进入更复杂的全球 CDN 容灾设计题。

## 14. 推荐故障注入顺序

建议先单故障，再组合故障；每轮只改变一个条件，避免无法归因。

1. Consumer 收到事件后、应用前崩溃。
2. Consumer 应用成功后、ACK 前崩溃，观察重复投递。
3. Redis 主节点故障切换，制造锁重叠持有者。
4. Edge 离线超过 Lease，有旧磁盘缓存。
5. Parent 保留旧 epoch，向新 epoch Edge 返回旧 revision。
6. 组合 1 + 3，观察 PURGE 收敛与重复回源是否相互影响。
7. 组合 3 + 4 + 5，验证正确性屏障、节点接入门禁和源站预算能否同时生效。

每轮记录：事件时间线、epoch、origin_revision、节点 lease、consumer offset、缓存 HIT/MISS、写入拒绝原因、Origin QPS / P99 / 5xx。不要只记录最终是否成功。

## 15. 与现有课程的关系

- [第26课：CDN 真实故障场景深度分析与应急处置](lesson-26-cdn-fault-analysis-and-incident-response.md)：基础雪崩、回源风暴和节点故障。
- [第27课：CDN 可观测性与故障自动化](lesson-27-cdn-observability-and-automated-incident-response.md)：指标、告警、自动化和恢复闭环。
- [第二十九课：CDN 缓存失效一致性与 PURGE 竞态](lesson-29-cache-invalidation-consistency-and-purge-races.md)：epoch、revision、Outbox、Lease 与多级缓存屏障。
- [第二十五课：CDN 核心架构综合设计与缓存一致性面试实战](lesson-25-cdn-cache-system-comprehensive-interview.md)：Version Fence、Redis Lua 与故障降级。

## 16. 资料依据

- [Redis Distributed Locks](https://redis.io/docs/latest/develop/clients/patterns/distributed-locks/)：单主 + 异步副本故障切换可能出现多个锁持有者，以及 fencing token 的必要性。
- [AWS Transactional Outbox Pattern](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/transactional-outbox.html)：数据库状态与事件发布的双写风险、重复消息、幂等消费和消息顺序。
- [RFC 9111 — HTTP Caching](https://www.rfc-editor.org/rfc/rfc9111.html)：缓存复用条件、Age、验证与 HTTP 缓存失效的协议边界。

> 本课的 PURGE epoch、origin revision、内部缓存元数据和 Lease 是系统设计模型，不是 Redis、MQ 或 HTTP 协议自动提供的保证。必须在实现中定义权威状态、失败语义、确认条件和恢复协议。
