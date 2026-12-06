# 第一百一十五课：GSLB BGP 控制面端到端可观测性与一致性 SLO

> **课程定位：**为多地域、多 PoP、多 Provider 的 CDN BGP 控制系统建立从策略提交到真实流量效果的统一证据链。重点不是堆叠 Prometheus、Grafana、BMP 或 OpenTelemetry，而是定义事件身份、资源版本、时钟语义、跨系统关联、阶段状态、可观测性覆盖率和可验收 SLO。
>
> **与既有课程的边界：**第 107 课负责路由安全与多视角异常监控；第 108 课负责 Adapter、RIB 分层与 Reconcile；第 110 课负责大规模路由处理和遥测成本；第 112 课负责 TE 灰度与路由/流量验证；第 114 课负责跨地域一致性和故障恢复。本课聚焦这些系统产生的证据如何关联、度量、归因和形成 SLO。
>
> **核心原则：**一次 BGP 变更不是一个 RPC，也不是一条 Trace。它可能跨越数分钟、多个设备、多个 Peer、多个 BMP Collector 和外部观察点。必须用持久化业务标识关联长生命周期变更，用分布式 Trace 分析短生命周期服务调用，用 Metrics 计算聚合 SLI，用事件与路由快照保留可审计事实。

## 1. 学习目标与可观测性边界

完成本课后，应能够：

- 定义 BGP 控制变更的统一事件模型，以及 Change ID、Policy Key、Revision、Epoch、Command ID 和 Branch ID 的作用。
- 建立从 Intent、策略仲裁、Policy Commit、Outbox、Device Gateway、设备配置、Loc-RIB、Adj-RIB-Out、外部路由可见性到真实流量的分阶段时间线。
- 区分 Trace、Event、Log、Metric、Snapshot 和路由原始观测的职责。
- 使用 W3C Trace Context / OpenTelemetry 传播短流程 Trace Context，同时避免将 Trace ID 当作跨小时/跨日变更的唯一主键。
- 处理 BMP/gNMI 采集范围、同步边界、乱序消息、数据缺口和设备时间戳语义。
- 建立事件时间、接收时间、处理时间和时钟误差模型。
- 定义控制面提交、命令交付、设备状态验证、路由传播和业务效果的独立 SLI/SLO。
- 使用 Histogram 计算阶段延迟和分布，不错误聚合不同实例的预计算百分位数。
- 控制高基数标签，将具体 Prefix、Peer、Command 和 Trace 等上下文放入事件、日志或 Trace，而不是无节制地加入 Metrics Label。
- 用证据矩阵定位失败阶段，区分真正的路由故障、观测缺失和用户流量未按预期迁移。
- 通过故障注入、时间线重放和可观测性覆盖率验证系统是否真的“看得见”。

可观测性的目标不是把所有数据放进同一个平台，而是能够回答：

1. 哪一次业务变更触发了什么控制决策？
2. 哪个策略版本、授权快照和仲裁结果生成了设备动作？
3. 哪些设备接受、拒绝、超时或部分执行了命令？
4. 本地 RIB、对邻居宣告的 Adj-RIB-Out 和外部路由观察分别看到了什么？
5. 真实流量是否按预期变化，数据是否足以支持这个结论？
6. 故障发生在提交、派发、设备应用、路由传播、遥测采集还是业务承接阶段？

## 2. 端到端证据链：一个变更，多个状态层

### 2.1 参考链路

~~~text
Business Intent
      |
      v
Policy Arbitration / Decision
      |
      v
Policy Commit (Revision / Commit Index / Epoch)
      |
      v
Transactional Outbox
      |
      v
Dispatcher / Device Gateway
      |
      v
Device Command Admission
      |
      v
Device Configuration Readback
      |
      +------------------------------+
      |                              |
      v                              v
Local BGP Loc-RIB              Peer Post-policy Adj-RIB-Out
      |                              |
      |                              v
      |                       Remote / External Observers
      |                              |
      +---------------+--------------+
                      |
                      v
              Traffic / Capacity / RUM
                      |
                      v
               SLO Evaluation
                      |
                      v
           Reconcile / Incident / Audit
~~~

### 2.2 五种成功不是一个 Success

| 层次 | 成功定义 | 可用证据 | 不能证明 |
|---|---|---|---|
| Control Commit | 权威策略 Revision 已提交 | Commit Index、Policy Digest、审批记录 | 设备收到命令 |
| Command Admission | 当前 Epoch 的设备命令已被 Gateway 接受并持久化 | Command ID、Idempotency Key、Gateway Journal | 设备已应用 |
| Device / Local Route | 配置读回、Loc-RIB 或目标本地状态符合期望 | Adapter Readback、Loc-RIB、设备遥测 | 邻居已收到 |
| Adj-RIB-Out / External | 对目标 Peer 的出站路由符合期望，外部观察点看到变化 | Post-policy Adj-RIB-Out、BMP、Route Collector | 所有互联网路径一致 |
| Traffic Effect | 真实流量、容量和质量指标达到业务验收条件 | 接口计量、NetFlow/IPFIX/sFlow、RUM、PoP 业务指标 | 变更是唯一因果因素 |

一个 RPC 返回成功最多证明它所定义的那个边界成功。控制面不能把“写接口成功”映射成“路由全网生效”，也不能将观测缺失映射成“路由不存在”。

### 2.3 时间线是图，不总是单条直线

一次 Change 可能：

- 编译成多个设备命令。
- 每个设备向多个 Peer 发布。
- 一个 Peer 对多个 AFI/SAFI 有独立状态。
- 多个 Route Collector 以不同时间看到公告。
- 业务流量在多个 ASN、区域和 PoP 上产生不同变化。

因此时间线应是一个以 Change 为根的有向证据图，具有多个 Device/Peer/Observer Branch。不能将所有事件压成一条全局排序列表，也不能假设“每次变更都只有一个设备和一个外部观察结果”。

## 3. 关联标识：Trace ID 不是业务 Change ID

### 3.1 推荐标识体系

| 标识 | 生命周期 | 用途 | 生成方 |
|---|---|---|---|
| change_id | 跨服务、设备执行和审计的整个变更生命周期 | 根业务关联键 | Intent/Change Service |
| intent_id + revision | 业务意图及其版本 | 追溯请求来源 | Intent Registry |
| decision_id | 一次仲裁决策 | 关联 Winner/Hold/Rejected | Policy Arbiter |
| policy_key | 逻辑路由资源 | 定位受控策略对象 | Policy Model |
| policy_revision | 同一 Policy Key 的单调版本 | 防旧写和状态对账 | Policy Store |
| control_epoch | 控制权任期 | 防止旧执行者写入 | Authority Service |
| commit_index | 共识日志提交位置 | 确认权威提交顺序 | Consensus Store |
| command_id | 一条设备命令 | 关联派发、回执与读回 | Outbox |
| idempotency_key | 同一个逻辑执行动作 | 幂等重试 | Command Service |
| branch_id | Change 下的设备/Peer/AFI 路径分支 | 分支级时间线 | Plan/Dispatcher |
| event_id | 一条不可变事实事件 | 去重与审计 | Event Producer |
| trace_id / span_id | 一次或一段分布式调用 | 服务内部性能分析 | Tracing SDK |

### 3.2 Change ID 与 Trace ID 的区别

Change ID 是持久化业务标识，可以跨越队列、重试、设备运维窗口和人工复盘；Trace ID 通常用于一段分布式调用链，不应要求一个 Trace 一直保持数小时或数天。

推荐方式：

- API 收到 Intent 时创建 change_id。
- 同步服务调用通过 W3C traceparent / OpenTelemetry Context 传播 Trace Context。
- 异步 Outbox 消费可创建新的 Trace，并在 Span Link 或事件属性中关联原始 trace_id 与 change_id。
- 每条事件都携带 change_id、policy_key、revision、epoch、command_id（适用时）。
- 指标聚合不依赖 trace_id；事件审计不依赖采样后的 Trace 是否存在。

W3C Trace Context 定义 traceparent 的 trace-id 与 parent-id 等字段，帮助跨服务传递请求上下文；它并没有定义长期业务变更的持久化身份。<https://www.w3.org/TR/trace-context/>

### 3.3 分支标识的必要性

例如 Change C 为一个 Prefix 在三个 PoP、两个 Provider 上派发六个设备/Peer Branch：

~~~text
Change C
  +-- Branch A1: PoP-A / Provider-A / Peer-1 / IPv4
  +-- Branch A2: PoP-A / Provider-B / Peer-2 / IPv4
  +-- Branch B1: PoP-B / Provider-A / Peer-3 / IPv4
  +-- Branch B2: PoP-B / Provider-B / Peer-4 / IPv4
  +-- Branch C1: PoP-C / Provider-A / Peer-5 / IPv6
  +-- Branch C2: PoP-C / Provider-B / Peer-6 / IPv6
~~~

Change 级状态表示全局变更；Branch 级状态表示每个执行对象的实际结果。必须同时保留二者，不能因五个分支成功就把第六个失败隐藏起来。

## 4. 事件模型：事件时间、接收时间和处理时间

### 4.1 统一事件字段

建议事件最少包含：

~~~json
{
  "event_id": "evt-uuid",
  "event_type": "adj_rib_out_observed",
  "change_id": "chg-uuid",
  "branch_id": "branch-pop-a-peer-1-ipv4",
  "intent_id": "intent-uuid",
  "decision_id": "decision-uuid",
  "policy_key": "service/prefix/provider/peer/pop/direction",
  "policy_revision": 72,
  "control_epoch": 13,
  "commit_index": 8810,
  "command_id": "cmd-uuid",
  "source_id": "bmp-collector-pop-a",
  "source_sequence": 908771,
  "clock_domain": "pop-a-ntp-domain",
  "observed_at": "2026-12-06T10:00:03.120Z",
  "received_at": "2026-12-06T10:00:03.480Z",
  "processed_at": "2026-12-06T10:00:03.515Z",
  "outcome": "confirmed",
  "evidence_ref": "immutable://evidence/...",
  "payload_digest": "sha256:..."
}
~~~

具体字段可以随事件类型扩展，但事件公共头应稳定。

### 4.2 三种时间不可混用

- **ObservedAt / Event Time：**源系统观察到状态变化或采集指标的时间。
- **ReceivedAt / Ingest Time：**采集平台收到该事件的时间。
- **ProcessedAt：**事件完成校验、归一化和存储的时间。

它们分别回答：

- 状态在业务/设备侧什么时候发生？
- 传输与采集链路延迟了多久？
- 平台自身处理积压有多大？

例如，设备在 10:00:00 观察到路由更新，BMP Collector 在 10:00:02 收到，事件处理在 10:00:02.2 完成。若只存收到时间，设备传播延迟和 Collector 处理延迟就无法区分。

### 4.3 统一 UTC 不是时钟同步证明

事件统一格式化为 UTC 并不能保证时钟准确。至少应记录：

- Clock Domain / Source ID。
- NTP/PTP 同步状态。
- 最近一次同步时间。
- 当前估计时钟偏差或误差上界。
- 采集时间戳的语义。
- 是否为设备生成时间、Agent 接收时间或 Collector 入库时间。

当两个系统的时钟误差上界接近或大于待测延迟时，不应报告精确的跨系统阶段耗时。可以报告延迟区间或标记 Clock Uncertain。

### 4.4 单调时钟与墙上时钟

Go 的 time.Time 在进程内可能携带单调时钟读数，适合测量同一进程内的持续时间；序列化到消息、数据库或跨机器传输后，不应依赖它恢复跨主机的单调时间差。

推荐：

- 单进程内部耗时用 monotonic clock。
- 跨机器观测使用 UTC wall clock，并附时钟误差。
- 消息延迟使用接收端记录的 ReceivedAt - 本地 Ingest Start。
- 不跨 Clock Domain 直接做毫秒级精确排序，除非误差边界已知。

## 5. 事件顺序：不要把到达顺序当作因果顺序

### 5.1 典型乱序场景

- Outbox 消息被重试，旧命令晚于新命令抵达 Worker。
- gNMI STREAM 的更新消息不保证按 Notification Timestamp 顺序发送。
- BMP 流重连后，初始同步状态和增量事件交错处理。
- 两个 Collector 对同一路由的接收延迟不同。
- 设备和 Collector 时钟存在偏差。
- 多个 Peer 分支并行完成，观测到达顺序不代表业务依赖顺序。

OpenConfig gNMI 规范规定，Notification Timestamp 是采集值或事件发生时间；SubscribeResponse 的 Update 消息不保证按时间戳顺序接收，客户端不应假定消息按 Timestamp 排序。初始更新完成后还会通过 sync_response 表示订阅同步边界。<https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-specification.md>

### 5.2 正确的顺序键

根据数据类型采用不同顺序依据：

| 数据类型 | 优先顺序依据 | 不应仅依赖 |
|---|---|---|
| 策略提交 | Policy Revision / Commit Index | 墙上时间 |
| 控制权 | Epoch / Authority Revision | Pod 启动时间 |
| 设备命令 | Command ID、Idempotency Key、Policy Revision | 消息到达顺序 |
| 单来源遥测 | Source ID + Source Sequence（若有定义） | 跨来源全局比较序号 |
| BGP Peer/RIB | Peer、AFI/SAFI、RIB View、BMP 时间/序列语义 | 单纯 Prefix |
| 多 Collector 观察 | Observer ID + ObservedAt + Clock Error | 任意 Collector 的到达顺序 |
| 真实流量 | 聚合窗口、采样率和数据完整性 | 某个单点瞬时值 |

### 5.3 迟到事件的处理

迟到事件不必然是错误：

- 若它属于旧 Revision，应保留为历史事实，不更新当前状态投影。
- 若事件的 Source Sequence 低于同一来源已接受序号，应标记 stale/out-of-order。
- 若事件没有可信的序号，只能依据资源版本和观测快照判断是否能更新。
- 若无法确定顺序，应保留为 Unknown Evidence，等待快照对账。
- 事件不能因迟到而被静默删除；审计层仍应能够看到它。

## 6. BGP 观测来源：每个来源能证明什么

### 6.1 BMP：路由视图观测，不是控制命令回执

BMP 用于从 BGP Speaker/Router 采集路由监控信息。当前设计不能只引用 RFC 7854 基础文档，因为它已经由多个扩展更新：

- RFC 7854：BMP 基础协议。
- RFC 8671：增加 Adj-RIB-Out 监控能力。
- RFC 9069：增加 Loc-RIB 监控能力。
- RFC 9736：为 Peer Up Message 建立独立命名空间，并更新相关 BMP RFC 的代码点安排。

RFC 9736 发布于 2025 年 3 月，明确更新 RFC 7854、8671 和 9069。生产 Collector 和解析器应验证 Peer Up TLV 命名空间与设备实现版本，不能仅根据旧 RFC 编码假定所有设备行为相同。<https://www.rfc-editor.org/rfc/rfc9736.html>

### 6.2 BMP 视图矩阵

| 视图 | 能观察什么 | 主要用途 | 限制 |
|---|---|---|---|
| Adj-RIB-In pre-policy | 从邻居接收、尚未应用 Import Policy 的视图 | 上游输入、过滤前审计 | 不表示本地最终选路 |
| Adj-RIB-In post-policy | 应用入站策略后的接收视图 | Import Policy 验证 | 不表示出站宣告 |
| Loc-RIB | 本地 BGP Decision Process 选中的路由 | 本地选路结果 | 不表示每个邻居都收到 |
| Adj-RIB-Out pre-policy | 出站策略处理前的候选路径视图 | 策略前候选状态 | 不代表最终对邻居宣告 |
| Adj-RIB-Out post-policy | 出站策略之后的对邻居路由视图 | Export Policy 验证 | 不能证明远端一定接收 |

实现支持与配置状态必须单独记录。一个设备没有提供某种 BMP RIB 视图，不代表该路由不存在。

### 6.3 BMP Peer 与 RIB 维度

观测事件至少要能区分：

- BMP Session / Router ID。
- Peer Type、Peer Address、Peer ASN。
- Local Address / Local Port。
- AFI/SAFI。
- Pre-policy / Post-policy。
- Adj-RIB-In / Loc-RIB / Adj-RIB-Out。
- Peer Up/Down、Route Monitoring、Statistics、Termination。
- BMP Session 重建与初始快照同步区间。

只使用 Prefix 做聚合会把不同 Peer、地址族、策略阶段和 PoP 的事实混在一起。

### 6.4 gNMI / OpenConfig：接口与设备状态遥测

gNMI 可用于订阅设备配置或状态树上的数据。需要记录：

- Target、Origin、Path 和 Subscription Mode。
- Notification Timestamp。
- 同步边界 sync_response。
- 订阅重建次数、断线和数据缺口。
- 每个指标的单位、采样周期和源端语义。

gNMI Timestamp 表示采集值或事件发生时间；不能把 Collector 收到消息的时间当作设备采样时间。Subscribe 更新可能乱序，初始 Sync 也必须显式跟踪。<https://github.com/openconfig/gnmi/blob/master/proto/gnmi/gnmi.proto>

### 6.5 外部 Route Collector / Looking Glass

外部观察只代表特定观察点：

- 一个 Route Collector 看到路径，不代表全球所有 AS 都看到。
- 没看到公告，可能是观察点覆盖不足、采集延迟、Peer 未接入或路径确实不可见。
- 不同 Collector 之间结果不一致，是需要归因的观测事实，不应简单用多数投票判定真实网络。
- 外部观察需要保存 Collector ID、Peer/ASN、采集时间、原始路径和解析器版本。

## 7. 业务流量观测：把路由事实与流量结果联系起来

### 7.1 可用的业务侧信号

- Provider/Peer 的 Ingress 带宽、PPS、流量峰值和连接数。
- PoP 的入口、出口和故障承载余量。
- 用户 ASN、区域、运营商和接入类型。
- RTT、丢包、重传、连接成功率、TLS/HTTP 错误率。
- DNS 答案、解析区域、TTL 和递归缓存行为。
- RUM、Synthetic Probe 和业务 SLA。
- CDN 命中率、回源压力、热点服务和用户请求量。

### 7.2 不同观测粒度不能随意拼接

例如接口计数器可能是设备/端口粒度，IPFIX 是流粒度，RUM 是请求/用户粒度，Route Collector 是 Prefix/Peer 路由视图。做关联前需要明确：

- 时间窗口是否对齐。
- Ingress/Egress 方向是否一致。
- 采样率是否稳定或可校正。
- Prefix 到 Service 的映射是否准确。
- ASN/地域归因是否存在未知或低置信样本。
- 多 PoP/Provider 是否有重复计量。
- 是否发生计数器 reset、设备重启、接口重命名或缺失数据。

### 7.3 路由变化与流量变化存在反馈延迟

即便路由变化已经在某些外部观察点可见，业务流量仍可能受以下因素影响：

- 远端 AS 本地策略和未观察到的路径。
- DNS TTL、递归缓存和客户端缓存。
- Anycast Catchment 与用户接入网络。
- 长连接和连接复用。
- 业务请求量、缓存命中率与应用层重试。
- Provider 内部路由传播和流量工程策略。

因此不应要求“Adj-RIB-Out 变化后下一分钟流量比例必须精确达到目标”。应按业务类型定义可接受的观察窗口、容量阈值与置信条件。

## 8. 统一的 Change Evidence Graph

### 8.1 根对象与分支对象

建议建立不可变的 Evidence Graph：

~~~text
Change
  |
  +-- Intent Revision
  |
  +-- Arbitration Decision
  |
  +-- Policy Commit / Commit Index
  |
  +-- Outbox Command(s)
        |
        +-- Device Branch
        |     |
        |     +-- Gateway Admission
        |     +-- Config Readback
        |     +-- Loc-RIB
        |     +-- Adj-RIB-Out per Peer/AFI
        |
        +-- External Observer Branch
        |     |
        |     +-- Collector A
        |     +-- Collector B
        |
        +-- Traffic Branch
              |
              +-- Provider Interface
              +-- PoP Metrics
              +-- ASN/Region Attribution
              +-- RUM/Synthetic
~~~

### 8.2 Evidence Graph 与当前状态投影

两者职责不同：

- Evidence Graph 保存发生过什么、谁报告、何时观察、基于哪个版本。
- Current State Projection 用于快速查询当前最新状态。
- Projection 可以从事件和快照重建；原始证据不能被后续状态覆盖。
- 某条迟到旧事件可以保留在历史证据图中，但不得回滚当前较新 Revision 的状态投影。
- 每次重建 Projection 都应保留代码/Schema 版本和重放输入摘要。

### 8.3 Evidence Quality

每条证据至少应包含：

- Source Identity。
- Source Version / Parser Version。
- ObservedAt / ReceivedAt。
- Clock Error Bound。
- Scope Completeness。
- Freshness。
- Confidence / Quality Label。
- Missing Data Flag。
- Payload Digest。
- Evidence Reference。

建议质量分级：

- CONFIRMED：来源、作用域、时间与版本均满足验证要求。
- PARTIAL：有数据，但作用域或覆盖不完整。
- STALE：数据超过最大允许陈旧时间。
- UNKNOWN：无法判断是否存在或是否发生。
- CONFLICTED：多个可信来源互相矛盾。
- INVALID：解析、身份、版本或校验失败。

不要将 STALE、UNKNOWN、CONFLICTED 都简化成 FAILED。

## 9. Trace、Log、Metric、Event、Snapshot 的分工

| 观测类型 | 主要回答 | 适合保存 | 不适合承担 |
|---|---|---|---|
| Trace | 一段服务调用为什么慢/失败 | Span、子调用、错误栈和 Span Link | 数小时设备传播过程的唯一身份 |
| Structured Log | 某服务在某时刻做了什么 | 诊断上下文、错误码、目标资源 | 聚合 SLO 计算的主要数据源 |
| Metric | 系统整体是否健康，是否违反 SLO | Counter、Gauge、Histogram | 每个 Prefix/Command 的完整历史 |
| Event | 某个业务/设备状态事实发生 | Event ID、Change ID、Revision、来源和结果 | 低成本无限基数实时聚合 |
| Snapshot | 某时点观测到的状态集合 | RIB/配置/容量快照与摘要 | 替代连续事件历史 |
| Audit Record | 谁批准、谁提交、谁执行 | 身份、审批、不可变操作记录 | 在线高频性能分析 |

不要把每个 BMP UPDATE 都变成一个 Trace Span。路由更新规模可能远高于业务变更规模；应将 BMP 路由事件聚合为状态变更事件、快照差异和统计指标，只在关键异常或抽样样本中关联 Trace/Event。

## 10. Metrics 设计：低基数、可聚合、可计算

### 10.1 推荐指标类别

**控制面：**

- policy_commit_total
- policy_commit_latency_seconds
- policy_revision_conflict_total
- arbitration_hold_total
- decision_to_outbox_latency_seconds

**命令与设备：**

- outbox_pending_commands
- outbox_oldest_age_seconds
- device_command_dispatch_total
- device_command_admission_total
- device_readback_mismatch_total
- device_reconcile_latency_seconds
- stale_epoch_rejection_total

**路由观察：**

- bmp_session_up
- bmp_session_reconnect_total
- bmp_last_message_age_seconds
- bmp_initial_sync_duration_seconds
- bmp_route_observation_total
- route_state_mismatch_total
- adj_rib_out_expected_mismatch_total
- external_route_observer_coverage_ratio

**业务侧：**

- provider_ingress_bytes_total
- provider_ingress_packets_total
- pop_capacity_utilization_ratio
- service_request_success_ratio
- service_rtt_seconds
- rum_sample_coverage_ratio

### 10.2 标签基数治理

适合作为 Metrics Label 的通常是有限枚举或受控维度，例如：

- region
- provider_tier
- device_family
- stage
- outcome
- afi_safi
- observation_type
- error_class

谨慎或禁止直接作为长期 Metrics Label 的通常是：

- trace_id
- command_id
- change_id
- 任意用户 ID
- 每个 Prefix
- 每个 BGP Update 的完整属性字符串
- 未受控的 Peer Description / Interface Description

这些高基数上下文应放在 Event、Structured Log、Trace、索引存储或按需查询的证据服务中。必要时可将 Prefix、Policy Key 做规范化或摘要，但不能只剩一个无法反查的 Hash；需要有受访问控制的映射表。

### 10.3 Histogram 与 Percentile

阶段延迟通常是分布，不应只保存平均值。使用 Histogram 记录样本，可以在聚合多个实例后计算整体分位数；不要将各实例预计算的 p95 再做平均。

Prometheus 文档明确说明，Histogram 可以聚合多个实例的观测，再通过 histogram_quantile 计算分位数；直接平均多个 Summary 的预计算 Quantile 通常没有统计意义。<https://prometheus.io/docs/practices/histograms/>

### 10.4 PromQL 查询示例

对 Classic Histogram，可以按阶段聚合所有实例，再计算 p99：

~~~promql
histogram_quantile(
  0.99,
  sum by (le, stage) (
    rate(bgp_change_stage_latency_seconds_bucket[5m])
  )
)
~~~

端到端延迟应使用独立的 Change 级 Histogram，而不是将阶段分位数相加：

~~~promql
histogram_quantile(
  0.99,
  sum by (le, change_class) (
    rate(bgp_change_end_to_end_seconds_bucket[1h])
  )
)
~~~

提交成功率的一个基础表达式：

~~~promql
sum(increase(bgp_policy_commit_total{result="success"}[30d]))
/
sum(increase(bgp_policy_commit_total[30d]))
~~~

以上查询假设指标已按稳定的低基数标签设计。实际 SLO 还需将取消、授权拒绝、人工中止和不合格请求的分母处理规则明确化，并按变更类别分别计算，不能把所有业务等级混在一起。

### 10.4 采样与保留成本

- Metrics 用于连续 SLI 计算，应保证覆盖稳定。
- Trace 可以采用 Head/Tail Sampling，但错误、高延迟和关键变更需要提高保留概率。
- Event/Audit 不应因 Trace Sampling 而丢失。
- 大规模 BMP 原始消息可按风险和用途分层留存：原始流、归一化事件、聚合摘要和快照差异。
- 数据保留周期按审计、排障、业务复盘和成本分别定义。
- 路由安全事件的证据保留要求应高于普通性能采样。

## 11. 时间同步与阶段延迟计算

### 11.1 分段延迟定义

建议将耗时拆分：

- T0：Intent Accepted。
- T1：Policy Decision Committed。
- T2：Outbox Dispatched。
- T3：Device Gateway Accepted。
- T4：Device Configuration Readback Verified。
- T5：Local Loc-RIB Verified。
- T6：Target Peer Post-policy Adj-RIB-Out Verified。
- T7：External Observer First Seen。
- T8：Traffic Effect Confirmed。

阶段延迟：

~~~text
ControlCommitLatency       = T1 - T0
OutboxDispatchLatency      = T2 - T1
GatewayAdmissionLatency    = T3 - T2
DeviceApplyLatency         = T4 - T3
LocalRouteLatency          = T5 - T4
PeerExportLatency          = T6 - T5
ExternalVisibilityLatency  = T7 - T6
TrafficEffectLatency       = T8 - T7
EndToEndObservedLatency    = T8 - T0
~~~

不是每个变更都会有全部阶段。例如某设备不支持 Adj-RIB-Out BMP，则 T6 是 Unsupported/Unknown，而不是任意填入 T5 或 T7。

### 11.2 跨主机延迟需要误差边界

如果 T3 与 T4 来自不同 Clock Domain：

- 使用各来源的时钟误差上界。
- 仅当误差总和低于 SLO 允许误差时报告精确阶段延迟。
- 若误差过大，标记 CLOCK_UNCERTAIN，不要用负延迟或零延迟掩盖问题。
- 同时统计接收侧 Ingest Lag，用于判断 Collector 自身是否积压。

### 11.3 端到端耗时不能用阶段 P99 相加

多个阶段延迟存在相关性，且 P99 通常不是同一批样本的联合分位数。不能将每个阶段 P99 相加并宣称等于端到端 P99。

应直接用同一 Change/Branch 的有效起止事件计算端到端样本，再对端到端样本分布计算分位数。阶段 Histogram 用来定位瓶颈；端到端 Histogram 用来衡量整体 SLO。

## 12. 一致性 SLO：每个阶段都要定义可验收结果

### 12.1 SLI / SLO / Error Budget

- **SLI：**实际测量的指标，例如在指定时间窗内成功完成策略提交的比例。
- **SLO：**对 SLI 的目标，例如某一变更类型在其截止时间内完成的比例。
- **Error Budget：**允许的不达标预算，用于决定发布速度、自动化权限和运维优先级。

SLO 的分母必须明确：哪些变更纳入、哪些因业务取消/人工中止而排除、哪些因证据缺失而未完成。规则要先定义，不能在事故发生后通过缩小分母来改善达标率。

### 12.2 推荐分层 SLI

| SLI | 分子 | 分母 | 单独说明 |
|---|---|---|---|
| Commit Success | 截止时间内成功提交的有效变更 | 所有合格提交请求 | 排除前需定义取消/授权拒绝 |
| Outbox Delivery | 截止时间内派发或被明确终态处理的命令 | 已提交的有效命令 | Unknown 不算成功 |
| Device Verification | 读回与目标 Hash 一致的命令 | 需要设备验证的命令 | 不把 Gateway Admission 当作应用完成 |
| Local Route Verification | Loc-RIB 达到预期的设备/前缀分支 | 有 Loc-RIB 能力且纳入验证的分支 | Unsupported 单独披露 |
| Peer Export Verification | 目标 Adj-RIB-Out 符合预期的分支 | 支持并要求该验证的 Peer 分支 | 受设备 BMP 能力影响 |
| External Visibility | 指定观察点在窗口内看到预期路径的分支 | 有明确观察点覆盖的分支 | 不是全球路由成功率 |
| Traffic Outcome | 流量/质量满足验收目标的业务分支 | 有充分采样和可归因的业务分支 | 不直接等同于路由控制面正确 |
| Evidence Coverage | 新鲜且满足质量标准的证据项 | 应采集的证据项 | Unknown/缺失降低覆盖率 |

### 12.3 设定时间目标的方法

不要为所有动作设置同一个固定秒数。时间预算取决于：

- 命令类型：普通策略发布、维护排空、紧急撤告。
- 设备/Peer 数量和依赖拓扑。
- Provider 行为和实际观察能力。
- 路由器实现与 RIB/FIB 更新成本。
- 外部 Collector 更新周期。
- 真实流量与连接迁移时间。
- 可接受的风险与业务等级。

建议为每一种变更类型定义：
- Control Plane Deadline。
- Device Apply Deadline。
- Local/Peer Verification Deadline。
- External Observation Window。
- Traffic Evaluation Window。
- Escalation / Rollback Deadline。

### 12.4 Unknown 与失败必须分开

- **Confirmed Failure：**证据确认预期状态未达到，或执行明确拒绝。
- **Unknown / Missing Evidence：**缺少观测、时钟不可信、Collector 中断或来源覆盖不足。
- **Stale：**证据已超过有效期。
- **Partial Success：**部分设备/Peer 分支通过，其他分支失败或未知。
- **Confirmed Success：**所有必需层次在约定范围和时间窗口达到验收条件。

Unknown 不应被统计成“路由失败”来做网络故障归因；但在 SLO 中也不能自动算作成功。建议同时报告可靠性 SLI 与 Evidence Coverage SLI。

## 13. 告警策略：从症状到责任阶段

告警应具备：

- 明确的 Scope：Change、Policy Key、Device、Peer、Provider、PoP。
- 当前状态和最后一次可信状态。
- 事件发生时间、接收时间和数据陈旧度。
- 关联 Change ID、Revision、Epoch 和 Command ID。
- 证据来源、观察视图及是否完整。
- 责任团队/Runbook。
- 是否已采取自动暂停、冻结或回滚动作。

告警等级建议：

- **Critical：**策略泄漏/越权、旧 Epoch 写入成功、核心前缀错误撤告、全局容量硬约束被突破。
- **High：**已批准变更的多个设备分支持续不一致、命令 Unknown 超过处理期限、核心 Peer 路由状态严重异常。
- **Warning：**BMP/gNMI 采集覆盖下降、Collector Lag 增大、外部观察延迟、部分非关键分支落后。
- **Info：**正常策略提交、灰度阶段推进、证据补齐和已完成的对账。

不要只告警“BMP Stream Down”；还要告警它影响哪些 Policy Key、哪些 Peer 的路由证据已经失效，以及哪些自动化动作因此需要降级。

## 14. 故障归因矩阵：哪里开始偏离预期

| 观察结果 | 可能责任阶段 | 下一步证据 |
|---|---|---|
| Policy Commit 延迟 | 仲裁、共识、存储 | 决策耗时、quorum/commit/apply lag |
| Commit 成功但 Outbox 未派发 | Outbox/Dispatcher | Outbox age、Worker backlog、消费偏移 |
| Gateway Admission 拒绝 | Epoch/Revision/授权 | Authority Proof、Command Digest、Fencing Epoch |
| Gateway 已接受但设备配置不符 | Adapter/设备事务 | 设备配置读回、事务 ID、设备错误 |
| 配置符合但 Loc-RIB 不符 | BGP 本地选路、Import/下一跳/Peer | Loc-RIB、Peer 状态、路径属性和策略 |
| Loc-RIB 符合但 Adj-RIB-Out 不符 | Export Policy、Peer 能力、出站过滤 | Post-policy Adj-RIB-Out、策略命中计数 |
| Adj-RIB-Out 符合但外部 Collector 未看到 | 邻接传播、观察覆盖或 Collector 延迟 | Peer 状态、多个 Collector、观察点覆盖 |
| 外部路径可见但流量没迁移 | 远端策略、用户接入、缓存/连接 | ASN/地域流量、DNS、连接与 RUM |
| 路由正确但体验恶化 | 容量、链路质量、业务侧 | Provider/PoP 容量、RTT、丢包、错误率 |
| BMP/gNMI 缺失 | Telemetry/Collector | Session、Subscription、Sync、Gap、Parser |
| 事件显示阶段顺序反常 | 时钟/乱序/版本 | Clock Domain、Source Sequence、Revision、Commit Index |

这是一张诊断入口，不是自动根因判定器。多种原因可能同时存在，应保留假设、证据和置信度。

## 15. Go 示例：Change Branch 事件关联与阶段延迟

本示例演示一个小型事件关联器：

- 按 Change ID、Policy Key、Branch ID、Epoch 和 Revision 隔离事件时间线。
- 通过 Event ID 去重；同一 Event ID 不同内容视为冲突。
- 保留 ObservedAt 和 ReceivedAt，不把接收时间当成状态发生时间。
- 允许事件乱序到达，延迟计算按逻辑 Stage 和事件时间取样。
- 只有 Clock Domain 一致且误差上界在允许范围内时，才计算跨阶段延迟。
- 不表示 BGP 路由实际已生效；事件的真实性仍依赖来源认证和证据校验。

~~~go
package timeline

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

type Stage string

const (
	StageIntentAccepted  Stage = "intent_accepted"
	StageDecisionCommit  Stage = "decision_committed"
	StageOutboxDispatch  Stage = "outbox_dispatched"
	StageGatewayAccepted Stage = "gateway_accepted"
	StageDeviceVerified  Stage = "device_verified"
	StageLocRIBVerified  Stage = "loc_rib_verified"
	StageAdjRIBOutSeen   Stage = "adj_rib_out_seen"
	StageExternalSeen    Stage = "external_route_seen"
	StageTrafficConfirmed Stage = "traffic_confirmed"
)

var (
	ErrInvalidEvent      = errors.New("invalid event")
	ErrEventIDCollision  = errors.New("event id collision")
	ErrStageMissing      = errors.New("required stage missing")
	ErrStageOrder        = errors.New("invalid logical stage order")
	ErrClockDomain       = errors.New("clock domains differ")
	ErrClockUncertain    = errors.New("clock uncertainty exceeds limit")
	ErrNegativeDuration  = errors.New("negative observed duration")
)

type Key struct {
	ChangeID  string
	PolicyKey string
	BranchID  string
	Epoch     uint64
	Revision  uint64
}

type Event struct {
	EventID      string
	Key          Key
	Stage        Stage
	SourceID     string
	ClockDomain  string
	ObservedAt   time.Time
	ReceivedAt   time.Time
	ClockError   time.Duration
	Outcome      string
	EvidenceRef  string
}

type Collector struct {
	mu     sync.RWMutex
	seen   map[string]Event
	events map[Key][]Event
}

func NewCollector() *Collector {
	return &Collector{
		seen:   make(map[string]Event),
		events: make(map[Key][]Event),
	}
}

func stageOrder(s Stage) int {
	switch s {
	case StageIntentAccepted:
		return 1
	case StageDecisionCommit:
		return 2
	case StageOutboxDispatch:
		return 3
	case StageGatewayAccepted:
		return 4
	case StageDeviceVerified:
		return 5
	case StageLocRIBVerified:
		return 6
	case StageAdjRIBOutSeen:
		return 7
	case StageExternalSeen:
		return 8
	case StageTrafficConfirmed:
		return 9
	default:
		return 0
	}
}

func validate(e Event) error {
	if e.EventID == "" || e.Key.ChangeID == "" || e.Key.PolicyKey == "" ||
		e.Key.BranchID == "" || e.Key.Epoch == 0 || e.Key.Revision == 0 ||
		e.SourceID == "" || e.ClockDomain == "" ||
		e.ObservedAt.IsZero() || e.ReceivedAt.IsZero() ||
		e.ClockError < 0 || stageOrder(e.Stage) == 0 {
		return ErrInvalidEvent
	}
	return nil
}

// Add returns inserted=false for an exact duplicate Event ID.
// A reused Event ID with a different payload is rejected.
func (c *Collector) Add(e Event) (inserted bool, err error) {
	if err := validate(e); err != nil {
		return false, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if old, ok := c.seen[e.EventID]; ok {
		if old != e {
			return false, ErrEventIDCollision
		}
		return false, nil
	}

	c.seen[e.EventID] = e
	c.events[e.Key] = append(c.events[e.Key], e)
	return true, nil
}

// Events returns a copy ordered by logical stage, then observed time.
// This order is a presentation order, not proof of cross-host causality.
func (c *Collector) Events(key Key) []Event {
	c.mu.RLock()
	defer c.mu.RUnlock()

	out := append([]Event(nil), c.events[key]...)
	sort.Slice(out, func(i, j int) bool {
		oi, oj := stageOrder(out[i].Stage), stageOrder(out[j].Stage)
		if oi != oj {
			return oi < oj
		}
		return out[i].ObservedAt.Before(out[j].ObservedAt)
	})
	return out
}

func (c *Collector) Duration(
	key Key,
	from, to Stage,
	maxCombinedClockError time.Duration,
) (time.Duration, error) {
	if stageOrder(from) == 0 || stageOrder(to) == 0 ||
		stageOrder(to) <= stageOrder(from) || maxCombinedClockError < 0 {
		return 0, ErrStageOrder
	}

	c.mu.RLock()
	events := append([]Event(nil), c.events[key]...)
	c.mu.RUnlock()

	var start, end *Event
	for i := range events {
		e := events[i]
		switch e.Stage {
		case from:
			if start == nil || e.ObservedAt.Before(start.ObservedAt) {
				copy := e
				start = &copy
			}
		case to:
			if end == nil || e.ObservedAt.Before(end.ObservedAt) {
				copy := e
				end = &copy
			}
		}
	}
	if start == nil || end == nil {
		return 0, ErrStageMissing
	}
	if start.ClockDomain != end.ClockDomain {
		return 0, ErrClockDomain
	}
	if start.ClockError > maxCombinedClockError-end.ClockError {
		return 0, ErrClockUncertain
	}

	d := end.ObservedAt.Sub(start.ObservedAt)
	if d < 0 {
		return 0, ErrNegativeDuration
	}
	return d, nil
}

func (k Key) String() string {
	return fmt.Sprintf("%s/%s/%s/epoch-%d/rev-%d",
		k.ChangeID, k.PolicyKey, k.BranchID, k.Epoch, k.Revision)
}
~~~

### 15.1 单元测试

~~~go
package timeline

import (
	"errors"
	"testing"
	"time"
)

func testKey() Key {
	return Key{
		ChangeID: "chg-1",
		PolicyKey: "svc-a/prefix-a/provider-a/peer-a/pop-a/inbound",
		BranchID: "device-a-peer-a-ipv4",
		Epoch: 4,
		Revision: 72,
	}
}

func testEvent(id string, stage Stage, at time.Time) Event {
	return Event{
		EventID: id,
		Key: testKey(),
		Stage: stage,
		SourceID: "source-a",
		ClockDomain: "pop-a-ntp",
		ObservedAt: at,
		ReceivedAt: at.Add(20 * time.Millisecond),
		ClockError: 2 * time.Millisecond,
		Outcome: "confirmed",
		EvidenceRef: "evidence/" + id,
	}
}

func TestOutOfOrderArrivalStillCalculatesDuration(t *testing.T) {
	base := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	c := NewCollector()

	end := testEvent("evt-device", StageDeviceVerified, base.Add(800*time.Millisecond))
	start := testEvent("evt-commit", StageDecisionCommit, base)

	if _, err := c.Add(end); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Add(start); err != nil {
		t.Fatal(err)
	}

	got, err := c.Duration(testKey(), StageDecisionCommit, StageDeviceVerified, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got != 800*time.Millisecond {
		t.Fatalf("want 800ms, got %s", got)
	}
}

func TestDuplicateEventIsIdempotent(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	e := testEvent("evt-1", StageIntentAccepted, now)

	inserted, err := c.Add(e)
	if err != nil || !inserted {
		t.Fatalf("first insert failed: inserted=%v err=%v", inserted, err)
	}
	inserted, err = c.Add(e)
	if err != nil || inserted {
		t.Fatalf("duplicate should be ignored: inserted=%v err=%v", inserted, err)
	}
	if got := len(c.Events(testKey())); got != 1 {
		t.Fatalf("want one event, got %d", got)
	}
}

func TestEventIDCollisionRejected(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	first := testEvent("evt-same", StageIntentAccepted, now)
	second := testEvent("evt-same", StageDecisionCommit, now.Add(time.Second))

	if _, err := c.Add(first); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Add(second); !errors.Is(err, ErrEventIDCollision) {
		t.Fatalf("want ErrEventIDCollision, got %v", err)
	}
}

func TestMissingStageReturnsUnknown(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	if _, err := c.Add(testEvent("evt-commit", StageDecisionCommit, now)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Duration(testKey(), StageDecisionCommit, StageDeviceVerified, time.Second); !errors.Is(err, ErrStageMissing) {
		t.Fatalf("want ErrStageMissing, got %v", err)
	}
}

func TestClockDomainMismatchRejected(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	start := testEvent("evt-a", StageDecisionCommit, now)
	end := testEvent("evt-b", StageDeviceVerified, now.Add(time.Second))
	end.ClockDomain = "device-b-ptp"
	_, _ = c.Add(start)
	_, _ = c.Add(end)

	if _, err := c.Duration(testKey(), StageDecisionCommit, StageDeviceVerified, time.Second); !errors.Is(err, ErrClockDomain) {
		t.Fatalf("want ErrClockDomain, got %v", err)
	}
}

func TestClockUncertaintyRejected(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	start := testEvent("evt-a", StageDecisionCommit, now)
	end := testEvent("evt-b", StageDeviceVerified, now.Add(time.Second))
	end.ClockError = 20 * time.Millisecond
	_, _ = c.Add(start)
	_, _ = c.Add(end)

	if _, err := c.Duration(testKey(), StageDecisionCommit, StageDeviceVerified, 10*time.Millisecond); !errors.Is(err, ErrClockUncertain) {
		t.Fatalf("want ErrClockUncertain, got %v", err)
	}
}

func TestNegativeObservedDurationRejected(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	start := testEvent("evt-a", StageDecisionCommit, now.Add(time.Second))
	end := testEvent("evt-b", StageDeviceVerified, now)
	_, _ = c.Add(start)
	_, _ = c.Add(end)

	if _, err := c.Duration(testKey(), StageDecisionCommit, StageDeviceVerified, time.Second); !errors.Is(err, ErrNegativeDuration) {
		t.Fatalf("want ErrNegativeDuration, got %v", err)
	}
}

func TestDifferentRevisionDoesNotCorrelate(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	start := testEvent("evt-a", StageDecisionCommit, now)
	end := testEvent("evt-b", StageDeviceVerified, now.Add(time.Second))
	end.Key.Revision = 73
	_, _ = c.Add(start)
	_, _ = c.Add(end)

	if _, err := c.Duration(testKey(), StageDecisionCommit, StageDeviceVerified, time.Second); !errors.Is(err, ErrStageMissing) {
		t.Fatalf("want ErrStageMissing for a different revision, got %v", err)
	}
}

func TestInvalidEventRejected(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	e := testEvent("evt-invalid", StageAdjRIBOutSeen, now)
	e.ClockError = -time.Millisecond
	if _, err := c.Add(e); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("want ErrInvalidEvent, got %v", err)
	}
}

func TestLogicalTimelineSortIsStableByStage(t *testing.T) {
	now := time.Now()
	c := NewCollector()
	late := testEvent("evt-late", StageDeviceVerified, now.Add(time.Second))
	early := testEvent("evt-early", StageDecisionCommit, now)
	_, _ = c.Add(late)
	_, _ = c.Add(early)

	got := c.Events(testKey())
	if len(got) != 2 || got[0].Stage != StageDecisionCommit || got[1].Stage != StageDeviceVerified {
		t.Fatalf("unexpected logical timeline: %+v", got)
	}
}
~~~

### 15.2 示例边界

- 该 Collector 是内存示例，不支持持久化、分布式去重、事件重放和多租户访问控制。
- Stage 顺序只是逻辑呈现顺序，不证明不同设备上的事件存在严格因果关系。
- 示例在同一 Clock Domain 且误差总和受限时计算事件时间差；跨 Clock Domain 直接返回不确定，不做猜测性补偿。
- 生产应将 Event ID、Payload Digest、Source Sequence 和资源 Revision 写入持久化 Event Store。
- 需要额外实现每个 Source/Entity 的序列单调性、迟到事件策略和快照对账。
- 收到事件不代表证据来源可信；还需要设备身份、Collector 身份、传输认证和签名/摘要校验。
- Duration 返回成功只表示时间证据满足计算条件，不表示该阶段业务成功。

## 16. SLO 看板与故障诊断面板

### 16.1 四层视图

**A. Change Overview**

- Change ID、Intent、Decision、Policy Revision、Epoch。
- 整体状态：In Progress / Partial / Unknown / Failed / Verified。
- 涉及的 Provider、Peer、PoP、设备分支。
- 预计截止时间与当前阶段。
- 当前 Evidence Coverage。

**B. Control & Command**

- 仲裁耗时、Commit Index 和提交延迟。
- Outbox 深度、最老命令 Age、重试次数和 Unknown 数。
- Gateway 接受/拒绝原因。
- Fencing Epoch 与 Revision 冲突。
- 设备配置读回差异。

**C. Routing & Observer**

- BMP Session、Peer Up/Down、最近消息时间。
- 初始同步状态、采集缺口和 Parser Version。
- Loc-RIB 与 Adj-RIB-Out 预期差异。
- 每个外部 Collector 的观察状态和时间。
- 观察覆盖率、数据陈旧度和来源冲突。

**D. Traffic & Service**

- Provider/PoP 实际带宽与容量余量。
- ASN/区域流量分布。
- 用户时延、丢包、成功率和 RUM。
- 采样率、样本量、数据延迟。
- 业务目标达成情况与控制器下一步建议。

### 16.2 一个看板不能把数据缺口涂成红色故障

应使用不同状态显示：

- 红色：有可信证据确认失败或违反硬约束。
- 黄色：Partial、Stale、Clock Uncertain 或证据冲突。
- 灰色：Unsupported / Unknown / No Observation。
- 绿色：在定义的范围内完成验证。

不能把所有没有采到路由的 Peer 都画成“路由撤回”。观测状态应和路由状态分开。

## 17. 证据覆盖率与观测盲区

### 17.1 Coverage 的定义

可以为每种必需证据定义覆盖率：

~~~text
Coverage =
  Count(fresh, valid, scope-complete evidence items)
  / Count(required evidence items)
~~~

例如某类变更要求验证 20 个 Peer 的 Adj-RIB-Out，但只有 15 个 Peer 支持并启用 BMP。应区分：

- 设备能力不支持。
- 能力支持但未启用。
- Collector 中断。
- Peer 状态不允许采集。
- 采集数据过期。
- 解析失败。
- 数据源覆盖不足。

不能只显示“75% coverage”，还要解释余下 25% 的原因和风险。

### 17.2 不可观测资源的自动化降级

建议把变更策略划分为：

- Full Automation：控制面、设备、路由和流量证据均满足。
- Guarded Automation：缺少部分外部证据，但本地设备状态和容量护栏完整，只允许低风险操作。
- Manual Approval：关键 Peer/Provider 观测缺失，需要人工确认。
- Read Only：证据系统大面积失效，停止普通 TE 变更。
- Emergency Path：仅允许预授权的紧急安全动作，并在事后补充完整证据。

证据缺失应降低自动化权限，不应让控制器根据“没有看到成功”就继续增强或反复撤告。

## 18. 安全、隐私和审计

### 18.1 关联标识不是访问权限

即使拿到 Change ID 或 Trace ID，也不意味着可以读取整个变更证据图。应根据服务、租户、网络域和操作角色控制访问。

### 18.2 不要泄漏敏感配置

日志和 Trace 不要记录：

- 设备认证口令、Token、Private Key。
- 未脱敏的管理面凭证和完整配置 Secret。
- 无业务需要的用户标识或请求原文。
- 供应商合同中受限制的策略细节。
- 可用于攻击的内部管理地址和运维凭证。

Prefix、ASN、Peer 和 Provider 是网络敏感信息的一部分；按运维角色、审计目的和保留周期控制可见范围。

### 18.3 审计事件与性能 Trace 分开保留

审批、策略提交、紧急撤告、Fencing 拒绝和设备写入应进入不可变审计链；不能依赖可能采样、被截断或短期保留的 Trace 替代审计。

## 19. 测试与验证矩阵

| 层级 | 测试重点 | 验收要求 |
|---|---|---|
| Event Unit | Schema、ID、Revision、Epoch、Stage | 非法事件拒绝，重复事件幂等 |
| Timeline | 乱序、迟到、不同 Revision | 不跨版本错误关联 |
| Clock | 偏差、漂移、Clock Domain 不同 | 不输出伪精确耗时 |
| Trace | Context 传播、异步 Span Link | Trace 可关联但不替代 Change ID |
| Metrics | Histogram、Label 基数、聚合 | 不出现 Prefix/Trace ID 维度爆炸 |
| BMP | Adj-RIB-In/Loc-RIB/Adj-RIB-Out | 明确视图和能力覆盖 |
| gNMI | Sync、Timestamp、乱序、断流重连 | 初始同步与增量边界正确 |
| Collector | 丢包、积压、重复、解析失败 | Evidence Quality 正确降级 |
| SLO | Deadline、Unknown、Partial | 分子、分母和排除规则固定 |
| Fault Attribution | 注入各阶段故障 | 告警指向证据不足或具体责任阶段 |
| Production Drill | 真实变更窗口和回滚 | 具备端到端 Change Evidence Graph |

### 19.1 必须注入的故障

- Outbox 延迟或重复派发。
- Gateway 接受但设备配置应用失败。
- 配置读回成功但 Loc-RIB 不符合预期。
- Loc-RIB 成功但 Adj-RIB-Out 失败。
- BMP Stream 断开、初始同步不完整或消息乱序。
- gNMI Sync 未完成或 Notification 乱序。
- Collector 时钟偏差、源端时间戳缺失。
- 外部 Collector 之间路径视图不一致。
- 流量采集延迟、采样率变化、计数器 reset。
- Trace 被采样丢弃，但 Change Event 仍需完整。
- 迟到的旧 Revision 事件试图覆盖新的 Current State Projection。
- 多 Branch 部分成功，整体 Change 不应被错误标记为全成功。

## 20. 典型设计误区

| 误区 | 风险 | 正确方式 |
|---|---|---|
| 一个 Trace ID 贯穿数小时设备传播 | Trace 超长、异步链路断裂、采样不完整 | Change ID 持久化，异步 Span Link 关联 |
| RPC 200 就是 BGP 成功 | 混淆调用回执与设备/路由结果 | 多层状态分别验证 |
| BMP Collector 未看到路由就认定撤回 | 可能是 Peer/Collector/覆盖问题 | Evidence Unknown + 设备读回 |
| 用 ReceivedAt 代替 ObservedAt | 把网络/采集延迟误判为路由传播延迟 | 同时存三种时间 |
| 不同主机时间戳直接相减 | 时钟偏差生成负延迟或虚假低延迟 | Clock Domain + Error Bound |
| 只保存 p95 平均值 | 分布信息丢失，统计结果无意义 | Histogram 聚合原始观测 |
| Prefix/TraceID 直接做 Metric Label | 时序数量膨胀 | 高基数上下文放 Event/Log/Trace |
| 所有 Unknown 都算路由失败 | 把观测故障误报成网络故障 | 路由 SLI 和 Evidence Coverage 分开 |
| 端到端 P99 等于各阶段 P99 相加 | 统计相关性和样本集合不一致 | 直接计算 Change 级端到端样本 |
| BMP 只引用 RFC 7854 | 忽略 Loc-RIB、Adj-RIB-Out 和后续更新 | 同时核对 RFC 8671、9069、9736 |
| 遥测缺失时继续自动调优 | 无证据闭环仍叠加路由动作 | 降低自动化权限并 Hold |

## 21. 面试回答框架：如何设计 BGP 端到端可观测性

建议按以下顺序表达：

1. **先拆状态层：**Policy Commit、Command Admission、Device Readback、Loc-RIB、Adj-RIB-Out、External Visibility 和 Traffic Effect 独立建模。
2. **统一关联标识：**Change ID 是长期业务键；Policy Key/Revision/Epoch 保证状态版本；Command ID 和 Branch ID 关联设备/Peer 分支；Trace ID 只用于服务调用链。
3. **定义事件时间语义：**ObservedAt、ReceivedAt、ProcessedAt 分开记录，附 Source ID、Clock Domain 和误差上界。
4. **选择正确路由视图：**BMP Adj-RIB-In、Loc-RIB、Adj-RIB-Out 不混淆；设备支持能力与采集状态单独管理。
5. **构建 Evidence Graph：**保存每个设备、Peer、Collector 和流量分支的原始事实，当前状态是可重建的投影。
6. **设计 Metrics：**用低基数标签和 Histogram 计算阶段延迟；高基数上下文放事件和 Trace。
7. **定义分层 SLO：**提交、派发、设备、路由传播、外部可见性和业务效果各自定义 Deadline 与分母。
8. **区分 Unknown 和 Failed：**观测缺失不能断言路由不存在，但 Unknown 不能在 SLO 中自动算成功。
9. **建立故障归因矩阵：**从第一个偏离预期的证据节点定位责任阶段，并保留不确定性。
10. **进行端到端演练：**注入 Outbox、设备、BMP、gNMI、时钟和流量采集故障，证明看板与告警不会误导自动化系统。

面试回答的关键不是“接入了 Prometheus、Grafana、OpenTelemetry”，而是**每个成功结论对应哪条证据、证据的时间和范围是否可靠、不同系统如何关联、缺失数据如何影响自动化权限和 SLO**。

## 22. 设计自测

1. 一个 Change 下有 12 个 Device/Peer Branch，其中 10 个完成 Adj-RIB-Out 验证，1 个失败，1 个 BMP 不可用。整体 Change 应显示什么状态？
2. 控制面 Policy Commit 成功，但 Dispatcher 还没有发送命令。应该更新哪一层 SLI？
3. BMP Collector 没看到某个 Prefix，但设备 Post-policy Adj-RIB-Out 显示已宣告。你如何归因？
4. gNMI 的两个 Notification 时间戳较早的消息晚到。如何避免 Current State Projection 回退？
5. Device 时间比 Collector 慢 80ms，而测得的阶段延迟只有 40ms。能否报告该阶段耗时？需要哪些额外信息？
6. Trace 被 Head Sampling 丢弃，但 Change Event 已经提交。审计链是否完整？性能诊断还缺什么？
7. 为什么不能把每个 Prefix 和 Trace ID 都作为 Prometheus Label？
8. 如何定义 Evidence Coverage 的分母？不支持 BMP 的设备和 Collector 临时故障应如何分别呈现？
9. 为什么不能将每一阶段的 p99 相加作为端到端 p99？
10. 如何证明流量迁移是某次 BGP Policy Change 导致，而不是同期业务量变化、DNS 缓存或链路故障导致？

## 23. 参考标准与实现资料

- [RFC 7854 - BGP Monitoring Protocol](https://www.rfc-editor.org/rfc/rfc7854)：BMP 基础监控协议。
- [RFC 8671 - Support for Adj-RIB-Out in BMP](https://www.rfc-editor.org/rfc/rfc8671)：BMP 的 Adj-RIB-Out 监控扩展。
- [RFC 9069 - Support for Local RIB in BMP](https://www.rfc-editor.org/rfc/rfc9069)：BMP 的 Loc-RIB 监控扩展。
- [RFC 9736 - The BGP Monitoring Protocol (BMP) Peer Up Message Namespace](https://www.rfc-editor.org/rfc/rfc9736)：Peer Up Message 独立命名空间；更新 RFC 7854、8671、9069。
- [OpenConfig gNMI Specification](https://github.com/openconfig/reference/blob/master/rpc/gnmi/gnmi-specification.md)：Subscribe、Timestamp、sync_response 与更新顺序语义。
- [W3C Trace Context](https://www.w3.org/TR/trace-context/)：traceparent / tracestate 跨服务传播标准。
- [OpenTelemetry Trace API](https://opentelemetry.io/docs/specs/otel/trace/api/)：SpanContext 与跨进程 Trace Context。
- [Prometheus Histograms and Summaries](https://prometheus.io/docs/practices/histograms/)：Histogram 聚合、分位数计算与 Summary 的限制。
- [RFC 4271 - A Border Gateway Protocol 4 (BGP-4)](https://www.rfc-editor.org/rfc/rfc4271)：BGP 路由与 Loc-RIB 语义基础。

> **最终边界：**端到端可观测性不是把所有系统统一成一个时间戳或一个状态字段，而是保留可关联的业务身份、独立的版本序列、可信的来源时间、清晰的路由视图和分层的业务结果。只有这样，系统才能区分“没有执行”“已经执行但没有传播”“已经传播但没有流量效果”和“观测系统本身看不见”。