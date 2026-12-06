# 第一百零七课：GSLB BGP 路由泄漏、前缀劫持与路由安全治理

> **课程定位：**面向多 PoP、多上游、多运营商 CDN 网络，建立 BGP 路由发布的授权、过滤、检测、处置和恢复闭环。本课聚焦路由控制平面的错误传播与恶意路由事件，不重复第 106 课的 Anycast 宣告状态机，也不把一般 GSLB API 权限控制当作 BGP 路由安全的全部。

> **标准状态说明：**截至 2026-12-06，ASPA AS_PATH 验证最新工作版本为 draft-ietf-sidrops-aspa-verification-32，仍属于 Internet-Draft，处于 IESG Evaluation 阶段，不能称为已发布 RFC。标准状态会变化，部署决策应重新核验 IETF Datatracker。

## 1. 学习目标与安全边界

完成本课后，应能够：

- 区分前缀劫持、路由泄漏、错误起源、路径操纵、错误更具体路由和内部路由外泄。
- 解释 RPKI、ROA、ROV、IRR、BGP Roles/OTC、ASPA 和 BGPsec 的能力边界。
- 为 CDN 自有前缀建立精确的 Origin AS、前缀长度、PoP、上游和地址族授权清单。
- 设计 BGP Import/Export 策略、前缀过滤、最大前缀、AS_PATH 检查和邻居角色约束。
- 从多个路由观测点检测 MOAS、Origin 变化、异常 more-specific、AS_PATH 变化和传播范围异常。
- 把路由控制面异常与真实业务可达性、PoP 命中、TLS/HTTP 体验和容量状态关联。
- 设计路由安全事件的分级、证据保全、上游协调、缓解、恢复和复盘流程。
- 定义 Go 侧前缀发布授权校验契约，并明确本地策略校验与实际 BGP 执行的边界。

本课治理的对象有三个层次：

1. **自身发布面：**自己的 ASN、前缀、ROA、路由策略、路由代理和上游邻居。
2. **外部路由面：**互联网中其他 AS 如何传播、过滤、选择和观察到这些路由。
3. **业务承载面：**用户真实流量最终进入哪个 PoP，服务是否可用，是否出现黑洞、绕路或容量冲击。

不能把某一个路由状态当作端到端安全结论。路由被本地设备接受，不代表公网传播正确；公网可见，不代表用户路径正确；ROV Valid，也不代表整条 AS_PATH 没有泄漏。

## 2. 威胁分类：不要把所有异常都称为“劫持”

### 2.1 前缀起源劫持（Origin Hijack）

未经授权的 AS 宣告某个目标前缀，或宣告了目标前缀的更具体子网，使部分网络将流量引向非预期 Origin AS。

需要注意：
- ROV 能基于 ROA 判断路由的 Origin AS 与前缀授权是否匹配。
- 如果合法 Origin AS 的 ROA 缺失，异常路由可能显示 NotFound，而不是 Invalid。
- 如果 ROA 的 Max Length 设置过宽，未经授权的更具体公告也可能落在允许范围内。
- 对 Anycast CDN 来说，攻击者不一定需要拿到源站数据；仅仅改变路由入口就可能造成流量绕路、丢包或被错误承载。

### 2.2 路由泄漏（Route Leak）

路由泄漏不是简单的 Origin AS 错误，而是一个 AS 把从某类邻居学到的路由传播给不应该收到该路由的邻居，违反了预期的商业或拓扑传播关系。

典型场景：
- 从一个 Transit Provider 学到的路由又转发给另一个 Provider。
- 从 Peer 学到的路由被传播给另一个 Peer 或 Provider。
- 客户网络把不应外传的内部前缀或更具体前缀发给上游。
- Route Server 或多层转接关系中的路由传播策略配置错误。

路由泄漏可能仍然保留合法的 Origin AS 和原始前缀，因此仅依赖 ROV 不能识别所有 route leak。RFC 7908 对路由泄漏给出了定义和分类；RFC 9234 使用 BGP Role 与 OTC 属性增强泄漏预防和检测。

### 2.3 更具体前缀与覆盖路由异常

更具体的路由在最长前缀匹配中可能优先于聚合路由。即使更具体路由只在短时间内发布，也可能把部分流量从原路径引走。

风险包括：
- PoP 内部或基础设施地址意外泄漏到公网。
- 某个服务前缀被错误拆分并跨上游传播。
- 路由策略发布错误的 Max Length 或允许范围。
- 维护/回滚过程意外保留旧的更具体路由。

### 2.4 AS_PATH 操纵与路径关系异常

AS_PATH 的变化可能来自合法路径选择、AS prepend、路由服务器行为、联盟或网络重构，也可能来自路径伪造或不符合提供商关系的传播。

不能只依据 AS_PATH 变长就认定劫持，也不能把“路径中出现了某 AS”直接当作路径真实性证明。路径判断必须结合邻居关系、策略上下文和可验证的路径安全机制。

### 2.5 故障、误配置与恶意行为必须区分

同一类外部症状可能由不同原因产生：
- 内部发布流水线把错误前缀推送到了上游。
- 上游过滤列表没有及时同步。
- 邻居关系或社区映射配置错误。
- 对端路由泄漏。
- 未授权 Origin AS 宣告。
- 路由收集器或探测点数据异常。

先建立证据和影响范围，再确定根因；不要在证据不足时把所有事件都定性为攻击。

## 3. 威胁模型：从前缀资产到用户请求

### 3.1 关键资产

至少维护以下资产清单：

- IPv4/IPv6 地址资源及 RIR 注册信息。
- 自有 ASN、备用 ASN、迁移 ASN 和授权代播 ASN。
- 服务前缀、聚合前缀、PoP 专用前缀和内部基础设施前缀。
- ROA、IRR Route/Route6 对象和 RPKI 发布仓库。
- eBGP/iBGP 邻居、上游、Peer、Customer、Route Server 和 DDoS 清洗供应商。
- Import/Export Policy、Prefix List、AS_PATH List、Community Map 和 Max-Prefix。
- 路由代理、配置生成器、审批记录、凭证和自动化发布任务。

### 3.2 威胁主体与入口

- 外部 AS：错误或恶意宣告、泄漏或操纵路径。
- 上游供应商：过滤策略错误、传播范围错误、路由社区映射错误。
- 内部工程系统：错误的前缀库存、策略生成、配置发布或回滚。
- 被盗凭证/越权用户：修改 ROA、邻居、前缀或导出策略。
- 观测系统：数据延迟、采集缺失、时间戳错乱或错误归因。
- 供应商/清洗服务切换：备用 ASN 或临时路径未预先授权。

### 3.3 核心安全目标

| 目标 | 要回答的问题 |
|---|---|
| Origin 授权 | 哪些 ASN 可以宣告哪些前缀和更具体长度？ |
| 传播约束 | 哪类邻居可以收到从哪类邻居学习的路由？ |
| 变更可信 | 谁批准了路由策略、ROA 和供应商授权变更？ |
| 最小暴露 | 内部前缀、管理网段和不应外传的更具体路由是否被挡住？ |
| 可检测 | 是否能在多视角识别异常起源、路径和传播范围？ |
| 可恢复 | 是否有经过验证的撤告、过滤、备用路径和回滚机制？ |
| 业务保护 | 路由异常时，Edge 容量、源站和用户体验是否有保护措施？ |

## 4. 自有前缀授权清单：安全策略的事实来源

### 4.1 建立唯一前缀资产目录

每个前缀条目建议包含：

- Prefix、Address Family、最小/最大允许前缀长度。
- Origin AS 集合和授权 ASN 角色。
- 关联 Service、Region、PoP 与业务等级。
- 允许宣告的上游、Peer、DDoS 清洗服务和传播范围。
- ROA 状态、IRR 对象、RPKI Repository 来源及最近验证时间。
- 生效时间、失效时间、审批单、策略版本和变更责任人。
- 是否为聚合前缀、服务前缀、Anycast 前缀或临时迁移前缀。

前缀库存必须作为控制面策略的权威输入。不要让路由代理在执行时根据自由文本、用户提交的 ASN 或不完整的 IPAM 查询临时猜测授权。

### 4.2 Origin AS 与 Max Length 必须最小化

ROA 授权由 Prefix、Max Length 和 Origin AS 构成。Max Length 不应为了“以后可能拆分”而随意设置过宽。

错误示例：
- 服务实际只需要宣告一个聚合前缀，却授权大量任意更具体长度。
- 为迁移 ASN 新增授权，但迁移完成后没有收回旧的临时授权。
- 把某个客户代播前缀和自己的服务前缀放在一个过大的授权对象里。
- 多个 Origin AS 的角色、有效期和备用状态不清晰。

推荐原则：
- 为实际需要的最小前缀集合创建 ROA。
- 对合法多 Origin 场景逐个列出并说明用途。
- 只授权需要的 Max Length。
- 对临时 ASN、清洗供应商和迁移阶段设置明确的生效/回收流程。
- 在修改 ROA 前先确认所有合法宣告路径已具备授权，避免变更窗口产生 ROV Invalid。

### 4.3 ROA 与 IRR 的定位不同

- ROA 是 RPKI 中由资源持有者签名的 Origin 授权对象，供 ROV 验证使用。
- IRR Route/Route6 对象用于表达前缀与 Origin AS 的路由注册信息，常被网络用于生成过滤列表。
- IRR 数据质量、授权流程和对象新鲜度由对应注册库与维护流程决定；不能把 IRR 对象等同于密码学授权。
- 运营商可能同时使用 IRR、RPKI、人工前缀清单和客户合同进行过滤；必须确认对方实际策略。

## 5. RPKI / ROA / ROV：能验证起源，不验证全部路径

### 5.1 三种 ROV 状态

| 状态 | 语义 | 运维处理 |
|---|---|---|
| Valid | 路由前缀与 Origin AS 被至少一个有效 VRP 覆盖，且长度满足授权 | 通过起源授权检查，但仍要检查传播关系和业务可达性 |
| Invalid | 存在覆盖关系，但 Origin AS 不匹配，或前缀长度超过授权 Max Length | 对自有前缀应优先阻止发布；对外部路由按明确策略拒绝或隔离 |
| NotFound | 没有可覆盖该公告的有效 VRP | 不等于被判定为劫持；结合前缀资产和风险策略处理 |

还必须区分 ROV 的 Unknown/Unavailable 与 NotFound：
- NotFound 是验证结果：当前 VRP 集合中没有覆盖该路由的授权。
- Unknown/Unavailable 是验证服务或数据链路无法提供可信的新鲜结果。
- Cache 过期、RTR 会话中断、VRP 更新延迟和本地验证器故障，都可能造成验证状态不可信。

不能把 NotFound 简单视为 Invalid；也不能把验证器不可用时的缓存旧状态当成实时可信状态。

### 5.2 ROV 的覆盖边界

ROV 主要检查前缀起源授权，不能单独回答：

- 中间 AS 是否按照客户/供应商/Peer 关系传播路由。
- AS_PATH 是否存在合法但异常的传播路径。
- 具有合法 Origin AS 的路由是否被其他 AS 泄漏。
- 实际数据路径是否到达正确的服务节点。
- Origin AS 内部是否把流量交给了正确的 PoP。

因此必须组合使用：前缀本地白名单、ROV、BGP Role/OTC、路径异常检测、路由观测和真实业务探测。

### 5.3 ROA 变更的安全发布

ROA 变更流程建议：

1. 从已审批的前缀资产目录生成差异。
2. 校验 Prefix、Origin AS、Max Length 和有效期。
3. 对所有合法上游和备用 Origin 做影响分析。
4. 先发布授权，再观察 RPKI Repository、Rsync/ RRDP 和验证器的传播。
5. 确认关键验证视角已看到期望 VRP 后，再发布对应 BGP 路由。
6. 观察 Valid/Invalid/NotFound 变化以及上游过滤状态。
7. 回收过期授权，并保留变更审计。

不要假设 ROA 发布成功的瞬间，全球所有验证器和路由器都已更新。

## 6. 路由泄漏预防：Import/Export Policy 与邻居关系

### 6.1 为每条 eBGP 邻居记录关系类型

每个 eBGP Session 应明确声明：
- Provider：本 AS 为对端提供 Transit。
- Customer：本 AS 从对端购买 Transit。
- Peer：双方为横向对等关系。
- Route Server / RS-Client：通过 IXP Route Server 交换路由。
- Complex：同一邻接在不同前缀或业务上具有复合关系，需要显式拆分策略。

这些角色是路由传播关系，不应直接等同于合同付款或商业客户等级。关系类型应由网络工程和商务合同共同确认，并有变更审批。

### 6.2 经典 Import/Export 约束

在常见的无复杂关系模型中：
- 从 Customer 学到的路由，可以按策略传播给其他 Customer、Peer 和 Provider。
- 从 Provider 或 Peer 学到的路由，通常只向 Customer 传播。
- 本地起源路由按授权策略发布。
- 从某个邻居学到的路由不应因为默认导出策略而意外送到另一个不允许的邻居。

具体规则必须结合 Route Server、联盟、私有互联、客户多归属、付费对等和供应商合同，不应机械套用一张固定表。

### 6.3 RFC 9234：BGP Roles 与 OTC

RFC 9234 为 eBGP OPEN 增加 BGP Role Capability，用来协商双方邻居关系，并定义 Only to Customer（OTC）可选传递属性。

其核心思想：
- 邻接建立时确认本地与远端的 BGP Role。
- 路由从 Provider、Peer 或 Route Server 等非客户方向进入时，按规定设置/处理 OTC。
- 带有 OTC 的路由不能被错误地继续传播给 Provider、Peer 或 Route Server。
- 接收方可以利用 OTC 识别中间 AS 发生的某些路由泄漏。

OTC 不是全能防泄漏机制：
- 需要双方和路径中相关设备支持、正确配置并保留属性。
- 复杂邻接、旧设备和非合规网络可能限制端到端效果。
- BGP Role 配错可能造成合法路由无法传播。
- 它不负责验证 Origin AS，也不负责检测所有前缀劫持。

应先在实验和非关键邻接验证互操作性，再按供应商能力逐步启用。

## 7. 路由发布过滤：默认拒绝比事后发现更可靠

### 7.1 Export Allowlist

对 CDN 自有网络，最关键的原则是：向每个外部邻居只发布经批准的前缀集合。

导出前至少检查：
- Prefix 是否属于已批准的自有资源或被授权代播资源。
- Origin AS 是否为当前邻居策略允许的 ASN。
- Prefix Length 是否在范围内。
- 是否属于内部管理网、链路地址、测试前缀或不应外传的子网。
- 是否允许向该 Neighbor Role 和 Provider 发送。
- Community 是否来自允许的策略集合。
- 是否超过前缀数量、速率和会话级变化预算。

### 7.2 Import Filter

接收路由时根据邻居角色和业务需求过滤：
- 拒绝不应路由的特殊用途和不可全球路由前缀。
- 拒绝超过合同和运营商约定长度的路由。
- 根据前缀清单、IRR、RPKI 和邻居角色核验客户路由。
- 对自身前缀、错误私有 ASN、异常 AS_PATH 和默认路由设置明确规则。
- 避免过滤规则破坏多归属、DDoS 清洗和灾备路径。

### 7.3 Max-Prefix 与异常速率保护

Max-Prefix 保护的是邻居发送的前缀数量，不等同于完整的路由安全策略。设置阈值时要考虑：
- 正常路由数量的历史分布。
- 业务扩容、Peer 新增和全表切换。
- IPv4 与 IPv6 分开计数。
- Route Server、Transit、Customer 的规模差异。
- 达到阈值后的动作：告警、拒绝新增、关闭会话或分级降级。

不能随意设置过低阈值，否则正常路由增长会让整个邻接被关闭；也不能为了避免告警把阈值设得无限大。

### 7.4 AS_PATH 与 Community 清洗

- AS_PATH 过滤应识别不允许的私有 ASN、非法本地 AS、异常路径形态和不允许的路径来源。
- 不能仅凭 AS_PATH 长度判断恶意行为。
- Community 应采用 allowlist，限制上游流量工程社区和 BLACKHOLE 社区的使用范围。
- 不应把客户可提交的任意 Community 原样传播到所有上游。
- 对跨供应商的内部策略标签，应在边界转换成供应商明确认可的社区值。

RFC 7454 提供了 BGP 会话保护、前缀过滤、Max-Prefix、AS_PATH 过滤、Route Flap Dampening 和 Community Scrubbing 等运维建议。

## 8. 路径验证机制：ROV、ASPA 与 BGPsec 不要混为一谈

### 8.1 ROV

ROV 检查 Origin AS 是否得到 ROA 授权。它是目前可运维使用的起源验证机制之一，但不能证明中间路径关系正确。

### 8.2 BGP Roles / OTC

RFC 9234 利用邻接角色协商和 OTC 属性，约束部分路由传播行为并提供泄漏信号。它解决的是传播关系问题，不是密码学验证整条路径。

### 8.3 ASPA

ASPA（Autonomous System Provider Authorization）由 AS 在 RPKI 中声明其 Provider 集合，可用于对 AS_PATH 的提供商关系进行验证，帮助识别某些路径泄漏和操纵。

**时效边界：**截至 2026-12-06，draft-ietf-sidrops-aspa-verification-32 于 2026-12-01 更新，Datatracker 显示处于 IESG Evaluation，安排在 2026-12-17 的 IESG telechat 议程，仍是 Internet-Draft，而不是 RFC。算法、状态分类和实现细节可能继续变化，生产支持情况也必须按路由器软件版本核验。

### 8.4 BGPsec

BGPsec 通过对路径信息进行密码学签名，提供与普通 Origin Validation 不同的 AS_PATH 安全能力。它的协议复杂度、密钥基础设施、设备支持和跨域部署要求较高，不能假设互联网所有路径均已启用。

### 8.5 机制能力对照

| 机制 | 主要验证对象 | 能发现的问题 | 不能替代 |
|---|---|---|---|
| Prefix Allowlist | 自有地址与授权前缀目录 | 未授权前缀、错误长度、错误邻居导出 | 外部 AS_PATH 真实性 |
| ROV | Prefix + Origin AS | Origin 不匹配、超过 ROA Max Length | 中间 AS 泄漏 |
| IRR Filter | 路由注册对象 | 与登记策略不一致的公告 | 密码学授权和实时路径检测 |
| BGP Role / OTC | 邻居关系与传播属性 | 某些关系违规的路由传播 | Origin 授权、全路径加密验证 |
| ASPA | AS 与 Provider 声明的关系 | 某些 AS_PATH 关系异常和泄漏 | Origin 授权的替代品 |
| BGPsec | 参与者签名的路径信息 | 路径签名链中的未授权修改 | 业务可达性、容量和服务健康 |

## 9. 多视角路由监控：从“出现变化”到“识别影响”

### 9.1 观测数据源

- 自有边界路由器的 Loc-RIB、Adj-RIB-In/Out 和路由策略计数。
- BGP Monitoring Protocol（BMP）或路由设备导出的更新事件。
- Route Collector，例如 RIPE RIS、Route Views 等公开路由观测平台。
- RPKI Validator / RTR Cache 的 VRP 和 ROV 状态。
- IRR 数据、前缀资产目录、ROA 与 ASN/邻居关系台账。
- 分布式主动探测、Traceroute、TCP/TLS/HTTP 业务探测。
- CDN 请求日志中的 PoP ID、Edge ID、ISP/ASN、连接和体验指标。

不同采集源的时间戳、覆盖视角、更新频率和数据延迟都不同。必须保留 Source、ObservedAt、ReceivedAt、Collector、Peer、AFI/SAFI 和数据质量状态。

### 9.2 关键检测信号

- **MOAS：**同一前缀同时被多个 Origin AS 宣告。可能是合法多归属，也可能是 Origin Hijack。
- **Origin Change：**原有前缀的 Origin AS 发生变化。
- **New More-Specific：**出现此前未授权或未预期的更具体前缀。
- **ROV Invalid：**路由与现有有效 VRP 不匹配。
- **AS_PATH Anomaly：**路径中出现不符合已知邻接关系或预期路径的变化。
- **OTC/Role Violation：**符合 RFC 9234 检测条件的传播关系异常。
- **Visibility Change：**某个区域/运营商视角突然看到或看不到路由。
- **Catchment Shift：**用户实际命中的 PoP 分布变化，与计划发布的路由策略不一致。
- **Reachability Degradation：**路由仍可见，但 TCP/TLS/HTTP 探测或真实用户请求失败。

### 9.3 不要仅凭 MOAS 直接报警为劫持

合法 MOAS 的来源包括：
- 有明确授权的多 Origin Anycast。
- 前缀迁移期间的新旧 ASN 并存。
- DDoS 清洗服务代播。
- 客户多归属或不同服务商的联合承载。
- 网络重构或临时灾备。

检测系统应把“授权多 Origin 目录”作为一等数据。未授权 MOAS 的风险等级更高，但仍要结合 ROA、邻居关系、路由可见性和业务路径证据。

### 9.4 路由数据不是全网实时真相

公开 Route Collector 只代表其采集点和邻居的路由视角；某条路径没有被观察到，不等于它没有在网络中传播。

路由检测系统应：
- 多区域、多运营商、多视角交叉验证。
- 对数据延迟和缺失建立 Unknown 状态。
- 同时比较自有设备、外部收集器和真实业务探测。
- 将告警标记为 Confirmed、Suspected、Informational 或 InsufficientEvidence。
- 保存原始 UPDATE、策略快照和采集来源，以支持事后复盘。

## 10. 异常检测与风险评估：避免规则误报

### 10.1 规则不是根因结论

建议把事件拆为：
- Signal：原始变化，例如某个 Origin AS 新增。
- Evidence：可验证证据，例如 ROA 状态、邻居角色、前缀授权、多个 Route Collector 视角。
- Hypothesis：可能原因，例如合法迁移、路由泄漏、起源劫持或数据源延迟。
- Impact：受影响服务、用户群、区域、运营商和 PoP。
- Decision：是否阻断、升级、通知上游或进入人工确认。

### 10.2 风险维度

风险评估可考虑：
- 是否命中自有或客户关键前缀。
- ROV 是否 Invalid，是否为 NotFound 或数据不可用。
- 是否出现未授权 Origin AS 或更具体前缀。
- 变化是否同时被多个独立观测点看到。
- 是否存在 BGP Role/OTC 违规信号。
- 真实业务流量是否出现 PoP 偏移、可达性下降或 RTT 突变。
- 是否影响大规模客户、关键业务或灾备能力。
- 当前路由策略能否安全撤销或通过上游过滤缓解。

不要把任意多个弱信号简单相加后自动执行全网撤告。安全动作的误判成本可能比单次告警误报更高。

### 10.3 告警抑制与升级

- 同一个 Prefix/Origin/事件窗口内合并重复告警。
- 变化恢复后保留完整事件，不直接删除告警历史。
- 只有多个独立证据源满足门槛，才从 Suspected 升级到 Confirmed。
- 路由采集器故障不能自动产生大规模劫持告警。
- 对自有前缀的 ROV Invalid、新增非授权 Origin 和未授权 more-specific 设高优先级。
- 任何自动封禁动作都必须有范围限制、审计记录和回滚条件。

## 11. 事件处置：发现异常后的安全操作顺序

### 11.1 第一阶段：确认事件和影响范围

1. 识别 Prefix、Address Family、Origin AS、AS_PATH、邻居和首次观察时间。
2. 对比自有前缀目录、ROA、IRR、授权代播和变更工单。
3. 从自有路由器与多个外部视角确认公告是否真实存在。
4. 判断是 Origin Hijack、Route Leak、误配置、合法切换还是数据异常。
5. 关联业务请求、用户命中 PoP、可达性、流量和容量变化。

### 11.2 第二阶段：限制传播和保护业务

根据根因选择动作：
- 自身误发布：优先撤回错误公告或修正精确的 Export Policy。
- 上游错误传播：联系上游 NOC，提供 Prefix、Origin、观察时间、AS_PATH 和期望传播关系。
- 非授权 Origin：推动相关上游执行精确前缀过滤/ROV 策略，检查自己的 ROA 是否正确。
- 错误 more-specific：按资产清单和路由证据处理，不应盲目发布更长的抢占路由。
- 路由泄漏：确认违反关系的邻接和传播方向，使用 RFC 9234 能力、过滤或上游策略限制泄漏路径。
- 用户流量受影响：启动业务降级、备用入口、容量保护和客户沟通流程。

### 11.3 不要使用“反向劫持”作为通用修复

遇到非法更具体路由时，不能简单地发布更长的前缀与对方竞争：
- 更长前缀可能同样被上游过滤。
- 可能扩大路由表和控制面负担。
- 可能引发新的前缀授权、ROA 和传播问题。
- 不能确保所有网络都会优先选择自己的路由。
- 可能掩盖真实根因并增加恢复复杂度。

缓解手段必须经过合法资源授权和上游协同，不能以扩大误宣告为代价。

### 11.4 第三阶段：恢复和复核

- 确认错误公告已撤回，相关路由过滤已生效。
- 从多个外部视角观察目标前缀的 Origin、AS_PATH 和可见性恢复。
- 验证真实用户流量命中正确 PoP，业务可达性与 SLO 恢复。
- 检查 DNS 缓存、连接复用、客户端重试和长连接残留。
- 重新计算恢复后的 PoP 容量及故障承接余量。
- 对临时 ROA、临时社区、供应商授权和临时过滤进行回收。
- 保留原始路由事件、策略版本、操作回执、上游沟通和业务影响记录。

## 12. CDN / Anycast 场景中的业务影响

### 12.1 流量偏移和错误 PoP 命中

一条路由变化可能只影响部分 AS、地区或运营商。全球探测正常并不代表目标 catchment 正常。

应将：
- 用户 ISP/ASN 与接入前缀。
- 路由观察点的 AS_PATH。
- 连接实际命中的 PoP/Edge ID。
- TLS/HTTP 状态和 TTFB。
- 带宽、PPS、连接数和回源压力；

按时间窗口关联，判断影响是路由绕行、黑洞、PoP 过载还是服务端故障。

### 12.2 Anycast 的特殊风险

同一个 Anycast 服务地址可能因为路由异常从一个 PoP 转向另一个 PoP。若目标 PoP 没有相同的服务配置、证书、内容版本、缓存数据或安全策略，就可能出现：
- TLS 证书或 SNI 配置不一致。
- 内容缓存未预热、回源量突然增加。
- 用户会话因跨 PoP 缺少状态而重置。
- 某个 PoP 的 Origin Pool 被突发流量压垮。
- 真实用户请求和 DNS/路由探测结果产生偏差。

所以路由安全不仅是网络可达性问题，也是容量、安全策略和业务一致性问题。

### 12.3 清洗供应商与多 Origin 授权

使用 DDoS 清洗供应商代播时，应明确：
- 哪些前缀、Origin AS、Max Length 和地址族被允许。
- 哪些场景可以启用代播，谁能触发。
- 清洗结束后如何撤回供应商路由并恢复原路径。
- 是否存在短时间双 Origin，及其路由和业务验证要求。
- 合同失效、供应商故障或误发布时如何阻断。
- 对应 ROA 与 IRR 是否预先准备，避免事件期间临时修改导致传播竞争。

## 13. 安全架构：从策略源到路由设备的可信链

### 13.1 组件边界

- **Prefix Registry：**维护自有前缀、Origin、Max Length、服务、PoP 和上游授权。
- **RPKI/IRR Sync：**读取并校验 ROA、VRP、IRR 和数据时间戳。
- **Neighbor Inventory：**维护 AS 关系、BGP Role、合同和社区能力。
- **Policy Compiler：**生成 Import/Export 过滤与路由属性策略。
- **Route Change Approval：**对前缀、Origin、邻居、Max Length 和传播范围变更做对象级审批。
- **Route Agent：**在本地执行签名/版本验证后的有限动作。
- **Route Monitor：**采集 BMP、RIB、外部 Route Collector 和告警信号。
- **Incident Orchestrator：**组织证据、通知、缓解任务、回滚和恢复验证。

### 13.2 控制面安全要求

- 变更输入使用结构化对象，不接受任意路由配置文本。
- 前缀和 Origin 的授权以资源目录为基准。
- 路由策略产物绑定版本、哈希、审批人和有效期。
- Route Agent 校验策略签名、目标设备、邻居范围和 epoch。
- 过期版本、重放命令和越权前缀必须拒绝。
- 设备命令超时后先查询实际状态再重试，不能假定执行未发生。
- 高风险变更支持影子校验、分批发布、快速停止和回滚。
- 所有发布、撤回和紧急过滤操作都生成审计事件。

### 13.3 数据面保护

- PoP 本地建立最大连接、带宽、PPS 和请求准入保护。
- 对绕路流量设置业务优先级和过载降级。
- 防止突然迁入流量放大缓存击穿和 Origin 负载。
- 业务入口保留真实 PoP 身份，可关联请求和路由变更。
- 当路由异常但暂时无法完成全球收敛时，业务侧仍要能保护源站和关键租户。

## 14. Go 侧前缀发布授权校验示例

下面示例只负责校验“本地是否允许发布某条前缀公告”。它不解析 BGP UPDATE，不实现 ROV 验证器，也不实现 AS_PATH 路径验证。真实系统应把可信 Prefix Registry 和 ROV 服务的标准化结果注入此校验层。

    package prefixpolicy

    import (
        "fmt"
        "net/netip"
    )

    type ROVState uint8

    const (
        ROVUnknown ROVState = iota
        ROVValid
        ROVInvalid
        ROVNotFound
    )

    type Policy struct {
        Aggregate       netip.Prefix
        MaxLength       int
        AllowedOrigins  map[uint32]struct{}
        RequireROAValid bool
    }

    type Announcement struct {
        Prefix   netip.Prefix
        OriginAS uint32
        ROV      ROVState
    }

    type Decision struct {
        Allowed bool
        Reason  string
        Warning string
    }

    func Evaluate(p Policy, a Announcement) Decision {
        if !p.Aggregate.IsValid() || p.Aggregate != p.Aggregate.Masked() {
            return Decision{Reason: "invalid_policy_aggregate"}
        }
        if p.MaxLength < p.Aggregate.Bits() || p.MaxLength > p.Aggregate.Addr().BitLen() {
            return Decision{Reason: "invalid_max_length"}
        }
        if !a.Prefix.IsValid() || a.Prefix != a.Prefix.Masked() {
            return Decision{Reason: "invalid_or_noncanonical_prefix"}
        }
        if a.Prefix.Addr().Is4() != p.Aggregate.Addr().Is4() {
            return Decision{Reason: "address_family_mismatch"}
        }
        if !p.Aggregate.Contains(a.Prefix.Addr()) ||
            a.Prefix.Bits() < p.Aggregate.Bits() ||
            a.Prefix.Bits() > p.MaxLength {
            return Decision{Reason: "prefix_outside_authorized_range"}
        }
        if _, ok := p.AllowedOrigins[a.OriginAS]; !ok || a.OriginAS == 0 {
            return Decision{Reason: "origin_as_not_authorized"}
        }
        if a.ROV == ROVInvalid {
            return Decision{Reason: "rov_invalid"}
        }
        if a.ROV == ROVUnknown {
            return Decision{
                Allowed: !p.RequireROAValid,
                Reason:  "rov_state_unknown",
                Warning: "validator_unavailable_or_state_untrusted",
            }
        }
        if a.ROV == ROVNotFound {
            return Decision{
                Allowed: !p.RequireROAValid,
                Reason:  "rov_not_found",
                Warning: "no_covering_vrp_is_not_the_same_as_rov_invalid",
            }
        }
        if a.ROV != ROVValid {
            return Decision{Reason: "unsupported_rov_state"}
        }
        return Decision{Allowed: true, Reason: "authorized"}
    }

### 14.1 代码边界与策略解释

- Aggregate 是资产目录中明确批准的聚合前缀，Prefix 必须在其地址族与覆盖范围内。
- MaxLength 限制允许的更具体路由长度，防止为了灵活性而过度授权。
- AllowedOrigins 约束允许的 Origin AS，覆盖正常宣告、备用 ASN 和经审批的清洗供应商。
- ROV Invalid 一律拒绝该条发布请求。
- NotFound 和 Unknown 语义不同；是否阻断由服务的发布风险策略决定，不能把 NotFound 当作 Invalid。
- 这段本地检查不会验证 BGP Role/OTC、AS_PATH、真实邻居关系或公网可见性。
- 生产系统还需校验策略版本、审批单、有效期、邻居方向、Community 和发布范围。

## 15. 测试矩阵与故障演练

| 类别 | 场景 | 预期结果 |
|---|---|---|
| 前缀资产 | 公告不属于授权聚合前缀 | 拒绝发布并记录原因 |
| 地址族 | IPv4 策略收到 IPv6 公告 | 拒绝并归类为配置错误 |
| 前缀长度 | 更具体公告超过 Max Length | 拒绝，防止超范围发布 |
| Origin AS | 未授权 ASN 作为 Origin | 拒绝并触发高优先级告警 |
| ROV | Invalid | 拒绝发布并检查 ROA/策略 |
| ROV | NotFound | 按策略降级或拒绝，不伪装成 Invalid |
| ROV | 验证服务不可用或数据过期 | 进入 Unknown，遵循 fail-open/fail-closed 明确策略 |
| ROA 发布 | 先发路由后发 ROA | 在验证传播完成前阻止不安全发布 |
| 合法 MOAS | 新旧 ASN 迁移期间同时宣告 | 只有授权 Origin 集合中的公告被接受 |
| 路由泄漏 | Provider 学到的路由被再次发给 Peer | Import/Export Policy 或 BGP Role/OTC 阻断 |
| OTC | 设备不支持或剥离 OTC | 降级到显式过滤并告警，不声称端到端已保护 |
| 内部路由外泄 | 内部地址或未批准更具体前缀向公网传播 | Export Allowlist 拒绝 |
| Max-Prefix | 邻居突然发送远超基线的前缀 | 触发分级保护并保留恢复路径 |
| Community | 客户试图携带未授权流量工程社区 | 边界清洗或拒绝 |
| 外部观测 | 单个 Route Collector 报告异常 | 先交叉验证，不直接执行全网撤告 |
| 多视角异常 | 多个独立视角观察到非授权 Origin | 升级事件并启动路由安全响应 |
| 用户影响 | 路由可见但 HTTP/TLS 探测失败 | 识别路由与服务层差异并启用业务保护 |
| 事件恢复 | 恶意/错误路由撤回但客户端路径尚未恢复 | 持续观察真实用户流量和业务 SLO |
| 供应商切换 | DDoS 清洗备用 Origin 尚未授权 | 阻止切换，要求提前准备 ROA/过滤授权 |
| 控制面 | 旧策略版本或重放命令试图改路由 | 拒绝并记录审计事件 |

## 16. 面试设计题：设计多上游 CDN 的 BGP 路由安全平台

某 CDN 在多个 PoP 通过两个 Transit Provider、多个 Peer 和一家 DDoS 清洗供应商发布 Anycast 前缀。某天外部路由观测发现一个关键服务前缀出现新的 Origin AS，同时部分运营商用户命中错误 PoP，业务错误率上升。

请设计安全治理和事件响应系统，回答：

1. 如何维护前缀、Origin AS、Max Length、上游和代播授权的唯一事实源？
2. ROV Valid、Invalid、NotFound 和验证器 Unknown 分别如何处理？
3. 为什么路由泄漏可能仍然显示 ROV Valid？如何使用 BGP Role/OTC？
4. 如何为 Transit、Peer、Customer 和 Route Server 设计 Export Policy？
5. 如何发现未授权 MOAS、异常 more-specific、AS_PATH 变化和可见性异常？
6. 多个 Route Collector 与真实用户观测不一致时如何建立证据等级？
7. 如何通知上游、限制错误传播并保护 PoP 容量与 Origin？
8. 如何为 DDoS 清洗供应商准备预授权 Origin、ROA 和过滤策略？
9. 如何设计紧急变更审批、命令幂等、审计和回滚？
10. 如何证明事件已恢复，而不是只看到本地路由撤回成功？

优秀答案应体现：**起源授权、传播关系、路径证据、业务可达性是四个不同层次；预防优先于检测，检测必须多视角，处置必须精确，恢复以真实用户流量和服务 SLO 为准。**

## 17. 设计验收清单

- [ ] 能区分 Origin Hijack、Route Leak、More-specific Leak 和 AS_PATH 操纵。
- [ ] 能解释 ROV 为什么不能检测所有 Route Leak。
- [ ] 能设计精确的 Prefix/Origin/Max Length 授权目录。
- [ ] 能区分 ROA 与 IRR 的可信度和用途。
- [ ] 能解释 ROV Valid、Invalid、NotFound、Unknown 的不同语义。
- [ ] 能按邻居角色设计 Import/Export Filter 与 Max-Prefix。
- [ ] 能解释 RFC 9234 BGP Role 与 OTC 的能力和部署限制。
- [ ] 能准确说明 ASPA 仍是工作草案时的标准状态，不能将 Draft 当 RFC。
- [ ] 能设计 MOAS、Origin Change、More-specific、OTC 和路径异常检测。
- [ ] 能关联路由观测与真实 PoP 命中、体验和容量影响。
- [ ] 能设计上游协调、精确缓解、恢复验证和事后复盘。
- [ ] 能识别本地准入代码不能替代路由器策略和外部路径验证的边界。

## 18. 本课结论

BGP 路由安全不能依赖单一机制。ROV 解决 Origin 授权问题，但不验证所有中间路径；BGP Role/OTC 约束部分路由传播关系；ASPA 路径验证仍需关注标准成熟度和设备互操作；前缀过滤和邻居策略仍是运营基础。

CDN 的关键做法是把前缀资产目录、ROA、邻居角色、Import/Export Policy、路由观测和业务流量关联到同一套治理闭环。

**发布前严格授权，传播时按邻居关系约束，运行中多视角监控，事件中精确缓解，恢复后用真实流量验证。** 这比单纯部署一个 RPKI Validator 或增加几条 BGP 告警更接近生产级路由安全。

## 19. 标准与延伸阅读

- [RFC 7908：Problem Definition and Classification of BGP Route Leaks](https://www.rfc-editor.org/rfc/rfc7908.html)：路由泄漏的定义和分类。
- [RFC 9234：Route Leak Prevention and Detection Using Roles in UPDATE and OPEN Messages](https://www.rfc-editor.org/rfc/rfc9234.html)：BGP Role Capability 与 Only to Customer（OTC）属性。
- [RFC 7454：BGP Operations and Security](https://www.rfc-editor.org/rfc/rfc7454.html)：BGP 会话保护、前缀过滤、Max-Prefix、AS_PATH 过滤和社区清洗等运维实践。
- [RFC 6811：BGP Prefix Origin Validation](https://www.rfc-editor.org/rfc/rfc6811.html)：RPKI Origin Validation 基础机制；使用时还应结合后续更新文档。
- [RFC 8481：Clarifications to BGP Origin Validation Based on RPKI](https://www.rfc-editor.org/rfc/rfc8481.html)：对起源验证状态和策略应用的澄清。
- [RFC 8893：RPKI Origin Validation for BGP Export](https://www.rfc-editor.org/rfc/rfc8893.html)：BGP 导出方向的 RPKI Origin Validation。
- [draft-ietf-sidrops-aspa-verification](https://datatracker.ietf.org/doc/draft-ietf-sidrops-aspa-verification/)：ASPA 对 AS_PATH 进行提供商关系验证的工作草案；标准状态需随 IETF Datatracker 更新。
- [RFC 8205：BGPsec Protocol Specification](https://www.rfc-editor.org/rfc/rfc8205.html)：BGPsec 路径签名协议规范。
- [RFC 8212：Default External BGP Route Propagation Behavior without Policies](https://www.rfc-editor.org/rfc/rfc8212.html)：缺少显式策略时的 eBGP 默认路由传播行为。
