# 第一百一十六课：GSLB BGP RPKI 验证数据链路：Validator、RTR Cache 与 ROV 运行治理

> **课程定位：**面向多 PoP、多边界路由器、多上游的 CDN 网络，建立从 RPKI Repository 到 Validator、RTR Cache、BGP Speaker 和路由策略的可运行验证链路。本课关注数据同步、RTR 会话状态、VRP 快照新鲜度、缓存高可用、ROV 重新评估和故障策略。
>
> **与既有课程的边界：**第 107 课已经解释 ROA/ROV 三态、前缀授权、MaxLength、路由安全和事件处置；本课不重讲起源验证原理，而是深入验证数据如何到达路由器、何时还能被信任、缓存失效时怎样处理，以及 VRP 变化后如何让 BGP 路由重新评估。第 108 课的设备 Adapter/Reconcile、第 110 课的路由规模治理仍是相关工程基础。
>
> **关键边界：**RPKI Validator 的签名对象验证成功、RTR 会话同步完成、路由器得到 VRP、某条路由被标记为 Valid/Invalid/NotFound、策略实际改变选路，是不同阶段。任一阶段成功都不能替代下一阶段的证据。

## 1. 学习目标与工程边界

完成本课后，应能够：

- 设计 RPKI Repository、Validator、RTR Cache、RTR Client 和 BGP Speaker 的职责边界。
- 区分 ROA/VRP、Validator 数据快照、RTR Session/Serial 与 BGP 路由的验证状态。
- 解释 RTR v1 的 Reset Query、Serial Query、Serial Notify、Cache Reset、End of Data 和会话重建语义。
- 正确使用 Refresh、Retry、Expire 三种计时参数，识别刷新逾期与数据过期的区别。
- 设计多 Validator / 多 RTR Cache 的冗余、独立故障域、数据差异检测和切换策略。
- 在缓存不可用、数据过期、首次同步未完成、验证器数据分歧时，避免把 Unknown 伪装为 NotFound。
- 设计 VRP 更新后的路由重新评估，避免因 ROV 更新向大量邻居发起不必要的 Route Refresh。
- 建立 RPKI 数据面 SLI/SLO、故障注入和恢复验收。
- 实现一个有限的 Go 缓存快照状态模型，并明确它不是 RTR 协议解析器或路由器实现。

本课不实现 RPKI Repository 协议客户端、证书链验证、RTR wire protocol、BGP 协议栈，也不声称已经完成真实路由设备或运营商集成测试。

## 2. 端到端数据链路：谁生产事实，谁消费结果

### 2.1 参考链路

~~~text
RIR / Trust Anchor / RPKI Repository
               |
       RRDP / rsync fetch
               |
               v
      Local RPKI Repository
               |
      Object / Manifest / CRL
        signature validation
               |
               v
       RPKI Validator
        |  validated objects
        |  VRP snapshot
        v
       RTR Cache Service
        |  TCP / SSH / supported transport
        |  Reset / Serial / EOD
        v
       RTR Client in BGP Speaker
        |  VRP database
        |  route revalidation
        v
       BGP ROV State
    Valid / Invalid / NotFound
               |
       Explicit Route Policy
               |
               v
       Loc-RIB / Adj-RIB-Out
               |
       BMP / External Observer
               |
               v
      Traffic / Reachability
~~~

### 2.2 组件职责

| 组件 | 职责 | 不应承担的职责 |
|---|---|---|
| Trust Anchor / TAL | 定义验证信任锚入口 | 不直接决定某条 BGP 路由的策略动作 |
| Repository Fetcher | 获取 RPKI 发布数据 | 不将下载成功等同于对象验证成功 |
| Validator | 验证对象并生成可消费的授权数据 | 不控制路由器 Best Path |
| RTR Cache | 向 RTR Client 提供完整数据或增量变化 | 不替代 Validator，也不是 BGP 控制器 |
| RTR Client | 管理会话、同步 VRP、处理计时器 | 不应把不同 Session 的 Serial 当作同一序列 |
| BGP Speaker | 对路由计算起源验证状态并执行配置策略 | 不应把验证器不可用当成 ROV Invalid |
| ROV Policy | 根据本地风险策略处理状态 | 不应由协议默认行为隐式代替运营商决策 |
| Monitoring | 观察数据新鲜度、会话和路由状态 | 不应只用某条路由的 ROV 属性推断数据链路健康 |

Validator 是将经过 RPKI 验证的数据转换为路由系统可消费结果的组件。Routinator 文档描述了从 RPKI 数据收集和验证到输出 VRP、提供 RTR/HTTP 服务的流程；这说明 Validator 与 RTR 服务是数据生产和分发职责，不应混同。参考：[Routinator Manual](https://routinator.docs.nlnetlabs.nl/en/stable/manual-page.html)。

### 2.3 VRP 不是 ROA 原始对象

ROA 是 RPKI 中的签名授权对象；Validator 验证相关对象后生成 Validated ROA Payload（VRP）。路由器通过 RTR 获取的是可用于起源验证的授权数据，而不是每次对 BGP UPDATE 实时下载并解析一份 ROA 文件。

用于比较 VRP 集合的规范化元素可表达为：

~~~text
VRP = {
  Prefix,
  MaxLength,
  OriginAS
}
~~~

比较两个 Validator 的内容一致性时，应基于规范化后的 VRP 集合摘要，并同时检查信任锚集合、验证时间和本地例外配置。不能直接比较两套独立 RTR Cache 的 Session ID 或 Serial：这些字段属于各自 Cache Session 的序列空间，并不构成跨 Cache 的全局版本号。

## 3. Validator 数据生产：从 Repository 到可发布 VRP

### 3.1 数据获取成功不等于验证成功

RPKI 数据更新链路至少存在以下阶段：

1. 读取配置的 Trust Anchor Locator（TAL）。
2. 从信任锚入口发现并获取相关发布点数据。
3. 通过 RRDP 或 rsync 等机制同步 Repository 内容。
4. 对对象执行签名、证书链、资源范围、Manifest/CRL 和有效期相关验证。
5. 汇总有效 ROA 等对象，生成规范化 VRP 集合。
6. 保存本次验证运行的状态、时间、问题明细和输出摘要。
7. 将有效数据发布给 RTR Client 或其他受控消费者。

任何一环失败都可能导致结果不完整、更新延迟或验证状态异常。HTTP/RRDP 请求成功、Repository 文件存在、某个 ROA 可解析，都不能单独证明整次验证产物完整可信。

### 3.2 Validator 运行结果应是原子快照

建议为每次成功验证生成不可变的 Snapshot Manifest：

| 字段 | 含义 |
|---|---|
| snapshot_id | 本次验证产物唯一标识 |
| trust_anchor_set_digest | TAL/信任锚配置摘要 |
| repository_generation | Repository 同步代次或等效标识 |
| validated_at | 完成验证的时间 |
| validation_result | Complete / Degraded / Failed |
| vrp_count_v4 / vrp_count_v6 | 按地址族统计的 VRP 数量 |
| vrp_set_digest | 规范化 VRP 集合摘要 |
| rejected_object_count | 验证拒绝对象数量 |
| stale_or_expired_object_count | 过期或不可用对象统计 |
| exception_policy_version | 本地例外配置版本 |
| validator_version | Validator 软件版本 |

只有一份完整验证快照通过本地发布门槛后，才应原子切换 RTR 服务的活动数据集。不要让 RTR Client 读取到一半旧、一半新的 VRP 数据。

这里的 Complete 是平台自己的数据质量状态，不是 RTR 协议中的 ROV 状态，也不意味着全球 RPKI Repository 已达到某种瞬时一致状态。

### 3.3 本地例外必须可审计

Validator 可能支持本地例外或额外配置。例外会改变最终 VRP 视图，因此必须作为数据来源的一部分纳入快照：

- 例外对象、适用范围和原因。
- 责任人、审批记录和有效期。
- 例外前后的 VRP 差异。
- 到期提醒、自动撤销和回归验证。
- 多 Validator 之间例外配置是否一致。

不能只比较 VRP Set Digest，却忽略本地例外可能导致的语义差异。

## 4. RPKI 数据快照与版本语义

### 4.1 四种版本不能混为一谈

| 标识 | 范围 | 用途 |
|---|---|---|
| Validator Snapshot ID | 一次完整验证产物 | 追踪 Repository 验证结果 |
| VRP Set Digest | 规范化 VRP 内容 | 对比不同 Validator 的数据内容 |
| RTR Session ID | 单个 Cache Session | 判断 Serial 是否属于同一会话 |
| RTR Serial Number | 单个 Session 内的数据变化序号 | 请求增量更新 |

Validator Snapshot ID 和 VRP Digest 是本地平台治理字段，不是 RTR 协议强制字段。RTR Session ID 和 Serial Number 则由 RTR 协议定义，不能用业务系统生成的全局递增 Revision 替换。

### 4.2 VRP Digest 生成规则

建议将每条 VRP 转成规范化的三元组：

~~~text
canonical_tuple = Prefix | MaxLength | OriginAS
~~~

处理顺序：

1. 将 IPv4/IPv6 地址和前缀长度标准化。
2. 将 Origin AS 转成统一整数表达。
3. 对完全相同的三元组去重。
4. 按地址族、Prefix、MaxLength、OriginAS 确定性排序。
5. 使用固定编码生成字节流，再计算 SHA-256。
6. 同时记录 VRP 数量、AFI 分布和异常统计。

Digest 用来识别内容差异，不替代对象签名验证，也不能仅凭 Digest 相同证明两台 Validator 的软件、信任锚和异常处理方式一致。

### 4.3 不要用 VRP 数量替代内容一致性

数量可能相同但具体授权内容不同。例如一个 Origin AS 的 VRP 被删除，同时另一条不同前缀的 VRP 被新增，集合数量仍然不变。

所以健康检查至少同时比较：

- 规范化 VRP Digest。
- IPv4/IPv6 VRP 数量。
- 验证成功时间与数据新鲜度。
- TAL/信任锚集合摘要。
- Validator 版本和例外配置版本。
- 数据验证是否完整、有无待处理的重大对象错误。

## 5. RTR v1：连接建立与会话同步

### 5.1 RTR 是 Cache 与 Router 之间的数据同步协议

RFC 8210 定义 RPKI-to-Router Protocol Version 1。路由器通过 RTR 接收缓存侧的起源授权数据。典型消息包括：

- Reset Query：请求完整数据集。
- Serial Query：请求某个 Session/Serial 之后的增量。
- Serial Notify：Cache 通知数据可能有变化。
- Cache Response：确认请求并标识会话。
- IPv4/IPv6 Prefix PDU：公布或撤回 VRP 记录。
- Cache Reset：表示无法按请求提供增量，需要重新同步。
- End of Data（EOD）：标识本次完整或增量传输结束，并携带计时参数。

协议顺序不是“连上 TCP 就认为数据已同步”。客户端必须完成协议协商、请求、数据接收和 EOD 才能确认该轮数据同步成功。

参考：[RFC 8210 — RPKI-to-Router Protocol, Version 1](https://www.rfc-editor.org/rfc/rfc8210.html)。

### 5.2 首次连接通常需要 Reset Query

客户端没有可信的上一轮缓存状态时，必须通过 Reset Query 请求完整数据集。若客户端保留了同一个 Cache Session 下尚未过期的数据，并记录了对应 Session ID/Serial，才可能使用 Serial Query 进行增量追平。

因此：

- 新 Cache Endpoint 不能直接复用另一 Cache 的 Serial。
- 客户端本地状态丢失后，不能猜测上次 Serial。
- Cache Session 变化时不能把旧 Serial 当作新 Session 的基线。
- 完整数据接收前不能把“TCP Connected”标记为“VRP Synced”。

### 5.3 增量更新与完整同步

~~~text
RTR Client                         RTR Cache
    |                                  |
    |---- Reset Query ---------------->|
    |<--- Cache Response --------------|
    |<--- Prefix Announce / Withdraw --|
    |<--- Prefix Announce / Withdraw --|
    |<--- End of Data -----------------|
    |                                  |
    |  commit complete local snapshot  |
    |                                  |
    |---- Serial Query(Session,Serial)->|
    |<--- Cache Response --------------|
    |<--- zero or more Prefix PDUs ----|
    |<--- End of Data -----------------|
    |                                  |
~~~

Serial Query 的目标是减少重复传输，不是弱化完整性要求。客户端应把一轮增量作为完整事务处理：校验会话与序列、应用全部记录、收到 EOD 后再原子提交新的本地数据版本。

若应用过程中崩溃，不能让部分撤回/新增记录以“已同步”状态暴露给 ROV 查询。

### 5.4 Cache Reset 不能当作空数据集

当 Cache 无法提供指定 Serial 之后的增量时，可以返回 Cache Reset。典型原因包括 Cache 丢失历史增量、客户端落后过久或 Cache 无法保留对应历史记录。

正确处理是重新发起 Reset Query 获取完整数据集。不能把 Cache Reset 理解成“所有 VRP 都被撤回”，也不能把尚未完成的 Reset 流程当成有效的空数据快照。

参考 RFC 8210 第 8.3 节：[No Incremental Update Available](https://www.rfc-editor.org/rfc/rfc8210.html#section-8.3)。

## 6. Session ID 与 Serial：序列号只在所属会话内有意义

### 6.1 组合识别会话身份

RTR Serial 不能单独标识数据版本。至少应将以下维度组合考虑：

~~~text
RTR Session Identity =
  Cache Endpoint
  + Negotiated Protocol Version
  + Session ID
  + Serial Number
~~~

Cache Endpoint 是本地资产键；Protocol Version、Session ID 和 Serial 是 RTR 会话数据。不同 Cache 的 Session ID 即便数值相同，也不表示是同一个会话；不同 Protocol Version 下的 Serial 也不能直接比较。

### 6.2 Session ID 变化的含义

RFC 8210 规定，协商完成后发现双方 Session ID 不匹配时，相关一方需要终止会话；路由器必须清除从该 Cache 学到的数据。之后通过新的 Reset Query 建立完整数据基线。

因此，Session ID 变化不能被当作普通 Serial 增长，也不能靠“取两者较大值”合并。

### 6.3 Serial Number 需要序列空间算术

32-bit Serial 会回绕，不能使用普通无符号整数的“新 Serial 大于旧 Serial”作为唯一判断。

RFC 1982 定义了 Serial Number Arithmetic。比较时必须考虑回绕；当两个序列号的距离恰好落在半个序列空间时，大小关系未定义，不能随意判定谁更新。

对 32-bit Serial，可用差值进行受限比较：

~~~go
func serialAfter(a, b uint32) bool {
    delta := a - b // uint32 arithmetic wraps modulo 2^32
    return delta != 0 && delta < 1<<31
}
~~~

这段逻辑只用于相同 Protocol Version、相同 Cache Session ID 的序列比较。Session 不同，必须走完整同步语义。参考：[RFC 1982 — Serial Number Arithmetic](https://www.rfc-editor.org/rfc/rfc1982.html)。

## 7. Refresh、Retry、Expire：三个时钟解决不同问题

### 7.1 参数语义

RFC 8210 的 EOD 携带三个时间参数：

| 参数 | 含义 | 不应误解为 |
|---|---|---|
| Refresh Interval | 正常情况下再次查询 Cache 的间隔 | 数据在这段时间后立即失效 |
| Retry Interval | 查询失败后再次重试的等待时间 | 整个系统的故障恢复目标 |
| Expire Interval | 无法成功刷新时，当前数据最多还能被使用的时长 | ROA 对象的 NotAfter 时间 |

Expire 倒计时从客户端收到对应 EOD 时开始。RFC 8210 规定路由器不得在 Expire Interval 之后继续保留该版本数据；默认建议值为 Refresh 3600 秒、Retry 600 秒、Expire 7200 秒，具体仍由 Cache 和 Router 协商配置。

三个参数的配置约束是：Cache 的 Expire Interval 必须大于 Refresh Interval 和 Retry Interval。

### 7.2 三个时间段的运行状态

假设 EOD 接收时刻为 T0：

~~~text
T0                    T0 + Refresh             T0 + Expire
|---------------------------|--------------------------|
  正常刷新周期                  刷新已到期                  数据不得继续保留
  可正常使用                    应发起/追踪同步              已超过可用窗口
~~~

从平台治理角度，可将状态区分为：

- **Current：**尚未到正常刷新时间。
- **RefreshDue：**刷新时间已到或刷新失败，但数据尚未超过 Expire 许可窗口。
- **Expired：**已经达到或超过 Expire，不能继续把旧数据视为有效输入。
- **Uninitialized：**尚未完成过一轮成功同步。
- **ClockInvalid：**本地计时出现倒退或时间源异常，不能计算可信年龄。

RefreshDue 不等于数据已经失效；Expired 也不应通过把刷新计时器清零来伪装成 Current。

### 7.3 RTR Expire 与 RPKI 对象有效期是两套机制

ROA、证书、Manifest、CRL 等对象有自身的有效期与验证规则。RTR Expire Interval 处理的是 Router 在无法成功联系 Cache 时，能继续使用当前缓存数据多久。

因此至少需要两个独立指标：

- Repository/Validator：对象是否有效、最后一次成功验证时间、验证异常与对象到期情况。
- Router/RTR：最后一次成功 EOD 时间、Expire 剩余时间、RTR 会话与数据更新状态。

Validator 一直运行不代表 Router 已成功同步；RTR 会话仍连接也不代表 Validator 正在提供最新的完整数据。

## 8. Cache 高可用：多地址不等于多数派共识

### 8.1 建议的冗余结构

面向多 PoP 的网络，可采用：

- 两个以上独立 Validator 实例，分布在独立故障域。
- 每个 Validator 对应受控 RTR Service，保留其数据源和验证状态。
- 边界路由器配置多个可用 Cache Endpoint。
- 监控平台独立采集 Validator 和 Router 两侧健康信息。
- 定期执行 Cache 不可达、数据过期、Session Reset 和故障切换演练。

### 8.2 独立验证与单纯多副本不同

多个 RTR Endpoint 如果全部代理到同一验证实例、同一故障域和同一份损坏数据，就只是网络入口冗余，不是数据生产冗余。

建议至少识别：

| 维度 | 检查点 |
|---|---|
| 运行故障域 | 主机、机架、PoP、云区域、电源和网络是否独立 |
| 数据获取路径 | Repository Fetcher 是否共享同一出口或代理 |
| Validator 软件 | 版本、配置和补丁是否一致 |
| 信任配置 | TAL/Trust Anchor 集合是否一致 |
| 本地例外 | Override/Exception 是否一致 |
| 数据结果 | 规范化 VRP Digest 和验证时间 |
| RTR 交付 | 每个 Router 到每个 Cache 的 Session/EOD/Expire 状态 |

多 Cache 的用途是可用性和数据源多样性，不是把不同 Cache 的 VRP 数量“投票”后决定正确集合。多数派也可能共同使用同一个陈旧来源。

### 8.3 FRR 配置中的 Cache Preference

FRRouting 当前 RPKI 文档支持配置多个 Cache Server，并提供 Preference、Polling、Retry、Expire 等参数；还提供邻居级 RPKI Strict Mode。具体语义和可用能力应以部署版本文档为准，不能外推成所有 BGP 实现的通用行为。

示意配置：

~~~text
rpki
 rpki polling_period 300
 rpki retry_interval 600
 rpki expire_interval 7200
 rpki cache tcp 192.0.2.10 323 preference 1
 rpki cache tcp 198.51.100.10 323 preference 2
exit
~~~

这是说明配置维度的示例，地址为文档保留地址，不是可直接使用的线上服务器。

Strict Mode 可能使指定 BGP Neighbor 在 RPKI Cache 未连接时无法建立 BGP Session。它会把 RPKI 可用性耦合到 BGP 邻居可用性，必须按邻居关键性、流量承接能力和故障策略单独评审，不能不加分析地全局启用。

参考：[FRRouting RPKI documentation](https://docs.frrouting.org/en/latest/rpki.html)。

### 8.4 不要用“最小 Serial”选择最新 Cache

不同 Cache 的 Session ID/Serial 是独立序列；没有一个可以跨 Cache 比较的全局 Serial。选择策略应综合：

- RTR Session 是否建立且完成同步。
- 本地数据是否仍在有效 Expire 窗口内。
- Validator Snapshot 是否完整、足够新鲜。
- VRP Digest 是否与独立 Validator 的数据相符。
- Cache 切换是否触发完整 Reset 流程。
- 当前路由器是否处于重同步期间。

## 9. ROV 状态与数据链路健康必须拆成两个维度

### 9.1 标准 ROV 三态

RFC 6811 定义的路由起源验证状态是：

| 状态 | 语义 |
|---|---|
| Valid | 至少有一个覆盖该路由且 Origin AS、前缀长度均匹配的 VRP |
| Invalid | 有覆盖该路由的 VRP，但没有任何一个 VRP 完全匹配 |
| NotFound | 当前 VRP 集合没有覆盖该路由的 VRP |

NotFound 不是 Invalid，也不是一种验证器故障告警。

### 9.2 数据健康不是第四种 ROV 状态

建议控制面和监控面额外记录数据链路健康：

| 数据健康状态 | 说明 |
|---|---|
| Fresh | 有成功完成的同步，且仍在正常刷新周期内 |
| RefreshDue | 刷新到期或刷新失败，但数据尚未超过 Expire |
| Expired | 已超过 RTR Expire 许可时间 |
| Uninitialized | 从未成功完成首次同步 |
| Divergent | 多个独立 Validator 的规范化结果出现未解释差异 |
| Incomplete | 当前验证/同步流程未完成或存在已识别数据缺口 |

以上是本地控制面健康分类，不是 RFC 6811 的 ROV Validation State。

RFC 6811 还描述了未执行验证时实现应如何初始化状态的行为。因此仅看某条路由的 NotFound 属性，不能推出 Validator 的数据链路当前一定健康。监控必须同时保留数据集状态、验证是否执行以及最后成功同步时间。

### 9.3 禁止把 Cache 不可用批量改写为 NotFound

错误逻辑：

~~~text
RTR disconnected
    |
    v
ROV data unavailable
    |
    v
set every route = NotFound
    |
    v
continue as if the dataset were current
~~~

正确做法是把数据源健康标记为不可用/过期，并依据已批准的运营策略处置；保留路由原始验证结果的历史与当前数据可用状态，不伪造一份新的“NotFound 评估结果”。

## 10. Fail-open / Fail-closed：按数据方向与风险分层

### 10.1 不存在适用于所有场景的统一答案

RPKI 数据过期时，BGP Speaker 必须遵守 RTR 的数据保留边界；但当验证数据不可用时，是否继续允许路由参与选路、是否暂停新策略、是否阻断自身前缀发布，属于部署和路由策略设计，不能从“Fail-open”或“Fail-closed”两个词直接推导。

需要拆开处理：

- **自身起源发布前校验：**自己的前缀和 Origin 由资产目录授权，应在发布计划编译阶段独立校验；不能只依赖外部 RTR Cache 的结果。
- **接收外部路由的 ROV 策略：**Invalid、NotFound 的具体处置应由邻居角色和网络策略定义。
- **验证器短暂不可用：**先识别最后成功数据和剩余 Expire 时间，不要立即把所有有效路径当成 Invalid。
- **已经过期或从未初始化：**暂停依赖未知数据的新自动化决策，触发明确降级策略和告警。
- **自有关键前缀出现 Fresh Invalid：**按照安全事件流程处理，不把验证数据故障和真实 Invalid 混淆。

### 10.2 建议的策略矩阵

| 路由来源/用途 | Fresh Valid | Fresh Invalid | Fresh NotFound | Data Expired / Uninitialized |
|---|---|---|---|---|
| 自有前缀对外发布 | 授权目录二次校验后允许 | 阻止计划并调查 ROA/Origin | 不应仅凭 NotFound 自动放行；先核对资产授权 | 阻止新的自动发布，进入人工/应急授权流程 |
| 外部 Transit 路由 | 按正常 Import Policy | 按已批准策略拒绝或降低偏好 | 按业务/风险策略处理 | 使用已批准的本地降级策略，禁止伪造 NotFound |
| Customer 路由 | 结合客户前缀授权与 ROV | 高优先级隔离/拒绝策略 | 必须结合客户资产清单 | 不自动扩大发布范围，必要时冻结变更 |
| 关键灾备/清洗路径 | 检查多 Origin 授权与路径状态 | 触发专项校验和人工确认 | 核对合同/ROA/资产授权 | 走预先演练的例外流程，不临时猜测 |

这张表是策略设计框架，不是通用路由器默认行为。真实动作需要结合网络角色、设备能力、业务连续性和风险审批。

### 10.3 Strict Mode 是依赖耦合，不是万能安全开关

例如 FRR 的 Neighbor RPKI Strict Mode 会在对应 Cache Server 未连接时阻止 BGP Session 建立。这一行为可能有助于避免在没有 RPKI 数据的前提下接收路由，也可能在 Cache 集群或链路发生故障时造成邻居中断。

启用前必须评估：

- 同一邻居是否有多个独立可用 Cache。
- Cache 切换是否能在 Expire 之前完成。
- 该邻居是否有替代链路和容量承接。
- 是否有不依赖该邻居的应急管理通道。
- Cache 故障是否会形成跨 PoP 同时断邻的相关性风险。

## 11. ROV Policy 更新：让新 VRP 重新影响旧路由

### 11.1 VRP 更新可能改变已存在路由的状态

例如某条已接收路由最初为 NotFound，后来新增 ROA/VRP 后变成 Invalid；也可能因为 ROA 撤销或更改，使原来的 Invalid 变为 NotFound 或 Valid。

因此 Validator 更新不是只影响后续新收到的 BGP UPDATE。BGP Speaker 必须对受影响的现有路径重新评估，并让相应策略与 Best Path 决策更新。

### 11.2 必须覆盖 VRP 新增与撤回

受影响集合至少包括：

- 新增 VRP 后，被该 Prefix 覆盖的所有现存路由。
- 修改 Prefix、MaxLength、Origin AS 后，原来和现在可能匹配的相关路由。
- 删除 VRP 后，原先依赖该 VRP 变为 Valid/Invalid 的路由。
- IPv4 和 IPv6 分别维护的受影响路径。
- 通过 eBGP、iBGP、静态或其他来源进入 BGP 的路由。

不能只处理“当前 Invalid 路由”，否则合法路由的重新变为 Valid 或 NotFound 时可能得不到正确恢复。

### 11.3 RFC 9324：不要因为 VRP 更新就向所有邻居发 Route Refresh

RFC 9324 的目标是避免 RPKI 数据变化触发面向邻居的 Route Refresh。若设备只保留经普通策略过滤后的路由，而此前因 ROV 被丢弃的路径没有保留，那么 VRP 更新时可能不得不请求邻居重新发送路由，给邻居和网络带来额外负担。

RFC 9324 要求 BGP Speaker 保留完整 Adj-RIB-In，或至少保留因 ROV 策略被丢弃、需要在未来重新评估的路径。它还指出 RPKI 策略应在可能修改路径属性的非 RPKI 策略之前运行并保存相关路径。

参考：[RFC 9324 — Policy Based on RPKI without Route Refresh](https://www.rfc-editor.org/rfc/rfc9324.html)。

### 11.4 不把全量 Route Refresh 当作默认补救

VRP 每次变化都触发对所有 Peer 的 Route Refresh，可能带来：

- 邻居侧 UPDATE/Refresh 处理压力。
- 本地路径重新接收和策略计算开销。
- 多 Peer 返回顺序不同导致短时 Best Path/出站公告振荡。
- Route Server、Transit 和客户边界的级联控制面压力。

应先核实路由实现是否保留完整 Adj-RIB-In 或被 ROV 拒绝的路径，再验证 RPKI 更新触发的本地重新评估范围。设备不支持所需保留能力时，应评估是否具备 ROV 部署条件，而不是把邻居 Route Refresh 隐藏在自动化流程里。

## 12. VRP 更新的规模治理与重评估风暴控制

### 12.1 变化集与受影响前缀索引

将新旧 VRP 集合做差，得到：

~~~text
VRP Delta =
  Added VRPs
  + Withdrawn VRPs
  + Changed VRPs
~~~

再利用 Prefix Trie、覆盖索引或等效结构找到潜在受影响路由。不要每次 Validator 产生小幅 VRP 更新都无差别扫描所有 Peer、所有 Prefix、所有 Path。

### 12.2 重评估流水线

~~~text
Validator Snapshot
       |
       v
Normalize + Digest
       |
       v
VRP Delta (Added / Withdrawn)
       |
       v
Affected Prefix Index
       |
       v
Local ROV State Re-evaluation
       |
       v
Import Policy / Best Path
       |
       v
Export Policy / Adj-RIB-Out
       |
       v
BMP / Traffic Observation
~~~

策略重评估应有版本标识和可观测进度，支持幂等重试、批次恢复和结果对账。VRP 更新尚未完成应用时，不应对外宣称所有路由都已经使用新数据。

### 12.3 需要度量的资源成本

- VRP 新增/撤回数量和变化比例。
- 受影响 Prefix 数量、Path 数量和 Peer 数量。
- 路由重新验证耗时与队列积压。
- RIB 内存、路径保留内存和策略重算 CPU。
- 更新前后 Invalid/Valid/NotFound 分布。
- 本地 Best Path 变化量。
- Adj-RIB-Out 变化量与 UPDATE 发送峰值。
- 是否产生 Route Refresh，以及发送对象和原因。

### 12.4 控制重评估速率，但不能破坏最终一致

可以按受影响前缀批次调度工作，限制 CPU/内存峰值，并对同一 Prefix 合并连续变化。但必须保证：

- 不丢失 VRP Delta。
- 每个待处理版本都有可查询状态。
- 新旧数据之间的工作可以安全重放。
- 更高优先级的安全事件不会被普通批处理长时间阻塞。
- 只有所有目标分区完成重评估并核实策略结果，才将该批次标记为完成。

## 13. Validator 与 RTR Cache 的健康指标

### 13.1 Validator 指标

| 指标 | 说明 |
|---|---|
| validation_last_success_timestamp | 最近一次完整成功验证时间 |
| validation_duration_seconds | 一轮 Repository 获取与验证的耗时 |
| validation_result_total | Complete / Degraded / Failed 次数 |
| repository_sync_errors_total | Repository 同步错误 |
| invalid_object_count | 验证拒绝对象数量 |
| vrp_count{afi} | 当前 IPv4/IPv6 VRP 数量 |
| vrp_digest_change_timestamp | 最近一次 VRP 内容变化时间 |
| snapshot_age_seconds | 活动快照年龄 |
| trust_anchor_set_digest | 信任锚集合版本摘要 |
| exception_policy_version | 本地例外配置版本 |

### 13.2 RTR Cache 指标

| 指标 | 说明 |
|---|---|
| rtr_clients_connected | 已建立 RTR 会话数 |
| rtr_sync_complete | 是否完成当前 Session 同步 |
| rtr_session_reset_total | Session/Cache Reset 次数 |
| rtr_serial | 当前 Session 的 Serial，作为诊断信息 |
| rtr_last_eod_timestamp | 最近一次完整 EOD 时间 |
| rtr_eod_age_seconds | 距最近一次 EOD 的时间 |
| rtr_client_expire_remaining_seconds | 客户端数据剩余可用时间 |
| rtr_protocol_error_total | RTR Error Report / 协议错误 |
| rtr_full_reset_total | 全量 Reset Query 次数 |
| rtr_incremental_update_total | 增量同步次数 |

Serial、Session ID 等适合作为事件或调试上下文，不宜不加约束地作为 Prometheus Label。按 Cache Endpoint 展开指标前应评估基数和客户拓扑暴露风险。

### 13.3 BGP Speaker 指标

- 按 AFI/SAFI 和邻居角色统计的 Valid / Invalid / NotFound 路由数。
- Validation State 未评估或数据不可用时的路由数量。
- 最近一次 VRP 数据更新和本地重评估完成时间。
- 因 RPKI Policy 被拒绝、降偏好或保留的路由数。
- 因 RPKI 更新触发的 Best Path 变化、Adj-RIB-Out 变化。
- 因 RPKI 更新产生的 Route Refresh 数量。
- ROV 规则加载失败、策略版本不一致和设备能力缺失。

## 14. 端到端 SLI / SLO：把数据新鲜度和路由动作分开

不要把“RTR TCP 连接成功率”作为完整的 RPKI 服务 SLO。TCP 连接成功但一直没有 EOD，或者 Validator 快照陈旧，都不能算验证数据已就绪。

推荐按层度量：

| 层次 | SLI | 目标定义建议 |
|---|---|---|
| Repository | 成功验证快照年龄、完整验证成功率 | 约束数据生产新鲜度 |
| Validator | Complete Snapshot 生成耗时、对象异常率 | 约束验证产物可靠性 |
| RTR | Session 可用率、完整同步时延、EOD Age | 约束数据交付 |
| Router | VRP 安装/更新时延、Expire 剩余时间 | 约束客户端数据状态 |
| ROV | 受影响路由重评估延迟和完成率 | 约束本地策略更新 |
| BGP | Best Path / Adj-RIB-Out 更新和异常 Refresh | 约束网络控制面影响 |
| Business | 可达性、路由异常、PoP 流量和用户体验 | 验证实际业务影响 |

SLO 必须由业务需求、设备规模和观测基线确定。本课不虚构一个适用于所有 CDN 的固定百分比或统一分钟数。

## 15. 故障矩阵：验证器、Cache、RTR 和 BGP 的失效方式

| 故障场景 | 主要症状 | 不能做的事 | 建议处理 |
|---|---|---|---|
| Repository 无法获取 | 快照年龄持续增长 | 把上次验证写成最新成功 | 告警、检查 RRDP/rsync/出口和对象有效期 |
| Validator 进程退出 | 无新快照 | 仅靠 RTR TCP 探活判定正常 | 启动独立实例并校验完整数据 |
| 两个 Validator Digest 不一致 | 不同数据视图 | 用数量多数票直接决定 | 对比 TAL、例外、验证时刻、对象异常和来源 |
| RTR TCP 断开 | 客户端开始 Retry | 立即将全网路由判为 Invalid | 追踪最后 EOD 与 Expire 剩余时间 |
| Cache Session 改变 | Session ID 不匹配 | 延用旧 Serial 做增量 | 按协议重建会话并执行完整同步 |
| Cache Reset | 无法提供请求的增量 | 将 Cache Reset 当作全量撤回 | 发起 Reset Query，等待完整 EOD |
| EOD 延迟 | 同步未完成 | 把 Connected 当作 Synced | 维持未完成状态，监控重试和到期时间 |
| VRP 更新但路径未重评估 | 设备数据版本已变，路由状态未变 | 宣称 ROV 已生效 | 检查 ROV Re-evaluation、Adj-RIB-In 保留和设备能力 |
| Route Refresh 激增 | 邻居和本地控制面负载升高 | 把它当作正常更新噪声 | 检查 RFC 9324 所要求的路径保留能力 |
| 时钟异常 | EOD Age/Expire 计算跳变 | 继续输出精确剩余时间 | 修复时钟并将相关状态标为 ClockInvalid |

## 16. 发布与升级：RPKI 数据链路也需要变更治理

### 16.1 Validator 升级

- 记录当前与目标版本、配置差异、Trust Anchor 和本地例外版本。
- 在独立环境执行完整验证并保存 VRP Digest。
- 与当前活动 Validator 比较差异，并解释新增、撤回和内容变化。
- 先切换一个非关键 RTR Cache 或测试 Router。
- 验证 Router 完整同步、ROV 状态重算和设备策略结果。
- 扩大到其他 PoP，并保留一段可回退窗口。

### 16.2 RPKI Repository 或 TAL 变更

TAL/Trust Anchor 变更会影响整个验证数据来源，不能当作一般进程配置热更新。需要记录：

- 生效时间与权威来源。
- 是否涉及信任锚替换、迁移或新增。
- 新旧 Validator 的 VRP 差异。
- 是否会使一部分 ROA 暂时无法验证。
- 对 Router 的完整同步和数据 Expire 时间是否有风险。
- 变更失败后的恢复方式与证据保留。

### 16.3 ROA 发布与撤回

ROA 的变更属于授权数据源变更。应先计算影响的 Prefix/Origin/MaxLength 集合，再观察 Validator 输出、RTR 分发和目标 Router 重评估结果。对自身关键前缀，必须确保合法路由仍然有有效授权后再扩大路由策略变化。

MaxLength 应谨慎使用。RFC 9319 建议避免在 ROA 中普遍使用 MaxLength，除非具体需求确有必要；尽可能用精确前缀授权减少伪造起源攻击面。参考：[RFC 9319](https://www.rfc-editor.org/rfc/rfc9319.html)。

## 17. RTR 安全与运行隔离

### 17.1 Cache 接口属于受控基础设施

- 仅允许授权 Router 连接 RTR 服务。
- 使用受控网络、访问控制列表和连接数限制。
- 对支持的安全传输方式配置双向身份认证。
- 对每个 Router 记录身份、证书/密钥轮换状态和连接日志。
- 限制不可信来源构造大量连接或触发频繁 Reset。
- 对 RTR 服务和 Validator 管理接口使用不同权限边界。
- 监控连接拒绝、协议错误、TLS/SSH 认证错误和异常流量。

### 17.2 不要把 RTR Service 暴露成通用查询 API

RTR 主要用于路由器获取经过验证的数据集。内部状态展示、调试和管理应通过独立的受控监控接口，不能因为需要查看 VRP 就扩大 RTR 端口的访问范围。

### 17.3 数据和控制权限分离

- Validator 管理员可以管理同步和验证配置，不应自动拥有修改 BGP Export Policy 的权限。
- 路由策略管理员可以消费验证结果，不应随意篡改 Validator 的信任锚和例外。
- 应急管理员执行短时例外时，必须有范围、有效期、审计和回收机制。
- 任何本地 VRP Override 都要与官方验证数据明确区分。

## 18. 标准演进观察：RTR v2 仍是 Internet-Draft

截至 **2026-12-06**，**draft-ietf-sidrops-8210bis-31** 于 **2026-12-02** 发布，标题为 *The Resource Public Key Infrastructure (RPKI) to Router Protocol, Version 2*，仍是 Internet-Draft，不能写成已经发布的 RFC。

当前草案描述 RTR Version 2，除前缀起源数据外，还覆盖 Router Key 和 ASPA 数据。v2 的 ASPA PDU（Type 11）承载 Customer ASN 与 Provider ASN 列表，且对 Provider 列表顺序、重复项和撤回语义提出了明确要求。

工程决策要遵守：

- 不能因为草案进入 IESG 流程，就假设线上路由设备已经支持 Version 2。
- 在 Router、Cache、Vendor Adapter 中显式记录可协商协议版本。
- 按实际协商结果决定可以传输哪些 PDU，不因某一端支持 v2 就假设整个路径启用。
- 对版本降级、未知 PDU、错误码和完整重同步做兼容性测试。
- 对 ASPA 数据使用与当前已部署 ROV 独立的功能开关，不能将 ASPA 验证结果冒充 RFC 6811 的三态 ROV。

参考工作文档：[draft-ietf-sidrops-8210bis-31（Work in Progress）](https://datatracker.ietf.org/doc/html/draft-ietf-sidrops-8210bis)。IETF Internet-Drafts 是工作文档，可能被更新或替代；生产部署必须按最终发布标准和实际软件版本核验。

## 19. Go 示例：RTR Cache 快照状态与安全切换

下面的示例只实现一个 Cache Endpoint 的本地快照状态模型：

- 同一个 Cache Session 内按 32-bit Serial Number Arithmetic 判断增量顺序。
- Session 或 Protocol Version 变化时，必须通过完整同步建立新基线。
- 只接受完整收到 EOD 的数据快照。
- Refresh Due 与 Expired 分开表达。
- 同一 Serial、相同 Digest 的重复快照可幂等刷新成功时间；同一 Serial 却出现不同 Digest 则拒绝。
- 不实现 RTR PDU 解析、TCP/SSH/TLS、Validator、VRP 查找或 BGP Policy。

### 19.1 实现

~~~go
package rovops

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrInvalidSnapshot     = errors.New("invalid snapshot")
	ErrIncompleteSync      = errors.New("snapshot has no completed end-of-data")
	ErrFullSyncRequired    = errors.New("new session requires a full sync")
	ErrSerialRegression    = errors.New("serial number moved backwards or is ambiguous")
	ErrSameSerialDifferent = errors.New("same serial has a different VRP digest")
	ErrUninitialized       = errors.New("cache state is not initialized")
)

type Freshness uint8

const (
	FreshnessUnknown Freshness = iota
	FreshnessCurrent
	FreshnessRefreshDue
	FreshnessExpired
	FreshnessClockInvalid
)

func (f Freshness) String() string {
	switch f {
	case FreshnessCurrent:
		return "current"
	case FreshnessRefreshDue:
		return "refresh_due"
	case FreshnessExpired:
		return "expired"
	case FreshnessClockInvalid:
		return "clock_invalid"
	default:
		return "unknown"
	}
}

type Snapshot struct {
	CacheID           string
	ProtocolVersion   uint8
	SessionID         uint16
	Serial            uint32
	VRPDigest         string
	EODReceivedAt     time.Time
	RefreshInterval   time.Duration
	RetryInterval     time.Duration
	ExpireInterval    time.Duration
	FullSync          bool
	EndOfDataComplete bool
}

func (s Snapshot) Validate() error {
	if s.CacheID == "" || s.ProtocolVersion == 0 || s.VRPDigest == "" {
		return ErrInvalidSnapshot
	}
	if s.EODReceivedAt.IsZero() || s.RefreshInterval <= 0 || s.RetryInterval <= 0 {
		return ErrInvalidSnapshot
	}
	if s.ExpireInterval <= s.RefreshInterval || s.ExpireInterval <= s.RetryInterval {
		return fmt.Errorf("%w: expire must exceed refresh and retry", ErrInvalidSnapshot)
	}
	if !s.EndOfDataComplete {
		return ErrIncompleteSync
	}
	return nil
}

func (s Snapshot) FreshnessAt(now time.Time) Freshness {
	if s.EODReceivedAt.IsZero() {
		return FreshnessUnknown
	}
	age := now.Sub(s.EODReceivedAt)
	if age < 0 {
		return FreshnessClockInvalid
	}
	if age >= s.ExpireInterval {
		return FreshnessExpired
	}
	if age >= s.RefreshInterval {
		return FreshnessRefreshDue
	}
	return FreshnessCurrent
}

type CacheState struct {
	initialized bool
	current     Snapshot
}

// Install accepts only a complete, atomically assembled snapshot.
// CacheID scopes SessionID and Serial; never compare serials across caches.
func (s *CacheState) Install(next Snapshot) error {
	if err := next.Validate(); err != nil {
		return err
	}

	if !s.initialized {
		if !next.FullSync {
			return ErrFullSyncRequired
		}
		s.current = next
		s.initialized = true
		return nil
	}

	previous := s.current
	sameSession := next.CacheID == previous.CacheID &&
		next.ProtocolVersion == previous.ProtocolVersion &&
		next.SessionID == previous.SessionID

	if !sameSession {
		if !next.FullSync {
			return ErrFullSyncRequired
		}
		s.current = next
		return nil
	}

	switch {
	case next.Serial == previous.Serial:
		if next.VRPDigest != previous.VRPDigest {
			return ErrSameSerialDifferent
		}
	case serialAfter(next.Serial, previous.Serial):
		// A valid newer serial in the same session.
	default:
		return ErrSerialRegression
	}

	s.current = next
	return nil
}

// RFC 1982 comparison for a 32-bit serial space.
// A difference of exactly 2^31 is intentionally not considered newer.
func serialAfter(a, b uint32) bool {
	delta := a - b
	return delta != 0 && delta < 1<<31
}

func (s *CacheState) FreshnessAt(now time.Time) Freshness {
	if !s.initialized {
		return FreshnessUnknown
	}
	return s.current.FreshnessAt(now)
}

func (s *CacheState) Current() (Snapshot, error) {
	if !s.initialized {
		return Snapshot{}, ErrUninitialized
	}
	return s.current, nil
}
~~~

### 19.2 设计说明

1. CacheID + ProtocolVersion + SessionID 界定 Serial 的比较范围。
2. Session 变化时必须用完整同步建立新的活动快照。
3. EndOfDataComplete 是数据快照可以安装的必要条件，TCP 连通或部分 PDU 到达都不够。
4. FreshnessRefreshDue 仅表示刷新时间已到，不表示数据已经失效。
5. 达到 Expire 后返回 FreshnessExpired，上层必须按部署策略降级，不能继续使用旧数据声称验证结果新鲜。
6. 本示例不负责跨 Cache 选择。多个 Cache 必须各自维护状态，再由上层结合数据摘要、验证时间、故障域和运营策略决定切换。

## 20. 单元测试：状态边界必须可复现

~~~go
package rovops

import (
	"errors"
	"math"
	"testing"
	"time"
)

func testSnapshot(now time.Time) Snapshot {
	return Snapshot{
		CacheID:           "cache-a",
		ProtocolVersion:   1,
		SessionID:         10,
		Serial:            100,
		VRPDigest:         "sha256:aaa",
		EODReceivedAt:     now,
		RefreshInterval:   time.Minute,
		RetryInterval:     30 * time.Second,
		ExpireInterval:    3 * time.Minute,
		FullSync:          true,
		EndOfDataComplete: true,
	}
}

func TestInitialFullSync(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	state := &CacheState{}
	snapshot := testSnapshot(now)

	if err := state.Install(snapshot); err != nil {
		t.Fatal(err)
	}
	if got := state.FreshnessAt(now.Add(10 * time.Second)); got != FreshnessCurrent {
		t.Fatalf("got %v", got)
	}
}

func TestInitialSnapshotRequiresFullSync(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	snapshot := testSnapshot(now)
	snapshot.FullSync = false

	if err := state.Install(snapshot); !errors.Is(err, ErrFullSyncRequired) {
		t.Fatalf("expected ErrFullSyncRequired, got %v", err)
	}
}

func TestRefreshDueIsNotExpired(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	if got := state.FreshnessAt(now.Add(90 * time.Second)); got != FreshnessRefreshDue {
		t.Fatalf("got %v", got)
	}
}

func TestExpireBoundary(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	if got := state.FreshnessAt(now.Add(3 * time.Minute)); got != FreshnessExpired {
		t.Fatalf("got %v", got)
	}
}

func TestClockRegressionIsUnknownForTrust(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	if got := state.FreshnessAt(now.Add(-time.Second)); got != FreshnessClockInvalid {
		t.Fatalf("got %v", got)
	}
}

func TestSessionChangeRequiresFullSync(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(time.Second))
	next.SessionID = 11
	next.Serial = 1
	next.FullSync = false

	if err := state.Install(next); !errors.Is(err, ErrFullSyncRequired) {
		t.Fatalf("expected ErrFullSyncRequired, got %v", err)
	}
}

func TestNewSessionAcceptsFullSyncWithoutComparingSerial(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(time.Second))
	next.SessionID = 11
	next.Serial = 1

	if err := state.Install(next); err != nil {
		t.Fatal(err)
	}
}

func TestSerialWrap(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	initial := testSnapshot(now)
	initial.Serial = math.MaxUint32
	if err := state.Install(initial); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(time.Second))
	next.Serial = 0
	next.FullSync = false
	if err := state.Install(next); err != nil {
		t.Fatal(err)
	}
}

func TestSerialRegressionRejected(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(time.Second))
	next.Serial = 99
	next.FullSync = false
	if err := state.Install(next); !errors.Is(err, ErrSerialRegression) {
		t.Fatalf("expected ErrSerialRegression, got %v", err)
	}
}

func TestAmbiguousHalfRangeRejected(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(time.Second))
	next.Serial = 100 + (1 << 31)
	next.FullSync = false
	if err := state.Install(next); !errors.Is(err, ErrSerialRegression) {
		t.Fatalf("expected ambiguous serial rejection, got %v", err)
	}
}

func TestSameSerialDifferentDigestRejected(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(time.Second))
	next.VRPDigest = "sha256:changed"
	next.FullSync = false
	if err := state.Install(next); !errors.Is(err, ErrSameSerialDifferent) {
		t.Fatalf("expected ErrSameSerialDifferent, got %v", err)
	}
}

func TestSameSerialSameDigestRefreshesEOD(t *testing.T) {
	now := time.Now().UTC()
	state := &CacheState{}
	if err := state.Install(testSnapshot(now)); err != nil {
		t.Fatal(err)
	}

	next := testSnapshot(now.Add(30 * time.Second))
	next.FullSync = false
	if err := state.Install(next); err != nil {
		t.Fatal(err)
	}

	current, err := state.Current()
	if err != nil {
		t.Fatal(err)
	}
	if !current.EODReceivedAt.Equal(next.EODReceivedAt) {
		t.Fatal("successful no-change sync must refresh local EOD time")
	}
}

func TestInvalidTimerRelationshipRejected(t *testing.T) {
	snapshot := testSnapshot(time.Now().UTC())
	snapshot.ExpireInterval = snapshot.RefreshInterval

	if err := snapshot.Validate(); !errors.Is(err, ErrInvalidSnapshot) {
		t.Fatalf("expected ErrInvalidSnapshot, got %v", err)
	}
}

func TestIncompleteEndOfDataRejected(t *testing.T) {
	snapshot := testSnapshot(time.Now().UTC())
	snapshot.EndOfDataComplete = false

	if err := snapshot.Validate(); !errors.Is(err, ErrIncompleteSync) {
		t.Fatalf("expected ErrIncompleteSync, got %v", err)
	}
}

func TestUninitializedState(t *testing.T) {
	state := &CacheState{}
	if got := state.FreshnessAt(time.Now()); got != FreshnessUnknown {
		t.Fatalf("got %v", got)
	}
	if _, err := state.Current(); !errors.Is(err, ErrUninitialized) {
		t.Fatalf("expected ErrUninitialized, got %v", err)
	}
}
~~~

测试覆盖首次同步、缺少完整快照、刷新逾期、Expire 边界、时钟倒退、Session 更换、Serial 回绕、序列倒退、半空间歧义、相同 Serial 的内容冲突和重复同步。

## 21. 验证计划：按层次验证，不夸大测试结论

| 验证层 | 验证方式 | 能证明什么 | 不能证明什么 |
|---|---|---|---|
| 文档/模型 | 规范语义审查、状态机边界检查 | 领域模型和边界描述一致 | 不能证明软件实现 |
| Go 单元测试 | Freshness、Session、Serial、快照完整性 | 本地状态模型符合预期输入输出 | 不证明 RTR 线协议互通 |
| RTR 协议测试 | 专用 Cache/Client、Reset/Serial/EOD/错误 PDU 测试 | 协议同步与错误处理 | 不证明 BGP Best Path |
| 路由软件集成 | GoBGP/FRR 与 Validator/RTR Cache 联调 | 指定软件版本的集成行为 | 不证明其他设备厂商 |
| 路由设备测试 | 真实设备观察 VRP 安装、重新评估和邻居行为 | 目标设备版本的行为 | 不证明互联网所有网络 |
| 运营商/生产验证 | 多视角路由、上游反馈和真实业务流量 | 具体部署范围内的真实效果 | 不可外推到未覆盖运营商或区域 |

必须单独测试：
- RTR Session ID 改变、Cache Reset 和完整重同步。
- Refresh/Retry/Expire 边界及系统时钟异常。
- 两个 Cache 的 VRP Digest 不一致。
- 大规模 VRP 新增/撤回触发的 ROV 重新评估。
- ROV 拒绝路径是否被保存，是否出现 Route Refresh。
- 一台 Validator 失败时，另一实例是否独立完成验证并服务 Router。
- Strict Mode 下 Cache 故障是否导致 BGP 邻居中断。

## 22. 资深面试题与设计自测

### 22.1 为什么 RTR Session Connected 不能作为 RPKI 健康状态？

应答要点：
- TCP Connected 只说明传输层连接存在。
- 还要确认协议版本协商、Cache Response、数据传输和 EOD。
- 需要监控 EOD Age 与 Expire Remaining。
- Validator 本身也可能持续输出陈旧或不完整数据。
- BGP Speaker 还需要完成 VRP 安装和受影响路径重评估。

### 22.2 Session ID 变化为什么不能延续旧 Serial？

应答要点：
- Serial 只在特定协议版本和 Cache Session 内可比较。
- Session ID 变化意味着序列空间不再是之前的同一个会话。
- 必须建立新的完整数据基线，不能使用“max(serial)”合并。
- 应避免把不同 Cache Endpoint 的 Session ID/Serial 当作全局版本。

### 22.3 Refresh Due 与 Expired 有什么区别？

应答要点：
- Refresh 是正常轮询间隔，到了应尝试拉取新数据。
- Expire 是 Router 允许继续使用当前数据的最大窗口。
- Refresh Due 但未 Expire 时，数据仍在协议允许的使用期限内。
- Expire 到达后，不能继续把旧数据当作有效数据。

### 22.4 为什么 VRP 更新不能简单地对所有邻居发 Route Refresh？

应答要点：
- 这会把本地验证数据变化放大成邻居侧的 UPDATE 处理压力。
- RFC 9324 要求保留完整 Adj-RIB-In，或至少保留因 ROV 被丢弃的路径供重新评估。
- 重新计算应限定在受影响路由，保持增量和可恢复。
- 应监控重评估耗时、路径保留内存和实际 Route Refresh。

### 22.5 多 RTR Cache 是否应该投票决定数据集？

应答要点：
- 不应该把 Cache Preference 或存活数当作数据正确性的多数派。
- 不同 Cache 的 Session/Serial 是独立序列。
- 使用规范化 VRP Digest、信任锚摘要、例外版本和验证时间做数据一致性核验。
- 差异未解释时降低自动化级别，不以简单多数票覆盖安全判断。

### 22.6 ROV 数据过期时应该 Fail-open 还是 Fail-closed？

应答要点：
- RFC 的 Expire 规定约束 Router 不能继续保留过期数据；它不自动给所有业务定义统一策略。
- 外部 Transit、Customer、自有 Origin、关键清洗路径的风险不同。
- 数据过期、NotFound、Fresh Invalid 必须是不同状态。
- 采取何种策略要按邻居角色、业务连续性、备用路径和演练结果批准。
- Strict Mode 会改变邻居可用性，必须评估故障域耦合。

## 23. 本课结论

RPKI ROV 的可运营性不止是“路由器能不能看到 Valid/Invalid/NotFound”。完整链路必须同时管理：

1. Repository 数据是否成功获取和完整验证。
2. Validator 是否产生可信、可追溯的 VRP 快照。
3. RTR Cache 是否在正确 Session 中提供完整数据或增量。
4. Router 是否完成 EOD 同步，且数据没有超过 Expire。
5. VRP 变化是否触发正确、可控的本地路由重新评估。
6. 路由策略是否按批准的风险模型执行。
7. 外部路由可见性和真实业务流量是否支持最终效果判断。

**最终原则：把 ROV 三态、数据集健康、RTR 会话状态和路由策略动作分别建模。** 不用 NotFound 掩盖数据不可用，不用 TCP Connected 掩盖同步未完成，不用新 VRP 掩盖路径未重评估，也不用本地策略成功冒充互联网全局安全结论。

## 参考规范与实现文档

- [RFC 6811 — BGP Prefix Origin Validation](https://www.rfc-editor.org/rfc/rfc6811.html)
- [RFC 8210 — The Resource Public Key Infrastructure (RPKI) to Router Protocol, Version 1](https://www.rfc-editor.org/rfc/rfc8210.html)
- [RFC 1982 — Serial Number Arithmetic](https://www.rfc-editor.org/rfc/rfc1982.html)
- [RFC 8481 — Clarifications to BGP Origin Validation Based on RPKI](https://www.rfc-editor.org/rfc/rfc8481.html)
- [RFC 9324 — Policy Based on RPKI without Route Refresh](https://www.rfc-editor.org/rfc/rfc9324.html)
- [RFC 9319 — The Use of maxLength in the RPKI](https://www.rfc-editor.org/rfc/rfc9319.html)
- [draft-ietf-sidrops-8210bis-31 — RPKI-to-Router Protocol, Version 2（Work in Progress）](https://datatracker.ietf.org/doc/html/draft-ietf-sidrops-8210bis)
- [Routinator Manual](https://routinator.docs.nlnetlabs.nl/en/stable/manual-page.html)
- [FRRouting RPKI Documentation](https://docs.frrouting.org/en/latest/rpki.html)
