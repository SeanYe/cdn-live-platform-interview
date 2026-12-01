# 第十二课：CDN 多级缓存架构与回源链路优化

## 学习目标

- 解释 Edge、Parent、Origin Shield、Origin 多级缓存的职责与请求路径。
- 理解分层请求合并（request collapsing）如何逐级收敛回源流量。
- 区分进程内 singleflight、跨实例刷新协调和源站回源限流。
- 设计热点对象同时过期时的 SWR、锁竞争和故障降级策略。
- 理解多级缓存 TTL、Age、缓存键和失效传播带来的边界问题。
- 使用指标评估缓存层级是否真正降低了源站压力。

## 1. 典型多级缓存拓扑

```mermaid
flowchart TD
    U[用户请求] --> E[Edge 边缘缓存]
    E -->|MISS| P[Parent 区域父节点]
    P -->|MISS| S[Origin Shield 源站保护层]
    S -->|MISS| O[Origin 源站集群]
    O --> S
    S --> P
    P --> E
    E --> U
```

| 层级 | 主要职责 | 设计关注点 |
|---|---|---|
| Edge | 就近服务用户，降低访问延迟 | 本地缓存命中、连接复用、热点保护 |
| Parent | 汇聚多个 Edge 的请求 | 请求合并、区域容量、父节点故障切换 |
| Origin Shield | 汇聚多个 Parent 的回源流量 | 源站保护、跨实例刷新协调、限流 |
| Origin | 提供权威内容 | 容量保护、过载拒绝、源站健康 |

多级缓存不是简单地增加缓存服务器。每一层都应当减少上游请求数量，并明确自己的容量、故障域和降级边界。

## 2. 热点对象同时过期：流量如何逐层收敛

假设有 1000 个 Edge、20 个 Parent、2 个 Origin Shield。一个热点对象同时过期。

若每个 Edge 都直接回源，源站可能收到大量重复请求。多级缓存通过逐层请求合并收敛流量：

1. Edge 在本机按 cache key 合并并发请求。
2. 多个 Edge 的 MISS 汇聚到所属 Parent。
3. Parent 对同一个 key 做请求合并，并限制向 Shield 的并发。
4. Shield 再次合并请求、协调刷新权，并限制到 Origin 的并发。
5. 成功获取内容后，响应沿层级返回并填充缓存。

示意：若 1000 个 Edge 平均归属 20 个 Parent，每个 Parent 同一时刻对同一个 key 只发出一个上游请求，则 Parent 到 Shield 的请求数可从最多 1000 个收敛到最多约 20 个。这个估算成立的前提是请求确实汇聚到相同 Parent、cache key 规范一致，且请求合并窗口覆盖并发请求。

## 3. 五个关键设计问题

### 3.1 Edge 如何避免同时请求 Parent

- 本地 singleflight：同一进程同一 key 的并发 MISS 合并为一次上游请求。
- SWR：对象进入允许的 stale-while-revalidate 窗口时，先返回旧对象，后台刷新。
- TTL jitter：给 TTL 加随机抖动，避免大量对象在同一时刻过期。
- 有界并发：限制每个 Edge 的上游并发、连接数和等待队列长度。
- 请求键规范化：确保同一资源的 URL、Host、Vary 维度和鉴权策略得到一致处理，避免本应合并的请求被拆成多个 key。

注意：singleflight 只作用于单个进程，不会自动合并不同 Edge 实例的请求。

### 3.2 Parent 如何避免同时请求 Shield

Parent 继续采用本地 request collapsing / singleflight，并配置：

- 每个 key 的刷新并发上限。
- 到 Shield 的全局并发预算和连接池上限。
- 锁竞争者的有界等待、短暂退避和缓存二次检查（double check）。
- 可用且业务允许时返回 stale；不能无限阻塞，也不能让锁失败后所有请求直接回源。

请求合并应覆盖“查缓存—竞争刷新权—二次查缓存—回源—写缓存”的完整时序，避免拿到锁后不再检查缓存，导致不必要的重复回源。

### 3.3 两个 Origin Shield 如何避免重复回源

如果两个 Shield 各自只使用本地 singleflight，它们仍可能各自向 Origin 发出一次请求。常见选择：

**方案 A：共享资源级刷新协调**
- 两个 Shield 使用同一协调域中的资源级租约锁。
- 成功获得租约的 Shield 执行刷新，其他 Shield 等待、重读缓存或按策略返回 stale。
- 锁需要唯一 owner、有限租约、续租、compare-and-delete 释放。
- 若旧持有者可能在租约过期后恢复并继续写入，写入端还需要校验 fencing token / 资源版本。

**方案 B：资源固定路由（single-flight owner）**
- 通过稳定 hash 将同一 cache key 路由到一个主 Shield。
- 备用 Shield 负责故障接管。
- 故障切换时仍要防止主备同时刷新；可用租约或带 epoch 的 owner 选举约束写入权。

可以组合使用固定路由和共享协调。共享 Redis 锁并不自动等于强一致性：还要评估 Redis 故障转移、复制语义、网络分区和锁租约风险。若业务要求严格的单写者语义，应让最终存储写入端校验单调 fencing token，而不能只依赖客户端“认为自己持有锁”。

### 3.4 Origin Shield 故障如何降级

不能让所有 Parent 在 Shield 故障时无约束地直连 Origin，否则 Shield 故障会放大成源站雪崩。

建议按故障范围分级：

| 故障场景 | 推荐处理 |
|---|---|
| 单个 Shield 实例故障 | 健康检查摘除，切换到同组健康实例 |
| 一个 Shield 集群不可用 | Parent 按资源路由切换备用 Shield，并受控限流 |
| 所有 Shield 不可用 | 仅允许有预算的 Parent 直连 Origin；设置全局/区域并发上限 |
| Origin 响应变慢或错误率升高 | 熔断、退避、SIE；避免同步重试风暴 |
| 所有上游不可用 | 对允许的内容返回 stale；否则快速失败，避免无限排队 |

降级策略应有明确的 fail-open / fail-closed 规则、最大并发、超时和恢复探测。重试必须有上限、退避和随机抖动，避免多层同时重试造成乘法放大。

### 3.5 如何降低热点再次击穿的概率

- TTL jitter：分散过期时间。
- SWR：freshness 结束后，在明确的 SWR 窗口内允许返回旧内容并后台刷新。
- SIE：上游错误时，在明确的 stale-if-error 窗口内返回旧内容。
- 分层请求合并：每层对同 key 的并发 MISS 做合并。
- 刷新协调：跨实例控制刷新权，并对写入校验版本 / fencing token。
- 回源限流：限制源站最大压力。
- 预热：重要资源在过期前主动刷新；预热也要限速、分批和去重。

SWR 和 SIE 是允许返回旧内容的策略，不适合所有资源。权限、账户余额、实时状态等数据必须按业务一致性要求决定是否允许 stale。

## 4. 多级 TTL 与缓存语义

多级缓存不能只看每层配置的 TTL 数值，还要看对象当前的 freshness 状态与 Age。

- 下游缓存不应把上游已经消耗掉的 freshness 时间重新当成完整 TTL。
- 转发和存储时应正确处理 Age、Date、Cache-Control、Expires、ETag 等语义。
- 若下游的 TTL 比上游剩余 freshness 更长，可能导致旧对象在下游停留更久。
- 不同层的 stale 窗口应明确计算口径，避免多个层级把 stale 时间无限叠加。
- Cache key 必须包含影响响应内容的维度；不完整的 key 可能导致内容串用。鉴权内容、Cookie、Vary 等需要保守处理。

例子：Parent 对象已缓存 50 秒，源站 freshness 为 60 秒。Edge 从 Parent 获取对象时，不能简单地再给它 60 秒完整 freshness；应根据 HTTP 缓存语义和 Age 计算剩余 freshness。

## 5. 回源流量预算与容量保护

回源治理要设置明确的预算，而不是只依赖锁。

建议至少设置：

- Edge → Parent：每 Edge 的并发上限、连接池和等待队列上限。
- Parent → Shield：每 Parent 的并发预算、每 key 的刷新并发上限。
- Shield → Origin：每资源刷新协调、区域级和源站级并发预算。
- Origin：请求超时、最大并发、熔断阈值和过载拒绝策略。

锁负责协调同一资源的刷新权；限流负责控制不同资源、不同 key 的总流量。二者不能互相替代。

## 6. 可观测性指标

| 指标 | 含义 | 观察重点 |
|---|---|---|
| cache_hit_ratio{tier} | 各层缓存命中率 | 分层观察，不能只看全局平均 |
| upstream_request_qps{from,to} | 层与层之间的请求量 | 判断请求是否逐级收敛 |
| origin_request_qps | 源站请求 QPS | 源站保护效果 |
| origin_amplification_ratio | 上游请求 / 用户请求或 MISS 请求的放大比例 | 统一分子分母口径后按层统计 |
| request_collapse_ratio | 被合并的请求比例 | 评估 request collapsing 效果 |
| refresh_lock_contention | 刷新锁竞争情况 | 热点程度与协调服务压力 |
| stale_response_ratio | stale 响应比例 | 新鲜度与可用性的权衡 |
| shield_failover_count | Shield 故障切换次数 | 故障域与恢复情况 |
| origin_timeout_rate | 源站超时比例 | 是否触发降级和熔断 |

指标应按区域、节点、资源类型、状态码和缓存层级拆分。命中率上升不一定代表体验改善，还要结合 TTFB、错误率、stale 比例和源站压力判断。

## 7. 面试题与参考回答

### 问题：1000 个 Edge 同时 MISS，一个热点对象如何避免源站被打爆？

答题结构：

1. Edge 本地用 singleflight 合并同进程同 key 请求；允许 stale 的对象使用 SWR。
2. 多个 Edge 的请求汇聚到 Parent；Parent 再做请求合并和上游并发限制。
3. Parent 到 Origin Shield 继续收敛；Shield 使用资源级刷新协调，避免多个 Shield 重复回源。
4. 锁竞争者有界等待并二次检查缓存；允许 stale 时优先返回 stale，不能无限等待。
5. Shield 故障时切换备用节点；全部 Shield 不可用时，Parent 只能按预设预算有限直连源站。
6. Origin 侧配置限流、超时、熔断和过载保护；所有重试都有上限、退避和抖动。
7. 通过分层命中率、请求合并率、回源 QPS、回源放大率、锁竞争、stale 比例和超时率验证效果。

### 追问：两个 Shield 各自使用 singleflight，为什么仍然会重复回源？

因为 singleflight 的作用域是单进程。Shield A 和 Shield B 各自只能合并本地请求，彼此不知道对方正在刷新。需要共享协调、稳定 owner 路由或其他跨实例机制。

### 追问：为什么不能在 Shield 故障时让 Parent 全部直接回源？

这会把一个 Shield 故障转化为大量 Parent 同时访问 Origin 的流量洪峰。必须配置源站级总预算、区域级限流、熔断和 stale 降级。

## 8. 本课边界与后续工程待办

本课为架构学习材料，不代表已在生产环境部署或完成对应代码实现。

后续可选工程实践：
- 构造 Edge → Parent → Shield → Origin 的多层模拟拓扑。
- 注入热点 key 同时过期，验证逐层 request collapsing。
- 模拟一个 Shield 宕机，验证备用切换和源站并发上限。
- 对比无合并、仅本地 singleflight、分层合并、共享协调下的回源 QPS。
- 验证多级 TTL、Age、SWR / SIE 的实际响应语义。

## 9. 自测题

1. 为什么 1000 个 Edge 的本地 singleflight 仍可能让 Parent 收到约 1000 个请求？
2. Parent 层 request collapsing 和 Shield 层分布式刷新协调分别解决什么问题？
3. 两个 Shield 各自使用 Redis 锁，但锁服务发生故障转移时，仍有哪些风险？
4. Shield 全部故障时，如何限制 Parent 直连源站的流量？
5. 多级缓存中，为什么不能简单地给每一层都重新分配完整 TTL？
6. SWR、SIE、TTL jitter 分别解决什么问题？它们不能解决什么问题？
7. 如何定义并测量回源放大率、请求合并率和分层缓存命中率？
8. 哪些类型的数据不适合返回 stale 内容？为什么？
