# 第29课：CDN 缓存失效一致性与 PURGE 竞态

> 本课进一步拆解 PURGE 的分布式一致性问题。第25课已经介绍 Version Fence、Redis Lua 和旧请求迟到写入；本课补充它们背后的完整协议：缓存失效代数、源站内容版本、可靠事件传播、节点生效确认、多级缓存屏障，以及节点隔离时的一致性边界。
>
> 核心结论：**缓存代数正确，不代表源站内容一定新；事件已发送，不代表节点已生效；任务已完成，也不自动等于全网强一致。**

## 1. 先区分四种“版本”

缓存一致性讨论中，最容易犯的错误是把版本号、ETag、PURGE ID 和锁 token 当成同一种东西。

| 标识 | 表达什么 | 能否排序 | 主要用途 |
|---|---|---|---|
| purge_epoch | 某资源或命名空间经历了第几代失效 | 必须单调递增 | 阻止失效前启动的旧缓存填充重新写入 |
| origin_revision | 源站内容实际发布到了哪个版本 | 只有源站定义为单调序号时才能排序 | 阻止从延迟副本重新读到旧内容 |
| ETag | 某个表示的实体标签 | 通常是不透明标识，不能按字符串大小判断新旧 | 条件请求和表示匹配 |
| lock_token / fencing_token | 一次协调持有权或写入代次 | 取决于设计 | 防止过期持有者执行危险写入 |

**必须记住：**

- purge_epoch 不是内容版本。
- origin_revision 不是锁 token。
- ETag 不能被默认当成单调递增版本号。即使它看起来像 `"v10"`，HTTP 语义也没有赋予字符串排序意义。
- 随机 UUID 可以做事件唯一 ID 或锁持有者身份，但不是 fencing token。

### 1.1 一个典型误区

假设：

- Edge 已经收到 PURGE，purge_epoch 从 10 变成 11。
- Edge 随后重新请求 Origin。
- 请求被路由到一个延迟复制的源站副本。
- 副本仍然返回旧内容 revision=10。

如果缓存写入逻辑只验证“请求携带的 purge_epoch 是否等于 11”，旧内容仍可能被错误写入第 11 代缓存。

因此，写入至少需要两类判断：

1. **失效代数判断**：请求启动时的 epoch 必须仍等于当前 epoch。
2. **源站内容判断**：响应的 origin_revision 必须满足本次刷新要求的最低 revision，或由源站提供等价的 read-after-write / 强一致读取保证。

若源站没有可排序 revision，必须使用明确的内容发布协议、权威读取路径或可验证的目标 ETag/hash；不能对不透明 ETag 做大小比较。

## 2. HTTP 标准失效与 CDN 全网 PURGE 不是一回事

RFC 9111 §4.4 定义了 HTTP 缓存收到 unsafe method 后的失效规则：

- 当缓存收到对 unsafe method 的非错误响应时，必须使目标 URI 的存储响应失效。
- 对同源的 Location / Content-Location 等其他 URI，缓存可以按规范决定是否失效。
- 失效可以通过删除对象，或将对象标记为 invalid、后续必须验证来实现。
- 这个机制只约束实际经过该请求的缓存，不能证明其他地域、其他节点或离线节点也已收到失效信息。

因此：

| 操作 | 实际语义 |
|---|---|
| HTTP PUT / POST / DELETE 后的缓存失效 | 对请求路径中实际收到响应的缓存生效，遵循 RFC 9111 |
| CDN 管理 API 的 PURGE | 厂商或平台自定义的控制面操作，需要独立定义范围、传播和确认 |
| Edge 本地删除文件 | 只表示某个本地缓存存储已执行删除 |
| 全网 PURGE 完成 | 必须定义目标节点集合、离线节点策略、应用确认及可验证的完成门槛 |

**面试不要说：**“HTTP 协议保证 PURGE 会清除全网缓存。”

更准确的表述是：

> HTTP 缓存规范规定了特定状态变更请求经过缓存时的失效行为；CDN 全局失效是额外的分布式控制面能力，需要任务持久化、节点传播、幂等处理、版本屏障和结果对账。

规范依据：[RFC 9111 §4.4 — Invalidating Stored Responses](https://www.rfc-editor.org/rfc/rfc9111.html#section-4.4)。

## 3. 为什么单纯 DEL 会产生竞态？

设资源当前版本是 V10：

~~~text
时间线

请求 A：读取缓存 MISS
请求 A：向 Origin 发起慢速回源，读到 V10

控制面：发布 V11
控制面：执行 PURGE，删除 V10 缓存

请求 B：回源成功，写入 V11

请求 A：延迟返回 V10
请求 A：再次写入缓存，覆盖 V11
~~~

删除操作只影响删除发生时已经存在的缓存对象，不能取消已经发出的异步请求，也不能阻止迟到的请求重新填充缓存。

因此，PURGE 必须不仅改变缓存数据，还要改变后续写入的准入条件。

## 4. 正确模型：Epoch Barrier + Origin Revision

建议把资源元数据抽象为：

~~~text
ResourceState {
  resource_id
  purge_epoch
  min_origin_revision
  updated_at
}

CacheEntry {
  resource_id
  purge_epoch
  origin_revision
  etag
  body
  freshness_metadata
}
~~~

字段含义：

- `purge_epoch`：当前可接受的缓存代数。
- `min_origin_revision`：当前允许写入的最低源站内容版本。
- `CacheEntry.purge_epoch`：该对象属于哪个失效世代。
- `CacheEntry.origin_revision`：对象实体实际来自哪个源站内容版本。
- `etag`：HTTP 表示验证器，不承担排序职责。

### 4.1 回源任务的正确流程

回源任务开始时记录：

~~~text
fetch_start:
  observed_epoch = 10
  required_origin_revision = 10
~~~

之后发生 PURGE：

~~~text
purge:
  purge_epoch = 11
  min_origin_revision = 11
~~~

原回源任务返回：

~~~text
fetch_result:
  observed_epoch = 10
  origin_revision = 10
~~~

写入条件：

~~~text
observed_epoch == current_purge_epoch
AND
origin_revision >= min_origin_revision
~~~

任一条件不满足，拒绝缓存写入。

### 4.2 旧请求迟到时序

~~~mermaid
sequenceDiagram
  participant A as Edge Request A
  participant CP as Control Plane
  participant O as Origin
  participant C as Cache Store

  A->>C: 读取当前 epoch=10
  A->>O: 发起回源，携带 observed_epoch=10
  CP->>CP: 发布内容 revision=11
  CP->>CP: 推进 purge_epoch=11
  A->>O: 旧请求返回 revision=10
  A->>C: 尝试写 epoch=10 / revision=10
  C-->>A: 拒绝，epoch 已变为 11
~~~

### 4.3 写入校验必须原子化

下面是逻辑伪代码，不代表可直接复制到任意存储中的生产脚本：

~~~text
atomic_write(resource, incoming):
    state = read_current_resource_state(resource)

    if state is missing:
        return REJECT_VERSION_UNKNOWN

    if incoming.observed_epoch != state.purge_epoch:
        return REJECT_STALE_EPOCH

    if incoming.origin_revision < state.min_origin_revision:
        return REJECT_STALE_ORIGIN

    current = read_cache_entry(resource)

    if current exists:
        if current.purge_epoch > incoming.observed_epoch:
            return REJECT_OLDER_EPOCH

        if current.origin_revision > incoming.origin_revision:
            return REJECT_OLDER_ORIGIN

    write_cache_entry(incoming)
    return ACCEPTED
~~~

需要注意：

1. 比较和写入必须位于同一个原子边界内，否则仍然存在 TOCTOU 竞态。
2. 如果使用 Redis Lua，参与脚本的 Key 在 Redis Cluster 中需要位于同一 Hash Slot。
3. 版本元数据不存在、无法读取或格式非法时，不应默认视为 0 并放行旧写入。
4. 对同一个 epoch 的并发回源，仍要定义同版本内容冲突策略。
5. 若 origin_revision 不可排序，应改为权威版本匹配或源站强一致读取，不能用 ETag 字符串排序替代。

## 5. PURGE 命令与事件必须可靠地产生

一个常见实现错误：

~~~text
1. 数据库更新资源 epoch
2. 发送 MQ 消息
~~~

两个操作不在同一个事务中，可能产生双写不一致：

- 数据库提交成功，进程在发消息前崩溃：节点永远不知道有新 epoch。
- 消息发送成功，但数据库事务回滚：节点执行了不存在的失效版本。
- 消息发送超时，但实际上已经被 Broker 接收：重试导致重复事件。

### 5.1 Transactional Outbox

将资源状态更新和 outbox 事件写入同一个数据库事务：

~~~sql
BEGIN;

UPDATE resource_state
SET purge_epoch = 11,
    min_origin_revision = 11,
    updated_at = NOW()
WHERE resource_id = 'asset-123'
  AND purge_epoch = 10;

INSERT INTO outbox (
    event_id,
    event_type,
    resource_id,
    purge_epoch,
    min_origin_revision,
    created_at
) VALUES (
    'event-uuid',
    'CACHE_INVALIDATE',
    'asset-123',
    11,
    11,
    NOW()
);

COMMIT;
~~~

生产实现必须检查前面的 UPDATE 是否恰好影响一行。若影响 0 行，说明版本已被其他事务推进或状态不符合预期，应回滚本事务并重新读取状态，不能继续插入一个没有成功提交的 epoch 事件。若使用数据库行锁，也要在同一事务内读取并计算下一版本。

事务提交后，由独立 dispatcher 扫描未发布 outbox 记录，发送到消息系统，确认后标记已发布。

这样可以避免“资源状态提交了，但事件没有持久记录”的双写窗口。Outbox dispatcher 仍可能重复发送，因此消费者必须幂等；事件顺序也需要明确设计。参考：[AWS Transactional Outbox Pattern](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/transactional-outbox.html)。

### 5.2 Outbox 不能替代消费端幂等

事件建议携带：

~~~json
{
  "event_id": "uuid",
  "event_type": "CACHE_INVALIDATE",
  "resource_id": "asset-123",
  "purge_epoch": 11,
  "min_origin_revision": 11,
  "selector_version": 3,
  "created_at": "2026-12-22T04:00:00Z"
}
~~~

消费端的核心规则：

~~~text
if event.purge_epoch < local.purge_epoch:
    IGNORE_OLD_EVENT

if event.purge_epoch == local.purge_epoch:
    ACK_DUPLICATE

if event.purge_epoch > local.purge_epoch:
    APPLY_NEW_EPOCH
~~~

但这里有一个非常重要的前提：

**只允许在高版本事件代表完整的当前期望状态，或低版本事件的效果已被高版本覆盖时，才可以简单地跳过低版本事件。**

如果事件是互相独立的增量操作，例如分别失效不同 Tag 或不同 URI，单纯记录最大 epoch 后丢弃中间事件可能漏掉失效范围。此时应使用可重放日志、事件序列补齐，或由事件触发节点重新获取完整的期望状态快照。

## 6. Edge 如何应用失效，而不是只删除文件？

假设 Edge 本地同时保存：

- 当前资源 epoch = 10。
- Cache Entry epoch = 10。
- 有一个正在执行的回源任务，也观察到了 epoch = 10。

收到 PURGE epoch=11 后，建议按以下顺序：

1. 校验事件签名/来源、资源身份和目标范围。
2. 将本地已应用 epoch 原子推进到 11，并持久化。
3. Read Path 不再允许读取 epoch 小于 11 的缓存对象。
4. 清理旧缓存对象，或将其标记为待淘汰。
5. 拒绝所有携带旧 epoch 的迟到回源写入。
6. 上报 applied epoch=11 及结果。
7. 后台清理磁盘和索引中的旧对象。

关键在于：**先建立不可复用屏障，再异步做物理删除。**

这样，即使节点在推进 epoch 后、删除文件前崩溃，重启后仍能根据持久化 epoch 判断旧对象不可服务。

反过来，如果先删文件、后写 epoch，节点可能在两步之间崩溃；重启后旧文件仍可能被索引重新识别，导致屏障失效。

### 6.1 Tombstone / Epoch 元数据不能随意过期

如果缓存对象已删除，但 epoch 元数据因为 TTL 到期也被清理，某个运行很久的旧回源任务可能再次写入旧对象。

因此不能简单给 epoch key 设置一个短 TTL。

安全回收至少需要证明：

- 所有可能携带旧 epoch 的回源任务已结束或其写入租约已失效；
- 目标节点已应用足够新的 epoch，或旧节点不会再对外提供服务；
- 旧事件不会在恢复后重新触发过期状态；
- 离线节点重新接入前会先做版本对账。

做不到这些，就应保留权威版本状态，或使用有严格边界的 generation namespace 与回收协议。

## 7. 多级缓存需要逐层建立屏障

假设拓扑：

~~~text
Client
  |
Edge
  |
Parent
  |
Origin Shield
  |
Origin
~~~

不能认为 Edge 删除成功就代表整条链路已经一致。Parent 或 Shield 可能仍保存旧版本。

建议每层都维护：

- 当前 purge_epoch 或可校验的上游 generation。
- 缓存对象所属 epoch。
- 源站内容 revision / validator。
- 节点已应用版本与事件 offset。

### 7.1 事件传播的安全顺序

控制面发出 epoch=11：

1. 先将权威资源期望状态推进到 11。
2. 通知 Shield / Parent / Edge。
3. 各层先推进本地 epoch 屏障，再清理旧对象。
4. 各层在回源时检查上游响应所属 epoch 和 origin revision。
5. Edge 不接受来自尚未追平的 Parent 的旧 epoch 内容。
6. 未确认节点继续保留为 pending，不得在统计上伪装成成功。

严格的传播先后顺序可按拓扑自顶向下或自下向上设计，但不应依赖消息“刚好按顺序到达”。真正的安全性应由版本检查和读写屏障保证。

### 7.2 Parent 仍返回旧内容怎么办？

如果 Edge 当前 epoch=11，却从 Parent 收到 epoch=10 的内容：

- 不应把它写入本地第 11 代缓存。
- 可让 Parent 重新校验或绕过 Parent 访问更权威的源站路径。
- 设置有限重试和超时，避免反复向落后 Parent 请求。
- 记录 stale upstream response 和 origin revision lag 指标。

不要把“Edge 已收到 PURGE”推导成“所有上游缓存已经更新”。

## 8. 离线节点与 Lease：怎样定义有界陈旧？

事件推送可以很快，但不能保证所有节点始终在线。

一个 Edge 可能在 PURGE 之前断网，并继续持有旧缓存。控制面无法立即让这个节点执行失效。

可以采用事件推送 + 周期对账 + 有效期租约的组合。

### 8.1 Lease 的基本思想

控制面向 Edge 发放版本租约：

~~~text
Edge:
  accepted_epoch = 10
  lease_valid_until = T
~~~

在租约有效期内，Edge 可以按该一致性等级使用已知版本。收到 epoch=11 事件后立即推进本地状态。

如果节点与控制面隔离，且租约到期：

- 强一致性资源：不得继续仅凭旧本地状态服务，应失败关闭或走权威校验路径。
- 可容忍短暂陈旧的公开静态资源：可按事先声明的最大 stale 窗口降级。
- 节点恢复连接后：先拉取完整期望版本并对账，再恢复正常服务。

### 8.2 Lease 的边界

Lease 不是“事件传播成功”的证明。它提供的是一个有期限的服务授权边界。

要想得到有意义的陈旧时间上限，必须同时满足：

- 租约发放基于可信的权威版本读取。
- 节点到期后确实停止使用未经确认的旧版本。
- 时钟偏差有安全余量，或者采用可靠的时间与租约机制。
- 租约不能在控制面失联时被本地无限续期。

**重要：** 异步事件传播下，不可能承诺 PURGE 提交瞬间所有隔离节点都不再返回旧内容。应明确系统提供的是最终收敛、最大陈旧窗口，还是强一致读取。

## 9. PURGE 的任务状态应该分层定义

建议不要只使用 `SUCCESS / FAILED` 两个状态。

| 状态 | 代表什么 | 还不能证明什么 |
|---|---|---|
| ACCEPTED | 请求校验通过并持久化 | 事件尚未必发出 |
| DISPATCHED | 事件已发送到分发通道 | 节点尚未必收到 |
| RECEIVED | 节点已接收事件 | 尚未必推进本地屏障 |
| APPLIED | 节点持久化了新 epoch，旧缓存已不可被正常读路径复用 | 物理文件可能仍待清理 |
| VERIFIED | 探测请求确认命中目标 revision / 不再命中旧 epoch | 未探测的节点仍需单独统计 |
| CONVERGED | 目标集合达到定义好的收敛门槛 | 离线或被排除节点是否纳入，必须看口径 |

对于异步 API，可以返回任务 ID 和 ACCEPTED 状态，再通过查询接口返回节点级进展。

不要在只完成 ACCEPTED 或 DISPATCHED 时，对外声称“全网缓存已清除”。

### 9.1 目标集合必须有快照或明确动态规则

一个 PURGE 任务要明确：

- 任务创建时的目标节点快照，还是执行期间动态加入的新节点？
- 离线节点是否纳入收敛分母？
- 被隔离、摘除或替换的节点如何处理？
- 新加入节点在何处读取最新资源 epoch？
- 任务超时后，未确认节点如何持续补偿？

建议同时记录提交时目标集合，以及执行中新增/替换的节点如何通过启动对账加入当前期望状态。

## 10. 缓存身份与 PURGE 范围必须使用一致的规范化规则

一种常见隐患是：缓存使用一套 Key 规则，PURGE 使用另一套 URI 规则。

例子：

~~~text
缓存键：
https://cdn.example.com:443/a%2Fb.js?lang=zh&v=11

PURGE 请求：
https://cdn.example.com/a/b.js?v=11&lang=zh
~~~

这两个 URI 是否相同，不能凭肉眼判断。涉及：

- Host 大小写与默认端口。
- Path percent-encoding 与路径归一化。
- Query 参数顺序、重复参数、空值和大小写规则。
- 哪些 Query 参数参与 Cache Key。
- Scheme 是否参与 Cache Key。
- Vary 产生的表示变体。
- 域名别名、重定向与多租户命名空间。

设计原则：

1. Cache Key 和 Purge Selector 应共用一套规范化/匹配定义。
2. 对 URL、目录、Tag、域名级刷新分别定义目标范围。
3. 对宽范围 PURGE 设置权限、配额、二次确认或审批。
4. 明确一次刷新是否覆盖所有 Vary 变体。
5. 记录最终解析出的目标资源集合或可复现的 selector 版本。
6. 不要为了方便把不同租户、Host 或身份空间合并到同一个失效命名空间。

## 11. 故障矩阵：系统要如何退化？

| 故障 | 风险 | 建议处理 |
|---|---|---|
| 数据库提交成功，MQ 发布失败 | 节点收不到失效事件 | Outbox 重试，保持任务未收敛 |
| MQ 重复投递 | 节点重复执行 PURGE | event_id 去重 + epoch 幂等 |
| 消息乱序 | 旧事件覆盖新状态 | 单调 epoch；增量事件需按 offset 补齐 |
| Edge 应用后、物理删除前崩溃 | 旧文件残留 | epoch 先持久化，启动时读路径屏障生效 |
| 旧回源晚返回 | 重新写入旧内容 | observed_epoch 写入校验 |
| 新请求从旧副本回源 | 新 epoch 仍填入旧实体 | min_origin_revision / 权威读取 |
| Redis 主从切换丢失最近版本 | 旧写入被错误放行 | 权威版本源恢复；版本未知 fail closed |
| Parent / Shield 尚未更新 | Edge 再次得到旧内容 | 上游 epoch 校验，必要时绕过或验证 |
| Edge 长期离线 | 持续服务旧内容 | Lease 到期策略、隔离、恢复先对账 |
| Epoch 元数据被提前清理 | 迟到写入绕过屏障 | 安全 GC 条件，不使用随意短 TTL |

## 12. 可观测性：必须能证明“旧数据没有再被服务”

建议指标：

| 指标 | 含义 |
|---|---|
| purge_accept_to_dispatch_seconds | 持久化到事件发送耗时 |
| purge_dispatch_to_apply_seconds | 事件发送到节点应用耗时 |
| purge_convergence_seconds | 到达约定收敛门槛的时间 |
| purge_pending_nodes | 尚未达到 applied / verified 的节点数 |
| purge_epoch_lag | 节点 epoch 与权威 epoch 的差距 |
| stale_epoch_write_rejected_total | 因旧 epoch 被拒绝的写入数 |
| stale_origin_revision_rejected_total | 因源站 revision 落后被拒绝的写入数 |
| stale_entry_served_total | 旧代缓存实际被服务的次数 |
| upstream_old_epoch_response_total | Parent / Shield 返回旧代对象的次数 |
| lease_expired_request_total | 租约过期后请求降级或失败次数 |

指标应按 region、ISP、PoP、tenant、resource class、cache tier 拆分。全网平均收敛率可能掩盖单一区域长期落后的问题。

### 12.1 一个关键验收指标

对要求严格的 PURGE，可以定义：

~~~text
old_epoch_serve_total = 0
~~~

但这个指标必须与统计范围一起声明：

- 是否覆盖全部在线 Edge？
- 是否覆盖 Parent / Shield？
- 离线节点如何计入？
- 观测窗口多长？
- 是否使用主动探测和真实请求日志交叉验证？

不能仅凭控制面收到所有节点的 ACK，就断言永远不会有旧数据被服务；还要验证读路径确实检查 epoch，迟到回源写入也被拒绝。

## 13. 面试综合题：1000 个 Edge 执行 PURGE，如何保证不回填旧内容？

推荐回答结构：

1. **身份建模**：明确 Purge Selector、资源 ID、Cache Key 和 Vary 变体的映射关系。
2. **权威状态**：为资源维护单调 purge_epoch，并维护最低可接受 origin_revision。
3. **提交可靠性**：控制面在同一数据库事务中推进 epoch 并写入 outbox。
4. **事件分发**：异步分片推送，允许重复，节点按 epoch 幂等应用；有序性或事件缺口通过 offset/快照对账补齐。
5. **Edge 应用**：先持久化本地 epoch 屏障，再清理旧缓存；读路径拒绝较低 epoch。
6. **回源写入**：回源任务携带启动时观察到的 epoch，响应携带 origin_revision；原子校验后才允许写入。
7. **多级缓存**：Edge、Parent、Shield 分层应用版本屏障，不能假定上游已自动收敛。
8. **离线节点**：使用租约限制旧版本可服务时间；租约到期后按资源一致性等级 fail closed 或有限 stale。
9. **确认语义**：区分 accepted、dispatched、received、applied、verified 和 converged。
10. **验证手段**：监控版本滞后、旧 epoch 写入拒绝、旧 revision 拒绝、旧对象实际服务次数及端到端收敛耗时。

最后补充两个不可回避的限制：

- 如果 Edge 不知道 PURGE 已发生，也没有有效租约或权威版本校验，它无法凭本地旧缓存判断数据已失效。
- 如果 Origin 的某个副本尚未包含新内容，而系统又没有最低 revision 或权威读取约束，缓存代数正确也可能再次缓存旧实体。

## 14. 自测题

1. purge_epoch 与 origin_revision 有什么区别？为什么两者都需要？
2. ETag 是否可以当作单调版本号？为什么？
3. 为什么数据库更新成功后再单独发布 MQ 消息存在双写风险？
4. Outbox 为什么仍然要求消费者幂等？
5. 如果事件版本 13 先于版本 12 到达，是否可以直接丢弃 12？在什么前提下成立？
6. 为什么 Edge 应先持久化 epoch 屏障，再物理删除缓存文件？
7. PURGE 之后新回源仍读到旧副本，如何避免旧实体进入新 epoch？
8. 为什么 epoch tombstone 不能随意设置短 TTL？
9. 离线 Edge 如何定义最大陈旧时间？Lease 到期后应如何处理？
10. accepted、applied、verified 和 converged 有什么区别？
11. 如何保证 Parent 返回的旧 epoch 内容不会被 Edge 再次缓存？
12. Cache Key 与 Purge Selector 的规范化逻辑不一致，会产生什么问题？

## 15. 推荐故障注入实验

无需真实大规模集群，可用 3 个 Edge Worker、1 个 Parent、1 个 Origin 和一个模拟控制面验证：

| 实验 | 故障注入 | 验收结果 |
|---|---|---|
| 旧请求迟到 | 暂停一个 V10 回源，发布 V11 后再放行 | V10 写入被 epoch fence 拒绝 |
| 源站副本延迟 | PURGE 后让 Origin Replica 继续返回 revision 10 | revision 10 被最低版本门禁拒绝 |
| Outbox 重复 | 同一事件重复投递 5 次 | 节点状态不回退，不重复产生副作用 |
| 事件乱序 | 先投递 epoch 13，再投递 epoch 12 | 节点保持 13；若是独立增量事件则触发缺口补齐 |
| Edge 崩溃恢复 | 推进本地 epoch 后、物理删除前杀进程 | 重启后旧缓存仍不可服务 |
| Redis 不可用 | 让版本服务超时 | 版本未知时不默认放行旧写入 |
| Edge 离线 | 断开一个节点，执行 PURGE，再恢复节点 | 恢复时先对账，不直接服务旧 epoch |
| Parent 滞后 | Parent 保留旧对象，Edge 已应用新 epoch | Edge 拒绝旧 epoch 上游响应 |
| Epoch 元数据回收 | 模拟旧任务长时间未退出 | 在旧写入者仍可能存活时不回收屏障 |

实验记录至少包含：事件时间线、各层 epoch、origin_revision、缓存命中状态、写入拒绝原因、节点应用状态和源站请求量。

## 16. 与现有课程的关系

- [第三课：HTTP 缓存机制与 CDN 缓存一致性](lesson-03-http-cache-and-consistency.md)：HTTP 新鲜度、验证和基础失效。
- [第十一课：多实例 CDN 热点 Key 防击穿与缓存协同](lesson-11-cache-hot-key-multi-instance-coordination.md)：锁租约、singleflight 和 fencing token。
- [第十二课：CDN 多级缓存架构与回源链路优化](lesson-12-multi-tier-cache-and-origin-shield.md)：多级请求合并、Age 和回源预算。
- [第二十五课：CDN 核心架构综合设计与缓存一致性面试实战](lesson-25-cdn-cache-system-comprehensive-interview.md)：基础 Version Fence 与 Redis 降级方案。
- [进阶补充：HTTP 缓存判定、Age 计算与重新验证](advanced-http-cache-semantics.md)：协议层的缓存存储、复用和 Age 语义。
- [实战训练：HTTP 缓存响应头判定](http-cache-header-lab.md)：基于响应头进行 Freshness 与 304 判定。

## 17. 规范与设计参考

- [RFC 9111 — HTTP Caching §4.4](https://www.rfc-editor.org/rfc/rfc9111.html#section-4.4)：HTTP unsafe method 响应触发的缓存失效范围和语义。
- [RFC 9110 — HTTP Semantics](https://www.rfc-editor.org/rfc/rfc9110.html)：HTTP 方法安全性、URI 和条件请求语义。
- [AWS Transactional Outbox Pattern](https://docs.aws.amazon.com/prescriptive-guidance/latest/cloud-design-patterns/transactional-outbox.html)：数据库状态与事件消息的可靠双写处理。

> 本课的 epoch、事件分发、节点确认和源站 revision 模型属于 CDN 系统设计方案，不是 RFC 9111 强制规定的内部实现。具体系统应根据一致性目标和缓存拓扑选择实现。
