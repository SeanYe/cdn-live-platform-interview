# 第一百一十课：GSLB BGP 路由规模化运维：RIB 容量、更新扇出与性能治理

> **课程定位：**面向多 PoP、多上游和多路由实例的 CDN 网络，治理 BGP 路由规模增长、路径数量膨胀、策略计算、更新扇出、RIB/FIB 压力和大规模变更。第 85 课讨论 GSLB 系统整体容量，第 109 课讨论故障收敛与重启恢复；本课聚焦 BGP 路由处理流水线在正常运行、策略变更和路由 churn 下的规模化性能。

> **实现边界：**Update Group、Subgroup、FIB Pending、Update Delay 等属于具体路由实现的能力或行为，不是所有 BGP Speaker 都保证相同的协议语义。课程中涉及 FRR 的实现细节时，应以实际部署版本的官方文档为准。

## 1. 学习目标与问题边界

完成本课后，应能够：

- 用路由数量、路径数量、邻居数量、更新速率和属性变化刻画 BGP 工作负载。
- 区分 Adj-RIB-In、Loc-RIB、Adj-RIB-Out、RIB 与 FIB 的资源消耗和数据流。
- 识别每前缀多路径、Add-Path、Route Reflector 和出站策略差异导致的状态与更新放大。
- 解释 Update Group / Subgroup 如何减少重复编码和更新发送成本，以及为什么出站策略差异会降低分组效果。
- 区分 Route Refresh、Enhanced Route Refresh、Inbound Soft Reconfiguration 与 ORF。
- 评估 ADD-PATH 带来的路径可见性收益、内存/带宽成本和风险边界。
- 设计 RIB/FIB 性能观测、BMP 采集隔离、路由更新限速和控制面背压。
- 建立覆盖全表加载、增量更新、Peer Flap、策略刷新、路径变更和批量撤告的测试模型。
- 设计 Go 侧批量变更规划，按对象键、版本和属性指纹进行合并与有界分批。
- 将路由器稳定容量、故障承接余量和业务 SLO 纳入规模化运维门槛。

本课不再讲 BGP 的基础路径选择算法，也不实现路由器内部的 RIB/FIB。目标是理解路由规模如何转化为 CPU、内存、队列、网络和转发硬件压力，并设计可操作的治理手段。

## 2. BGP 规模不能只用前缀数量衡量

### 2.1 六个基本维度

至少需要区分：

1. **Unique Prefixes：**唯一前缀数量，按 IPv4/IPv6 和 AFI/SAFI 分开统计。
2. **Path Cardinality：**同一个前缀在不同 Peer、路径来源和 Path Identifier 下的路径数量。
3. **Peer Cardinality：**BGP 邻居、RR Client、Transit、Peer、Customer、Route Server 和内部 Speaker 数量。
4. **Policy Fanout：**不同 Peer 使用的 Import/Export Policy、Route Map、Community 处理和属性改写组合。
5. **Update Churn：**单位时间新增、替换、撤回和重新计算的路由数量。
6. **FIB Programming Rate：**从 Loc-RIB 变化到硬件或内核 FIB 安装/删除的吞吐与延迟。

同样是 100 万个唯一前缀，若每个前缀只有一个路径、Peer 很少、策略高度共享，和每个前缀有多个候选路径、多个 Peer、不同策略并频繁抖动，资源成本可能完全不同。

### 2.2 路由数量与路径数量是不同概念

示例：

- 100 万个 Unique Prefix，每个前缀平均 1.2 条路径，约 120 万条 path entries。
- 同样的前缀数量，若启用了多路径接收，平均每前缀 4 条路径，就会有约 400 万条 path entries。
- 若在多个 VRF、AFI/SAFI 和 Peer 视图分别保存状态，还需额外考虑实例和副本数量。

这些只是说明计数关系的例子，不是内存估算。不同实现对前缀树、Path、Path Attribute、字符串、索引、引用计数和 Adj-RIB 存储方式不同，不能用一个固定的 bytes-per-prefix 常数推导所有设备的真实内存。

### 2.3 路由状态副本

需要识别哪些状态在设备内部被保留：

- 接收的路径与策略处理后的路径。
- 每个 Peer 的 Adj-RIB-In 或等价输入状态。
- 全局/VRF 的 Loc-RIB。
- 每个 Peer 的 Adj-RIB-Out 或等价导出状态。
- 多路径、备选路径、路由反射和策略计算缓存。
- RIB 到 FIB 的待安装队列与硬件状态。

某些功能会为了查询、策略重评或可观测性保留额外副本。打开某个“方便排障”的配置项前，必须量化它增加的状态和更新成本。

## 3. 路由处理流水线与性能瓶颈

### 3.1 从 UPDATE 到 FIB

一个外部路由更新可能经历：

1. TCP/BGP 报文读取和解码。
2. NLRI、Path Attribute 和 capability 相关字段解析。
3. Peer 级 Import Policy 与过滤。
4. Adj-RIB-In 或实现内部输入状态更新。
5. Next Hop 可达性与递归解析。
6. Best Path / Multipath 决策。
7. Loc-RIB 状态更新。
8. Route Reflection 或其他内部传播。
9. 每个出站 Peer 的 Export Policy。
10. UPDATE 消息构造、属性共享/编码和发送队列。
11. Zebra/内核/ASIC FIB 编程。
12. BMP、日志、指标和控制器事件消费。

各实现可以融合、缓存或并行处理其中某些步骤，但性能分析应保留这些逻辑阶段，便于把延迟归因到正确的环节。

### 3.2 关键延迟

建议分别观察：

- UPDATE 从 Socket 到解析完成。
- Import Policy 执行与输入状态写入。
- Best Path 重新计算。
- Loc-RIB 变更到 FIB 提交。
- Loc-RIB 变更到 Adj-RIB-Out 生成。
- UPDATE 排队到实际发送。
- BMP 事件生成到 Collector 消费。
- 控制器事件观察到设备实际状态的延迟。

不能只看 Peer 是否 Established，也不能只看 BGP UPDATE 的收发字节。一个设备可能协议处理很快，但 FIB 编程严重积压；也可能本地 RIB 正常，出站策略导致某些 Peer 的更新持续排队。

## 4. 路由更新负载模型

### 4.1 计数模型

对一个观察窗口 T，可以统计：

- N_add：新安装路径数量。
- N_replace：属性或下一跳变化的路径替换数量。
- N_withdraw：撤回路径数量。
- N_refresh：Route Refresh 触发的重公告路径数量。
- N_policy：策略变化导致重新评估的路径数量。
- N_fib：要求安装/删除的 FIB 项数量。
- N_export：各 Peer 实际需要生成的导出路径数量。

平均更新速率可表示为：

\[
R_{update}=\frac{N_{add}+N_{replace}+N_{withdraw}+N_{refresh}+N_{policy}}{T}
\]

但仅统计路由条数仍然不够。路径属性长度、共享属性比例、Peer 扇出、消息打包效率和 FIB 操作成本都会改变实际负载。

### 4.2 更新成本不是线性等价

以下变化的成本不同：

- 单个前缀属性变更，只影响一个 Prefix。
- 一个 Route Map 变更，可能触发大量前缀重新评估。
- 一个 Peer 重新建立 Session，可能触发该 AFI/SAFI 全量路由同步。
- 一次 Route Refresh，可能触发发送方重新公告一大批路由。
- 多个上游同时恢复，可能让 RIB、FIB、BMP 和控制器队列同时升高。
- Add-Path 增加每个前缀的路径数，会改变接收、存储、选择和传播规模。

容量测试应对上述事件分别建模，不能用稳定期的平均 UPDATE/s 直接预测路由刷新或故障恢复峰值。

### 4.3 路由 churn 与控制面稳定性

路由 churn 可能来自：
- 链路与 Peer 频繁 Up/Down。
- Next Hop 可达性反复变化。
- 路由策略频繁改动。
- MED、Local Preference 或 Community 变化。
- 自动化控制器连续更新路由属性。
- 多路径反复进入/退出候选集。
- 外部网络不稳定导致路径持续替换。

持续 churn 会消耗解析、策略、Best Path、FIB、UPDATE 编码和监控系统资源。路由变化频率本身应成为 SLI，并设置告警和变更速率预算。

## 5. Update Group / Subgroup：减少重复的出站工作

### 5.1 基本机制

为不同 Peer 生成 UPDATE 时，如果它们的出站策略、路径属性和地址族等条件等价，路由实现可以把这些 Peer 归入同一个 Update Group 或 Subgroup，尽量共享路由决策、属性处理和 UPDATE 编码结果。

这能减少：
- 相同路径被重复做出站处理。
- 相同 UPDATE 被重复编码。
- 相同内容被多次构造。
- 部分邻居更新中的 CPU 和内存压力。

它是路由实现内部的性能优化机制，不是 BGP 对端必须支持的独立协议能力。

### 5.2 策略差异会拆分分组

如果 Peer 使用不同的：
- Prefix Filter。
- Route Map。
- Community Add/Remove。
- Next Hop Self。
- Local-AS 或 AS_PATH 改写。
- Maximum Prefix Out。
- AFI/SAFI 和发送能力。

这些差异可能需要独立的 Update Group/Subgroup，降低共享效果。

FRR 的运行状态会展示 Update Group、Subgroup 和 Packet Queue；官方文档还提供 coalesce-time，允许在一定时间窗口内等待更多 Peer 归入同一 Update Group。FRR 文档明确指出，某些 Peer 级设置（例如 maximum-prefix-out）会创建单独的出站 Update Group。

### 5.3 如何治理 Group Fragmentation

- 先识别是否真的需要每个 Peer 独立的出站策略。
- 将相同的策略编译成共享、可复用的策略对象。
- 避免为没有实际业务差异的 Peer 添加无效的属性改写。
- 观测 Update Group 数量、每组 Peer 数、Subgroup 数和 Packet Queue。
- 在策略变更前估算会拆分多少 Group，以及 UPDATE 编码和发送成本。
- 对不同运营商必须保留的社区差异，不要为了分组数量强行合并。

不要把 Peer 数量等同于 Update Group 数量；实际关系取决于实现和策略等价性。也不要把 Update Group 视为可以无限减少所有出站工作，发送队列、socket 和链路带宽仍然受每个 Peer 影响。

## 6. 路由策略计算的成本治理

### 6.1 策略复杂度

策略计算成本通常与以下因素有关：
- Prefix List 条目规模与查找方式。
- Route Map 的规则数量与匹配顺序。
- AS_PATH 正则表达式的复杂度。
- Community/Extended Community/Large Community 匹配与改写。
- Next Hop、Local Preference、MED 和其他属性的条件分支。
- 每条路由要经过的策略链长度。
- 每个 Peer 的策略差异与重新评估范围。

### 6.2 减少不必要的策略重算

- 避免修改一个共享策略后，触发所有 Peer 和所有 AFI/SAFI 无差别重算。
- 把策略版本和作用范围显式化，尽可能做影响面分析。
- 优先用结构清晰的 Prefix List/集合匹配，避免不必要的复杂字符串规则。
- 对大规模策略替换先评估受影响的前缀和 Peer，再灰度应用。
- 对策略编译结果做静态缓存，但要按版本和作用域失效缓存。
- 监控策略修改后的 CPU、路由更新数、Group Fragmentation 和收敛时间。

不要仅因某个正则表达式“看起来短”就假设其执行成本低；需要针对实现、数据规模和匹配分布压测。

### 6.3 Maximum Prefix 不是精细过滤策略

Maximum Prefix 常用于限制某个邻居向本地发送的前缀数量，作为邻接级异常保护。阈值触发后的行为可能是告警、拒绝或重置 Session，具体取决于实现和配置。

FRR 文档说明，超过配置上限可能销毁 BGP Session，并建议通常优先使用更精细的 Prefix List 限制不需要接收的路由。

合理分工：
- Prefix Filter：精确约束允许接收的路由。
- Maximum Prefix：保护设备免受意外路由数量暴涨。
- Alert Threshold：在接近阈值时提前发现增长，不等到硬阈值触发。
- Route Inventory：解释新增前缀来自哪个 Peer、业务和策略变更。

不能把 Maximum Prefix 配得过低，让正常路由增长导致邻接断开；也不能把它设得过高而失去保护作用。

## 7. Inbound Soft Reconfiguration 与 Route Refresh

### 7.1 Inbound Soft Reconfiguration

开启 Inbound Soft Reconfiguration 后，设备可能保存从邻居收到的原始路由信息，包括后来被 Import Policy 拒绝的路由。修改入站策略后，可以使用保存的原始路由重新评估，而不必让邻居重新发送全部路由。

代价是额外的 Adj-RIB-In 内存和索引状态。FRR 文档明确说明，该功能会为邻居保留额外的 Adj-RIB-In 表，使用更多内存。

### 7.2 Route Refresh（RFC 2918）

若双方协商 Route Refresh Capability，接收方可以请求对端重新发送指定 AFI/SAFI 的路由。这样可以在不重置 BGP Session 的情况下重新评估入站策略。

与 Soft Reconfiguration 的差异：
- Route Refresh：要求发送端重新公告路由，带来一次更新发送和接收处理峰值。
- Soft Reconfiguration：本地保存原始输入状态，减少刷新对端的需要，但占用额外内存。
- 两者不是同一个功能，也不是所有设备默认以相同方式启用。

### 7.3 选择依据

优先评估：
- 对端是否支持 Route Refresh。
- 当前设备是否能稳定处理全量重新公告。
- Adj-RIB-In 内存余量是否足够。
- 策略变更是否只影响有限前缀。
- 是否需要统计过滤前的接收数量。
- 是否有明确的维护窗口与速率控制。

不能为了避免 Route Refresh 峰值就无差别开启所有 Peer 的 Soft Reconfiguration；也不能在设备 CPU 已经接近饱和时同时刷新多个全表邻居。

## 8. Enhanced Route Refresh：让刷新边界可观察

RFC 7313 在普通 Route Refresh 基础上增加刷新开始和结束的标记：

- BoRR：Begin of Route Refresh，标记刷新开始。
- EoRR：End of Route Refresh，标记完整重公告结束。

它可以帮助接收方识别刷新过程中收到的路由更新与刷新前状态之间的边界，辅助非中断的 RIB 一致性校验。

运维时应：
- 核验双方是否协商 Enhanced Route Refresh Capability。
- 记录 BoRR、EoRR 的时间、AFI/SAFI 和刷新范围。
- 监测刷新持续时间、更新数和刷新期间 stale 状态。
- 在 EoRR 到达前，不应把局部更新完成误判为整个刷新已结束。
- 若 EoRR 超时或缺失，按设备版本、GR stale path 计时器和恢复流程处理。

Enhanced Route Refresh 不是减少刷新数据量的压缩协议，也不能自动避免一次大规模 UPDATE 造成的 CPU/带宽峰值。

## 9. ORF：由接收方请求发送方减少无用更新

### 9.1 Outbound Route Filtering

RFC 5291 定义 Outbound Route Filtering（ORF），让 BGP Speaker 可以向邻居发送一组过滤条件，由邻居在本地出站策略之外应用这些过滤条件，减少不需要的路由更新。

其意义在于：
- 过滤条件可以由接收方提出。
- 发送方可以避免生成和传输一部分接收方最终会丢弃的路由。
- ORF 可结合 Route Refresh，使过滤条件变更后重新发送符合条件的路由。

### 9.2 ORF 的适用边界

- 必须确认双方支持相应 ORF 类型并完成 Capability 协商。
- ORF 类型、AFI/SAFI、Add/Remove 操作和匹配规则必须一致。
- 接收方不能假设所有 Provider/Peer 都支持 ORF。
- ORF 只约束对应邻居和对应路由方向，不会替代本地 Import/Export Policy。
- 不能把 ORF 当成网络安全授权的唯一来源。

对运营商和大型 Route Server，先核验实际支持的 ORF Type、部署行为和操作流程，再决定是否启用。

## 10. ADD-PATH：多路径信息与规模成本的权衡

### 10.1 为什么需要 ADD-PATH

普通 BGP 对同一 NLRI 通常只向邻居公告选定的一条路径。RFC 7911 定义 ADD-PATH，允许在同一前缀下公告多条路径，并为每条路径附带 Path Identifier。

ADD-PATH 不是只在一端打开的本地配置。按 RFC 7911，能力按 AFI/SAFI 协商：发送方必须声明自己可以发送多路径，且必须收到对端可接收多路径的能力，才可按 Prefix + Path Identifier 的组合处理多条路径。Path Identifier 由发送方本地分配，不是全网稳定的路径身份；撤回和更新必须使用对应会话中协商的 ADD-PATH 编码与标识。

它能帮助：
- 减轻 Route Reflector 场景中的路径隐藏。
- 向下游提供多个候选路径。
- 为快速切换和多路径选择提供信息。
- 在特定网络中缓解持续路由振荡或改善选路。

### 10.2 路径规模会被放大

启用 ADD-PATH 后，必须考虑：
- 每个前缀平均公告路径数。
- Path Identifier 和路径属性状态。
- 发送端和接收端的 RIB 内存。
- 每个 Peer 的出站路径数量。
- 更新和撤回时对路径标识的处理。
- Route Reflector、下游节点和 BMP Collector 的规模。
- GR/重启时 Path Identifier 的恢复与转发连续性。

RFC 7911 的安全考虑明确指出，大量额外路径可能耗尽内存或导致网络不稳定。

### 10.3 选择性启用

建议：
- 按具体 AFI/SAFI、RR 层级和应用场景启用。
- 使用 Best-N、Best-Path-per-AS 等经过验证的路径选择方式，而不是无差别传播所有路径。
- 配置接收路径数量限制，并验证双方能力。
- 比较启用前后的 RIB Path Count、内存、更新速率和故障收敛。
- 如果只是为了缓解某一条路径隐藏问题，应先确认更小范围的替代架构。

ADD-PATH 是以资源换取路径可见性，不应成为所有邻居、所有前缀默认开启的选项。

## 11. Route Reflector 的规模与路径传播

### 11.1 RR 的容量维度

RR 不能只看 Client 数量，还要考虑：
- Client 数量与分布。
- 每个 Client 发送的 Prefix/Path 数量。
- 每前缀候选路径数量。
- RR 的 Loc-RIB 与 Adj-RIB-Out 状态。
- ADD-PATH / Best-N 路径传播。
- Policy、Community 和 Next Hop 处理。
- Client Up/Down 和全量重同步事件。
- RR 更新发送队列与下游设备承载能力。

### 11.2 RR 层级和故障域

可根据规模拆分：
- 区域 RR：服务某个区域或一组 PoP。
- 核心 RR：连接区域 RR 或特定网络域。
- 独立地址族或业务 VRF：在有充分理由时隔离状态和故障影响。

分层 RR 能减少部分节点的邻接规模，但也会增加传播层数和端到端收敛延迟。部署时需要验证路径属性、Cluster ID、Originator ID、冗余关系和路由环路防护。

### 11.3 路径隐藏与 ADD-PATH

RR 只传播其选出的路径时，可能让下游看不到其他可用候选路径。ADD-PATH 可在支持的 AFI/SAFI 上向下游发送多条路径，但会增加状态和更新负担。

应以具体的路径隐藏故障、下游切换目标和容量基准来决定是否启用，而不是只因为网络已经使用 RR 就一律开启。

## 12. FIB 编程：RIB 收敛不等于数据面完成

### 12.1 RIB/FIB 的不同瓶颈

- RIB：内存数据结构、路径属性和 Best Path 计算。
- FIB：内核路由表、硬件表项、Next Hop Group、ECMP 和资源编程。
- 邻居导出：属性改写、UPDATE 构造、发送队列与链路带宽。

某些路由在 Loc-RIB 中已经成为 Best Path，但 FIB 编程仍在队列中；某些路由已经写入 FIB，但相关 Peer 的导出更新还未发送。

### 12.2 FIB Pending 抑制公告

部分路由实现支持在确认 FIB 安装成功后再公告对应路由。FRR 文档提供 bgp suppress-fib-pending 能力，并支持在 FIB 确认后使用可配置的短时间窗口批量公告，以减少频繁 UPDATE。

这类功能的代价是可能增加对外公告延迟。要根据业务对收敛延迟和数据面正确性的要求进行测试，不能假设所有平台都支持相同的 FIB 回执语义。

### 12.3 FIB 瓶颈指标

- Loc-RIB 与 FIB 项数的差异。
- FIB Pending 数量和最长等待时间。
- Next Hop Group 创建与更新速率。
- ASIC/内核表项利用率和失败计数。
- ECMP Group 规模与硬件资源占用。
- FIB 事件到实际流量生效的延迟。

若 FIB 已接近硬件上限，继续增加 RIB 候选路径和 Add-Path 可能只增加控制面成本，而不会带来可用的转发能力。

## 13. BMP 与 Telemetry 的规模治理

### 13.1 观测也会消费路由资源

BMP、gRPC Watch、日志和指标系统会对设备和采集平台产生额外负担：
- 每次路由变化产生事件和消息。
- 多个 Collector 订阅相同路由视图，放大复制和传输。
- 全量同步会带来瞬时内存、网络和处理压力。
- 高基数标签会把存储成本放大。
- 解析和索引原始 UPDATE 会消耗 CPU 与磁盘。

### 13.2 分层采集

建议区分：
- 设备自身的实时关键指标。
- BMP 的 Peer/RIB 状态流。
- 外部 Route Collector 的互联网视角。
- 业务请求和 RUM 的实际 PoP 命中。
- 面向长期分析的聚合数据。

不必让每个业务控制器都订阅全量路由变化。将路由采集、规范化、分发和消费分离，并对每个租户或服务只提供必要的视图。

### 13.3 低基数与原始证据

Prometheus 指标标签不要使用完整 Prefix、Path Identifier、AS_PATH 字符串或请求 ID 作为无界标签。原始路由事件应存储在适合检索的日志/事件系统中，指标只表达聚合状态。

在压缩和采样原始路由事件时，要保留安全与审计要求涉及的关键事件，例如自有前缀 Origin 变化、非授权更具体公告、Peer Down、路由数量突增和策略版本变更。

## 14. Go 控制器的背压与批量变更治理

### 14.1 控制器不能追随每一条中间状态

当某个前缀在短时间内连续收到多次目标变更时，控制器若把每个历史动作都排队执行，会产生不必要的路由更新。

对相同对象，在业务允许的前提下，可以按版本合并为最新期望状态：
- 同一对象的旧版本可以被新版本覆盖。
- 相同版本且内容相同的重复命令可以去重。
- 相同版本但动作或属性不同，必须报告冲突，不能任意选择。
- 不同 Peer、AFI/SAFI、PoP 或服务作用域不能混为同一个对象。

注意：这是**期望状态合并**，不是任意丢弃 BGP UPDATE。不能对来自外部 Peer 的路由协议事件做“最新事件覆盖全部历史”处理，否则可能丢失必须应用的路径变化。

### 14.2 有界并发与分批

- 为每个设备/Peer 限制并发变更数。
- 按前缀数量、属性大小和估算操作成本形成批次。
- 批次之间检查 RIB/FIB、更新队列和真实流量。
- 观察到 Peer OutQ、FIB Pending 或控制器事件延迟升高时暂停扩大变更。
- 失败后先读取设备状态，再决定补偿或重试。
- 将限速和批次规模配置纳入策略版本与审计。

### 14.3 关键保护

- 队列满时不能静默丢弃安全关键动作。
- 同一对象不同版本必须有单调顺序。
- Withdraw 不应被较旧 Advertise 覆盖。
- 多控制器写入仍需第 108 课中的单写者与 Fencing。
- 背压应反馈给上游任务发起方，不能只在内部无限堆积。
- 变更速率预算不能阻塞紧急故障撤告；应设计独立的高优先级安全通道和配额。

## 15. 容量规划：建立控制面性能包络

### 15.1 必需输入

- IPv4/IPv6 的 Prefix Count。
- 每前缀 Path Count 分布，而非只有平均值。
- Peer 数量、类型和每个 Peer 的路由规模。
- Update Group/Subgroup 数量及每组 Peer 分布。
- 路由策略数量、复杂度和策略作用范围。
- 稳态 UPDATE/s、峰值 UPDATE/s、Withdraw/s。
- Route Refresh、Peer Restart 和全表重同步频率。
- FIB 表项容量、Next Hop Group 容量与编程吞吐。
- BMP/Telemetry 订阅数量、事件速率和 Collector 处理能力。

### 15.2 资源预算

至少分别预算：
- BGP 进程常驻内存和峰值内存。
- RIB/Path/Attribute 状态。
- CPU：解析、策略、Best Path、编码、FIB 管理和 GC。
- 进程文件描述符、TCP Socket 和 Peer 数量。
- UPDATE 接收/发送队列与控制器任务队列。
- FIB 硬件表项与 Next Hop Group。
- BMP/Telemetry 输出带宽和 Collector 存储。
- 故障切换与全量刷新时的瞬时余量。

不应使用一个 CPU 百分比作为唯一容量阈值。控制面可能 CPU 尚可但 FIB 先耗尽；也可能 RIB 充足但出站队列已持续积压。

### 15.3 稳定容量与峰值容量

稳定容量是在目标 SLO、合理内存余量和故障场景约束下，可持续承载的路由规模和变化速率。

峰值能力则要考虑：
- Peer 同时恢复。
- 全量 Route Refresh。
- 策略变更触发大范围重新评估。
- 上游路由表突增。
- 多 PoP 同时进行维护。
- 大量前缀 Withdraw 与新路径插入。

容量设计必须为最坏的已知操作窗口留出余量，而不是用平均日常数据占满路由器。

## 16. BGP 规模压测：场景要对应运维事件

| 场景 | 输入形态 | 主要观察 |
|---|---|---|
| 稳态全表 | 固定前缀、路径和 Peer 数 | 常驻内存、CPU、RIB/FIB 和更新延迟 |
| Peer 扇出 | 同样路由分发到更多 Peer | Update Group、Subgroup、编码和 OutQ |
| 策略差异 | 不同 Peer 应用不同 Export Policy | Group Fragmentation、CPU 和发送速率 |
| Route Refresh | 单 Peer 与多 Peer 分批刷新 | BoRR/EoRR、UPDATE 峰值、内存与 CPU |
| Enhanced Route Refresh | 支持 BoRR/EoRR 的完整刷新 | 刷新边界、stale 状态和完整性 |
| Inbound Soft Reconfiguration | 开启/关闭输入路由保留 | 内存增长、策略重新评估耗时 |
| ORF | 更新过滤条件后刷新路由 | 发送端更新量和接收端处理量变化 |
| ADD-PATH | 不同每前缀路径上限 | 路径数量、内存、UPDATE/s、FIB 和收敛 |
| RR 重同步 | 大量 Client 同时重建 | 路由计算、更新扇出和下游排队 |
| FIB 压测 | 批量新增/撤回前缀和 Next Hop | FIB Pending、安装速率与失败率 |
| Route Churn | 随机和热点前缀持续变更 | CPU、队列、Route Flap 和 P99 |
| BMP 全量同步 | 多 Collector 同时订阅 | 设备资源、网络带宽和采集延迟 |
| 设备故障切换 | 单路由器或单 Peer 故障 | 备用设备承载、更新峰值和真实流量 |

### 16.1 开环和闭环

路由压测要避免只用“等待上一批完成再发送下一批”的闭环流量生成器，否则系统变慢后，输入速率也会自动下降，掩盖真实的积压和过载。

建议同时建立：
- 按固定速率输入的开环路由事件。
- 按真实 Peer 变化规律回放的流量。
- 全表同步与增量更新混合场景。
- 控制器与 BMP Collector 同时工作的端到端场景。

### 16.2 验收不能只看吞吐

记录：
- P50/P95/P99 路由处理时延。
- UPDATE 入站/出站速率和队列长度。
- RIB/FIB 安装完成时间。
- 内存常驻、峰值和回落速度。
- CPU 利用率、调度延迟与进程重启。
- Peer Reset、Notification 和错误计数。
- 真实路由可见性与业务 SLO。
- 在停止输入后，队列排空所需时间。

## 17. 性能优化顺序：先缩小工作量，再提高吞吐

推荐优先级：

1. **减少无用路由：**精确 Import/Export Filter、必要时使用 ORF。
2. **减少不必要路径：**谨慎启用 ADD-PATH，控制每前缀路径数量。
3. **减少策略差异：**共享等价出站策略，降低 Update Group Fragmentation。
4. **减少不必要重算：**控制策略变更范围和 Route Refresh 批次。
5. **减少重复控制器命令：**按对象键和版本合并期望状态，批量下发。
6. **保护 FIB：**评估 FIB Pending、设备硬件容量和 Next Hop Group。
7. **保护观测链路：**限制不必要的全量订阅，隔离 BMP 和控制操作。
8. **最后才是加资源：**CPU、内存、文件描述符、设备和 Collector 扩容必须有压测依据。

单纯提高 UPDATE 发送速率或增加 CPU，不一定能解决策略分组、FIB 资源和下游设备处理瓶颈。

## 18. Go 侧变更合并与批次规划示例

下面的代码是路由控制器的**期望状态批次规划器**，不是 BGP UPDATE 合并器，也不会直接调用路由器。

约束：
- Key 必须包含 service、AFI/SAFI、Prefix、PoP 和 Peer Scope。
- 同一 Key 只保留最高版本的目标状态。
- 同一版本、同一动作、同一属性指纹的重复请求可以去重。
- 同一版本却有不同动作或属性指纹时，返回冲突。
- 输出顺序确定，并按最大批次大小切分，便于审计与重放。

~~~go
package batchplan

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

type Action uint8

const (
	Advertise Action = iota + 1
	Withdraw
)

type Change struct {
	// Key includes service, AFI/SAFI, prefix, PoP and peer scope.
	Key string
	Version uint64
	Action Action
	// Fingerprint covers all route attributes relevant to this desired state.
	Fingerprint string
}

func CoalesceAndBatch(input []Change, maxBatch int) ([][]Change, error) {
	if maxBatch <= 0 {
		return nil, errors.New("maxBatch must be positive")
	}

	latest := make(map[string]Change, len(input))
	for _, next := range input {
		if strings.TrimSpace(next.Key) == "" {
			return nil, errors.New("change key is required")
		}
		if next.Version == 0 {
			return nil, fmt.Errorf("version is required for key %q", next.Key)
		}
		if next.Action != Advertise && next.Action != Withdraw {
			return nil, fmt.Errorf("unsupported action for key %q", next.Key)
		}
		if next.Action == Advertise && strings.TrimSpace(next.Fingerprint) == "" {
			return nil, fmt.Errorf("advertise fingerprint is required for key %q", next.Key)
		}

		current, exists := latest[next.Key]
		if !exists || next.Version > current.Version {
			latest[next.Key] = next
			continue
		}
		if next.Version < current.Version {
			continue
		}
		if next.Action != current.Action || next.Fingerprint != current.Fingerprint {
			return nil, fmt.Errorf(
				"conflicting desired states at version %d for key %q",
				next.Version, next.Key,
			)
		}
		// An exact duplicate at the same version is idempotently collapsed.
	}

	keys := make([]string, 0, len(latest))
	for key := range latest {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	batches := make([][]Change, 0, (len(keys)+maxBatch-1)/maxBatch)
	for start := 0; start < len(keys); start += maxBatch {
		end := start + maxBatch
		if end > len(keys) {
			end = len(keys)
		}
		batch := make([]Change, 0, end-start)
		for _, key := range keys[start:end] {
			batch = append(batch, latest[key])
		}
		batches = append(batches, batch)
	}
	return batches, nil
}
~~~

### 18.1 代码边界

- Fingerprint 必须覆盖 Next Hop、Origin、Community、MED、策略版本及其他会影响路由行为的属性；不能只用 Prefix 计算。
- Withdraw 作为最新目标状态可以覆盖旧 Advertise；反向情况同理，但必须遵守版本顺序。
- 该函数合并的是控制面目标，不允许用来压缩或丢弃从外部 Peer 接收到的 BGP 协议更新。
- 批次大小只限制对象数量，不代表每批字节数和设备操作成本相同；生产实现还需加入估算字节数、Peer 成本和设备并发预算。
- 批次执行要逐项记录回执，并按第 108 课的超时未知语义回读设备状态。
- 紧急撤告必须拥有高优先级通道，不能被普通策略发布队列无限阻塞。

## 19. 测试矩阵与验收

| 类别 | 测试场景 | 预期结果 |
|---|---|---|
| 规模计数 | Unique Prefix 与 Path Count 不同 | 分别统计，不用前缀数代替路径数 |
| Update Group | Peer 出站策略相同 | 验证实现是否可共享更新处理 |
| Update Group | Peer 级属性差异 | 观察 Group/Subgroup 拆分和队列 |
| 策略计算 | Route Map 大范围变更 | 精确记录重新评估范围和耗时 |
| Max-Prefix | 接近告警阈值 | 提前告警，不等待邻居断开 |
| Soft Reconfiguration | 开启输入路由保留 | 记录 Adj-RIB-In 额外内存成本 |
| Route Refresh | 单 Peer 刷新 | 测量刷新时间和 UPDATE 峰值 |
| Route Refresh | 多 Peer 同时刷新 | 触发限流/批次调度，避免路由风暴 |
| Enhanced Refresh | BoRR/EoRR 完整往返 | 正确判断刷新边界 |
| Enhanced Refresh | EoRR 缺失 | 保留 Unknown/Stale，不提前宣告完成 |
| ORF | 双方 Capability 不匹配 | 明确降级，不假设过滤已生效 |
| ADD-PATH | 每前缀多条路径 | 统计内存、UPDATE、Path ID 和 FIB 影响 |
| RR | 大量 Client 同时恢复 | 验证扇出、队列和下游处理能力 |
| FIB | RIB 更新快于 FIB 安装 | 检测 Pending，不误报数据面完成 |
| BMP | 多 Collector 全量订阅 | 评估采集带宽、事件延迟和设备资源 |
| 控制器 | 同 Key 多版本连续变化 | 只保留最新期望状态 |
| 控制器 | 同 Key 同版本属性冲突 | 拒绝合并并报错 |
| 控制器 | 多 Peer/PoP 作用域不同 | 不跨对象合并 |
| 背压 | 队列达到上限 | 明确拒绝/暂停并反馈，不静默丢动作 |
| 故障恢复 | 多 Peer 同时重同步 | 监控 CPU、FIB、UPDATE 和实际流量 |
| 长时间运行 | 持续路由 churn 后停止输入 | 队列能够排空，内存回落到合理范围 |

### 19.1 验证层级

- 文档与模型检查：核对术语、状态和容量口径。
- 单元测试：验证批次规划、版本比较和冲突检测。
- 模拟路由器测试：检查 Route Refresh、ORF、ADD-PATH、Update Group 和 FIB 队列行为。
- 设备集成测试：在指定 FRR/GoBGP 版本和配置上核验真实能力。
- 多设备网络测试：覆盖 RR、Peer、上游和故障场景。
- 生产验证：通过变更审批、灰度和真实用户指标观察效果。

单元测试通过并不代表真实 BGP UPDATE 性能通过；在模拟设备上通过也不代表硬件 FIB、上游和多运营商路径已验证。

## 20. 面试设计题：设计百万级前缀规模的 CDN BGP 控制面

某 CDN 有多个 PoP、多个 Transit Provider、若干 Route Reflector 和大量 Edge 服务前缀。日常路由稳定，但遇到全表刷新、Peer 同时恢复和策略更新时，设备 CPU 与 FIB Pending 急剧上升，部分邻居 OutQ 持续积压。

请回答：

1. 为什么不能只根据 Unique Prefix 数估计 BGP 设备容量？
2. 如何拆分 Adj-RIB-In、Loc-RIB、Adj-RIB-Out、Path Count 和 FIB 的资源预算？
3. Update Group 为什么可能减少重复处理，哪些策略差异会导致分组碎片化？
4. Route Refresh 与 Inbound Soft Reconfiguration 的内存/CPU 取舍是什么？
5. Enhanced Route Refresh 的 BoRR/EoRR 能帮助解决什么一致性问题？
6. ORF 如何减少不必要的路由传输，为什么不能假设所有上游都支持？
7. ADD-PATH 如何缓解路径隐藏，为什么它也可能导致内存和更新放大？
8. Route Reflector 如何分层、扩容和隔离故障域？
9. 如何区分 Loc-RIB 完成、FIB 安装、邻居导出和真实用户流量生效？
10. 如何对 Route Refresh、Peer Flap、策略重算和批量 Withdraw 做容量压测？
11. Go 控制器如何合并重复目标、控制并发、设置背压和保留紧急撤告通道？
12. 设备 CPU 不高但 OutQ/FIB Pending 持续增长时，如何判断瓶颈？

优秀答案应体现：**路由规模由前缀、路径、邻居、策略和更新变化共同决定；先减少无用路由与无效计算，再优化共享和批处理；所有规模优化都必须以 RIB/FIB 正确性、上游传播和真实业务 SLO 验收。**

## 21. 设计验收清单

- [ ] 能区分 Unique Prefix、Path Count、Peer Count、Update Churn 和 FIB Programming Rate。
- [ ] 能画出 UPDATE 到 Loc-RIB、FIB 和 Adj-RIB-Out 的逻辑处理链路。
- [ ] 能解释 Update Group/Subgroup 与策略等价性的关系。
- [ ] 能识别策略变更、Route Refresh、Peer Flap 和 ADD-PATH 的不同资源成本。
- [ ] 能解释 Inbound Soft Reconfiguration 为什么占用额外 Adj-RIB-In 内存。
- [ ] 能区分 Route Refresh、Enhanced Route Refresh、ORF 和 ADD-PATH 的用途。
- [ ] 能说明 BoRR/EoRR 的刷新边界以及 EoRR 缺失时的处理。
- [ ] 能用 Update Group、OutQ、RIB、FIB Pending 和 BMP 延迟定位瓶颈。
- [ ] 能设计 RR 的容量、层级、路径隐藏和故障域治理。
- [ ] 能通过有界批次、背压和版本合并降低控制器的路由变更冲击。
- [ ] 能制定 BGP 专项压测模型，并区分单元、模拟、设备和生产验证。
- [ ] 能将路由处理性能与真实用户流量恢复时间联系起来。

## 22. 本课结论

BGP 规模治理不是单纯扩大路由表，也不是让设备更快地发送 UPDATE。它是对路径数量、Peer 扇出、策略差异、更新 churn、RIB/FIB 写入和观测成本的整体控制。

最有效的优化通常来自减少不必要的工作：
- 过滤不需要的前缀。
- 限制没有业务收益的多路径传播。
- 共享等价的出站策略。
- 避免无差别全量刷新和大范围策略重算。
- 让 FIB、路由更新和控制器队列都有明确的容量预算。
- 以真实流量验证变更结果，而不是只看本地路由器的 API 成功。

**规模化 BGP 的核心不是追求最大路由数量，而是在可控资源与故障余量内，稳定地处理真实需要的路由状态与变化。**

## 23. 标准与官方资料

- [RFC 2918：Route Refresh Capability for BGP-4](https://www.rfc-editor.org/rfc/rfc2918.html)：基本 Route Refresh Capability；该 RFC 已由 RFC 7313 更新。
- [RFC 7313：Enhanced Route Refresh Capability for BGP-4](https://www.rfc-editor.org/rfc/rfc7313.html)：BoRR/EoRR 刷新边界及非中断一致性检查。
- [RFC 5291：Outbound Route Filtering Capability for BGP-4](https://www.rfc-editor.org/rfc/rfc5291.html)：由接收方向邻居提供出站路由过滤请求。
- [RFC 7911：Advertisement of Multiple Paths in BGP](https://www.rfc-editor.org/rfc/rfc7911.html)：ADD-PATH、Path Identifier 与多路径传播。
- [RFC 7854：BGP Monitoring Protocol (BMP)](https://www.rfc-editor.org/rfc/rfc7854.html)：BGP 路由监控协议。
- [FRR BGP Documentation](https://docs.frrouting.org/en/latest/bgp.html)：Update Group/Subgroup、coalesce-time、Soft Reconfiguration、Maximum Prefix、ADD-PATH、FIB Pending 与刷新相关实现说明。
- [FRR BGP Source Documentation](https://github.com/FRRouting/frr/blob/master/doc/user/bgp.rst)：核对部署版本的具体命令和实现差异。
- [GoBGP Documentation](https://github.com/osrg/gobgp/tree/master/docs/sources)：GoBGP 配置、路由和事件处理参考；具体功能以部署版本 API 为准。
