# 第一百一十一课：GSLB BGP 多上游流量工程：入向/出向路径控制与运营商策略调优

> **课程定位：**面向多 PoP、多 Transit Provider、多 Peer 和 Anycast 前缀的 CDN 网络，设计 BGP 入向/出向流量工程（Traffic Engineering, TE）策略。本课重点是理解不同控制杠杆的作用方向、适用边界、运营商协同契约和真实流量反馈，不把 BGP 当作可以精确分配百分比的流量调度 API。

> **与前序课程的边界：**第 96 课覆盖通用流量整形和渐进迁移；第 97 课覆盖 Multi-CDN 跨供应商调度；第 106 课覆盖 Anycast/BGP 入口和路由声明；第 110 课覆盖 BGP 规模与更新性能。本课专门讨论**同一 AS 多上游/多入口下的 BGP 路径偏好控制**，以及如何通过运营商策略实现可测量、可回滚的流量工程。

## 1. 学习目标与设计边界

完成本课后，应能够：

- 明确区分本 AS 的出向路由选择与互联网流量进入本 AS 的入向路径选择。
- 解释 LOCAL_PREF、AS_PATH Prepend、MED、Standard/Large Communities、Selective Advertisement 和前缀粒度的作用方向。
- 判断哪些控制杠杆由本 AS 直接掌握，哪些必须依赖上游运营商的策略支持。
- 设计多 Provider 的社区能力目录，将运营商社区视为有文档、有版本、有审批的外部策略 API。
- 为 CDN Anycast 前缀建立按 Provider、Region、PoP、AFI/SAFI 的路由调优模型。
- 根据带宽、PPS、流量成本、延迟、丢包、用户体验和故障承接余量评估调优效果。
- 识别精确流量比例不可保证、MED 比较范围有限、AS_PATH Prepend 可能被忽略等典型误区。
- 设计防振荡、渐进发布、冷却期、变更审计和反向恢复机制。
- 使用 Go 对运营商社区目录和路由调优意图进行校验、编译和输出受限动作。
- 通过实际路由视图与真实流量证明策略有效，而不是只看配置变更成功。

本课不为任何真实运营商编造 Community 值，也不承诺“某个 Community 一定将流量切到某区域”。社区语义、作用范围、前缀过滤和生效时延都必须来自具体 Provider 的正式文档与合同，并在真实邻接环境中验证。

## 2. 先把方向说清楚：入向与出向是两个不同问题

### 2.1 出向流量（Outbound Traffic）

出向是指**本 AS 发起的流量从本 AS 离开，去访问 Origin、上游服务、其他 CDN、DNS、控制面或互联网目的网络**。

对于 CDN，典型出向业务包括：
- Edge 缓存未命中后向 Origin 回源。
- PoP 之间复制或预热内容。
- 控制面访问外部 API、日志平台和管理服务。
- 监控探测从本网络访问外部目标。

出向路径主要由本 AS 内部的路由策略和路由选择控制。常见控制手段是：
- 对不同上游收到的目的路由设置本地 LOCAL_PREF。
- 按业务、目的前缀、Region 或服务等级选择出口。
- 在可行时配置 BGP Multipath/ECMP。
- 配合 IGP 代价、出口路由器健康和链路容量进行选择。

**出向路径可以由本 AS 的策略直接控制，但仍受目的路由可达性、下一跳和本地设备能力约束。**

### 2.2 入向流量（Inbound Traffic）

入向是指**其他网络中的用户、客户端或服务访问本 AS 对外公布的 CDN 服务前缀，流量从某个上游或对等互联进入本 AS**。

对 CDN 来说，这是用户到 Edge 的主方向。可用的控制手段包括：
- 对不同 Provider 宣告不同的社区，以请求对方调整其内部 Local Preference 或传播范围。
- 对特定 Provider 的公告进行 AS_PATH Prepend，尝试降低部分网络对该路径的偏好。
- 使用 MED 表达同一相邻 AS 的多个入口偏好。
- 在经批准且被对端接受的范围内进行选择性公告。
- 在具备地址资源、过滤和 ROA 授权前提下使用更具体前缀做有限的流量分流。

这些动作是**向远端网络表达偏好或策略请求**。真正的选路决定由每个远端 AS 在自己的策略下完成。本 AS 无法强制互联网每个网络都按期望路径进入。

### 2.3 入向/出向的常见混淆

| 问题 | 正确控制方向 | 不应误用的机制 |
|---|---|---|
| CDN 回源流量应该优先走低成本 Provider P | 本 AS 出向 | 对自有服务前缀做 AS_PATH Prepend |
| 用户访问 CDN 前缀时希望 Provider Q 少吸收流量 | 入向 | 只调整本 AS 的 LOCAL_PREF |
| 同一 Provider 有两个物理入口，想偏好其中一条 | 由 Provider 侧入向策略/MED 协调 | 假设 MED 会影响所有互联网 AS |
| 所有远端网络都应该精确按 60/40 进入两家 ISP | BGP 无法保证 | 用 prepend 次数直接换算流量比例 |
| 只想改变一个 Provider 内部的路径偏好 | Provider 支持的 Community 策略 | 把社区数值当成全球标准语义 |

一定要先明确“流量从谁的视角进入/离开哪个 AS”，再选择 BGP 属性。否则容易出现控制方向完全相反、策略配置成功但业务流量毫无变化的情况。

## 3. 出向路径控制：本 AS 的 LOCAL_PREF 与出口策略

### 3.1 LOCAL_PREF 的语义

RFC 4271 定义 LOCAL_PREF，用于向本 AS 内部 BGP Peer 传递本地路由偏好。数值越高，越优先。

关键边界：
- LOCAL_PREF 是本 AS 内部的偏好信号。
- 普通 eBGP UPDATE 不向外部邻居传播 LOCAL_PREF。
- Provider P 与 Provider Q 的出向路径选择，可以由本 AS 根据收到的路由设置不同 LOCAL_PREF。
- 远端 AS 不会因为本 AS 把某条路径 LOCAL_PREF 设得更高，就自动改变它们的入向选路。

### 3.2 按业务和目的地做出向选路

不要把所有出向流量都使用同一个默认出口。可以根据：
- 目的前缀、目的 AS 或 Origin 服务。
- 回源业务、控制面、探测业务和管理业务。
- 目的 Region、业务 SLA 和数据驻留要求。
- Provider 合同成本、峰值带宽余量和链路健康。
- 目标服务的 RTT、丢包和连接成功率；

形成不同的路由策略或 VRF/Policy Routing 视图。

但不能为了回源成本而影响用户入站路径，也不能仅凭一个目标 IP 的 RTT 就推导整家 Provider 的全局质量。

### 3.3 LOCAL_PREF 与 Multipath

如果两条出口路径的属性满足设备的 multipath 条件，且实现和配置允许，可以安装多个等价下一跳。它与单一路径偏好不同：

- 单一路径策略：选择一个最优下一跳。
- Multipath/ECMP：让多个满足条件的路径参与转发，分担流量。
- 两者可能在不同前缀、不同业务或不同 VRF 下并存。

需要明确：Multipath 是否要求 AS_PATH 长度一致、MED 一致、Community/Next Hop 条件一致，以及流哈希字段和硬件能力，取决于具体设备实现和配置。启用 BGP Multipath 不保证两条链路流量精确平均。

## 4. 入向路径控制：从可控到不可控的杠杆排序

入向 TE 的控制能力由强到弱通常取决于 Provider 是否愿意提供专门策略接口。可将杠杆分成四类：

1. **Provider 文档化 Community：**上游明确承诺将社区映射为 Local Preference、Prepend、区域传播或 Peer 范围控制。对于该 Provider 内部策略，这是最可解释的客户接口。
2. **MED：**在同一相邻 AS 的多个入口之间表达相对偏好，依赖对端的 MED 比较策略。
3. **AS_PATH Prepend：**通过增加公告路径长度影响部分远端 AS 的选择，但更高优先级的本地策略可能覆盖它。
4. **Selective Advertisement / More-Specific：**通过控制哪些邻居收到路由、或在受支持的范围内公告更具体前缀改变路径可见性。影响范围更大，风险也更高。

这些手段不是简单的强弱排名：例如 Provider Community 若只在某个区域生效，影响范围可能小于全网 prepend；更具体前缀则可能在某些网络中比社区更强，但它也更容易引发路由规模和过滤风险。

## 5. AS_PATH Prepend：有用的启发式，不是流量分流算法

### 5.1 基本原理

当本 AS 向某个上游公告自己的前缀时，可以在该邻居方向重复附加本地 ASN，形成更长的 AS_PATH。部分远端 AS 在比较路径时会倾向较短的 AS_PATH。

典型用途：
- 让某个 Provider 的路径成为备用或次优路径。
- 对部分网络降低某条入向路径的吸引力。
- 在没有 Provider 专用社区时，提供较粗粒度的调节手段。

### 5.2 为什么 Prepend 经常不按预期生效

远端 AS 的路由选择通常先受其内部策略影响。某条路径即使 AS_PATH 更长，如果被远端配置了更高的 LOCAL_PREF，仍可能胜出。

还会受到：
- 上游对 AS_PATH 的过滤或规范化。
- 远端网络的 LOCAL_PREF、Peer/Customer 路由偏好。
- AS_PATH 长度以外的选路策略。
- 多归属网络和 IXP 拓扑。
- 不同 ISP 的流量规模和用户分布。
- 路由缓存、连接复用和实际流量分布。

因此：
- Prepend 2 次不代表流量减少 2 倍。
- Prepend 3 次不代表另一条路径获得 75% 流量。
- 对某个 Route Collector 有效，不代表所有网络都有效。
- 更长 AS_PATH 可能导致路径在部分网络中失去可达性或被过滤。

### 5.3 使用原则

- 优先通过 Provider 官方支持的策略接口完成有明确语义的调优。
- Prepend 次数使用有限、经过验证的档位，不连续增加到很大。
- 一次只调整一个 Provider/前缀/策略变量。
- 变化后观察不同 ISP/ASN 的路由和真实流量。
- 如果没有可见效果，不要无上限地继续 Prepend。
- 必须保留未 Prepend 的可用备份路径和恢复步骤。

## 6. MED：适合同一 Provider 的多个入口

### 6.1 MED 的语义

RFC 4271 将 MULTI_EXIT_DISC（MED）定义为可选、非传递的属性，用于向相邻 AS 表达多个入口之间的相对偏好。较低 MED 通常表示更优先的入口。

关键边界：
- MED 面向同一相邻 AS 的多个入口场景。
- MED 是非传递属性，不是全球通用的距离分数。
- 不同 AS 之间是否比较 MED，以及何时比较，受实现和运营商策略影响。
- 如果 Provider 的 LOCAL_PREF 或其他更高优先级策略不同，MED 可能不起作用。

### 6.2 CDN 多 PoP 场景

某 CDN 在 Provider P 的两个 PoP 都有上联，且 Provider P 在其内部网络中支持基于 MED 的入口选择。此时可以在不同连接方向上设置不同 MED，让 Provider P 在同一相邻 AS 的多个入口之间优先选择目标路径。

但如果 PoP-A 和 PoP-B 分属完全不同的上游 AS，不能简单把 MED 值相互比较，宣称较低 MED 的 Provider 一定会吸收流量。

### 6.3 验证步骤

- 与 Provider 确认是否比较 MED、比较范围和默认策略。
- 确认对端是否保留客户发送的 MED，是否对其进行重写。
- 在多个入口的邻居侧查看实际接收路径与 Best Path。
- 观察真实流量是否从目标入口转移。
- 确认回程路径、状态设备和容量余量没有被破坏。

## 7. Provider Community：把上游策略变成可管理接口

### 7.1 社区的价值

RFC 1997 定义 BGP Community Attribute；RFC 1998 展示了客户使用社区请求 Provider 调整内部 LOCAL_PREF 的多宿主应用。

运营商可能提供以下类别的社区能力：
- 调整该 Provider 内部对客户路由的偏好。
- 对某些上游或对等方向进行 AS_PATH Prepend。
- 限制路由向特定区域或 Peer 传播。
- 只向指定区域或指定 Peer 公告。
- 触发经授权的 DDoS 黑洞动作。
- 对备用链路、维护和灾备状态进行标记。

**这些值和语义由 Provider 自己定义，不存在一套所有运营商都通用的“主/备/降权”社区值。**

### 7.2 Community Catalog

应建立一个可版本化的 Provider Community 目录，至少包含：

- provider_id、ASN、邻居和合同标识。
- Community 类型：Standard、Extended 或 Large Community。
- 精确数值、名称、动作语义与生效方向。
- 支持的 AFI/SAFI、前缀范围和作用域。
- 是否影响 Provider Local Preference、Prepend、传播范围或其他策略。
- 是否需要工单、人工审批或维护窗口。
- 供应商文档版本、生效时间、失效时间和核验人。
- 是否在实验邻接验证过、最后一次验证日期和结果。
- 发生异常时的回滚社区或恢复策略。

### 7.3 Community 应视为外部 API

把运营商社区当作“路由策略 API”，就要有和软件 API 类似的治理：
- Schema：明确输入类型与作用范围。
- Version：记录文档和实现版本。
- Compatibility：确认 Provider 侧能力和邻居版本。
- Authorization：限制谁能使用哪些社区。
- Audit：记录每次发送的前缀、邻居、社区与审批单。
- Rollback：明确如何撤销标签或恢复默认策略。
- Test：在受控前缀和范围内验证，再逐步扩大。

不能把未经文档确认的 Community 整数硬编码进程序，更不能接受租户或用户自由提交任意社区。

### 7.4 Standard Community 与 Large Community

- Standard Community（RFC 1997）：32 bit，常见表示为 ASN:value。
- Large Community（RFC 8092）：三个 32-bit 字段，表示为 Global Administrator:Local Data 1:Local Data 2，更适合四字节 ASN 的命名空间表达。
- Well-known Communities 如 NO_EXPORT / NO_ADVERTISE 有标准语义。
- 运营商自定义 Community 依赖对端实现和合同，不应仅依据数值格式推断含义。

Provider 可能支持 Standard Community，也可能使用 Large Community 或两者兼有。必须按其文档配置，不能自行转换或把不同类型社区混在一起比较。

## 8. 前缀粒度与 Selective Advertisement

### 8.1 按前缀区分服务策略

例如：
- 交互请求服务前缀优先低延迟上游。
- 大文件下载前缀优先容量与成本。
- 控制面/API 前缀保留高可靠路径。
- 灾备前缀只在维护或故障期间通过特定 Provider 发布。

这种策略要求地址规划与服务边界相匹配。若大量服务共享一个聚合前缀，路由层就无法对其中的 URL、租户或单个服务做独立选择。

### 8.2 Selective Advertisement

只向部分上游或 Peer 公告某个前缀，可以改变不同网络看到的路径集合，但也会带来：
- 某些网络没有备用路径。
- 上游路由策略和传播范围不透明。
- 路由撤回后的收敛延迟和连接残留。
- 与 DNS GSLB 或 Anycast 入口策略叠加，产生重复切流。
- 误配置后局部网络完全不可达。

选择性公告应在前缀资源、RPKI/ROA、Provider 过滤和灾备容量都确认后执行。

### 8.3 More-Specific 的使用边界

更具体路由可在接受该公告的网络中覆盖聚合路由，但不能作为常规的精准比例分流手段。

风险包括：
- Provider 过滤规则可能丢弃过长前缀。
- 不同运营商的最大前缀长度策略不一致。
- 更多前缀会增加 RIB、更新和监控压力。
- 需要确保 ROA Max Length 覆盖实际公告。
- 聚合路由和更具体路由的撤回顺序错误可能造成黑洞。
- 误配置可能演变为路由泄漏或前缀劫持事件。

应优先使用已被 Provider 明确支持的社区策略；仅在地址规划与路由传播范围允许时，才使用有限的前缀拆分。

## 9. 多上游调优方法：从目标到可验证动作

建议将每次 BGP TE 变更拆成以下步骤：

1. **定义目标：**要优化的是哪个方向、哪个前缀、哪个 Provider、哪个 Region/ISP 的流量。
2. **建立基线：**记录当前路径、接口流量、用户体验、容量、成本和故障余量。
3. **选择杠杆：**优先使用具有明确语义的 Provider Community，其次考虑 MED 或有限 Prepend；慎用 Selective Advertisement/More-Specific。
4. **检查硬约束：**确认目标路径健康、容量充足、ROA/过滤允许、源站和回程没有额外风险。
5. **静态验证：**核对前缀范围、属性组合、Community Catalog、邻居方向和审批。
6. **影子评估：**使用策略仿真或设备候选配置评估影响范围，但不把影子结果当作公网效果。
7. **小范围发布：**先在一个 Provider/PoP/前缀或实验范围应用。
8. **路由验证：**查看 Loc-RIB、Adj-RIB-Out、上游/外部 Route Collector 视图。
9. **业务验证：**测量真实入向流量、用户体验、链路负载和成本变化。
10. **继续、暂停或回滚：**根据证据判断，不按预设流量比例盲目加大调节。

一次调优应有一个主要变化变量。不要同时修改 Community、MED、Prepend 和前缀粒度，否则即使流量变化，也难以判断哪项动作产生了效果。

## 10. CDN 业务场景：用户入向与 Origin 回源分开治理

### 10.1 用户流量进入 CDN

用户访问 Anycast CDN 服务前缀时，流量可能通过多个 Transit Provider 和 Peer 进入。调优目标可能是：
- 将特定 ISP/ASN 的流量引导到体验更好的入口。
- 将过载 Provider 的部分用户流量迁往有余量的路径。
- 让特定区域或接入网络优先进入指定 PoP。
- 在维护期间降低某个入口的路由吸引力。

注意：用户源 IP 属于某个运营商，不代表一定从该运营商直连到 CDN。上游、对等、转接和远端 Local Preference 都可能影响实际路径。最终要以接口/流量采样、路由观测和真实请求命中 PoP 的证据归因。

### 10.2 CDN 回源流量离开网络

Edge 缓存未命中后向 Origin 回源，属于出向流量。应按：
- Origin 前缀或服务域名解析结果。
- Region/PoP。
- 回源类型和内容大小。
- 上游带宽成本与合同峰值。
- RTT、丢包、连接成功率与源站配额；

设置本 AS 的出口 LOCAL_PREF/路由策略。不要把用户入向 Provider Community 当作控制回源出口的工具。

### 10.3 双向路径可能不对称

入向路径经 Provider P 进入，回程却经 Provider Q 离开，不一定是故障；但需要验证：
- Stateful Firewall、NAT 和连接跟踪是否支持非对称路径。
- DDoS 清洗和安全设备是否要求固定路径。
- 回源响应或大文件下载是否因非对称路由出现质量问题。
- 计费是否按不同方向分别计算。
- 故障切换后是否存在回程黑洞。

BGP 路由选择和业务连接路径需要分开观察，不能只检查一个方向。

## 11. 流量测量：不能只看 BGP 路由变化

### 11.1 路由层指标

- 每个 Prefix 在每个 Provider/Peer 的公告状态。
- AS_PATH、MED、Community 和 Next Hop 变化。
- 多视角 Route Collector/Looking Glass 可见性。
- Peer Session 状态、路由更新量和撤回量。
- Provider 返回的策略生效或工单确认状态。

### 11.2 流量层指标

- 每个上游接口的入/出字节、pps、流数。
- 按 Provider、PoP、Region、服务和地址族聚合的流量。
- IPFIX/NetFlow/sFlow 的采样比例和丢失率。
- 接口错误、丢包、队列、利用率和突发峰值。
- 预期流量比例与实际承载比例的偏差。

要特别注意：接口总流量可能混入控制流量、回源、跨 PoP 或其他客户服务；必须根据方向和业务标签拆分，避免把所有入接口字节都当作用户访问 CDN 的流量。

### 11.3 用户体验指标

- 按 ISP/ASN/Region/PoP 统计的 TCP Connect、TLS Handshake、HTTP 错误率。
- RTT、丢包、重传和 TTFB 分位数。
- 下载/播放成功率和中断率。
- 缓存命中率、回源压力和 Origin 延迟。
- RUM 样本量、覆盖率、采样偏差和数据新鲜度。

如果流量份额改善但用户体验恶化，不能把调优判定为成功。

## 12. BGP TE 的稳定性：防止控制器与路由策略互相振荡

### 12.1 常见正反馈

1. Provider P 流量占比上升，控制器判定 P 过载。
2. 控制器增加 P 的 Prepend 或要求 Provider 降低本地偏好。
3. 流量集中迁往 Q，Q 开始过载。
4. 控制器再次反向调整 P。
5. Provider 的路由偏好、网络 catchment 和实际流量在反馈延迟下反复变化。

这不是简单的权重平滑问题，而是多个 AS 各自决策、路由收敛延迟和真实用户需求共同组成的分布式控制系统。

### 12.2 防振荡策略

- 明确一个 BGP TE 主控制器，避免多个控制器同时修改同一前缀/邻居。
- 使用策略版本、epoch 和唯一写入者。
- 使用死区、滞回、最小保持时间和冷却期。
- 限制每次调整的动作幅度，例如 Prepend 档位或社区等级变化。
- 一次只对一个 Provider/前缀维度调整，避免同时改变多个变量。
- 每步变化后等待路由视图和真实流量达到可评估状态。
- 容量数据或流量归因不可信时，停止自动调优。
- 故障撤告和安全保护应有独立高优先级通道，不被普通 TE 冷却时间阻塞。

### 12.3 控制周期应匹配反馈时延

入向路由调优的反馈时延来自：
- 路由公告传播。
- 远端 AS 路由重算。
- 运营商策略更新。
- DNS 缓存和客户端连接复用。
- 长连接持续时间。
- 真实流量采样和聚合窗口。

不能以秒级 CPU 指标变化为触发依据，立刻修改公网 BGP 属性。控制器至少要等待到足够多的路由和业务证据成熟，再评估该步动作。

## 13. 成本、容量和可靠性约束

BGP TE 只能在可行路径之间优化，不能让价格或流量份额优先于硬约束。

硬约束：
- Provider/Peer 路径健康、路由可达和策略已授权。
- 目标 PoP 与出口链路有承接容量。
- N-1/N-k 故障场景仍保留安全余量。
- Origin 回源和关键租户配额足够。
- 不能违反服务 SLO、数据驻留和合规要求。
- 不能造成错误前缀传播、ROA Invalid 或路由泄漏。

软目标：
- 降低上游流量成本。
- 改善特定 ISP/Region 的用户体验。
- 优化入/出向带宽利用率。
- 提高故障冗余和运营商路径多样性。
- 改善跨区域流量分布和缓存局部性。

成本模型要区分固定承诺、边际流量费、95th percentile、跨区域和方向性费用。减少某条链路的短时流量不一定降低最终账单，必须结合计费窗口和合同计算。

## 14. Go 侧 Provider Community Catalog 与策略编译示例

下面代码只将经过验证的 Provider Community 目录编译为受限的出站属性动作。它不包含真实运营商社区值，也不直接构造或发送 BGP UPDATE。

~~~go
package trafficengineering

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

type InboundIntent uint8

const (
	IntentNeutral InboundIntent = iota
	IntentPrefer
	IntentDePrefer
)

type ProviderCapability struct {
	ProviderID string

	// Values must come from the provider's published policy catalogue.
	// The map key is an intent, and the uint32 value is a standard community.
	CommunityByIntent map[InboundIntent]uint32

	MaxPrepend int
	SupportsIPv4 bool
	SupportsIPv6 bool
}

type Catalog struct {
	Providers      map[string]ProviderCapability
	AuthorizedPrefixes map[string]struct{}
}

type Request struct {
	ProviderID  string
	Prefix      netip.Prefix
	Intent      InboundIntent
	PrependCount int
	PolicyVersion uint64
}

type RouteAction struct {
	ProviderID string
	Prefix      netip.Prefix
	Communities []uint32
	PrependCount int
	PolicyVersion uint64
}

func Compile(c Catalog, req Request) (RouteAction, error) {
	if req.PolicyVersion == 0 {
		return RouteAction{}, errors.New("policy version must be non-zero")
	}
	if !req.Prefix.IsValid() || req.Prefix != req.Prefix.Masked() {
		return RouteAction{}, errors.New("prefix must be valid and canonical")
	}
	if _, ok := c.AuthorizedPrefixes[req.Prefix.String()]; !ok {
		return RouteAction{}, fmt.Errorf("prefix %s is not authorized", req.Prefix)
	}

	provider, ok := c.Providers[req.ProviderID]
	if !ok || strings.TrimSpace(provider.ProviderID) == "" {
		return RouteAction{}, fmt.Errorf("provider %q is not in the capability catalogue", req.ProviderID)
	}
	if provider.ProviderID != req.ProviderID {
		return RouteAction{}, errors.New("provider catalogue key mismatch")
	}
	if req.Prefix.Addr().Is4() && !provider.SupportsIPv4 {
		return RouteAction{}, errors.New("provider does not support IPv4 for this policy")
	}
	if req.Prefix.Addr().Is6() && !provider.SupportsIPv6 {
		return RouteAction{}, errors.New("provider does not support IPv6 for this policy")
	}
	if req.PrependCount < 0 || req.PrependCount > provider.MaxPrepend {
		return RouteAction{}, fmt.Errorf("prepend count %d exceeds provider policy", req.PrependCount)
	}

	action := RouteAction{
		ProviderID:  req.ProviderID,
		Prefix:      req.Prefix,
		PrependCount: req.PrependCount,
		PolicyVersion: req.PolicyVersion,
	}

	if req.Intent != IntentNeutral {
		community, found := provider.CommunityByIntent[req.Intent]
		if !found {
			return RouteAction{}, fmt.Errorf(
				"provider %q does not define community for intent %d",
				req.ProviderID, req.Intent,
			)
		}
		action.Communities = []uint32{community}
	}

	return action, nil
}
~~~

### 14.1 代码边界

- Community 数值必须由 Provider 正式目录注入；代码不生成、不猜测运营商私有语义。
- 该示例只处理 Standard Community 的 32-bit 数值；Large Community 应使用独立的三字段类型和 Provider 能力定义。
- Prefix 采用精确授权匹配，避免调用方随意扩大公告范围。
- PrependCount 只是请求的动作参数，不代表真实流量比例变化。
- 生产实现还要加入邻居 Scope、AFI/SAFI、最大公告前缀数、ROA/Max Length、策略版本、审批、变更 TTL、幂等键、单写者和路由回读。
- 发布完成必须检查 Adj-RIB-Out、Provider/外部路由视图以及真实用户流量，不能把本地 API 成功当成业务结果。

## 15. 测试矩阵与策略验收

| 类别 | 测试场景 | 预期结果 |
|---|---|---|
| 方向性 | 用出向 LOCAL_PREF 控制用户入向 | 设计评审指出方向错误 |
| LOCAL_PREF | 选择 Origin 回源出口 | 本 AS 内按已验证策略选路 |
| Community | 使用目录中支持的 Prefer/DePrefer 值 | 编译出受限策略动作 |
| Community | Provider 未定义某类意图 | 拒绝编译，不猜测社区值 |
| Community | 运营商文档版本过期 | 阻止自动执行并要求重新验证 |
| MED | 同一 Provider 两个入口 | 仅在对方支持比较 MED 时生效 |
| MED | 不同 Provider 之间比较 | 不把 MED 视为跨 AS 全局排序 |
| Prepend | 不同上游不同 prepend 档位 | 观察路径和实际流量，不假设固定比例 |
| Prefix Scope | 未授权前缀或不支持 AFI | 拒绝发布 |
| More-Specific | 超过 Provider 过滤范围 | 阻止公告 |
| More-Specific | ROA Max Length 未覆盖 | 阻止公告并报告授权差异 |
| Selective Advertisement | 单一上游撤告 | 先检查备用路径与故障承接容量 |
| 流量测量 | 路由变化但实际入向流量不变 | 标记无可证明效果，不继续叠加动作 |
| 流量归因 | 上游接口混入回源和管理流量 | 使用方向和服务维度拆分 |
| 用户体验 | 流量分布改善但 P95/错误率恶化 | 暂停或回滚 |
| 容量保护 | 目标 Provider 余量不足 | 不允许向该路径转移更多流量 |
| 防振荡 | 多次调权导致流量来回跳 | 触发滞回、冷却期和自动停止 |
| 控制器冲突 | 两个控制器修改同一 Prefix/Provider | 由单写者/epoch 拒绝旧版本 |
| 故障恢复 | TE 过程中 Provider 路径失效 | 紧急撤告优先于普通调优冷却 |
| 双向路径 | 入向和回程 Provider 不同 | 验证防火墙、NAT、状态和计费 |

## 16. 面试设计题：设计多上游 CDN 的 BGP 流量工程平台

某 CDN 有两个 Transit Provider、若干 IXP Peer 和多个 Anycast PoP。用户流量大部分从 Provider P 进入，但 P 在部分运营商区域的成本较高，且某些 ISP 的 RTT 高于 Provider Q。与此同时，Edge 回源流量也需要在 P/Q 之间控制成本。

请回答：

1. 如何区分用户流量入向 TE 与 Edge 回源出向 TE？
2. 为什么 LOCAL_PREF 能控制本 AS 出向，但不能直接控制互联网入向？
3. AS_PATH Prepend 为什么无法保证精确的流量分配比例？
4. MED 的作用对象是什么，为什么不能跨 Provider 简单比较？
5. 如何把 Provider Community 设计成版本化、可审计的外部策略 API？
6. Standard Community 与 Large Community 的结构和适用场景有什么差异？
7. 如何通过 Prefix、Provider、Region、ISP/ASN 和 PoP 维度归因实际流量？
8. 如何使用用户体验、容量余量、链路成本和故障域约束评价 TE 效果？
9. 如何设计分步调整、冷却期、滞回和自动回滚？
10. 当某条入向路径改变但用户实际流量没有变化时，如何定位原因？
11. 如何处理 Provider 失效、Selective Advertisement 和备用路径？
12. 如何防止社区值误用、错误更具体公告和路由泄漏？

优秀答案应体现：**出向由本 AS 策略直接选择；入向通过 Provider 和远端 AS 的策略间接影响；社区是供应商契约而不是全球标准；流量份额只能观测和近似调优；任何动作都必须受健康、容量、合规和业务体验硬约束。**

## 17. 设计验收清单

- [ ] 能清楚解释出向/入向流量是相对于本 AS 的方向。
- [ ] 能说明 LOCAL_PREF 不能作为控制其他 AS 入向流量的直接工具。
- [ ] 能解释 AS_PATH Prepend 的启发式属性和局限。
- [ ] 能说明 MED 是面向相邻 AS 多入口的非传递属性。
- [ ] 能设计 Provider Community Catalog，且不假设社区数值有跨供应商的统一语义。
- [ ] 能区分 Standard Community 与 Large Community。
- [ ] 能按 Provider/Prefix/PoP/Region/ISP 归因流量。
- [ ] 能区分路由可见性变化与真实用户流量变化。
- [ ] 能将成本、容量、SLO 和 N-1 故障承接纳入硬约束。
- [ ] 能设计小步发布、观察、暂停、恢复和审计流程。
- [ ] 能识别 More-Specific 和 Selective Advertisement 的传播风险。
- [ ] 能说明 Go 策略编译器只生成受限动作，不能直接保证真实流量比例。

## 18. 本课结论

BGP 流量工程的关键，是正确区分谁在做选择，以及本 AS 能够控制到什么程度。

- 本 AS 的出向路径，可以用 LOCAL_PREF、Multipath 和本地策略进行相对直接的控制。
- 面向本 AS 的入向路径，只能通过 Provider Community、AS_PATH Prepend、MED、选择性公告或受控前缀粒度影响远端网络的选择。
- Provider Community 是供应商定义的策略接口，必须文档化、版本化、审批和验证。
- AS_PATH Prepend 和 MED 都不能直接换算成目标流量比例。
- 路由属性变化必须与接口流量、路由视图、PoP 命中和用户体验共同验证。
- 所有流量工程动作都要在健康、容量、合规和 N-1 承接约束内执行。

**BGP TE 是分布式路径偏好治理，不是集中式流量百分比分配。**可靠的做法不是追求一个看似精确的流量比例，而是通过受控策略逐步改善路径质量、成本和承载稳定性，并以真实业务指标证明收益。

## 19. 标准与延伸阅读

- [RFC 4271：A Border Gateway Protocol 4 (BGP-4)](https://www.rfc-editor.org/rfc/rfc4271.html)：AS_PATH、MED、LOCAL_PREF 与 BGP 决策过程。
- [RFC 1997：BGP Communities Attribute](https://www.rfc-editor.org/rfc/rfc1997.html)：Standard Community 与 Well-known Community 语义。
- [RFC 1998：An Application of the BGP Community Attribute in Multi-home Routing](https://www.rfc-editor.org/rfc/rfc1998.html)：通过社区让客户请求 Provider 调整其内部 LOCAL_PREF 的多宿主应用。
- [RFC 8092：BGP Large Communities Attribute](https://www.rfc-editor.org/rfc/rfc8092.html)：三字段 Large Community，支持四字节 ASN 命名空间。
- [RFC 7454：BGP Operations and Security](https://www.rfc-editor.org/rfc/rfc7454.html)：BGP 前缀过滤、社区清洗、AS_PATH 过滤和运营安全实践。
- [RFC 4786：Operation of Anycast Services](https://www.rfc-editor.org/rfc/rfc4786.html)：Anycast catchment、路由拓扑、服务部署和观测边界。
- [RFC 8212：Default External BGP Route Propagation Behavior without Policies](https://www.rfc-editor.org/rfc/rfc8212.html)：eBGP 缺少显式策略时的默认传播边界。
