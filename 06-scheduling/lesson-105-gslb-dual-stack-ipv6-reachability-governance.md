# 第一百零五课：GSLB 双栈调度与 IPv6 可达性治理

> **课程定位：**面向同时提供 IPv4/IPv6 接入的 CDN、GSLB 和 Multi-CDN 系统，设计按地址族隔离的健康、容量、网络质量与调度策略。本课关注 A/AAAA 两类答案背后的实际服务可达性，以及终端如何从 DNS 答案走到真实连接；不重复讲 DNS 报文解析、权威服务实现和通用缓存机制。

## 1. 学习目标与设计边界

完成本课后，应能够：

- 区分 A 与 AAAA 查询语义，并为 IPv4、IPv6 建立独立的健康和容量视图。
- 识别双栈服务中“IPv4 正常、IPv6 黑洞”或相反的非对称故障。
- 建立覆盖运营商、地域、PoP、前缀和接入网络的 IPv6 实测体系。
- 理解客户端地址选择、Happy Eyeballs 与 DNS 返回地址之间的责任边界。
- 正确处理 IPv6-only 网络、DNS64/NAT64、Pref64 和 464XLAT 场景。
- 将 IPv6 路由、ICMPv6、PMTU、监听器和防火墙问题纳入服务可达性治理。
- 设计 Go 侧地址族快照校验、A/AAAA 独立候选过滤和测试矩阵。
- 建立发布、降级、回切和观测闭环，避免错误 AAAA 记录造成大面积连接失败。

本课的核心原则是：**IPv4 可达不代表 IPv6 可达；存在 AAAA 记录不代表 IPv6 路径健康；返回了 A/AAAA 也不代表客户端最终使用了该地址族。**

本课不把 IPv6 讲成地址格式入门，也不尝试覆盖完整 IPv6 路由协议课程。重点是 GSLB 的决策边界、跨网络测量和故障治理。

## 2. 双栈调度的端到端链路

### 2.1 从 DNS 查询到业务连接

端到端链路至少包含：

1. 客户端解析域名，可能并发或近乎同时发出 A 与 AAAA 查询。
2. 递归解析器向权威 DNS 查询，可能应用缓存、策略、DNS64 或其他中间逻辑。
3. GSLB 按查询类型、视图、候选集和策略生成相应 RRset。
4. 客户端获得一个或多个 IPv4/IPv6 地址，并按本机地址选择策略排序。
5. 客户端尝试建立 TCP、QUIC 或其他传输连接，可能采用 Happy Eyeballs。
6. 网络路径经过运营商、互联、隧道、NAT64 或其他转发环节抵达 Edge。
7. Edge 监听器、TLS/SNI、应用路由和后端依赖共同决定请求是否真正成功。

因此需要分开观测：

- A/AAAA 查询是否成功。
- 权威 DNS 返回了什么地址集合。
- 递归解析器实际返回了什么地址集合。
- 客户端选择了哪个地址。
- 实际连接的 peer 地址和地址族。
- TCP/QUIC 握手、TLS、首字节和业务请求是否成功。

不要用权威 DNS 的 AAAA 查询成功率代替 IPv6 用户体验，也不要用 IPv6 探测成功率替代真实用户连接成功率。

### 2.2 A 与 AAAA 是独立的资源记录集合

RFC 3596 定义 AAAA 资源记录用于存储 IPv6 地址；A 与 AAAA 是不同查询类型，不是一个“开启双栈”布尔值就能表达的状态。

对同一个域名，可能存在以下情况：

| A 状态 | AAAA 状态 | 含义 | 调度处置 |
|---|---|---|---|
| 健康 | 健康 | 两种地址族都可用 | 两类 RRset 均可参与调度 |
| 健康 | 不可用 | IPv4-only 可服务，IPv6 路径存在故障 | 保留 A，停止发布故障 AAAA |
| 不可用 | 健康 | IPv6-only 路径可服务 | 保留 AAAA，停止发布故障 A |
| 不可用 | 不可用 | 服务不可达或证据不足 | 进入明确的故障响应和安全降级 |
| 健康 | 未知 | IPv4 已验证，IPv6 证据不足 | 不把 Unknown 当成健康 |
| 未知 | 健康 | IPv6 已验证，IPv4 证据不足 | 同样独立处理 |

这里的“停止发布故障地址”是调度数据面策略，不等于删除整个域名。域名仍有其他地址族可服务时，应保持名称存在，并按 DNS 语义返回正确的查询结果；不能把“没有 AAAA”误答成整个域名 NXDOMAIN。

### 2.3 DNS 查询传输地址族与查询类型是两回事

一个客户端可以通过 IPv4 连接递归解析器，并发出 AAAA 查询；也可以通过 IPv6 连接递归解析器，发出 A 查询。

所以：
- AAAA query 不等于查询报文本身通过 IPv6 传输。
- DNS 请求来源地址不等于最终业务连接的源地址族。
- 权威 DNS 看到的通常是递归解析器地址，而不是终端完整网络上下文。
- ECS 等客户端子网信息可能缺失、被截断或被策略屏蔽，不能视为必然可用。

GSLB 应把 QTYPE、解析器视图、可用的用户网络线索和业务侧真实连接反馈分开建模。

## 3. 按地址族建立健康状态机

### 3.1 健康维度不能只看主机存活

同一台 Edge 主机可能出现：
- IPv4 地址可路由，但 IPv6 前缀没有正确宣告。
- IPv6 路由正常，但服务进程只监听 IPv4。
- TCP/443 可建立，但大包传输因 PMTU 问题卡住。
- IPv6 某个运营商可达，另一个运营商存在回程黑洞。
- IPv4 与 IPv6 共用 CPU，但出口接口、路由策略或上游链路不同。

因此健康模型至少要拆分：

| 维度 | IPv4 观测 | IPv6 观测 |
|---|---|---|
| 地址配置 | A 地址、接口和路由 | 全局单播地址、前缀、接口和路由 |
| 路由 | IPv4 默认路由、BGP/静态路由状态 | IPv6 默认路由、IPv6 前缀可达性 |
| 传输 | TCP/UDP/QUIC 端口连通 | TCP/UDP/QUIC 端口连通 |
| 应用 | HTTP/TLS/业务探测 | HTTP/TLS/业务探测 |
| 容量 | IPv4 入口/出口与队列 | IPv6 入口/出口与队列 |
| 用户体验 | IPv4 RTT、连接时延和失败率 | IPv6 RTT、连接时延和失败率 |

主机 Alive、进程 Alive、Service Ready 和 Traffic Eligible 仍需区分；本课增加的是每个阶段都应有地址族维度。

### 3.2 建议的地址族状态

可使用以下状态机：

- Unknown：尚无足够证据，或观测数据已过期。
- Probing：正在建立或恢复探测证据。
- Ready：满足发布门槛，可正常参与调度。
- Degraded：部分网络视图存在质量退化，只允许在明确策略下有限参与。
- Draining：停止新增流量，等待 DNS/连接自然收敛。
- Unavailable：故障证据充分，禁止新流量进入。

状态迁移必须采用连续失败阈值、恢复阈值、最小保持时间和滞回。一次 ICMP 探测失败不应立即摘除 IPv6；同样，单个探测点恢复也不能立即把整个全球 IPv6 视图标记为 Ready。

### 3.3 健康视图必须分层

IPv6 可达性可能在不同范围呈现不同结果：
- Region 级：整个地域的 IPv6 出口或上游故障。
- PoP 级：某站点的 IPv6 前缀、设备或链路故障。
- ISP/ASN 级：只影响特定运营商或互联路径。
- Prefix 级：一个 IPv6 前缀路由或回程异常。
- Service/Listener 级：某业务端口或监听器未启用 IPv6。

不要因为某个探测点无法访问，就无差别关闭所有 IPv6 前缀；也不能因为另一个探测点正常，就忽略区域性黑洞。

建议将状态键设计成 service × region × PoP × provider/ISP cohort × address family，并对缺失维度使用明确的聚合规则，而不是用一个全局 IPv6 健康值覆盖所有视图。

## 4. IPv6 实测：探测点、路径和样本质量

### 4.1 探测必须具备真实 IPv6 出口

从 IPv4-only 探测器访问一个 IPv6 URL，不能证明该探测点具有原生 IPv6 可达能力。探测资源应记录：

- Probe ID、地域、运营商/ASN、接入类型。
- 是否原生双栈、IPv6-only、NAT64 或隧道接入。
- IPv6 源地址前缀、默认路由和网络出口。
- Probe 软件版本、DNS resolver、探测协议和目标端口。
- 采样时间、超时、重试和数据质量。

同一运营商内不同地区的 IPv6 路径可能不同；单个云厂商探测点也不能代表所有终端网络。

### 4.2 从网络层到应用层分层探测

建议至少覆盖：

1. 地址与路由：本地 IPv6 地址是否有效，默认路由和目标前缀路由是否存在。
2. ICMPv6：可达性、时延和必要的错误反馈；不能只以 Echo Reply 作为唯一判据。
3. TCP/UDP：目标端口建连、连接复位、超时和重传。
4. TLS：SNI、证书链、ALPN 和握手时延。
5. HTTP：状态码、TTFB、响应完整性和业务请求结果。
6. 大包传输：不同包长、路径 MTU 和持续数据传输表现。

对任一探测结果都要区分 DNS 失败、路由不可达、连接超时、TLS 错误、应用错误和传输停滞。只有这样，RCA 才能指向正确的网络或服务层。

### 4.3 不能只探测 IPv6 小包

一种常见故障是：TCP 三次握手成功，小请求也成功，但较大的响应或持续传输停滞。这可能与 ICMPv6 Packet Too Big 反馈被错误过滤、路径 MTU 发现失败或隧道封装开销有关。

RFC 8201 指出 IPv6 Path MTU Discovery 依赖 ICMPv6 Packet Too Big；相关消息不能被无差别丢弃。探测应包括持续传输和不同尺寸的应用负载，而不仅是 Ping 或小型 HTTP HEAD 请求。

### 4.4 样本聚合不能掩盖局部黑洞

全局 IPv6 成功率可能很高，但某个 ISP/ASN、某一前缀或某个 region 的用户完全不可达。聚合时应同时观察：
- 全局成功率与分位数。
- region / PoP / ISP / ASN cohort 分组。
- 探测样本数量和有效样本比例。
- 最近成功时间、失败持续时间和数据新鲜度。
- 探测源自身故障与目标故障的区分。

样本不足应标记 Unknown，而不是把“没有探测到失败”解释成“没有故障”。

## 5. IPv6 路由与接入配置的服务影响

### 5.1 地址配置与前缀路由

服务端存在一个 IPv6 地址，并不表示全球用户能够访问它。需要检查：
- 前缀分配和地址配置是否符合站点规划。
- 主机、网关、交换设备和上游路由是否一致。
- 对外宣告的前缀是否覆盖目标业务地址。
- 回程路径是否可达，是否存在非对称路由或错误过滤。
- 地址变更、前缀迁移和设备替换是否完成端到端同步。

GSLB 需要消费可被验证的前缀/站点状态；不能仅凭配置中心里存在一个 AAAA 字符串就判定可发布。

### 5.2 BGP 与路由可见性

在多地域或多运营商部署中，IPv4 和 IPv6 路由可能由不同邻接、策略和过滤规则承载。需要分别监控：
- IPv6 前缀宣告和撤销。
- 上游邻居与会话状态。
- RIB/FIB 安装结果及下一跳可用性。
- 外部路由观察点看到的可达性。
- 路由收敛时间、路径变化和前缀异常。

控制平面看到前缀已宣告，不代表每个目标运营商都已经收敛；反过来，某个 Looking Glass 的结果也不代表整个互联网视图。路由观测应与主动探测和真实用户数据交叉验证。

### 5.3 ICMPv6 与防火墙策略

IPv6 不应照搬“默认阻断所有 ICMP”的 IPv4 防火墙经验。ICMPv6 承担差错反馈和邻居发现等重要功能；其中 Packet Too Big 对 PMTU 发现尤其关键。

安全策略应按消息类型、方向、作用域和必要的速率限制精细配置。不能为了减少扫描或 Ping 噪声而无差别丢弃必要的 ICMPv6 控制报文。

## 6. 双栈容量模型：共享资源与地址族独立瓶颈

### 6.1 共享资源不意味着容量完全相同

IPv4 与 IPv6 可能共享 CPU、内存、进程、缓存和物理 NIC，但也可能使用不同的：
- 逻辑出口、上游链路和路由策略。
- 防火墙规则、连接跟踪或安全设备资源。
- 运营商互联、流量合同和队列。
- 内核协议栈路径、监控和限速配置。

因此容量模型应同时包含共享瓶颈与地址族独立瓶颈。

### 6.2 两层容量预算

设共享资源集合为 S，IPv4/IPv6 专属资源集合分别为 V4、V6。可行条件需要同时满足：

- SharedUsage(x) 不超过共享资源安全预算。
- IPv4Usage(x) 不超过 IPv4 专属安全预算。
- IPv6Usage(x) 不超过 IPv6 专属安全预算。
- 故障承接和预留资源仍有足够余量。

不能把同一物理 NIC 的全部带宽分别记为 IPv4 容量和 IPv6 容量后再各自满载，否则双栈合计会超卖共享资源。也不能只看总带宽，忽略特定地址族的上游路由或队列已经拥塞。

### 6.3 按实际流量占比估算容量

容量观测至少要按地址族拆分：
- bps、pps、连接建立速率和活跃连接。
- TCP/UDP/QUIC 连接成功率与重传率。
- CPU、软中断、队列和丢包。
- 回源请求、缓存命中和响应字节。
- SLO、P95/P99 延迟以及故障承接余量。

地址族流量比例是实时负载事实，不是固定常量。启用 AAAA 后，真实 IPv6 连接占比可能逐步变化，也可能因终端 Happy Eyeballs、DNS 缓存和运营商覆盖而与 DNS 查询比例显著不同。

## 7. Happy Eyeballs：客户端才是最终连接选择者

### 7.1 DNS 返回顺序不是最终连接顺序

RFC 6724 规定默认源地址和目标地址选择算法，其中目标地址排序会结合地址策略表；实现和本地策略可能影响 IPv4/IPv6 的相对优先级。

RFC 8305（Happy Eyeballs v2）描述客户端处理 A/AAAA 查询、排序多个地址并错开连接尝试的机制。典型实现不会无限期等待两个地址族都完成解析，也不会要求所有连接尝试同时发出。

因此 GSLB 应理解：
- 返回 IPv6 优先的记录，不等于客户端一定先用 IPv6。
- 返回多个 IPv6 地址，不等于客户端只会尝试第一个。
- A 与 AAAA 查询的完成时间可能不同。
- 客户端可能在 IPv6 连接尚未成功时启动 IPv4 尝试。
- 不同操作系统、浏览器、SDK 和应用可能具有不同策略。

### 7.2 GSLB 无法完全控制客户端策略

权威 DNS 能控制候选地址集合、TTL、视图和响应策略，但无法保证客户端：
- 一定查询 A 和 AAAA。
- 一定使用某个地址排序。
- 一定采用 Happy Eyeballs。
- 一定遵循 RRset 中的记录顺序。
- 一定在某个固定时间内回退另一地址族。

因此不要把 DNS 返回的 IPv6 比例直接当成真实 IPv6 流量比例，也不要通过调换 AAAA RRset 顺序来假设可以可靠控制终端流量分配。

### 7.3 地址族质量门槛与客户端体验

GSLB 的责任是尽可能避免把已知不可用或严重退化的地址发布给客户端；客户端的责任是根据自身网络和地址选择策略建立连接。

即使 Happy Eyeballs 可以缓解单一地址族连接慢的问题，也不能把它当成发布错误 AAAA 的理由：
- 失败尝试仍会消耗时间、连接状态和网络资源。
- 某些客户端没有实现或禁用了相关机制。
- IPv6-only 网络没有原生 IPv4 回退路径。
- NAT64/DNS64 场景可能无法自动绕过一个存在但不可达的真实 AAAA。
- 应用可能缓存地址或复用既有连接。

GSLB 应尽量在服务端治理坏地址，而不是把故障成本推给每个终端。

## 8. IPv6-only、DNS64 与 NAT64

### 8.1 DNS64 的职责

RFC 6147 定义 DNS64：当递归解析器对 AAAA 查询没有获得可用的真实 AAAA 数据时，可基于 A 记录合成 AAAA，让 IPv6-only 客户端通过 NAT64 访问 IPv4-only 服务。

典型流程：

1. IPv6-only 客户端向 DNS64 递归解析器查询 AAAA。
2. 解析器发现目标没有 AAAA 数据。
3. 解析器再查询 A 记录。
4. DNS64 根据配置的 Pref64 和 IPv4 地址生成合成 AAAA。
5. 客户端连接合成地址，NAT64 将流量转换到 IPv4 服务端。

DNS64 通常位于递归解析器侧，不是权威 GSLB 为所有用户合成一个全球统一的 IPv6 地址。

### 8.2 错误 AAAA 可能阻断 DNS64 的正常合成路径

一个关键边界：RFC 6147 默认规定，当真实 AAAA 数据存在时，DNS64 不合成额外的 AAAA。

因此，如果一个服务发布了格式合法但实际不可达的 AAAA，IPv6-only 网络的客户端可能拿到这个坏 AAAA，而 DNS64 不会像处理 AAAA NODATA 那样自动回退到 A 并合成地址。

这也是为什么 IPv6 健康状态不能只检查地址格式、DNSSEC 或权威响应成功率。必须验证目标 IPv6 服务真实可达；若该服务并不准备提供 IPv6，就不应发布误导性的 AAAA。

不能假设所有 DNS64 部署都采用完全相同的配置；RFC 允许特定实现策略存在差异，具体行为需要在目标运营商和终端环境中实测。

### 8.3 Pref64 与地址合成边界

Pref64 是 NAT64 地址合成所使用的 IPv6 前缀。RFC 7050 描述了通过 ipv4only.arpa 等机制发现网络所使用 Pref64 的方法。

关键原则：
- Pref64 属于具体接入网络的转换上下文，不能由 GSLB 假定全球统一。
- 权威 DNS 不应把一个运营商的 NAT64 前缀写成所有用户通用的 AAAA。
- DNS64/NAT64 的地址合成应由相应递归解析器和转换系统依其部署配置处理。
- 客户端、递归解析器和企业 VPN 的 DNS 视图可能不一致，需要按访问环境验证。

### 8.4 464XLAT 与 IPv4 字面量

部分 IPv6-only 网络采用 464XLAT，使只会使用 IPv4 的应用在一定条件下仍能通信。但它不能证明服务已经提供原生 IPv6；也不能解决所有不使用 DNS 的应用、嵌入式 IPv4 地址或复杂协议问题。

监控和账单归因需要区分：
- 原生 IPv6 到 IPv6 Edge。
- IPv6 客户端经 NAT64 到 IPv4 Edge。
- 464XLAT 路径。
- 双栈客户端实际选择 IPv4 的连接。

否则可能把合成 IPv6 地址误认为原生 IPv6 服务端地址，造成路由、地理位置和服务 PoP 归因偏差。

## 9. GSLB 的双栈候选集与调度流程

### 9.1 分开构建 A/AAAA 候选集

建议为每个服务和策略视图维护两组候选：

- IPv4 Candidate Set：具备有效 A 地址、IPv4 健康、IPv4 容量和目标视图可达证据的候选。
- IPv6 Candidate Set：具备有效 AAAA 地址、IPv6 健康、IPv6 容量和目标视图可达证据的候选。

共同依赖的服务健康、租户配额、共享容量、合规和故障域约束仍应在两组候选中统一计算；地址族专属路由、端口和容量条件则独立校验。

### 9.2 推荐决策流水线

1. 解析域名、QTYPE、resolver view、租户和可用网络上下文。
2. 加载版本化、不可变的服务与地址族状态快照。
3. 选择与当前 QTYPE 对应的候选集。
4. 执行地址格式、服务监听、路由、探测数据新鲜度校验。
5. 执行地址族专属容量与共享资源预算校验。
6. 应用运营商/地域亲和性、健康和可靠性硬约束。
7. 对可行候选进行质量评分、负载均衡和热点保护。
8. 生成 A 或 AAAA 响应，并记录候选过滤和最终选择证据。
9. 通过实际连接遥测验证真实地址族流量与用户体验。

若某个查询类型的候选集为空，应执行该 QTYPE 的明确失败策略；是否返回 NOERROR/NODATA、SERVFAIL 或其他响应，必须由域名存在性、服务状态和 DNS 语义决定，不能将不同故障混成一种响应。

### 9.3 地址族故障的局部降级

- IPv6 某个 PoP 失效：仅将该 PoP 从相关 IPv6 视图中降权或摘除。
- 某个 ISP 的 IPv6 路径黑洞：仅调整该 ISP/cohort 的 IPv6 候选或视图。
- 整个 Region IPv6 失效：按区域故障承接计划切换 IPv6 候选。
- IPv4 和 IPv6 共享底层资源过载：按共享容量预算同时约束两类流量。
- 健康数据过期：进入 Unknown/保守策略，不能继续把旧状态当成 Ready。

是否关闭整个业务的 AAAA，取决于故障范围和观测覆盖，不能把单点故障扩大成全球关停。

## 10. Go 侧地址族快照与发布门槛示例

数据面不应在 DNS 查询时临时探测 IPv6，也不应同步调用外部路由或账单服务。控制面负责聚合探测、路由和容量数据，生成带版本与有效期的不可变快照；数据面只做有界校验和候选过滤。

下面示例演示地址族状态、数据新鲜度、容量余量以及 A/AAAA 独立发布判断。它是决策边界示例，不是完整 DNS 服务实现。

~~~go
package dualstack

import (
	"math"
	"net/netip"
	"time"
)

type HealthState uint8

const (
	HealthUnknown HealthState = iota
	HealthReady
	HealthDegraded
	HealthDraining
	HealthUnavailable
)

type FamilySnapshot struct {
	State         HealthState
	ObservedAt    time.Time
	MaxAge        time.Duration
	CapacityMbps  float64
	UsedMbps      float64
	ReserveMbps   float64
}

func (s FamilySnapshot) Eligible(now time.Time) bool {
	if s.State != HealthReady ||
		s.ObservedAt.IsZero() ||
		s.MaxAge <= 0 ||
		now.Before(s.ObservedAt) ||
		now.Sub(s.ObservedAt) > s.MaxAge {
		return false
	}

	values := []float64{s.CapacityMbps, s.UsedMbps, s.ReserveMbps}
	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return false
		}
	}
	if s.CapacityMbps <= 0 ||
		s.UsedMbps+s.ReserveMbps >= s.CapacityMbps {
		return false
	}
	return true
}

type Endpoint struct {
	ID       string
	IPv4     netip.Addr
	IPv6     netip.Addr
	V4Health FamilySnapshot
	V6Health FamilySnapshot
}

type AnswerEligibility struct {
	PublishA    bool
	PublishAAAA bool
}

func (e Endpoint) Eligibility(now time.Time) AnswerEligibility {
	return AnswerEligibility{
		PublishA: e.IPv4.IsValid() &&
			e.IPv4.Is4() &&
			e.V4Health.Eligible(now),

		PublishAAAA: e.IPv6.IsValid() &&
			e.IPv6.Is6() &&
			!e.IPv6.Is4In6() &&
			e.V6Health.Eligible(now),
	}
}
~~~

示例中的关键边界：

- IPv4 与 IPv6 采用独立健康快照，不能复用单一 HostReady。
- Unknown、Degraded、Draining 和 Unavailable 默认不满足正常发布门槛；若业务希望 Degraded 参与，应由显式策略定义限额和适用视图。
- 观测时间来自未来、超过最大有效期或容量字段非法，都应拒绝发布。
- 地址必须经过地址族校验，避免把 IPv4-mapped IPv6 地址或错误格式混入原生 IPv6 候选集。
- 示例把容量余量视为单地址族预算；生产系统还必须校验共享 CPU、NIC、PPS、连接池和区域故障承接预算。

不能把这个布尔结果直接当作完整的 DNS 响应：响应码、TTL、CNAME、DNSSEC、负缓存、视图和策略发布仍由权威 DNS 层按既有协议实现处理。

## 11. 观测、归因与双栈效果评估

### 11.1 DNS 指标与连接指标分开

DNS 层：
- A/AAAA QPS、NOERROR、NODATA、NXDOMAIN、SERVFAIL。
- 两类 RRset 的地址数、候选过滤原因和策略版本。
- Resolver view、ECS 可用性、响应时延和缓存命中信息。
- IPv4/IPv6 地址族状态与数据新鲜度。

连接与业务层：
- 实际连接 peer 的地址族。
- Connect/TLS/QUIC 成功率、握手时延、重传和连接超时。
- HTTP P50/P95/P99、TTFB、错误率和响应完整性。
- IPv6 大包传输、PMTU 黑洞和特定 ISP/前缀异常。
- 真实用户网络类型、region、ISP/ASN、PoP 与策略版本。

### 11.2 DNS 查询占比不等于真实流量占比

可能出现：
- AAAA 查询很多，但客户端最终使用 IPv4。
- AAAA 查询量不高，但某些 IPv6-only 网络贡献大量实际流量。
- DNS64 递归解析器向终端返回合成 AAAA，而权威侧只看到 AAAA 查询和 A 查询链路。
- 浏览器连接复用导致一个 DNS 解析结果对应大量后续请求。
- 缓存、预连接和连接迁移使查询时间与请求发生时间不一致。

因此地址族流量份额必须以实际连接或可靠的传输层遥测为准；DNS 层只说明“候选地址被提供”，不代表“客户端已经使用”。

### 11.3 成本和容量也需要按真实地址族归因

双栈上线后应分别核算：
- IPv4/IPv6 用户出口流量与运营商成本。
- 两种地址族的 PPS、连接数和设备负载。
- 原生 IPv6、NAT64 和 464XLAT 路径的比例。
- 地址族切换、回源和缓存命中带来的额外成本。

不要用地址族查询比例去分摊出口账单。费用归因应基于真实流量计量点，并保留无法判定的转换路径为 Unknown，而不是强行归类。

## 12. 发布、灰度与故障回切

### 12.1 IPv6 上线门槛

发布 AAAA 前至少应确认：

- 地址配置、前缀宣告、路由和回程路径可验证。
- Edge 监听器、TLS、应用路由和依赖服务支持 IPv6。
- 多地域、多运营商和目标接入网络的 IPv6 主动探测通过。
- 小包和大包、短请求和持续传输均经过验证。
- 防火墙允许必要 ICMPv6 控制与错误反馈。
- IPv6 专属容量、共享资源和 N-1/N-k 余量满足安全预算。
- DNS64/NAT64 与 IPv6-only 用户路径已完成兼容性验证。
- 监控、告警、策略回滚和业务负责人已就绪。

### 12.2 渐进发布

建议按服务、region、PoP、ISP cohort 和域名分层灰度。可先在内部探测域名或受控流量中发布，再逐步扩大。

灰度时重点观测实际 IPv6 连接成功率、TTFB、长连接稳定性、错误分布和容量余量，而不是只观察 AAAA 查询成功率。DNS TTL 和递归缓存会延迟变更传播，灰度结果必须覆盖足够的真实流量收敛窗口。

### 12.3 回滚不是简单删除配置

回滚可能受到以下因素影响：
- 递归解析器仍缓存旧 AAAA。
- 终端和连接池仍持有旧 IPv6 地址或长连接。
- DNS64 递归解析器可能根据 A 与 AAAA 状态生成不同结果。
- 仅回滚权威配置不一定立即终止既有连接。

需要为回滚定义策略版本、响应变化、缓存收敛观察、连接排空、服务端保护和实际流量恢复验证。不要把“控制台显示已回滚”当作用户路径已经恢复。

## 13. 测试矩阵

| 类别 | 测试场景 | 预期行为 |
|---|---|---|
| RRset | A 健康、AAAA 健康 | 两个地址族独立发布 |
| RRset | A 健康、AAAA 故障 | 保留 A，不发布坏 AAAA |
| RRset | A 故障、AAAA 健康 | 保留 AAAA，不误伤 IPv6 |
| 状态 | IPv6 探测数据 Unknown/过期 | 不按 Ready 发布 |
| 路由 | IPv6 前缀撤销或回程黑洞 | 相关 IPv6 视图降级/摘除 |
| 区域 | 单个 PoP IPv6 不可达 | 只影响相关 PoP 和视图 |
| 运营商 | 单一 ASN 的 IPv6 路径异常 | 不误关全球 IPv6 |
| 应用 | IPv6 地址可路由但监听器未启用 | AAAA 不通过发布门槛 |
| 传输 | TCP 握手成功，大包传输停滞 | 识别 PMTU/ICMPv6 相关故障 |
| 防火墙 | ICMPv6 Packet Too Big 被错误丢弃 | 探测和发布测试发现问题 |
| 客户端 | Happy Eyeballs 选择 IPv4 回退 | 以真实连接地址族归因 |
| 客户端 | 不支持 Happy Eyeballs 的客户端 | 不能依赖客户端自动回退 |
| DNS64 | 没有真实 AAAA，仅有 A | 在符合条件的 DNS64 网络验证合成 |
| DNS64 | 存在错误但可解析的真实 AAAA | 验证 DNS64 不一定触发合成 |
| NAT64 | Pref64 变化或多前缀 | 按接入网络验证转换路径 |
| 464XLAT | IPv4-only 应用在 IPv6-only 接入 | 单独标记转换路径 |
| 容量 | IPv4/IPv6 共用 NIC，总流量超预算 | 共享资源约束生效 |
| 容量 | IPv6 专属链路饱和 | 只限制相应 IPv6 候选 |
| 灰度 | AAAA 发布后实际流量增长快于预测 | 容量保护和自动停止生效 |
| 回滚 | 旧 AAAA 仍在递归缓存中 | 监控残余流量并保护旧地址 |
| 数据质量 | DNS 查询指标与连接指标不一致 | 不把查询比例当成流量比例 |

测试应覆盖单元测试、配置静态校验、跨运营商主动探测、真实客户端兼容性测试、DNS64/NAT64 网络测试、影子评估和小流量灰度。文档中的模型与代码片段不代表已经完成真实 IPv6 网络验证。

## 14. 面试题：如何设计生产级双栈 GSLB？

**问题：**CDN 已经对外发布 A 和 AAAA，但部分 IPv6 用户访问失败，IPv4 正常。如何定位问题，并设计长期治理机制？

**建议回答结构：**

1. **先拆观测链路：**区分 DNS 查询、权威响应、递归响应、客户端地址选择、实际连接 peer 和业务请求。
2. **拆地址族状态：**建立 A/AAAA 独立的健康、路由、容量和数据新鲜度视图。
3. **补充真实探测：**从不同 region、PoP、ISP/ASN 和 IPv6-only 网络探测 TCP/QUIC、TLS、HTTP 与大包传输。
4. **定位网络层：**检查 IPv6 前缀宣告、回程、监听器、防火墙、ICMPv6 和 PMTU。
5. **理解客户端：**评估 RFC 6724 地址排序与 RFC 8305 Happy Eyeballs 行为，不把 DNS 顺序等同于实际选择。
6. **覆盖过渡网络：**在 DNS64/NAT64/464XLAT 环境验证真实 AAAA、NODATA、合成 AAAA 和转换路径。
7. **实施局部调度：**按 QTYPE、region、PoP 和 ISP cohort 独立过滤候选，避免单个网络故障导致全球关停。
8. **灰度和回滚：**观察实际 IPv6 连接成功率、SLO、容量和缓存收敛，失败时按地址族和故障域降级。

**关键追问：**

- AAAA 查询是通过 IPv6 DNS 连接发出的吗？
- 为什么有 A 记录不代表 IPv6-only 用户一定可以访问？
- 为什么错误 AAAA 可能让 DNS64 无法按默认方式合成地址？
- Happy Eyeballs 能否替代服务端坏 AAAA 治理？
- 如何证明 TCP 小包成功但大包卡住与 PMTU 有关？
- 如何避免 IPv6 单一运营商故障触发全球 AAAA 摘除？
- DNS 查询占比和真实 IPv6 业务流量为什么可能不同？

## 15. 验收清单

- [ ] 能说明 A/AAAA 的独立查询和资源记录语义。
- [ ] 能建立地址族独立健康状态，并区分 Unknown、Degraded 与 Unavailable。
- [ ] 能按 region、PoP、ISP/ASN 和前缀识别 IPv6 局部黑洞。
- [ ] 能说明 DNS 查询来源、DNS 传输地址族和业务连接地址族的区别。
- [ ] 能解释 RFC 6724 地址选择与 RFC 8305 Happy Eyeballs 的客户端职责。
- [ ] 能解释 DNS64/NAT64、Pref64、真实 AAAA 和 NODATA 的交互边界。
- [ ] 能把 ICMPv6 Packet Too Big 和 PMTU 问题纳入应用可达性检查。
- [ ] 容量模型同时覆盖地址族专属瓶颈和共享资源预算。
- [ ] 能按 QTYPE 独立构建候选集并实施局部故障降级。
- [ ] 能通过真实连接遥测评估 IPv6 使用率、体验和成本。
- [ ] AAAA 发布、灰度、停止发布和回滚都有可审计证据。

## 16. 本课结论

双栈 GSLB 不是在 DNS 配置中额外增加一条 AAAA 记录，而是建立两套可独立验证、又受共享资源约束的服务可达性视图。

**A/AAAA 分开治理、路径实测、客户端行为不臆测、DNS64/NAT64 单独验证、真实连接闭环归因**，才能让 IPv6 从“配置上可用”变成“用户侧稳定可用”。
  
## 17. 标准与延伸阅读

- [RFC 3596：DNS Extensions to Support IP Version 6](https://www.rfc-editor.org/rfc/rfc3596.html)：AAAA 资源记录和 DNS IPv6 扩展。
- [RFC 6724：Default Address Selection for IPv6](https://www.rfc-editor.org/rfc/rfc6724.html)：源地址与目标地址默认选择算法。
- [RFC 8305：Happy Eyeballs Version 2](https://www.rfc-editor.org/rfc/rfc8305.html)：双栈 DNS 查询、地址排序和错开连接尝试。
- [RFC 6147：DNS64](https://www.rfc-editor.org/rfc/rfc6147.html)：从 A 记录合成 AAAA 的递归解析机制。
- [RFC 6146：Stateful NAT64](https://www.rfc-editor.org/rfc/rfc6146.html)：IPv6 客户端访问 IPv4 服务的状态转换机制。
- [RFC 7050：Discovery of the IPv6 Prefix Used for Address Synthesis](https://www.rfc-editor.org/rfc/rfc7050.html)：发现接入网络用于地址合成的 Pref64。
- [RFC 8201：Path MTU Discovery for IPv6](https://www.rfc-editor.org/rfc/rfc8201.html)：IPv6 PMTU 发现及 ICMPv6 Packet Too Big 的作用。
- [RFC 6877：464XLAT](https://www.rfc-editor.org/rfc/rfc6877.html)：IPv4/IPv6 转换共存方案。
