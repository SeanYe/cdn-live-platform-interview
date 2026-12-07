# 第一百二十课：权威 DNS 抗 DDoS 与协议级安全治理

> **课程定位：**面向资深 DNS、CDN、网络平台与 Go 后端研发。围绕权威 DNS 在互联网边界面对的反射放大、随机子域名/NXDOMAIN Flood、查询洪泛、DNSSEC 计算与报文放大、UDP 分片、TCP 连接耗尽和多地域 Anycast 流量冲击，设计协议、应用、网络和运营商协同的分层防护。
>
> **与已有课程的边界：**
> - 第 98 课覆盖权威 DNS 报文处理、Zone 发布、UDP/TCP、EDNS 与查询热路径；本课从攻击面和资源保护角度深入协议行为，不再重复服务器基础实现。
> - 第 99 课覆盖缓存体系、NXDOMAIN 缓存、随机子域名风险与解析链路性能；本课聚焦随机 QNAME 对权威服务的压力、递归缓存穿透和防护误伤。
> - 第 119 课覆盖 DNSSEC 密钥和签名信任链；本课讨论 DNSSEC 对报文尺寸、否定证明和验证/签名资源的影响，不重复密钥轮换。
> - 第 105 课覆盖 IPv6 双栈与可达性；本课只讨论 IPv4/IPv6 下的 DNS 传输、分片、过滤与攻击面差异。
> - 本课讨论的是 **Authoritative DNS**。开放递归、递归缓存投毒和递归服务器访问控制不是同一问题，不能把权威侧 RRL 套用成递归服务的主要保护方案。
>
> **核心原则：**DNS DDoS 不能靠单一限流开关解决。必须区分反射放大、伪造来源、真实来源洪泛、缓存穿透、协议/密码计算放大与网络传输故障，并分别在网络入口、协议应答、资源隔离、权威发布和上游清洗层建立控制。

## 1. 威胁模型：先分清攻击目标和流量路径

权威 DNS 对外提供 UDP/TCP 服务，查询来源可能是家庭/企业递归解析器、运营商递归集群、公共 DNS、应用内解析器、监控节点和其他权威服务器。权威服务器看到的源 IP 通常是递归解析器地址，不是最终用户地址。

这会带来两个重要设计约束：

1. 按源 IP 限流并不等于按最终用户限流。大量用户可能共享公共递归解析器或运营商出口。
2. 同一个递归解析器代表许多用户发起查询，针对一个真实递归器的错误限流可能造成大范围解析故障。

### 1.1 攻击类型矩阵

| 攻击类型 | 典型表现 | 主要受害面 | 优先防护层 |
|---|---|---|---|
| DNS Reflection / Amplification | 伪造源地址的小查询触发较大响应 | 被反射的目标网络、权威服务出口 | 上游反欺骗、响应控制、DNS Cookies、RRL |
| Direct Query Flood | 大量真实来源地址持续查询 | 权威 CPU、NIC、连接与带宽 | Anycast、容量隔离、分层限流、清洗 |
| Random QNAME / Random Prefix | 大量几乎不重复的随机子域名 | 权威查询路径、NXDOMAIN 生成 | QNAME 异常检测、租户治理、响应最小化、容量保护 |
| NXDOMAIN Flood | 对不存在名称持续查询 | Zone 查找、否定证明、权威出口 | 速率控制、Wildcard 评估、上游协同 |
| DNSSEC Response Amplification | DNSKEY、RRSIG、NSEC/NSEC3 等增加响应字节 | 出口带宽与包处理 | UDP 大小控制、最小响应、缓存/签名数据工程 |
| NSEC3 CPU Exhaustion | 对签名 Zone 的随机名称触发昂贵的否定证明处理 | 权威处理成本、验证器 CPU | NSEC3 参数治理、查询限速、容量与行为检测 |
| TCP Connection Flood | 大量连接、慢读慢写、连接保持 | FD、内存、连接跟踪、线程/goroutine | TCP 并发与超时边界、SYN 防护、连接调度 |
| Fragmentation / PMTU Blackhole | 大 UDP 或 TCP 数据包丢失、重组失败 | DNS 可用性与响应真实性 | 分片规避、TCP fallback、MSS/MTU 管理 |
| Control Plane Abuse | 非法 Zone 更新、配置投毒、签名发布失控 | 数据正确性与信任链 | 管理面隔离、签名、审批、版本回滚 |

### 1.2 反射放大的基本关系

DNS 反射放大依赖源地址伪造：攻击者发送查询时把源 IP 伪装成目标受害者地址，权威服务器把响应发往该目标。若响应字节数大于查询字节数，攻击者可以利用 DNS 服务放大到达目标的流量。

可用两个指标描述：

~~~text
Response Amplification Ratio
    = DNS Response Bytes / DNS Query Bytes

Reflected Traffic
    = Forged Query Rate × Response Bytes
~~~

这只是流量估算，不代表完整的攻击强度。真实影响还取决于：
- 包速率（PPS）与带宽（bps）。
- 查询和响应尺寸分布。
- UDP 丢包、分片与链路 MTU。
- 目标端口和目标网络的可用容量。
- 权威服务是否对重复响应做限速或截断。
- 上游网络是否实施源地址验证和流量清洗。

**重要区分：**反射放大需要伪造源地址；但攻击者也可以使用真实来源直接洪泛权威 DNS。DNS Cookies 能缓解部分离路径伪造请求，不会让真实来源的大流量洪泛自动消失。

## 2. 防护架构：网络、协议、应用和运营协同

建议以独立的权威 DNS 数据面为核心，设置多层防线：

~~~text
                      Internet / Recursors
                               |
                               v
                    Upstream Network / ISP
                    BCP 38 / ACL / Scrubbing
                               |
                               v
                    DDoS Protection / Anycast
                               |
                               v
                    L3/L4 Admission & Filtering
                    PPS / BPS / SYN / Fragment
                               |
                               v
                     Authoritative DNS Front
                     UDP / TCP / DNS Cookies
                               |
                 +-------------+-------------+
                 |                           |
                 v                           v
           Protocol Guard               Abuse Detector
           EDNS / Size / RRL             QNAME / QTYPE / NXDOMAIN
                 |                           |
                 +-------------+-------------+
                               |
                               v
                       Bounded Query Engine
                       Zone / Policy Snapshot
                               |
                               v
                      Authoritative Response
                               |
                 +-------------+-------------+
                 |                           |
                 v                           v
           Response Guard               Telemetry
           TC / Minimal Answer           Metrics / Samples
                 |                           |
                 v                           v
            Network Egress                SRE / SOC
~~~

### 2.1 四个控制平面

| 层次 | 控制目标 | 主要责任 |
|---|---|---|
| Network Plane | 不让异常流量耗尽链路和主机入口 | 上游反欺骗、清洗、ACL、Anycast、PPS/BPS 保护 |
| DNS Protocol Plane | 降低伪造查询收益与超大响应成本 | DNS Cookies、EDNS 尺寸、TC、TCP、RRL、ANY 最小响应 |
| DNS Application Plane | 限制查询处理和数据访问成本 | Zone 索引、NXDOMAIN、Wildcard、租户预算、并发/CPU 隔离 |
| Operations Plane | 快速发现、处置和恢复 | 事件分类、攻击指纹、运营商协同、策略审批、回滚、演练 |

### 2.2 必须隔离权威与递归服务

权威 DNS 通常只回答其托管 Zone，不应开放任意递归。若同一组织还运营递归解析器，应建立独立的：
- IP/端口监听与访问策略。
- 容量、连接池和资源限额。
- 缓存与解析失败隔离。
- DDoS 规则和监控指标。
- 控制面权限和应急预案。

ISC 对 BIND RRL 的说明强调该机制主要用于权威服务器；在递归服务器上使用可能误伤真实应用流量，关闭开放递归和限制递归访问是更直接的滥用防护手段。不能把权威 RRL 当成递归防护的替代品。

## 3. DNS Reflection / Amplification：减少伪造查询的收益

### 3.1 首要控制在源地址真实性

反射放大的根因是网络允许带伪造源 IP 的报文进入。应优先推动：
- 上游和接入网络实施源地址验证（Ingress/Egress Filtering）。
- 数据中心边界过滤不属于租户或链路的源前缀。
- 对不应从互联网到达的管理、控制和同步网络设置 ACL。
 - 对清洗服务和运营商明确源地址验证、流量采样和事件协作责任。
- 对来自异常来源的流量留存五元组、地址族、接口和时间窗口证据。
- 多宿主/CDN 网络存在非对称路由，严格 uRPF 可能误丢合法流量；应由运营商结合实际路由可见性选择 ACL、Feasible-Path 或 Enhanced Feasible-Path 等 SAV 方法，不能把 Strict uRPF 当作所有链路的通用配置。

权威 DNS 自身无法完全解决互联网上其他网络是否允许源地址伪造。BCP 38/84 一类网络源地址验证实践应在接入和上游网络实施。

### 3.2 减少响应放大因素

防护目标不是让所有 DNS 响应都尽可能短，而是在协议正确性和业务需要的前提下避免不必要的数据：

- 对 QTYPE=ANY 使用 RFC 8482 所描述的最小响应行为，避免将整套 Zone RRset 无差别打包。
- 对 Additional Section 采用必要数据策略，避免无必要 Glue、附加记录和冗余 RR。
- 控制一个名称上发布的 A/AAAA RR 数量，避免把大规模地址池全部放入单次响应。
- 在应用场景允许时，减少过度膨胀的 NS 列表和响应记录。
- 对 DNSSEC 算法/密钥大小做安全合规评估，避免仅为减小响应而降低密码强度。
- 对 DNSKEY、DS、RRSIG 和否定证明数据进行尺寸采样，识别大响应热点。
- 对可疑的超大响应或异常 QTYPE 请求执行限速、截断或受控降级。

RFC 8482 提供权威服务器对 ANY 查询返回最小响应的标准化方法；它不等于可以随意把 ANY 全部返回 REFUSED。具体响应行为应符合 RFC 8482 和本地产品兼容性策略。

### 3.3 不要依赖单一响应字节阈值

同一个响应尺寸对不同网络路径的风险不一样。应结合：
- IPv4/IPv6 和链路 MTU。
- EDNS(0) 请求方声明。
- 服务器接口与运营商配置 MTU。
- DNSSEC 签名和否定证明的记录构成。
- UDP 分片能力与中间设备丢弃行为。
- 是否支持 TCP fallback。
- 递归解析器对 TC、重试和传输切换的实现。

响应尺寸控制是一种防护能力，也是一种兼容性约束。错误压低阈值会让 DNSKEY、DS 或其他必要 RRset 无法通过 UDP 获取；如果 TCP 不可用，还会造成真实解析失败。

## 4. DNS Cookies：降低离路径伪造请求的收益

### 4.1 协议目标

DNS Cookies 通过 EDNS COOKIE Option 在客户端和服务器之间交换 Client Cookie 与 Server Cookie：
- Client Cookie 由客户端生成，标识当前客户端与目标服务器交互。
- Server Cookie 由服务器使用秘密值计算，绑定 Client Cookie、请求来源地址及服务器信息。
- 后续请求携带已学习的 Server Cookie，服务器可验证客户端是否大概率来自此前收到 Cookie 的源地址。

它为 DNS 事务提供轻量级的弱认证，有助于缓解部分离路径（off-path）伪造、反射放大和伪造响应问题。

**限制：**
- DNS Cookies 不提供传输加密。
- 不防御能观察客户端与服务器流量的在路径（on-path）攻击者。
- 不防御带真实源地址的高容量查询洪泛。
- 不替代上游源地址验证、容量保护和 RRL。
- 依赖客户端与服务器实现支持；不应假定所有递归解析器都携带 Cookie。

RFC 7873 定义 DNS Cookies；RFC 9018 更新 Server Cookie 构造、Anycast 部署互操作性、客户端隐私和 Server Secret 轮换规则。

### 4.2 Anycast 环境下 Server Secret 的一致性

同一 Anycast IP 背后的多个权威节点可能由不同实现、不同机房和不同软件版本组成。客户端可能先访问 PoP-A 学习 Server Cookie，下一次查询被路由到 PoP-B。

因此：
- 同一个 Anycast Service 的节点需要能够验证服务集合签发的有效 Server Cookie。
- Server Secret 或等价验证材料要按服务域隔离，并通过受控安全渠道同步。
- 不能让同一 Anycast 地址后面的节点各自随意使用互不兼容的 Cookie 构造。
- Cookie 版本、Server Secret 代次、时间戳和校验失败原因应可观测。
- 跨 Provider/跨 Anycast 服务切换时，要确认 Server Cookie 的作用域和服务器地址绑定行为。

RFC 9018 给出了适用于 Anycast Server Set 的互操作 Server Cookie 构造方法。不能自行发明各节点完全不同的 Server Cookie 算法，再期望客户端在不同 PoP 间无感切换。

### 4.3 Server Secret 轮换

Server Secret 轮换时，如果直接废弃旧 Secret，仍持有旧 Server Cookie 的合法客户端会突然失去 Cookie 验证能力。

RFC 9018 描述分阶段轮换：
1. **Stage 1：**停止发放使用旧 Secret 的新 Server Cookie，并开始按新 Secret 生成 Cookie；仍保留旧 Secret 验证能力。
2. **Stage 2：**同时接受由新旧 Secret 生成的有效 Cookie，逐步让客户端获取新 Cookie。
3. **Stage 3：**满足等待条件后移除旧 Secret，不再验证旧 Cookie。

RFC 9018 建议在 Stage 2 到 Stage 3 之间至少等待所服务 Zone 中最长 TTL 加一小时；同时应等待超过客户端允许复用同一 Server Cookie 的时间窗口。实际实施时还需要考虑 Anycast 路由变化、客户端地址变化、递归器缓存和软件支持。

**不要把 DNS Cookie Secret 轮换与 DNSSEC KSK/ZSK 轮换混为一谈。** 两者保护对象、传播范围和依赖关系不同。

### 4.4 Cookie 失败时的兼容行为

- 对无 Cookie 客户端，服务器是否返回简短 Cookie Challenge 或继续回答，应依据实现、流量风险和兼容策略决定。
- 对无效、过期、地址变化或错误版本 Cookie，要明确记录失败原因。
- 不要把所有 Cookie 缺失都当成恶意流量；大量合法递归器可能尚未实现或启用该机制。
- 可以分阶段部署 Observe、Challenge、Selective Enforcement，先评估客户端支持面。
- 对高风险伪造流量可以更严格要求 Cookie 验证，但必须评估公共 Resolver、Anycast、NAT 和地址变化造成的误伤。

## 5. Response Rate Limiting：权威服务的响应型保护

### 5.1 RRL 的作用

RRL（Response Rate Limiting）主要在权威 DNS 软件侧限制重复或高度相似的响应，避免服务器被利用为反射放大器。以 BIND 实现为例，RRL 使用基于响应类别和客户端身份的额度/令牌机制，在超出速率后丢弃或按配置发送截断响应（slip）。

RRL 是 DNS 服务器软件的响应治理能力，不是新增 DNS 线上协议，也不是一份 IETF DNS 协议 RFC。客户端无需理解 RRL 内部令牌算法，但可能看到响应被丢弃或 TC 截断后进行重试。

### 5.2 RRL 不能只按 IP 机械限流

权威服务器看到的来源地址可能是：
- 公共递归 DNS 集群。
- 运营商递归集群出口。
- 企业共享递归器。
- 大型 NAT 出口。
- 监控平台和探测代理。

若按单一源 IP 严格限制，可能把大量合法用户聚合流量一起限掉。RRL 的策略维度应结合响应类别、客户端身份、QNAME/QTYPE 或实现提供的分组语义，但必须控制高基数状态和资源开销。

### 5.3 响应分组与限额策略

建议按以下维度设计策略与观测：

| 维度 | 用途 | 风险 |
|---|---|---|
| Response Identity | 识别相同/相近响应 | 过粗会误限合法热门记录 |
| Client Identity | 区分不同查询来源 | Resolver/NAT 聚合导致误伤 |
| QNAME / QTYPE 类别 | 识别热点名称、ANY、NXDOMAIN | 高基数状态耗尽内存 |
| RCODE | 对 NXDOMAIN、REFUSED 等分级 | 将正常大量 NXDOMAIN 一律阻断会破坏产品行为 |
| UDP/TCP | 优先控制可被反射放大的 UDP | TCP 仍可能遭受连接耗尽 |
| Tenant / Zone | 分隔业务资源预算 | 需要可信的租户映射，不能由客户端任意声明 |

### 5.4 Slip、Drop 与合法流量

RRL 超额处理可能是丢弃响应，也可能发送带 TC 的较短响应（具体取决于软件实现和配置）。其行为影响：
- Drop 会造成客户端等待超时并重试。
- Slip/TC 可让合法递归器更快转向 TCP，但也会增加 TCP 连接压力。
- 对伪造来源流量，Slip 的目标是降低单个伪造查询带来的响应字节，而不是保证每条合法查询都一定成功。
- 过度限流可能将 DNS 反射防护转化成真实用户的权威解析故障。

上线需要按 Zone、Response Class 和源网络分层灰度，观察解析成功率、UDP/TCP 比例、TC 比例与公共 Resolver 错误反馈。

### 5.5 RRL 不是所有流量攻击的答案

RRL 主要针对重复或相近响应，不能独立处理：
- 入口链路已经拥塞的攻击。
- 来自大量真实源 IP 的高 PPS flood。
- 随机 QNAME 导致的高基数 NXDOMAIN 查询。
- 大量 TCP 握手和慢连接。
- 控制平面 API 或管理网络攻击。
- 被其他业务共享的主机资源耗尽。

因此要把 RRL 和上游清洗、Anycast、协议限额、连接治理、热点隔离结合起来。

## 6. EDNS 与 UDP 分片：正确处理响应大小和 TCP Fallback

### 6.1 EDNS UDP Payload Size 不是路径 MTU

EDNS(0) 中 OPT RR 的 UDP Payload Size 告诉对端请求方愿意接收的最大 DNS UDP 消息尺寸。它不是：
- 网络路径 MTU 的保证；
- 运营商允许 IP 分片的证明；
- 权威服务器必须无条件返回该尺寸的承诺；
- TCP 最大报文大小。

真正可用尺寸还受接口 MTU、隧道开销、中间设备、路径 MTU 和接收端栈限制。

### 6.2 1232 与 1400：应按 RFC 语境解释

IPv6 最小链路 MTU 为 1280 octets，减去 IPv6 基础头 40 octets 和 UDP 头 8 octets，得到 1232 octets DNS UDP Payload。DNS Flag Day 2020 广泛推动使用 1232，减少 IPv6 UDP 分片风险。

RFC 9715（2025，Informational）对 UDP 响应方建议：响应尺寸取请求方声明上限、接口/网络 MTU 和推荐最大 DNS/UDP Payload 1400 octets 三者的最小值；也建议通过最小响应和 TCP fallback 避免分片。RFC 10001（2026，BCP 91）进一步给出混合 IPv4/IPv6 DNS 传输运行建议，并指出 1232 仍被多数实现采用。

工程结论：
- 1232 是常见、保守且有利于 IPv6 最小 MTU 的配置 Profile。
- 1400 是 RFC 9715 提供的推荐最大 DNS/UDP Payload 上限，不等于每条路径都能无分片承载 1400。
- 权威服务应尊重客户端 EDNS 声明，并取本机/网络确认的更小约束。
- 有自有网络和路径 MTU 证据时可以采用经过验证的配置；公共互联网服务应偏保守，并持续测量。
- 不应把“EDNS 报 4096”理解为服务器要发送 4096 字节 UDP 回答。

### 6.3 DNSSEC 响应尤其需要尺寸治理

DNSKEY、RRSIG、DS 和否定证明数据可能使响应比普通 A/AAAA 查询更大。可采取：
- 仅返回协议要求的 Answer/Authority/Additional 数据。
- 控制单个名称的 A/AAAA RR 数量。
- 避免不必要的附加记录。
- 对 DNSKEY、DS、DNSSEC 否定证明单独测量响应尺寸。
- 对无法放入 UDP 上限的响应正确设置 TC，确保 TCP fallback 可用。
- 选择 DNSSEC 算法时遵循安全政策，并将密钥/签名尺寸作为可用性因素，而不是唯一决定因素。

### 6.4 不能依赖 IP 分片交付 DNS 响应

IP 分片会受中间设备过滤、重组状态、NAT 和防火墙影响，也有 DNS 缓存投毒相关风险。RFC 9715 建议 UDP 响应方避免 IPv6 分片、控制响应尺寸，并建议请求方在分片响应路径上采取保护和最终切换到替代传输。

推荐行为：
- 避免发送需要 IP 分片的 DNS UDP 响应。
- 对无法在 UDP 尺寸内完整返回的回答设置 TC。
- 保证 DNS over TCP 可用且具备容量。
- 在防火墙/网络层审查分片流量策略，避免合法 DNS 完全依赖分片。
- 对 IPv4 和 IPv6 分开验证，不能只测试一个地址族。

### 6.5 RFC 10001 的 TCP/MSS 补充

RFC 10001（2026 年 8 月，BCP 91）指出，DNS over TCP 也可能在 PMTU 探测消息被过滤或路径存在 MTU 黑洞时失败。该文建议 DNS Server 配置最大响应和 TCP MSS，提出 TCP Sender MSS 不高于 1388 octets 的建议，以限制对应 IP 包尺寸。实际应用需结合部署 OS、IPv4/IPv6、TCP options、隧道与网络 MTU 验证，不能把一个 MSS 数值直接写死到所有网络设备。

## 7. Random QNAME / NXDOMAIN Flood：缓存穿透型攻击

### 7.1 为什么随机子域名特别难防

递归缓存对重复查询通常有效；但随机子域名攻击不断生成几乎不存在的 QNAME，例如每次都使用不同随机标签。不同名称通常对应不同的负缓存项，无法像固定热点域名那样稳定命中缓存。

常见现象：
- 权威 QPS 突然上升。
- NXDOMAIN 比例显著增加。
- QNAME 唯一值（Distinct QNAME）增长。
- 同一 Zone 或少数 Zone 承受大量随机名称。
- 来源 IP 可能是公共递归器或运营商递归出口，而不是直接攻击者。
- 按源 IP 限流可能误伤大量真实用户，因为递归器聚合了多个客户端查询。

### 7.2 不能简单地“所有 NXDOMAIN 都拒绝”

NXDOMAIN 是合法 DNS 语义。错误地拦截会破坏：
- 应用的名称存在性判断。
- 邮件、安全和服务发现流程。
- CDN 客户端 fallback 与错误处理。
- 负缓存与 DNSSEC 否定证明的正确性。

应建立分层检测而不是统一阻断：
- 单位时间 QNAME 唯一数与查询总数的比例。
- NXDOMAIN 比例及其变化幅度。
- 标签长度、字符分布、熵和层级深度的统计。
- 同一 Zone 的随机标签分布和时间连续性。
- QTYPE、DO、EDNS、响应尺寸和来源网络的联合分布。
- 是否集中到某个业务发布或合法随机子域名应用。
- 与历史正常访问、发布事件和营销活动的对照。

不要把高熵字符串直接等同于攻击。验证码、短链、追踪 ID、动态服务发现和多租户子域名都可能产生随机标签。

### 7.3 Wildcard 的双刃剑

Wildcard RR 可以让大量不存在的名称返回某个通用答案，减少 NXDOMAIN 否定响应和某些动态解析路径成本。但它也改变 DNS 语义：
- 原本不存在的名字会解析到通用目标。
- 负缓存行为、应用错误检测和子域名存在性判断会变化。
- DNSSEC 签名和否定证明行为也会随 Zone 数据变化。
- 错误的 Wildcard 可能把任意随机 QNAME 导向业务入口，进一步把压力转移到 HTTP/TLS/应用层。

不能为了降低 NXDOMAIN 率就全局启用 Wildcard。必须按 Zone/业务评估，校验 CNAME 与其他 RRset 规则，并分析上游应用是否承受新流量。

### 7.4 随机名称保护的资源设计

- Zone 查询路径应采用有界索引和有界临时分配。
- NXDOMAIN 响应和否定证明构造应有 CPU/内存预算。
- 对不存在名称不建立无限期或无界高基数状态。
- 负缓存由递归解析器承担，权威端不应假设自己能控制外部缓存。
- 对单个租户/Zone 设置查询预算和突发保护。
- 当部分 Zone 被攻击时，隔离其资源和查询处理，不让共享索引、线程、CPU 或日志队列耗尽整个权威集群。
- 高风险时优先使用上游清洗与边界控制，不依靠在应用里记录每个 QNAME 后再做判断。

## 8. DNSSEC/NSEC3 的协议级资源治理

DNSSEC 增加的是签名记录、验证链和否定证明等处理成本。权威侧与递归验证侧承担的成本不同：

| 位置 | 主要成本 |
|---|---|
| Signer / Zone Publisher | RRset 签名、NSEC/NSEC3 链生成、Zone 重签和发布 |
| Authoritative Query Path | 查找 DNSKEY/RRSIG/否定证明数据、构造大响应、索引与内存命中 |
| Recursive Validator | DS/DNSKEY 链验证、RRSIG 密码学验证、NSEC/NSEC3 否定证明验证 |

不能笼统说“每次权威 DNS 查询都执行私钥签名”。很多生产权威服务预先签署 Zone 并服务现成 RRSIG；高成本可能发生在签名流水线、动态签名或验证器路径。

### 8.1 NSEC3 参数与 DoS 成本

RFC 9276（BCP 236）建议：
- 若没有实际需求，应优先使用 NSEC，而不是为了避免 Zone Walking 一律使用 NSEC3。
- 必须使用 NSEC3 时，Iterations 应为 0。
- 不必要的 NSEC3 Iterations 会提高权威服务器和验证器计算成本，并增加 CPU 耗尽攻击的影响和互操作风险。
- 对小型 Zone 不建议无必要启用 NSEC3 Opt-Out。
- Salt 并不是通过频繁变更就能低成本增强安全；重新 Salt 需要重建整条 NSEC3 链，可能引入明显计算和发布负担。

### 8.2 不要把 NSEC/NSEC3 当成速率限制器

NSEC/NSEC3 是认证否定证明机制，不是反 DDoS 流控协议。NSEC3 也不是万能的 Zone Enumeration 防护；攻击者可能收集哈希链并对低熵名称离线猜测。采用 NSEC3 应有明确隐私/运营需求，并遵循 BCP 参数。

### 8.3 Signer 与在线数据面的资源隔离

- 将 Zone 重签与在线查询 Worker 分离资源池。
- 对大批量重签、密钥切换和 NSEC3 链重建设置队列和并发预算。
- Signer backlog 与 RRSIG 到期剩余时间联动告警。
- 对动态 DNSSEC 签名设置每查询 CPU 与并发上限。
- 对 DNSKEY、RRSIG、NSEC/NSEC3 响应尺寸建立基线。
- 上线任何算法、密钥尺寸或否定证明模式前，先完成查询尺寸、CPU 和验证成功率评估。
- 防止签名流水线故障将在线查询服务的资源一并耗尽。

## 9. TCP 防护：不能只盯 UDP

DNS over TCP 是协议必需能力，不是异常流量专用通道。客户端可能因为 UDP 截断、响应尺寸、网络策略或重试行为使用 TCP。

TCP 攻击面包括：
- SYN Flood 与连接建立状态耗尽。
- 大量短连接带来 accept、握手和连接关闭成本。
- Slow Read / Slow Query 导致连接长期占用。
- 空闲连接占用 FD、内存和连接跟踪表。
- 高并发 TCP fallback 使本来被 UDP 限制的响应压力转移到 TCP。

### 9.1 连接资源预算

权威 DNS 服务应明确：
- 最大并发连接数。
- 每源/每网段的软硬连接预算。
- 握手、首包、读、写、空闲和总连接 deadline。
- 单连接未完成查询数量限制。
- 最大 DNS TCP Frame Size 和每连接累计数据量限制。
- 慢客户端和异常 pipelining 行为。
- 每个进程的文件描述符限制与安全余量。
- 连接关闭、超时和服务退出时的资源回收。

不能简单限制为“一连接只允许一次查询”，除非已评估客户端和标准行为；也不能允许单连接无限 pipelining 和无限等待。

### 9.2 UDP 与 TCP 的联合保护

- RRL Slip/TC 会将一部分客户端引导至 TCP，因此灰度 RRL 前要验证 TCP 容量。
- UDP 包洪泛可能占用 NIC、软中断和内核队列；应用层限流不一定来得及执行。
- TCP 连接洪泛需要 L4/内核和网络设备共同保护。
- 大 UDP 响应与 TCP MSS 需要分别做 MTU/PMTU 验证。
- TCP 服务不能因高负载而完全关闭，否则会使合法截断响应无法恢复。

## 10. Anycast、多 PoP 与地域故障域

Anycast 通过多个 PoP 宣告同一个服务地址，可以分散流量并缩小单点故障。但 Anycast 不是自动 DDoS 清洗器。

### 10.1 Anycast 能做什么、不能做什么

能做：
- 将流量分布到多个 PoP。
- 让不同网络就近到达或按路由策略到达不同节点。
- 结合健康联动撤告，将 PoP 故障从服务路径中摘除。
- 为清洗、容量扩展和运营商协同提供多个网络入口。

不能保证：
- 任意攻击流量均匀分布。
- 攻击源与目标总会被路由到最优 PoP。
- 一个 PoP 过载时，其他 PoP 有足够容量承接。
- 任何路由撤告都能立即将连接或递归解析器切到新 PoP。
- 同一 Anycast IP 后的 DNS Cookie、签名快照、限流状态会自动一致。

### 10.2 Anycast 容量规划

每个 PoP 建议拥有：
- 正常峰值容量与攻击预算分离。
- UDP PPS、TCP Concurrent、BPS、CPU、内存和连接跟踪多维限制。
- 至少一个区域级故障承接预算。
- 清洗前后流量计量。
- 入口与出口网络带宽余量。
- 本地 Zone 快照和 DNSSEC 签名版本检查。
- 健康撤告阈值与防振荡/恢复策略。

全网容量不能只按所有 PoP 标称带宽简单相加。还要模拟：
- 某一大区或主要运营商链路不可用。
- 攻击被集中路由到单个 PoP。
- RRL/TC 导致 TCP 流量明显增加。
- 上游清洗切换引入额外路径与时延。
- 同一 Anycast 地址出现不对称回程或源地址验证问题。

### 10.3 撤告与清洗切换边界

DNS PoP 过载可能触发 Anycast BGP 撤告，但要谨慎：
- 撤告范围应该是服务前缀/PoP 级，不应误影响其他产品共享前缀。
- 路由撤告与 DNS 健康、服务容量和清洗状态应有清晰触发条件。
- 撤告后流量可能集中到剩余 PoP，必须先验证 N-1 容量。
- 清洗路径上线后要确认返回路径、DNS Cookies Secret、ACL、EDNS/TCP 和 RRL 语义。
- 回切前确认清洗出口与原始 PoP 均已健康，并进行小比例流量恢复。

Anycast 撤告会影响路由路径，不是针对单一 QNAME 的精准流控。DNS 策略和 BGP 流量工程要协同，但两者属于不同控制层。

## 11. 控制面与数据面隔离：攻击期间不要让保护系统先崩溃

DDoS 期间，防护策略、流量统计、黑白名单和 Zone 数据发布都可能成为新的攻击目标。

需要确保：
- 管理 API 不与公网 UDP/TCP 查询共用同一入口、限流桶和连接池。
- Zone Publisher、Signer、Metrics Pipeline、RRL/ACL 控制服务各有独立资源预算。
- 异常查询日志采样/聚合，避免每个随机 QNAME 写数据库造成二次故障。
- 黑名单/规则同步支持版本、签名、TTL 和快速回滚。
- 控制面不可用时，权威数据面仍能使用最后一个已验证快照提供服务。
- 规则发布具有本地校验和原子激活，禁止在高负载下逐条修改线上规则。
- DDoS 清洗供应商接口超时不能阻塞 DNS 查询热路径。
- 监控系统过载时保留关键低基数指标和事件摘要。

不要为所有 QNAME 创建实时精确计数器。随机 QNAME 攻击本身就能制造高基数状态。如果确实需要识别高维行为，应使用采样、Count-Min Sketch、HyperLogLog 或滑动窗口聚合等有界结构，并验证误差、内存与热点更新成本。

## 12. Go 实现：高负载下的有界准入与轻量统计

权威 DNS 的数据面实现应追求固定成本、可预测资源和故障隔离。以下代码仅展示设计边界，不是完整 DNS 协议服务器或生产级 DDoS 清洗器。

### 12.1 固定成本的令牌桶概念

令牌桶可用于单实例内部的请求准入。它不能代替分布式上游限流，也不能从根本上识别伪造来源。

~~~go
package admission

import (
    "sync"
    "time"
)

type Bucket struct {
    mu        sync.Mutex
    capacity  float64
    tokens    float64
    refillPS  float64
    last      time.Time
}

func NewBucket(capacity, refillPS float64) *Bucket {
    now := time.Now()
    return &Bucket{
        capacity: capacity,
        tokens:   capacity,
        refillPS: refillPS,
        last:     now,
    }
}

func (b *Bucket) Allow(now time.Time, cost float64) bool {
    if cost <= 0 {
        return false
    }

    b.mu.Lock()
    defer b.mu.Unlock()

    elapsed := now.Sub(b.last).Seconds()
    if elapsed > 0 {
        b.tokens += elapsed * b.refillPS
        if b.tokens > b.capacity {
            b.tokens = b.capacity
        }
        b.last = now
    }

    if b.tokens < cost {
        return false
    }
    b.tokens -= cost
    return true
}
~~~

实现注意：
- 需要对 Bucket 数量设置硬上限，不能按每个 QNAME 或任意客户端输入无限创建。
- 高并发时单一 Mutex 可能变成热点；按可信维度分片，或使用现有成熟限流组件。
- 不要仅按源 IP 做最终准入判断，尤其是大型公共递归器出口。
- 时间源和时钟回拨要有明确策略。
- 分布式集群可以按 PoP 本地预算执行，不一定要在每次 DNS 查询时同步访问中心 Redis。
- 允许/拒绝的结果要有 reason code 和低成本计数器。

### 12.2 不要在随机 QNAME 上建立无限状态

错误设计示意：

~~~go
// Anti-pattern: every unique QNAME creates a permanent state entry.
map[string]*Counter // unbounded growth under random-QNAME traffic
~~~

更稳妥的方向：
- 固定维度的 Zone/租户/地址族/响应类别指标。
- 对高基数标签只做采样或近似计数。
- 使用固定大小或可淘汰窗口。
- 以 Zone ID 而非任意客户端输入构造规则键。
- 限制每次查询的最大分配和最大处理时间。
- 监控统计系统自身的内存和丢样。

### 12.3 响应决策分层

建议将“允许查询”“是否回答”“如何回答”拆开：

~~~text
Ingress Admission
       |
       v
Protocol Validation
       |
       v
Client / Cookie Risk Classification
       |
       v
Zone / Tenant Budget
       |
       v
Bounded Lookup
       |
       v
Response Class / Size / RRL
       |
       v
UDP Answer or TC / TCP Retry
~~~

注意不要把 RRL 决策直接写成应用层强制 DROP 所有未携带 DNS Cookie 的查询。缺失 Cookie 不等于恶意；高风险分类应结合来源信誉、异常响应模式和网络层证据。

## 13. 监控与检测：需要能区分攻击流量与合法热点

### 13.1 核心指标

| 指标 | 维度 | 诊断价值 |
|---|---|---|
| auth_dns_queries_total | PoP、AFI、Transport、QTYPE | 总查询负载 |
| auth_dns_responses_total | RCODE、QTYPE、Transport | 响应分布 |
| auth_dns_response_bytes_total | PoP、Transport、Response Class | 出口带宽贡献 |
| auth_dns_response_size_bytes | QTYPE、DO、RCODE、Transport | 放大因子与大响应 |
| auth_dns_nxdomain_total | Zone、PoP、QTYPE | NXDOMAIN 变化 |
| auth_dns_distinct_qname_estimate | Zone、窗口 | 随机 QNAME 指标 |
| auth_dns_cookie_total | good、bad、missing、unsupported | Cookie 支持与失败 |
| auth_dns_rrl_total | response class、action | RRL 命中及动作 |
| auth_dns_udp_tc_total | Zone、QTYPE、AFI | UDP 截断情况 |
| auth_dns_tcp_connections | PoP、AFI、state | TCP 并发占用 |
| auth_dns_fragment_drop_total | AFI、direction | 分片过滤影响 |
| auth_dns_zone_lookup_duration | Zone class、result | 查询处理成本 |
| auth_dns_dnssec_response_total | DO、QTYPE、RRset class | DNSSEC 流量构成 |
| auth_dns_signer_backlog | Zone、signer pool | 离线签名与在线隔离状态 |
| auth_dns_upstream_scrubbing_state | PoP、provider | 清洗联动状态 |
| auth_dns_route_health | PoP、prefix | Anycast 发布与健康 |

不要把完整 QNAME、用户 IP、Cookie 值或请求 ID 作为 Prometheus 标签。Cookie 是防护材料的一部分，完整值不应进入普通日志或指标系统。

### 13.2 攻击识别组合

**Reflection/Amplification：**
- UDP 入站查询包速率上升。
- UDP 出站响应字节快速上升。
- 查询来源 IP/前缀异常分散或信誉异常。
- 同一响应类和相似 Query 的重复比例上升。
- Cookie good 比例下降或缺失率变化。
- 出站流量与实际查询业务基线不匹配。

**Random QNAME / NXDOMAIN：**
- QNAME 唯一数显著高于查询总量基线。
- NXDOMAIN 比例快速上升。
- 标签熵、长度、层级和字符分布异常。
- 大量查询指向同一个或少数 Zone。
- 解析器来源是大量公共 Resolver 或少量聚合出口。
- Cache hit 对权威查询的缓解效果很低。

**TCP Flood：**
- 并发连接、握手重传、半开连接、超时和 FD 使用率上升。
- 平均连接存活时间异常变长。
- 每连接有效 DNS Query 数下降。
- UDP TC 与 TCP fallback 增加，但 TCP 完成率降低。

**DNSSEC / Fragmentation：**
- 大型 DNSKEY/DS/RRSIG 响应增多。
- IPv4/IPv6 UDP 超时差异增加。
- TCP fallback、TC 和分片丢弃计数变化。
- NSEC3 相关查询与 CPU 时间变化。
- Resolver 验证失败或 SERVFAIL 反馈增多。

### 13.3 SLO 与告警要分开

| 目标 | 含义 |
|---|---|
| Query Availability | 合法权威查询得到有效响应的比例 |
| Response Correctness | Answer、AA、RCODE、DNSSEC 数据语义正确 |
| Tail Latency | P95/P99 服务端处理与端到端解析延迟 |
| UDP/TCP Reachability | 两种传输在 IPv4/IPv6 上都能正常使用 |
| Amplification Exposure | 伪造查询可触发的响应放大暴露 |
| RRL False Positive | 合法递归器被响应限流的比例/事件 |
| NXDOMAIN Abuse Impact | 随机名称流量占用的 CPU、带宽和预算 |
| PoP Survivability | 单 PoP/大区受攻击或故障时剩余容量 |
| DNSSEC Validation Success | 不同验证器/网络视角的实际验证成功率 |

不要仅看 DNS QPS 或进程 CPU。一个进程 CPU 很低的权威服务也可能已经把上游出口带宽打满；而高 NXDOMAIN 比例也可能来自合法产品发布，必须结合业务事件判断。

## 14. 应急处置：先保护控制面，再处理查询平面

### 14.1 事件分级

- **P1：**上游链路拥塞、多个 PoP 服务不可用、合法递归查询成功率明显下降、DNSSEC 广泛验证失败。
- **P2：**局部 PoP 过载、单个/少数 Zone 出现异常 QPS 或 NXDOMAIN Flood、TCP 容量接近上限。
- **P3：**异常扫描、少量来源持续触发 RRL、个别解析器兼容问题或统计异常。

分级阈值应基于历史流量、PoP 容量和业务 SLO 定义，不应直接复制其他运营商的固定 QPS 数值。

### 14.2 推荐处置步骤

1. 识别受影响的 Zone、PoP、地址族、Transport 和上游链路。
2. 判断是反射放大、真实来源洪泛、随机 QNAME、TCP 资源耗尽还是传输 MTU 问题。
3. 检查入站 QPS/PPS/BPS 与出站响应字节，确认是否存在放大。
4. 联系上游运营商或 DDoS 清洗服务，确认源地址验证、过滤和清洗路径。
5. 对权威服务启用经过预案验证的响应控制、RRL、Cookie 策略和 TCP/UDP 资源预算。
6. 对可确认的恶意流量做分层处理，不把大型 Resolver 的共享出口轻易加入全局黑名单。
7. 必要时按 PoP 触发 Anycast 流量调整或撤告，但先检查剩余 PoP 的 N-1 容量。
8. 保持 Zone、DNSSEC、管理 API 和发布系统的最后已验证版本，不在攻击高峰期叠加无关发布变更。
9. 持续观察 TC、TCP、NXDOMAIN、DNSSEC 验证与真实业务错误。
10. 解除防护时分阶段回收限额和清洗流量，避免恢复瞬间发生二次拥塞。
11. 保存事件证据、规则版本、上游响应、误伤情况和业务影响，完成复盘。

### 14.3 需要避免的操作

- 只按来源 IP 封禁大量公共递归器。
- 把所有 NXDOMAIN 当成攻击并统一拒绝。
- 因 DNSSEC 响应较大就关闭 DNSSEC 或删掉验证必需 RR。
- 通过阻断 TCP 来规避 UDP 大响应。
- 把 RRL Slip 的 TC 流量引导到一个没有容量的 TCP 服务。
- 在所有 PoP 同时大幅调低速率阈值，造成系统性解析中断。
- 在 DDoS 期间让控制面为每个异常 QNAME 写入实时数据库。
- 在没有 N-1 容量验证时撤销多个 PoP 的 Anycast 宣告。

## 15. 测试与演练：不只压 QPS

### 15.1 测试矩阵

| 测试场景 | 测试内容 | 通过标准 |
|---|---|---|
| Reflection Simulation | 伪造源地址流量在隔离实验网络中验证响应控制 | 不向实验目标产生超预算响应 |
| DNS Cookies | Cookie 缺失、错误、过期、换源、跨 Anycast PoP | 按策略正确挑战/响应，合法客户端兼容 |
| Server Secret Rollover | RFC 9018 分阶段密钥轮换 | 旧 Cookie 在兼容窗口内可验证，新 Cookie 可跨 PoP 验证 |
| RRL | 重复响应类、多个 Resolver、NAT/共享出口 | 攻击抑制有效，合法 Resolver 误伤受控 |
| ANY | QTYPE=ANY 与 RFC 8482 最小响应 | 响应尺寸降低且语义兼容 |
| EDNS Sizes | 不同 EDNS UDP Size、DNSSEC 大响应 | 不超过选定网络 Profile 上限，正确 TC |
| UDP Fragmentation | IPv4/IPv6 大包、分片丢弃和 PMTU 黑洞 | 不依赖分片，失败时 TCP fallback 可用 |
| DNS over TCP | 大量连接、慢读、慢写、pipelining | FD、内存、连接和处理时间有界 |
| Random QNAME | 高唯一名称与 NXDOMAIN 组合 | 高基数状态不会无限增长，正常业务不过度误伤 |
| NSEC3 | 随机不存在名称、Iterations 配置差异 | CPU 预算与验证行为可预测 |
| Anycast PoP Failure | 撤告、清洗和流量迁移 | 剩余 PoP 保持 N-1 容量与正确返回 |
| Control Plane Isolation | Metrics/Publisher/API 故障 | 查询数据面使用最后已验证快照持续服务 |

### 15.2 压测不能只用固定 QNAME

固定 QNAME 压测会大量命中缓存/热点路径，无法模拟 Random QNAME。测试数据应覆盖：
- 高频重复 QNAME。
- 大量唯一 QNAME。
- 合法热点域名。
- NXDOMAIN 与 NODATA。
- ANY、DNSKEY、DS、TXT、A/AAAA 等不同 QTYPE。
- DO 位开启与关闭。
- 不同 EDNS UDP Payload。
- UDP 与 TCP 混合。
- IPv4 与 IPv6。
- DNS Cookies 正常、缺失、错误和 Secret 轮换。

压测结果至少记录 QPS、PPS、BPS、响应尺寸、TC、UDP/TCP 比例、NXDOMAIN 比例、CPU、内存、GC、软中断、FD、连接数、RRL 命中、Cookie 状态和端到端解析成功率。

### 15.3 演练结论的真实性

- 本地模拟器通过：只能证明模拟规则和预期输入下的程序行为。
- BIND/PowerDNS/Knot 等指定版本实验通过：只能说明对应版本和配置在实验拓扑中的表现。
- Anycast 多 PoP 实验通过：说明测试 PoP、路由、上游和负载条件下的行为。
- 真实运营商流量观察：才能验证实际公共递归器、运营商路径和用户访问分布。

不要将“本地压测达到某个 QPS”写成生产容量承诺。容量还依赖硬件、网络、响应尺寸、DNSSEC、攻击流量特征和上游清洗链路。

## 16. 典型设计追问

### Q1：DNS Cookies 打开后，是否就不怕 DNS Amplification？

不是。它对部分离路径伪造查询提供有限保护，但不防御真实来源洪泛、在路径攻击者或入口链路拥塞。需要配合源地址验证、上游清洗、响应限流和容量隔离。

### Q2：RRL 与普通 QPS 限流有什么差别？

RRL 主要针对重复或相近的响应类别，限制权威 DNS 被用于反射放大的收益；普通 QPS 限流通常按请求来源、租户或接口消耗预算。两者统计对象、误伤风险和执行位置不同。RRL 是服务器软件功能，不是 DNS 协议扩展。

### Q3：为什么随机 QNAME 不容易靠递归缓存抵挡？

因为每个随机名称通常都是缓存未命中，递归解析器需要向权威服务器查询；不同随机名称的负缓存项也很难复用。应结合唯一 QNAME、NXDOMAIN 比例和 Zone 热点判断，不能单纯封禁公共递归器出口。

### Q4：NXDOMAIN 率达到 90%，能否直接限流？

不能仅凭一个比例。要结合 QNAME 唯一性、业务发布事件、租户流量、递归器来源聚合、响应尺寸和历史基线。合法的服务发现、动态域名和错误配置也可能造成大量 NXDOMAIN。

### Q5：EDNS UDP Payload Size 配置为 4096 是否更好？

不一定。请求方声明的尺寸不是路径 MTU，较大的 UDP 响应更容易触发分片和路径丢包。常见 1232 Profile 旨在避免超过 IPv6 最小 MTU；RFC 9715 推荐的最大 DNS/UDP Payload 上限是 1400，实际仍应取请求方、接口和网络可用尺寸中的最小值。

### Q6：为什么不直接关闭 UDP，只保留 TCP？

UDP 是 DNS 的常用传输，全面关闭会影响兼容性、延迟和大量递归器的行为。正确做法是控制 UDP 大小、正确设置 TC、保留 TCP fallback，并保护两条传输通道。

### Q7：DNSSEC 是否会让每次权威查询都做签名计算？

不一定。常见权威服务预先签署 Zone 并返回已有 RRSIG；签名成本主要在签名流水线，验证成本主要在递归验证器。动态签名场景则需要单独管理在线 CPU 预算。NSEC3 的参数也可能增加否定证明相关处理成本。

### Q8：Anycast 为什么不能自动解决 DDoS？

Anycast 只能通过路由把流量分布到多个 PoP，攻击可能被集中到一个 PoP，也可能造成剩余 PoP 过载。需要容量预测、N-1 预算、上游清洗和健康撤告护栏。

### Q9：RRL 把响应改成 TC 后，是否一定能保护用户体验？

不一定。客户端要能成功建立 TCP，权威 TCP 服务也必须有足够容量。若 TCP 连接被防火墙阻断、MSS/PMTU 错误或连接池已耗尽，TC 反而会暴露第二条传输链路的故障。

### Q10：NSEC3 增加 Iterations 能否显著提高防枚举安全性？

RFC 9276 建议若必须使用 NSEC3，Iterations 应为 0。额外迭代会增加权威和验证器计算成本，并可能扩大 CPU DoS 风险；固定 Salt 也不能持续消除离线字典攻击的可能性。

### Q11：为什么不把所有 NXDOMAIN、ANY 和 DNSKEY 请求都拒绝？

它们都是可能合法的 DNS 查询语义。DNSKEY 对 DNSSEC 验证必需，NXDOMAIN 是正常否定答案，ANY 可用于运维诊断。应采用符合标准的最小响应、分级容量控制和异常检测，而不是用统一拒绝制造解析故障。

## 17. 设计自测

为一个有 20 个 Anycast PoP、托管大量客户 Zone、提供 DNSSEC 签名和多运营商解析的权威 DNS 平台设计抗 DDoS 体系。至少回答：

1. 如何区分反射放大、真实来源 Flood、随机 QNAME、DNSSEC/分片和 TCP Flood？
2. 如何把 BCP 38/84、上游清洗、Anycast 和本地权威服务串成分层保护？
3. DNS Cookies 在 Anycast PoP 间如何共享/验证 Server Cookie？Secret 如何按 RFC 9018 轮换？
4. 如何设计 RRL 以降低反射放大，同时避免误伤共享公共 Resolver？
5. 如何按 EDNS 请求尺寸、接口 MTU、网络 MTU 和 1232/1400 Profile 控制 UDP 响应？
6. 如何保证 TC 后 TCP 可用，并对 TCP 连接、FD、慢客户端和 MSS 建立预算？
7. 如何识别随机 QNAME/NXDOMAIN Flood，避免把合法高熵域名误判为攻击？
8. NSEC3 的 Iterations、Opt-Out 和 Salt 如何纳入安全与成本审查？
9. 如何分离在线查询、签名器、控制 API、日志和 Metrics 的资源池？
10. Anycast 撤告/清洗切换时如何证明剩余 PoP 有 N-1 容量？
11. 如何用低基数指标和采样机制观测攻击，而不被高基数日志拖垮？
12. 如何设计从攻击识别、流量清洗、误伤评估到逐步解除防护的应急流程？

## 18. 本课结论

权威 DNS 抗 DDoS 需要建立从源地址真实性到业务查询处理的多层控制：

**Source Validation → Upstream Scrubbing → Anycast Capacity → DNS Cookies / RRL → EDNS & TCP → Bounded Query Engine → Observability & Incident Response。**

工程上最重要的七点：

1. 反射放大与真实来源洪泛是不同攻击面，不能只依赖 DNS Cookies。
2. DNS Cookies 只能提供有限的离路径保护；Anycast 节点必须按 RFC 9018 保持 Server Cookie 互操作。
3. RRL 是权威 DNS 软件的响应限速能力，不是 DNS 协议扩展，也不宜直接套用于递归服务。
4. EDNS UDP 尺寸必须结合请求方声明和真实路径能力；1232 常见 Profile 与 RFC 9715 的 1400 推荐上限应按语境解释。
5. 必须避免 DNS UDP IP 分片，并保证 TC 后 TCP fallback 有容量。
6. Random QNAME/NXDOMAIN Flood 应按高基数特征和业务背景识别，不能简单按源 IP 或 RCODE 封禁。
7. NSEC3、DNSSEC 大响应、Anycast 清洗、控制面与数据面隔离都要纳入容量与故障演练。

## 19. 参考标准与工程资料

### 协议与最佳实践

- [RFC 7873 — Domain Name System (DNS) Cookies](https://www.rfc-editor.org/rfc/rfc7873.html)：DNS Cookies 的 Client/Server Cookie 机制与安全边界。
- [RFC 9018 — Interoperable Domain Name System (DNS) Server Cookies](https://www.rfc-editor.org/rfc/rfc9018.html)：Anycast Server Cookie 互操作与 Server Secret 轮换，更新 RFC 7873。
- [RFC 8482 — Providing Minimal-Sized Responses to DNS Queries That Have QTYPE=ANY](https://www.rfc-editor.org/rfc/rfc8482.html)：ANY 查询的最小响应。
- [RFC 6891 — Extension Mechanisms for DNS (EDNS(0))](https://www.rfc-editor.org/rfc/rfc6891.html)：EDNS 扩展机制与 UDP Payload Size。
- [RFC 9715 — IP Fragmentation Avoidance in DNS over UDP](https://www.rfc-editor.org/rfc/rfc9715.html)：DNS UDP 分片规避建议，Informational。
- [RFC 10001 / BCP 91 — Operational Guidelines for DNS Transport in Mixed IPv4/IPv6 Environments](https://www.rfc-editor.org/rfc/rfc10001.html)：2026 年发布的混合 IPv4/IPv6 DNS 传输运行指南，替代 RFC 3901。
- [RFC 9276 / BCP 236 — Guidance for NSEC3 Parameter Settings](https://www.rfc-editor.org/rfc/rfc9276.html)：NSEC3 参数 BCP，建议额外 Iterations 为 0。
- [RFC 7766 — DNS Transport over TCP](https://www.rfc-editor.org/rfc/rfc7766.html)：DNS over TCP 要求。
- [RFC 8900 — IP Fragmentation Considered Fragile](https://www.rfc-editor.org/rfc/rfc8900.html)：IP 分片的可靠性与安全问题。
- [RFC 5452 — Measures for Making DNS More Resilient against Forged Answers](https://www.rfc-editor.org/rfc/rfc5452.html)：递归解析器应答伪造防护背景。
- [RFC 2827 — Network Ingress Filtering](https://www.rfc-editor.org/rfc/rfc2827.html)：源地址验证与反欺骗网络过滤。
- [RFC 3704 — Ingress Filtering for Multihomed Networks](https://www.rfc-editor.org/rfc/rfc3704.html)：多宿主网络入口过滤方法，已由 RFC 8704 更新。
- [RFC 8704 — Enhanced Feasible-Path uRPF](https://www.rfc-editor.org/rfc/rfc8704.html)：改进多宿主场景下源地址验证的可行路径 uRPF 方法。

### 实现与运维资料

- [ISC BIND — Response Rate Limiting](https://kb.isc.org/docs/aa-01148)：RRL 适用范围、反射放大防护与递归服务误伤风险。
- [ISC BIND — Using Response Rate Limiting](https://kb.isc.org/docs/aa-00994)：RRL 配置与额度/响应分组行为。
- [IETF RFC Editor — DNS RFC Index](https://www.rfc-editor.org/search/rfc_search_detail.php)：查询规范状态、更新关系与勘误。

## 20. 学习结论与证据边界

本课给出的架构、门禁和测试矩阵是系统设计基线，不代表某个具体 BIND、PowerDNS、Knot DNS 或自研权威服务器版本已实现全部能力。

完成实际项目评估还需锁定：
- 权威 DNS 软件与版本。
- Linux/BSD 内核与网卡驱动。
- IPv4/IPv6、MTU、隧道和上游网络条件。
- Anycast 路由拓扑与清洗供应商。
- DNS Cookies、RRL、EDNS 和 TCP 配置能力。
- Zone 数量、RRset 规模、DNSSEC 算法、签名策略和响应尺寸分布。
- 正常流量、合法峰值、攻击模型和 N-1 容量。

只有经过具体软件版本的协议测试、实验拓扑压测、上游清洗演练和真实递归器观察，才能形成生产容量与防护效果结论。