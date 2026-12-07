# 第一百二十一课：GSLB BGP DDoS 防护：RTBH、FlowSpec 与清洗调度协同

> **课程定位：**面向 CDN 网络控制面、Go 后端、SRE 与流量工程研发。将 DDoS 监测事件转化为受控 BGP 缓解动作，覆盖 Destination/Source RTBH、BLACKHOLE Community、IPv4/IPv6 BGP FlowSpec、上游清洗服务商联动、Anycast/PoP 容量保护、GSLB 新连接迁移，以及解除缓解后的安全恢复。
>
> **与已有课程的边界：**
> - 第 106 课负责 Anycast/BGP 服务前缀宣告、PoP 摘除和路由收敛；本课仅在攻击缓解需要改变路由引流时复用这些能力。
> - 第 107 课负责 BGP 路由泄漏、劫持、RPKI/ROV、邻居角色和路由安全；本课将这些约束用于保护黑洞与 FlowSpec 规则的发布授权。
> - 第 108 课负责 GoBGP/FRR Route Adapter、Reconcile、设备状态和未知结果处理；本课定义 DDoS Mitigation Intent 及其与路由控制器的调用契约，不重复实现完整控制器。
> - 第 111 课覆盖 Provider Community Catalog 与多上游 TE 属性；本课仅处理已经和供应商明确约定的黑洞/清洗社区及能力。
> - 第 112 课负责常规 BGP TE 计划编译、灰度、反馈和回滚；本课专注事件驱动的 DDoS 缓解、短时高风险动作、资源上限和自动到期撤销。
> - 第 120 课处理权威 DNS 自身的 DDoS；本课处理 CDN/网络前缀及上游链路承载的 IP 流量攻击。DNS 可以协助迁移新连接，但不是 BGP 层攻击过滤器。
>
> **核心原则：**先识别攻击类型与受影响边界，再选择对业务损害最小且能够在瓶颈之前生效的手段。RTBH、FlowSpec、清洗引流不是同一能力的三个名字；每一个动作都必须经过前缀授权、邻居授权、设备能力、影响范围、有效期和可观测证据校验。

## 1. 问题模型：检测到 DDoS 不等于应该立即黑洞

DDoS 缓解的目标不是单纯让某个接口的流量归零，而是在网络链路、PoP、服务前缀和业务可用性之间做受控取舍。

典型攻击路径：

~~~text
Attacker / Botnet
       |
       v
Transit / Peering / IXP
       |
       v
CDN Network Edge
       |
       +----> Target PoP / Edge / Service Prefix
       |
       +----> Upstream Link / Router / Firewall
       |
       v
Origin / Application
~~~

攻击可能在不同位置耗尽资源：
- 上游链路带宽已满，流量尚未进入 CDN ASN。
- 边界路由器 PPS、ACL/TCAM 或接口队列先耗尽。
- 某个 PoP 的 Edge 节点、NAT、连接跟踪或防火墙资源耗尽。
- 某个目标服务 IP 遭受 UDP、TCP SYN、ICMP 或其他 L3/L4 flood。
- HTTP 请求量、TLS 握手或应用资源被耗尽，单纯 L3/L4 过滤无法识别请求语义。
- 多个 PoP 同时受到攻击，或 Anycast catchment 将攻击流量集中到少数站点。

**缓解动作必须放在瓶颈之前。** 如果上游接入链路已经被攻击流量填满，在 CDN 内部路由器上新增 FlowSpec 规则只能减少后续设备和主机的负担，无法恢复已被占满的上游链路。此时需要上游清洗、Provider RTBH/FlowSpec 或链路扩容/切换。

### 1.1 先分类，再选择缓解手段

| 攻击/故障类型 | 主要信号 | 适合考虑的手段 | 主要限制 |
|---|---|---|---|
| 目标 IP/前缀遭受大流量攻击 | 某目标前缀入向 BPS/PPS 异常 | Destination RTBH、上游黑洞、清洗 | RTBH 会丢弃目标前缀的合法流量 |
| 可识别的 L3/L4 攻击流 | 源/目的 IP、协议、端口或 TCP 标志可区分 | FlowSpec 精确过滤/限速 | 受设备组件、TCAM 和策略能力约束 |
| 上游链路遭受容量型攻击 | 接口入向带宽饱和，合法流量也无法进入 | Provider 清洗、上游 FlowSpec/RTBH | 需要供应商合同、能力与协同 |
| 多个攻击源持续变化 | 攻击来源高基数、伪造源地址可能存在 | 目的侧 FlowSpec、速率策略、清洗 | 不能依赖 Source-IP 黑名单 |
| HTTP/L7 攻击 | URL、Header、TLS、请求行为异常 | WAF、Bot 管理、应用层限速/挑战 | BGP FlowSpec 看不到 HTTP 语义 |
| 单 PoP 承载异常 | PoP 容量、错误率或丢包恶化 | PoP 本地过滤、清洗、受控撤告 | Anycast 撤告可能把流量推向其他 PoP |
| 源地址滥用 | 明确恶意源前缀、入口方向可信 | Source RTBH/uRPF 或入口 ACL | uRPF/非对称路由、共享源网络可能误伤 |

攻击分类不是互斥关系。一次事件可能同时是 UDP 放大、目标前缀洪泛和上游链路拥塞。控制面应保留多种证据，不应把单个告警名称直接映射成一个固定 BGP 命令。

## 2. 缓解动作的决策层级

建议把处置分成四个层级：

1. **本地精准过滤：**在攻击入口附近用 FlowSpec、ACL 或硬件过滤只丢弃可识别攻击流。
2. **上游精准过滤/清洗：**流量抵达客户接入链路前，由 Provider 或 Scrubbing Center 执行过滤。
3. **RTBH：**当目标已经无法正常承载、攻击大于可用清洗能力或业务明确接受服务中断时，将受影响目标流量导向丢弃。
4. **服务迁移与恢复：**在替代地址/PoP/清洗链路健康的前提下，通过 GSLB 和路由控制面恢复新连接及服务能力。

| 决策条件 | 优先方向 |
|---|---|
| 攻击流可用 L3/L4 字段精确识别，且入口硬件支持 | FlowSpec |
| 上游链路已饱和，Provider 能提前过滤 | Provider FlowSpec / Provider 清洗 |
| 攻击不可区分、目标已无承载价值或必须快速止损 | Destination RTBH |
| 需要尽可能保持目标 IP/业务可用 | 清洗引流 |
| 仅个别 PoP 有问题，其他 PoP 有足够 N-1 余量 | 本地过滤、PoP 级调度/撤告组合 |
| 攻击针对 HTTP URL、账户或 API 语义 | WAF/应用层防护，不能仅靠 BGP |

**RTBH 是强制牺牲可达性的保护动作，不是无损限速。** 清洗服务也不是无限容量，必须确认对方可承载 PPS/BPS、过滤类型和回注路径。

## 3. Destination RTBH：目标地址黑洞

### 3.1 基本机制

Remote Triggered Black Hole（RTBH）通过 BGP 分发一条指向预设 discard/null next hop 的路由。参与设备安装到转发表后，将匹配目标前缀的数据包丢弃。

~~~text
DDoS Detection
      |
      v
Authorized Blackhole Request
      |
      v
BGP Route / Community
      |
      v
Ingress Router / Provider Edge
      |
      v
Discard Next-Hop / Null Interface
      |
      v
Packets to target prefix are dropped
~~~

Destination-based RTBH 的过滤条件是数据包的目的地址前缀。它通常作用于一个被攻击的目标主机或目标服务前缀。

### 3.2 业务影响必须先量化

若目标前缀为一个独立服务 IP，黑洞可能只影响一个主机；若目标前缀是承载多个域名、客户或共享 Edge 的聚合前缀，黑洞会扩大到所有落在该前缀范围内的流量。

执行前必须计算：
- 目标前缀是否仅承载一个受影响对象。
- 目标地址是否与其他租户/服务共享。
- 同一前缀下是否包含健康的业务 IP。
- 该前缀是否是 Anycast 服务入口或 DNS 服务 IP。
- 是否有备用 IP/PoP，且其容量已验证。
- 黑洞路由传播范围是本 AS、单个 Provider，还是多个上游。
- 正常业务流量预计损失多少，以及是否获得业务方授权。

**不要因为攻击指标最大，就直接选择最大的可宣告前缀。** RTBH 的目标应是能够被路由系统接受且对相邻业务影响最小的前缀范围。

### 3.3 通过社区触发上游黑洞

RFC 7999 定义了 well-known transitive BGP BLACKHOLE Community，值为：

~~~text
BLACKHOLE = 0xFFFF029A = 65535:666
~~~

该社区是一个提示，表示接收方可以按本地策略丢弃发往被标记前缀的流量。它不是设备在收到后必须无条件执行的“全网黑洞命令”。

关键约束：
- 是否接受并执行 BLACKHOLE 由每个运营商决定。
- 双边邻居必须事先约定该社区在该 BGP Session 上的使用方式。
- 接收方应验证发送方是否有权宣告被黑洞的前缀。
- 被接受的黑洞路由应按运营策略添加 NO_EXPORT、NO_ADVERTISE 或等价限制，避免意外扩散。
- 目标前缀应尽可能精确，减少丢弃相邻合法地址空间。
- 黑洞 UPDATE 应留存，供审计、误操作调查和事件复盘。

RFC 7999 是 Informational RFC，不是强制所有运营商接受该社区的 Internet Standard。供应商 Community Catalog 和合同约定仍然决定真实互通行为。

**不要把 BLACKHOLE Community 当成 FlowSpec Action 使用。** RFC 7999 明确说明 BLACKHOLE Community 不用于通过 FlowSpec NLRI 分发流量规格。普通前缀黑洞和 FlowSpec NLRI 是不同的 BGP 地址族/动作模型，必须分别编译和验证。

### 3.4 前缀长度：互联网过滤边界与精确黑洞之间的取舍

RFC 7999 说明，黑洞前缀通常尽可能具体，典型是 IPv4 /32、IPv6 /128，以减少对相邻地址的影响。但很多运营商在公共互联网侧通常不会接受比 IPv4 /24、IPv6 /48 更具体的普通路由。

因此应区分：
- **本 AS 内部 RTBH：**可以使用本地路由策略支持的精确主机路由。
- **向 Provider 请求黑洞：**是否能接受 /32 或 /128，取决于双方事先约定的过滤例外与上游能力。
- **公共互联网传播：**不能假设 host route 会被全球接受或传播。
- **服务商的本地黑洞社区：**可能在该 Provider 内部触发丢弃，而不向公共互联网传播该更具体路由。

需要在 Provider Capability Catalog 中记录每个会话允许的最大前缀长度、特殊黑洞规则和可接受范围，而不能把 RFC 典型值当作所有上游的默认配置。

### 3.5 RPKI/ROV 与黑洞更具体路由

黑洞路由通常比普通服务前缀更具体。如果它超出 ROA Max Length，按 ROV 规则可能被判为 Invalid。RFC 7999 要求运营者确保起源验证机制不会意外阻断合法的 BLACKHOLE 宣告。

这不意味着可以为了黑洞随意扩大 ROA Max Length：
- 扩大 Max Length 会影响该前缀其他更具体路由的起源验证范围。
- 过宽的 ROA 会降低对未授权更具体宣告的检测能力。
- 应与上游确认它对 BLACKHOLE Community 的本地处理、ROV 顺序和允许的主机路由范围。
- 优先采用范围受控的供应商本地黑洞接口/社区或其他隔离方式。
- 如确需修改 ROA，应作为单独的高风险授权变更评审，不能作为告警处理脚本的自动副作用。

### 3.6 黑洞撤销与到期

BGP 路由本身没有通用的业务级 TTL。若控制面只发布黑洞路由而没有持久化到期机制，攻击结束后可能长期遗留黑洞。

必须为每个黑洞动作设置：
- Incident ID。
- 目标 Prefix / AFI。
- 请求来源和审批人。
- 使用的本地动作/Provider Community。
- 作用域（本地、单上游、多个 Provider）。
- valid_until 与最长允许生存期。
- 自动撤销任务和人工续期审批。
- 设备 RIB、Adj-RIB-Out、远端观察和撤销确认。

到期时间触发的是撤销工作流，不是依赖 BGP 协议自动过期。若撤销命令执行超时，状态必须转成 Unknown 并进行实际路由对账。

## 4. Source RTBH：基于源地址的黑洞

Source-based RTBH 与 Destination RTBH 作用对象不同。

RFC 5635 描述了将攻击源前缀路由指向 discard next hop，并结合 uRPF，让从被攻击源地址发出的流量在入口校验中失败，从而丢弃来源流量。

### 4.1 作用机制

~~~text
Source Prefix identified as abusive
               |
               v
Authorized Source-RTBH Route
               |
               v
Discard Next-Hop Route
               |
               v
uRPF validation on ingress
               |
               v
Packets using blocked source are discarded
~~~

这不是简单地对目的地址发一条 host-route 黑洞路由。Source RTBH 会影响使用该源地址发出的流量，不论它访问哪个目的地。

### 4.2 Source RTBH 的风险

- 攻击源地址可能被伪造，源 IP 不一定代表真实攻击主机。
- 一个源前缀可能包含大量合法用户、NAT 出口、企业网络或共享运营商地址。
- 非对称路由会影响 uRPF 判定，错误部署可能误丢合法流量。
- 基于源地址的黑洞路由不能误用 Destination RTBH 的社区和策略。
- RFC 5635 建议 Source RTBH 路由严格限制在本 AS，不得传播到本地 AS 以外，并使用 NO_EXPORT 等限制。
- 默认只允许本 AS 内部的攻击管理系统安装 Source RTBH。RFC 5635 建议不接受来自 Peer/Customer 的 Source RTBH 宣告；若网络存在明确的合作方例外，应独立授权、严格过滤并限制在本地 AS，不能将其视为通用社区互通。

### 4.3 适用条件

适用于：
- 源地址归属可靠且有证据支持。
- 该源网络确实在当前管理域可控。
- uRPF/过滤模型与非对称路径已经验证。
- 影响范围和误伤风险已评估。
- 规则只在预定本地范围内传播。

不适用于：
- 仅凭单个异常流量探测源 IP 就判断其恶意。
- 高比例源地址伪造攻击。
- 大型公共 NAT/Resolver 地址且无法识别租户。
- 需要在整个公网传播源黑洞的场景。

## 5. FlowSpec：按数据包字段分发过滤意图

### 5.1 FlowSpec 的定位

BGP Flow Specification（FlowSpec）把流量匹配条件编码为 BGP NLRI，并通过 Extended Community 附带 Traffic Filtering Actions，让支持的路由设备在转发路径上对匹配数据包执行过滤、限速、重定向或标记。

与 RTBH 相比：
- RTBH 的匹配对象通常是一个目标前缀。
- FlowSpec 可以匹配目标/源前缀、协议、端口、TCP Flags、ICMP 字段、DSCP、包长度和分片属性等。
- FlowSpec 可精准抑制某类攻击流，而不一定要丢弃整个目标 IP 的所有业务流量。
- FlowSpec 的动作与硬件执行能力取决于路由器平台、软件版本和配置策略。

FlowSpec 是控制面规则传播机制，不是通用的深包检测、WAF 或 HTTP 规则引擎。它无法根据 URL Path、HTTP Header、Cookie、账户身份或加密 TLS 内容直接匹配。

### 5.2 AFI / SAFI

常见 FlowSpec 地址族：

| 业务 | AFI | SAFI |
|---|---:|---:|
| IPv4 Unicast FlowSpec | 1 | 133 |
| IPv6 Unicast FlowSpec | 2 | 133 |
| IPv4 VPN FlowSpec | 1 | 134 |
| IPv6 VPN FlowSpec | 2 | 134 |

IPv6 FlowSpec 由 RFC 8956 扩展 RFC 8955，使用 AFI=2 并通过 Multiprotocol Capability 协商 SAFI=133（IPv6 Unicast FlowSpec）或 134（IPv6 VPN FlowSpec）。IPv4 FlowSpec 与 IPv6 FlowSpec 的 NLRI 组件有差异，不能将 IPv4 编码器生成的字节流直接当作 IPv6 使用。

### 5.3 匹配组件

RFC 8955 定义了 IPv4 FlowSpec 的基础组件，RFC 8956 扩展到 IPv6。常见维度包括：

| 维度 | 典型作用 | 风险/限制 |
|---|---|---|
| Destination Prefix | 限定被保护的目标地址 | 必须受自有前缀授权范围约束 |
| Source Prefix | 匹配攻击来源网段 | 可能伪造或包含合法用户 |
| IP Protocol / Next Header | 区分 TCP、UDP、ICMP 等 | IPv6 扩展头和硬件支持可能限制匹配 |
| Source/Destination Port | 匹配特定服务端口 | 仅对相关传输层协议有意义 |
| TCP Flags | 匹配 SYN 等 TCP 标志组合 | 不应依赖设备未实现或不同解释的标志组合 |
| ICMP Type/Code | 匹配 ICMP/ICMPv6 类型 | 不能忽略 IPv4/IPv6 协议差异 |
| Packet Length | 匹配包长度区间 | 设备支持和匹配成本有差异 |
| DSCP | 匹配差分服务字段 | 不可把业务 DSCP 信任假设用于所有来源 |
| Fragment | 匹配分片相关属性 | 分片报文未必包含完整传输层字段 |
| IPv6 Flow Label | IPv6 特有匹配维度 | 路由器硬件支持需核验 |

FlowSpec 组件是一组结构化的 NLRI 条件，不等同于任意正则表达式。编译器应只生成设备支持且经过测试的子集。

### 5.4 Traffic Filtering Actions

RFC 8955 标准化了一组常见 Traffic Filtering Actions：

| Action | 语义 | 注意事项 |
|---|---|---|
| traffic-rate-bytes | 按 bytes/s 限制匹配流量 | 速率为 0 表示丢弃该 Flow |
| traffic-rate-packets | 按 packets/s 限制匹配流量 | 速率为 0 表示丢弃该 Flow |
| traffic-action | Sample 与 Terminal 等行为标志 | Terminal 会影响后续匹配规则执行 |
| rt-redirect | 将流量重定向到导入指定 Route Target 的 VRF | 不等于任意 IP 下一跳重定向；IPv6 还有 RFC 8956 定义的 IPv6 地址族专用 Redirect 编码 |
| traffic-marking | 改写转发流量的 DSCP | 需要有明确的网络 QoS 语义 |

重要细节：
- traffic-rate-bytes 的浮点数单位是 bytes per second。
- traffic-rate-packets 的浮点数单位是 packets per second。
- 对这两类动作，速率 0 表示丢弃匹配流量。
- traffic-action 的 Sample 位用于启用采样/日志；Terminal 位会影响是否继续评估后续 FlowSpec。
- rt-redirect 根据 Route Target 将匹配流量导入相应 VRF；清洗服务需有预先设计的 VRF、回注路由和防环策略。
- 多个动作可以组合，但互相冲突时的选择可能依赖实现。控制面不应将冲突动作交给设备“自行决定”。

### 5.5 规则排序与重叠

多个 FlowSpec 可以同时匹配一个数据包。RFC 8955 定义了 Flow Specification 的排序/优先级比较规则，包含目的/源前缀更具体优先及其他组件的比较顺序；不能简单依赖控制器创建顺序。

还要注意：
- Terminal 标志会影响后续 FlowSpec 是否继续评估。
- 若多个规则都匹配同一流量，多个 Traffic Filtering Actions 可能被一起应用。
- 不同速率限制、Rate 与 Redirect、Drop 与其他动作可能互相干扰。
- RFC 8955 将一些动作冲突的实际选择留给实现，并要求实现记录其行为。
- 不同厂商可能在硬件 offload、ACL 顺序、计数器和动作组合上存在差异。

工程建议：在编译器侧建立 Flow Match Set 与 Action Set，提前计算规则相交和动作冲突。不能确定执行结果的规则组合应拒绝发布或限制在已验证的 Profile 内。

## 6. FlowSpec 安全验证：最容易被误用的地方

### 6.1 RFC 8955 的默认验证过程

FlowSpec 规则不是只要 BGP 邻居建立成功就应该被接受。RFC 8955 要求将 FlowSpec NLRI 与对应 AFI 的单播路由进行关联验证。

默认情况下，需要满足：
1. FlowSpec 中包含 Destination Prefix 组件。
2. FlowSpec 的 Originator 与覆盖该目标前缀的最佳匹配单播路由 Originator 相匹配。
3. 不存在从不同邻接 AS 收到、且比该 FlowSpec 目标前缀更具体的单播路由。

此外：
- eBGP 收到的路径必须验证 AS_PATH 最左侧 AS 是邻居 AS。
- 对应单播路由变化时必须重新验证 FlowSpec NLRI。
- RFC 允许在显式配置下放宽“必须包含目标前缀”的条件；一旦放宽，后续两个匹配条件也不再适用，因此会明显扩大信任边界。

**建议生产控制器默认不放宽 Destination Prefix 要求。** 即使某些网络在内部域内为了快速分发过滤规则而放宽，也必须添加更严格的邻居、Origin、前缀授权和动作限制。

### 6.2 为什么这项验证很重要

FlowSpec 可以下发丢弃、限速和重定向动作。若未验证的邻居能够对任意目标前缀发布 FlowSpec，就可能：
- 把合法业务流量全部丢弃。
- 将流量重定向到未经授权的 VRF/清洗路径。
- 修改流量标记，影响 QoS。
- 利用规则覆盖或重叠造成其他业务中断。
- 通过高数量规则耗尽设备控制面、TCAM 或 ACL 资源。

因此 FlowSpec 的可写权限应该比普通路由宣告更严格。

### 6.3 自有网络内部也不能无条件信任

即使 FlowSpec Controller 部署在本 AS 内，也必须限制：
- 哪个控制器身份可发布。
- 规则允许作用的 Prefix Asset 集合。
- 允许的源/目的地址族与前缀长度。
- 允许的组件类型、协议和端口。
- 允许的动作类型与速率范围。
- 规则数量、更新频率和占用 TCAM 预算。
- 规则传播到哪些边界设备、PoP、VRF 和上游。
- 每条规则的有效期、审批与自动撤销。

不要让 DDoS 探测服务直接获得 BGP 写权限。推荐流程是 Detection → Mitigation Intent → Policy Compiler → Approval/Guardrail → Route Controller。

### 6.4 IPv6 FlowSpec 的额外约束

RFC 8956 指出，IPv6 扩展头链、分片以及硬件能力会影响上层协议字段匹配：
- 当扩展头链过长时，设备可能无法定位传输层字段。
- 不符合 IPv6 分片规则的报文可能无法按预期匹配。
- 多种路由器硬件并不一定支持所有 Type 3 或传输层组件匹配。
- FlowSpec 规则存在于控制面 RIB，不代表匹配动作一定被安装到所有硬件转发路径。

因此 IPv6 FlowSpec 必须经过具体设备型号和软件版本的组件能力测试，不能仅凭 RFC 支持就假设硬件已支持全部匹配字段。

## 7. RTBH、FlowSpec 与清洗：统一缓解动作模型

### 7.1 DDoS Mitigation Intent

示例：

~~~yaml
incident:
  id: ddos-incident-example
  service: video-api
  severity: high
  detected_at: "2026-12-07T12:00:00Z"

target:
  destination_prefix: "198.51.100.23/32"
  address_family: ipv4
  owner: service-video-api
  scope:
    pops: ["pop-a", "pop-b"]
    providers: ["transit-a"]

observed_attack:
  protocol: udp
  destination_ports: [443]
  packet_rate_pps: 1800000
  bandwidth_bps: 9500000000
  source_confidence: low

mitigation:
  kind: flowspec-rate-limit
  match:
    destination_prefix: "198.51.100.23/32"
    ip_protocol: udp
    destination_ports: [443]
  action:
    rate_bytes_per_second: 125000000
  valid_until: "2026-12-07T12:20:00Z"
  allow_provider_propagation: false
~~~

所有地址、流量和时间仅为模型示例，不代表实际运营商容量或可直接复制的生产阈值。

### 7.2 Intent 必须携带的字段

| 字段 | 作用 |
|---|---|
| Incident ID | 将告警、动作、路由变化和业务结果关联 |
| Target Asset | 前缀、租户、服务、PoP 和地址族归属 |
| Detection Evidence | BPS/PPS、流量向量、来源可信度、采集时间 |
| Mitigation Type | Local FlowSpec、Provider FlowSpec、RTBH、Scrubbing |
| Match Scope | 目标/源前缀、协议、端口、Flags 等 |
| Action | Drop、Rate Limit、Redirect、Mark |
| Propagation Scope | 哪些设备、Peer、Provider、PoP 或 VRF |
| Approval | 自动风险等级、人工审批、Break-glass ID |
| Lifetime | Valid Until、续期条件和最长持续时间 |
| Rollback | 撤销命令、旧配置快照和验证门槛 |
| Evidence | BGP RIB、Adj-RIB-Out、FIB、接口计数和真实业务结果 |

### 7.3 决策树

~~~text
Attack Signal
     |
     v
Is attack classification reliable?
     | no
     +------> Observe / Increase Sampling / Manual Review
     |
    yes
     |
     v
Can L3/L4 fields isolate the attack?
     | yes
     +------> Can filtering run before bottleneck?
     |              | yes
     |              +----> Local / Provider FlowSpec
     |              |
     |              no
     |              +----> Provider Scrubbing / Upstream Filtering
     |
     no
     |
     v
Can service remain online through scrubbing?
     | yes
     +------> Redirect to Scrubbing VRF / Provider Service
     |
     no
     |
     v
Is target loss explicitly accepted?
     | yes
     +------> Destination RTBH / Provider Blackhole
     |
     no
     +------> Escalate / Capacity / Service Migration Plan
~~~

这个流程不是固定自动决策算法。控制面还需要评估误伤范围、设备能力、攻击容量、供应商状态、业务等级和审批策略。

## 8. 清洗服务商联动：将流量移出拥塞链路

### 8.1 清洗架构

常见清洗架构把攻击流量引导至具备更高容量和专用清洗能力的网络，再将过滤后的流量回送目标服务。

~~~text
Internet
   |
   v
Transit Provider
   |
   +-------------------+
   |                   |
   v                   v
Normal Path        Scrubbing Center
   |                   |
   |              DDoS Detection
   |                   |
   |              Filter / Rate Limit
   |                   |
   |              Clean Traffic
   |                   |
   +<------ GRE / IPsec / Private Interconnect
   |
   v
CDN Edge / Origin Service
~~~

清洗引流的实现可能通过 Provider Community、BGP FlowSpec、专用服务 API、GRE/IPsec Tunnel 或私有互联完成。具体方式取决于供应商合同、产品和网络拓扑，不能假设所有 Provider 都支持相同的重定向动作。

### 8.2 清洗服务能力目录

Provider Capability Catalog 至少记录：
- Provider / Service ID 与 API 版本。
- 支持的 IPv4/IPv6 地址族。
- 可接受的前缀长度和授权范围。
- RTBH Community 与其作用域。
- FlowSpec AFI/SAFI、组件和动作支持。
- 清洗触发方式：人工、API、社区、自动检测。
- 清洗中心位置、容量档位和 PPS/BPS 限制。
- GRE/IPsec/专线回注方式、MTU 和可用带宽。
- 回注路由、下一跳和路由环路防护。
- Clean Traffic 交付 SLA、丢包率和故障通知。
- 是否允许快速撤销及操作回执。
- 计费方式、合同窗口和紧急联系渠道。

### 8.3 Redirect to VRF 的边界

RFC 8955 的 rt-redirect 将匹配流量重定向到导入对应 Route Target 的 VRF。它不表示“在互联网中任意指定一个清洗 IP”。

在使用该方式时必须验证：
- 对应 VRF 只导入授权 Route Target。
- 清洗服务路径与回注路径已配置。
- 清洗后流量不会重新命中同一条 FlowSpec 形成循环。
- 回注路由不会让未清洗流量绕过保护直接到达服务。
- 目标设备支持该动作，且硬件转发结果符合预期。
- 清洗 VRF 的 MTU、MSS、隧道开销和路由可达性已测试。

若 Provider 使用私有社区或专有 Redirect Action，应将它作为厂商/网络专用能力单独编目，不要把它误标为 RFC 8955 标准动作。

### 8.4 清洗前后的流量与路由证据

需要分层观察：
- Redirect Request 是否受理。
- Provider 是否确认进入 Scrubbing Mode。
- 流量是否实际从正常接口切入清洗路径。
- 清洗前后 BPS/PPS 的差异。
- 清洗设备是否判定攻击并执行过滤。
- 回注 Tunnel/Interconnect 是否达到容量。
- Clean Traffic 是否真正到达目标 PoP。
- 目标服务错误率、RTT、丢包与应用成功率是否恢复。

Provider API 返回 accepted 不是业务恢复证据；本地 BGP RIB 中出现 Redirect/FlowSpec 也不是清洗中心已在数据面执行的证明。

## 9. 与 CDN GSLB、Anycast 和 PoP 容量的协同

### 9.1 DNS GSLB 能做什么

当一个服务拥有多个独立地址、PoP 或供应商时，GSLB 可以让**之后的新解析请求**选择健康的替代目标。其主要作用是迁移新连接或新流量入口。

DNS 切流的边界：
- 递归解析器可能缓存旧答案。
- 客户端/应用可能使用额外缓存。
- 已建立的 TCP/TLS/HTTP/QUIC 连接不会因为 DNS 答案更新而自动迁移。
- 若所有备用地址也被同一攻击向量攻击，简单切换 DNS 只会转移问题。
- 若攻击流量直接打向原始目标 IP，GSLB 返回新 IP 并不会停止攻击者继续向旧 IP 发包。

### 9.2 Anycast 与 DDoS 的组合

Anycast 可以让同一个服务前缀由多个 PoP 承载，也可以配合上游清洗和站点故障摘除。但：
- 攻击流量可能被路由到一个或少数 PoP，不一定平均分配。
- 撤告一个 PoP 可能使流量集中到其他 PoP。
- 若服务状态或连接绑定在单个 PoP，路由切换会造成连接重建。
- 目标前缀全局 RTBH 会影响该前缀所有宣告点及合法流量。
- 若仅一个 PoP 受攻击，优先评估局部 FlowSpec、清洗或站点引流，不要把全局前缀黑洞当成局部保护。

### 9.3 容量护栏

在任何自动切流或撤告前，应计算：
- 剩余 PoP 正常流量容量。
- 剩余 PoP 攻击流量预算。
- CPU、带宽、PPS、连接数和 TCAM 等多维余量。
- 清洗中心可承载的攻击流量和回注容量。
- DNS 缓存/连接重建可能造成的迁移峰值。
- 多攻击目标间是否共享同一上游链路和下一跳。
- N-1 / N-k 故障时的容量可行性。

**流量迁移不是容量创造。** 如果剩余 PoP 或回注链路没有足够承载能力，自动切流可能把一个局部攻击扩大成全局故障。

## 10. 防止控制面把缓解动作变成二次攻击

### 10.1 关键威胁

| 风险 | 结果 | 控制方式 |
|---|---|---|
| 未授权 BLACKHOLE | 合法服务被黑洞 | 邻居/前缀/会话授权、严格过滤 |
| 错误 Prefix | 大范围业务丢失 | Prefix Asset Inventory、最大长度与作用域校验 |
| FlowSpec 过宽规则 | 误丢大量合法流量 | 必须有目标前缀、组件白名单与范围证明 |
| FlowSpec 动作冲突 | 不同设备行为不一致 | 编译期检测、设备 Profile、拒绝不确定组合 |
| FlowSpec 规则耗尽 TCAM | 其他 ACL/QoS 规则受影响 | 设备容量预算、规则数上限、优先级预留 |
| 规则未撤销 | 攻击结束后持续误伤 | Lease、自动 Withdraw、Reconcile |
| Provider 错误重定向 | 路由环路或黑洞 | RT/VRF 白名单、回注验证、分阶段启用 |
| 清洗回注环路 | 流量重复经过清洗或被丢弃 | 方向标记、路由隔离与路径验证 |
| 多控制器同时修改 | 重复/冲突动作 | 单写者、Epoch、幂等 Change ID |
| 观测数据过期 | 依据旧攻击信号持续封禁 | 时间戳、数据新鲜度、自动续期审查 |

### 10.2 黑洞操作必须最小权限

- 只有受控的 Incident Response 身份可以提交黑洞 Intent。
- 操作对象必须属于本地授权前缀或被授权的客户前缀。
- 向 Provider 宣告前必须匹配具体 Session 的社区约定。
- 黑洞路由必须符合上游允许前缀长度。
- 默认加 NO_EXPORT/本地抑制策略，除非明确要求传播到特定上游。
- 不允许检测系统自行构造任意 BGP UPDATE。
- 每条黑洞路由必须绑定 Incident、审批、TTL/Lease 和自动撤销任务。

### 10.3 FlowSpec 操作必须比普通路由更严格

- 只允许授权控制器和已授权邻居发布 FlowSpec。
- 默认要求 Destination Prefix。
- 必须和对应单播路由的可达性/Originator 关系关联验证。
- 允许的 FlowSpec 组件和 Traffic Filtering Actions 采用白名单。
- 限定目标前缀、源地址范围、协议、端口和最大匹配复杂度。
- 对 Rate Limit 设置合理上下界，特别处理 0 的全丢弃语义。
- 禁止未经审查的 Redirect Route Target。
- 规则必须有最大数量、最大更新速率、设备容量预算和到期时间。
- 发生单播路由变化时触发 FlowSpec 再验证。
- 设备无法明确证明动作下发/硬件安装时，返回 Unknown 并暂停扩展。

### 10.4 Community 不能被当成可信身份

BGP Community 可以在路由传播中被添加、删除或改写。即使是 well-known BLACKHOLE，也不能单凭“收到社区”就接受动作。必须结合：
- 邻居身份与会话。
- 对方授权宣告的前缀集合。
- 会话级社区使用协议。
- RPKI/ROV、Prefix Filter 和 Import Policy。
- 该社区是否能继续向其他邻居传播。
- 社区是否来自可信的本 AS 控制器或外部 Peer。

## 11. 自动化状态机：事件、动作、观察与撤销

建议将 DDoS Mitigation Workflow 建模为持久化状态机，而不是告警触发 Shell 脚本。

~~~text
DETECTED
    |
    v
CLASSIFIED
    |
    v
AUTHORIZED
    |
    v
PLANNED
    |
    v
VALIDATED
    |
    v
APPROVED / AUTO-GATED
    |
    v
PREPARED
    |
    v
ACTIVE
    |
    v
MONITORING
    |
    +------> EXTEND (re-authorize)
    |
    v
MITIGATION_RELEASED
    |
    v
WITHDRAWING
    |
    v
ROUTE_AND_FIB_CLEAR
    |
    v
SERVICE_RECOVERY_CONFIRMED
    |
    v
CLOSED
~~~

异常状态包括：
- REJECTED：授权或策略校验失败。
- BLOCKED：设备容量、路由验证或供应商前置条件不满足。
- UNKNOWN：命令超时且实际状态不能确认。
- PARTIAL：多个设备/Provider 中部分成功。
- ROLLBACK_REQUIRED：观察到误伤或业务恶化。
- ESCALATED：需要运营商、清洗服务商或人工介入。

### 11.1 事件状态与路由状态分开

不能只存 mitigation_active=true。至少分开记录：

| 状态域 | 典型内容 |
|---|---|
| Incident State | 发现、分类、等级、结束条件 |
| Desired Mitigation | 期望启用哪些 RTBH/FlowSpec/清洗动作 |
| Command State | 命令已发出、成功回执、超时、未知 |
| BGP State | 本地 Adj-RIB-In/Loc-RIB/Adj-RIB-Out |
| Device FIB State | 规则是否真正安装在转发硬件 |
| Provider State | 上游是否确认黑洞/清洗执行 |
| Traffic State | BPS/PPS、丢包、清洗前后流量 |
| Service State | 用户请求成功率、延迟、可用性 |
| Expiry State | Lease 剩余时间、续期/撤销计划 |

### 11.2 命令必须幂等

- 每个 Mitigation Intent 有稳定 ID 和版本。
- 同一 Incident 的重复告警不能无限增加同一规则。
- Apply/Withdraw 都要有幂等操作键。
- 外部 API 超时不能直接重复执行高影响动作；先查询真实状态。
- 多设备部分成功时进入 PARTIAL，先对账再决定补偿。
- 每次更新要保存前版本、规则差异、目标设备、审批和时间。
- 不能通过“删除整个 Peer 的全部 FlowSpec”来回滚一个 Incident 的单条规则。

### 11.3 规则到期与撤销

每条缓解规则应有：
- valid_from / valid_until。
- 最长允许持续时间。
- 自动撤销任务。
- 续期时重新评估攻击仍然存在的证据。
- 设备/Provider 对撤销的回执。
- FIB/FlowSpec 规则计数器确认。
- 业务服务恢复验证。

自动到期只是一种撤销触发器，不是设备协议级 TTL。若 BGP session 中断或控制器停机，必须有独立的重启后 Reconcile 和到期恢复任务。

## 12. Go 控制面示例：将 Mitigation Intent 编译为受限动作

本节示例仅定义控制面校验与计划编译边界，不实现 BGP UPDATE、FlowSpec NLRI 编码，也不连接真实 GoBGP/FRR 或 Provider API。

### 12.1 类型建模

~~~go
package mitigation

import (
    "math"
    "net/netip"
    "time"
)

type Kind string

const (
    KindDestinationRTBH Kind = "destination-rtbh"
    KindSourceRTBH      Kind = "source-rtbh"
    KindFlowSpec        Kind = "flowspec"
    KindScrubbing       Kind = "scrubbing"
)

type ActionKind string

const (
    ActionDrop       ActionKind = "drop"
    ActionRateBytes  ActionKind = "rate-bytes"
    ActionRatePacket ActionKind = "rate-packets"
    ActionRedirect   ActionKind = "redirect-vrf"
)

type FlowMatch struct {
    Destination netip.Prefix
    Source      *netip.Prefix
    Protocol    *uint8
    DstPorts    []uint16
    TCPFlags    []string
}

type SourceEvidence struct {
    DetectorID string
    Confidence float64
    ObservedAt time.Time
}

type Intent struct {
    IncidentID string
    ServiceID  string
    Kind       Kind
    Match      FlowMatch
    Action     ActionKind

    // nil 表示未配置限速动作；0 对应 FlowSpec discard 语义。
    RatePerSecond *float64

    // 目标 Route Target 必须由受控清洗 VRF Catalog 解析。
    RedirectTarget string

    // Source RTBH 必须带有新鲜且达到置信门槛的源地址证据。
    SourceEvidence *SourceEvidence

    ProviderID string
    PeerID     string
    ValidUntil time.Time
}

type Asset struct {
    TargetPrefixes   []netip.Prefix
    AllowedPeers     map[string]bool
    AllowedProviders map[string]bool
    MaxLifetime      time.Duration

    // 最小允许前缀长度是部署策略，不是 RFC 固定值。
    SourceRTBHMinBitsV4 int
    SourceRTBHMinBitsV6 int
    MinSourceConfidence float64
    MaxSourceEvidenceAge time.Duration
}

type Decision struct {
    Allowed bool
    Reason  string
}
~~~

### 12.2 按动作类型执行不同授权检查

~~~go
func prefixCoveredByAssets(p netip.Prefix, assets []netip.Prefix) bool {
    if !p.IsValid() {
        return false
    }

    p = p.Masked()
    for _, parent := range assets {
        if !parent.IsValid() {
            continue
        }
        parent = parent.Masked()

        if parent.Addr().Is4() != p.Addr().Is4() {
            continue
        }
        if parent.Bits() <= p.Bits() && parent.Contains(p.Addr()) {
            return true
        }
    }
    return false
}

func sourcePrefixWithinPolicy(p netip.Prefix, asset Asset) bool {
    if !p.IsValid() {
        return false
    }

    p = p.Masked()
    minBits := asset.SourceRTBHMinBitsV6
    if p.Addr().Is4() {
        minBits = asset.SourceRTBHMinBitsV4
    }
    if minBits <= 0 || p.Bits() < minBits {
        return false
    }
    return true
}

func ValidateIntent(now time.Time, in Intent, asset Asset) Decision {
    if in.IncidentID == "" || in.ServiceID == "" {
        return Decision{Reason: "incident and service identity are required"}
    }
    if !in.ValidUntil.After(now) {
        return Decision{Reason: "mitigation lease has expired"}
    }
    if asset.MaxLifetime <= 0 || in.ValidUntil.Sub(now) > asset.MaxLifetime {
        return Decision{Reason: "mitigation lifetime exceeds policy"}
    }

    if in.PeerID != "" && !asset.AllowedPeers[in.PeerID] {
        return Decision{Reason: "peer is not authorized"}
    }
    if in.ProviderID != "" && !asset.AllowedProviders[in.ProviderID] {
        return Decision{Reason: "provider is not authorized"}
    }

    if in.RatePerSecond != nil {
        rate := *in.RatePerSecond
        if math.IsNaN(rate) || math.IsInf(rate, 0) || rate < 0 {
            return Decision{Reason: "rate must be a finite non-negative value"}
        }
    }

    switch in.Kind {
    case KindDestinationRTBH:
        if !in.Match.Destination.IsValid() ||
            !prefixCoveredByAssets(in.Match.Destination, asset.TargetPrefixes) {
            return Decision{Reason: "destination prefix is outside authorized target assets"}
        }
        if in.Action != ActionDrop {
            return Decision{Reason: "destination RTBH only permits discard action"}
        }

    case KindSourceRTBH:
        if in.PeerID != "" || in.ProviderID != "" {
            return Decision{Reason: "source RTBH is restricted to the local AS control plane"}
        }
        if in.Match.Source == nil || !in.Match.Source.IsValid() {
            return Decision{Reason: "source RTBH requires a source prefix"}
        }
        if !sourcePrefixWithinPolicy(*in.Match.Source, asset) {
            return Decision{Reason: "source prefix is broader than the configured source-block policy"}
        }
        if in.SourceEvidence == nil || in.SourceEvidence.DetectorID == "" {
            return Decision{Reason: "source RTBH requires attributable detector evidence"}
        }
        if math.IsNaN(in.SourceEvidence.Confidence) ||
            math.IsInf(in.SourceEvidence.Confidence, 0) ||
            in.SourceEvidence.Confidence < asset.MinSourceConfidence ||
            in.SourceEvidence.Confidence > 1 {
            return Decision{Reason: "source evidence confidence is outside policy"}
        }
        if asset.MaxSourceEvidenceAge <= 0 ||
            now.Sub(in.SourceEvidence.ObservedAt) < 0 ||
            now.Sub(in.SourceEvidence.ObservedAt) > asset.MaxSourceEvidenceAge {
            return Decision{Reason: "source evidence is stale or has an invalid timestamp"}
        }
        if in.Action != ActionDrop {
            return Decision{Reason: "source RTBH only permits discard action"}
        }

    case KindFlowSpec:
        // RFC 8955 默认要求 FlowSpec NLRI 包含 Destination Prefix。
        if !in.Match.Destination.IsValid() ||
            !prefixCoveredByAssets(in.Match.Destination, asset.TargetPrefixes) {
            return Decision{Reason: "FlowSpec destination is outside authorized target assets"}
        }
        if in.Action != ActionDrop &&
            in.Action != ActionRateBytes &&
            in.Action != ActionRatePacket &&
            in.Action != ActionRedirect {
            return Decision{Reason: "FlowSpec action is not allowlisted"}
        }
        if in.Action == ActionRedirect && in.RedirectTarget == "" {
            return Decision{Reason: "redirect requires an approved Route Target"}
        }

    case KindScrubbing:
        if !in.Match.Destination.IsValid() ||
            !prefixCoveredByAssets(in.Match.Destination, asset.TargetPrefixes) {
            return Decision{Reason: "scrubbing destination is outside authorized target assets"}
        }
        if in.Action != ActionRedirect || in.RedirectTarget == "" {
            return Decision{Reason: "scrubbing requires an approved redirect target"}
        }

    default:
        return Decision{Reason: "unknown mitigation kind"}
    }

    if (in.Action == ActionRateBytes || in.Action == ActionRatePacket) &&
        in.RatePerSecond == nil {
        return Decision{Reason: "rate action requires an explicit rate"}
    }

    return Decision{Allowed: true, Reason: "intent passed local policy checks"}
}
~~~

这里刻意将目标地址和攻击源地址分成两种授权逻辑：
- Destination RTBH、FlowSpec 和 Scrubbing 的目标前缀必须属于受保护的服务/客户前缀资产。
- Source RTBH 的源前缀通常是攻击源地址，不要求它属于本 CDN 自有前缀；但必须有可追溯检测证据、足够置信度、足够新鲜的观测，以及严格配置的最大封锁范围。
- Source RTBH 默认由本 AS 内部攻击管理系统发起；不应将外部 Peer/Customer 的 Source RTBH 路由作为常规输入，任何例外都需要单独的会话级授权和本地传播限制。
- 上述最小前缀长度、置信门槛和证据时效都属于本地策略配置，不是 RFC 规定的通用常量。

真实实现仍需校验：
- 前缀长度是否符合本地与 Provider 的接受范围。
- IPv4/IPv6 地址族与具体设备 AFI/SAFI。
- FlowSpec 源前缀、协议、端口和 TCP Flags 是否在允许组件范围内。
- RTBH BLACKHOLE Community 是否允许在指定 Session 使用。
- Source RTBH 是否限制为本地 AS、NO_EXPORT 和源前缀授权。
- Redirect Target 是否属于受控 VRF Catalog。
- 规则重叠、动作冲突、设备 TCAM 预算与单 Incident 规则数上限。
- 当前路由验证结果是否满足 RFC 8955/8956 的 FlowSpec NLRI 验证规则。

### 12.3 Rate Limit 的语义验证

需要特别避免把不同动作单位混用：

~~~text
traffic-rate-bytes  -> bytes per second
traffic-rate-packets -> packets per second

rate = 0 -> discard all matching packets
rate > 0 -> cap matching traffic to configured rate
~~~

业务输入可能以 bps 表示，而 RFC 8955 的 traffic-rate-bytes 使用 bytes/s。编译器必须明确单位转换：
- bytes_per_second = bits_per_second / 8。
- 使用浮点扩展社区编码时，校验 finite、非负、可表示范围。
- 不能把 Mbps、MB/s 和 Mbit/s 混为一谈。
- 限速值应结合目标服务容量、攻击流量基线和设备实现上限。

### 12.4 计划编译的输出

建议生成只读 Change Plan：

~~~text
MitigationPlan {
  PlanID
  IncidentID
  IntentVersion
  TargetDevices[]
  TargetPeers[]
  AFI / SAFI
  FlowMatch
  ActionSet
  MaxLifetime
  ProviderCapabilityVersion
  PrefixAssetVersion
  ApprovalID
  PreconditionEvidenceDigest
  RollbackPlan
}
~~~

编译结果通过只意味着本地策略检查完成。之后仍需要审批/风险门禁、设备执行、RIB/FIB 验证和实际流量观测。

## 13. 可观测性：同时验证控制面与数据面

### 13.1 指标分层

| 指标 | 维度 | 用途 |
|---|---|---|
| ddos_incidents_total | vector、target、severity | 攻击事件统计 |
| ddos_detected_bps | target prefix、PoP、provider | 入向带宽 |
| ddos_detected_pps | protocol、target、PoP | 包速率 |
| mitigation_intents_total | kind、result | 缓解意图数量 |
| mitigation_plan_rejected_total | reason | 授权/能力/范围拒绝 |
| bgp_rtbh_routes_active | AFI、scope、provider | 活动黑洞路由 |
| bgp_flowspec_rules_active | AFI/SAFI、device、action | 活动 FlowSpec 数 |
| bgp_flowspec_validation_failures | reason、peer | NLRI 验证失败 |
| bgp_flowspec_unsupported_components | vendor、version、component | 设备不支持的组件 |
| bgp_flowspec_fib_install_state | device、result | 数据面安装状态 |
| bgp_flowspec_match_packets_total | device、rule class | 规则命中计数 |
| mitigation_provider_state | provider、state | 清洗/黑洞状态 |
| scrubbing_in_bps | provider、service | 进入清洗的流量 |
| scrubbing_clean_bps | provider、service | 回注干净流量 |
| scrubbing_tunnel_utilization | tunnel、provider | 回注瓶颈 |
| mitigation_expiry_due_total | state、action | 到期撤销任务 |
| mitigation_withdraw_failures | device、provider、reason | 撤销失败 |
| service_success_ratio | service、region、path | 业务恢复 |
| service_packet_loss | PoP、provider、path | 真实网络效果 |

完整前缀、完整 QNAME、源 IP、Incident ID 等高基数对象不应无约束地作为 Prometheus 标签。可以在审计/事件存储中保留详细标识，指标采用 Zone、服务等级、动作类型、设备和错误类别等有限维度。

### 13.2 必须关联的证据

对每次缓解动作，应关联：
- Detection Snapshot：攻击流量与采集源。
- Asset Snapshot：目标前缀授权。
- Provider Capability Snapshot：社区、动作和最大前缀长度。
- Policy Snapshot：允许的动作与传播边界。
- Route Evidence：BGP UPDATE、RIB、Adj-RIB-Out、Peer 观察。
- FIB Evidence：硬件规则安装、计数器和丢弃/限速统计。
- Scrubbing Evidence：供应商确认、清洗前后流量和回注状态。
- Service Evidence：成功率、RTT、丢包和容量。
- Expiry Evidence：规则撤销、路由消失和业务恢复。

### 13.3 如何判断缓解真的有效

不能只看被过滤流量增加。有效缓解至少要回答：
- 攻击是否在瓶颈之前被过滤？
- 合法请求丢包是否下降？
- 目标服务是否恢复？
- 其他租户/前缀是否被误伤？
- 清洗中心回注路径是否成为新瓶颈？
- 是否有 FlowSpec 规则没有安装到 FIB？
- 所有临时路由/规则是否按期撤销？
- 新 PoP 是否有足够容量承接切换后的流量？

## 14. 故障场景与恢复

### 14.1 部分设备成功

若多个 PoP/边界路由器中只有部分设备安装了 FlowSpec：
- 事件状态应为 PARTIAL，而不是 ACTIVE。
- 需要读取每台设备的 RIB、FIB、规则计数和设备能力。
- 若剩余设备会导致攻击继续进入瓶颈，升级到上游清洗或更广范围策略。
- 若部分设备安装错误动作，先隔离并撤销该规则，再对账。
- 不能为追求“全部成功”而绕过设备硬件容量和安全验证。

### 14.2 清洗服务商不可用

- 若攻击仍未达到链路瓶颈且 FlowSpec 可以有效过滤，按备用策略保留局部过滤。
- 若链路已饱和且 Provider 清洗不可用，评估更上游的 RTBH 或替代 Provider。
- 若 RTBH 会让业务整体不可用，必须由业务应急策略授权，而不是检测系统自动决定。
- 若清洗回注中断，停止继续将新流量导入失效回注路径，并校验路由和 Tunnel 状态。

### 14.3 攻击结束后的恢复

建议分层恢复：
1. 确认攻击指标低于解除阈值并持续足够观察窗口。
2. 检查是否仍有攻击残留或攻击者切换向量。
3. 暂停新增 FlowSpec/RTBH 动作。
4. 逐条撤销 FlowSpec 规则，观察设备 RIB/FIB 和合法流量。
5. 停止 Provider 清洗/重定向，确认正常路径可达。
6. 撤销临时黑洞路由，确认其不再出现在本地和上游传播视图。
7. 逐步恢复 GSLB/PoP 的正常权重和 Anycast 宣告。
8. 观察 DNS 缓存、连接重建和流量恢复峰值。
9. 关闭 Incident，保存动作、误伤、路由证据与业务恢复时间。
10. 对超时未知或遗留规则执行周期性对账，直到全部清除。

**不能只看攻击 BPS 降低就自动撤销。** 攻击可能已被当前规则压制，撤销太早会导致反弹；也不能因为规则计数为零就永久保留规则。

## 15. 测试与演练：验证规则、设备和供应商的实际行为

### 15.1 测试层次

| 层级 | 测试内容 | 能证明什么 |
|---|---|---|
| Intent Unit | 前缀授权、Lease、动作 allowlist、单位转换 | 控制面校验逻辑 |
| FlowSpec Compiler Unit | NLRI 组件、匹配顺序、Community、冲突检测 | 编码与编译器语义 |
| RTBH Policy Unit | BLACKHOLE、NO_EXPORT、Prefix Filter、Provider Scope | 本地路由策略行为 |
| Simulator / Replay | 流量样本、Flow Match、动作组合 | 模型中的匹配效果 |
| Router Lab | 指定厂商/版本 FlowSpec 与 RTBH 配置 | 实际控制面和转发硬件表现 |
| Provider Integration | 真实服务商社区/API/清洗流程 | 指定 Provider 的受理与执行行为 |
| Traffic Test | 攻击/正常流量混合与清洗回注 | 过滤质量、误伤与链路容量 |
| Production Observation | 真实互联网路由、清洗和业务 SLI | 生产范围的实际效果 |

### 15.2 必须覆盖的负向场景

1. BLACKHOLE Community 来自无授权邻居。
2. 黑洞路由前缀不属于该邻居可宣告范围。
3. Provider 未约定 BLACKHOLE，却收到该社区。
4. /32 或 /128 超出该 Provider 接受的前缀长度。
5. 黑洞路由缺少本地传播限制，意外向其他 Peer 泄漏。
6. RPKI Max Length 与临时黑洞更具体路由不匹配。
7. Source RTBH 对非本地源前缀开放。
8. FlowSpec 不包含 Destination Prefix。
9. FlowSpec Originator 不匹配目标单播路由。
10. 目标前缀的单播路由发生变化，但 FlowSpec 未重新验证。
11. FlowSpec 组件超出设备支持能力。
12. Rate 为 0 被误认为“取消限速”而不是 Drop。
13. 多条重叠 FlowSpec 具有冲突动作。
14. Redirect Target 未授权或清洗 VRF 发生回注环路。
15. FlowSpec 规则超过 TCAM/ACL 预算。
16. 某个 PoP 的 FlowSpec 已安装，其他 PoP 未安装。
17. 清洗服务商 API 超时，但服务商已实际开始清洗。
18. Incident 到期后撤销失败，临时黑洞仍然存在。
19. GSLB 切换后备用 PoP 超过 N-1 容量。
20. L7 HTTP 攻击被误判为 FlowSpec 可以按 URL 精准过滤。

### 15.3 事件演练

以一个多 PoP CDN 的攻击事件进行桌面演练和实验网络演练：
- 先识别目标前缀、攻击向量、上游链路和业务影响。
- 用 FlowSpec 在实验路由器过滤一个已知 UDP/TCP 流向。
- 对照设备 RIB 与 FIB，确认规则实际安装。
- 引入规则重叠和非法 FlowSpec，验证拒绝门禁。
- 模拟 Provider 接受 BLACKHOLE Community，验证 /32 授权、NO_EXPORT 和撤销。
- 模拟 Provider 清洗切换，验证 Tunnel、VRF、回注与容量。
- 模拟控制器超时和部分成功，检查 Unknown/Partial 状态。
- 模拟攻击解除，验证规则撤销和业务回切。

没有指定厂商设备、真实 Provider 约定、清洗能力与生产流量数据时，只能报告到文档设计或实验验证层级，不能声称完成真实上游互操作。

## 16. 典型设计追问

### Q1：RTBH 和 FlowSpec 最大的区别是什么？

RTBH 通常对目标前缀进行整体丢弃，动作简单、部署面广，但会让目标前缀的合法流量一起中断。FlowSpec 可以对 L3/L4 匹配字段定义更细粒度的过滤、限速或重定向，保留其他业务流量的机会更大，但依赖更复杂的策略验证和设备硬件支持。

### Q2：RFC 7999 的 BLACKHOLE Community 是不是收到就必须丢弃？

不是。RFC 7999 定义的是 well-known advisory transitive community。是否 honor 由接收运营商决定；双方需要事先约定。接收方还应验证前缀授权并限制传播范围。它不是强制全球网络执行的黑洞命令。

### Q3：为什么黑洞路由通常尽可能使用 /32 或 /128？

越具体越能缩小被丢弃的地址范围，降低邻近合法业务被误伤的风险。但公共互联网运营商通常过滤比 IPv4 /24、IPv6 /48 更具体的普通宣告。实际能否接受 host route 要由 Provider 合同、特殊黑洞政策和会话配置决定。

### Q4：能否通过扩大 ROA Max Length 解决黑洞路由的 ROV Invalid？

不应为了一个紧急黑洞动作自动扩大 Max Length。Max Length 扩大影响所有符合该授权范围的更具体宣告，可能降低劫持检测能力。应优先与上游确认其黑洞社区与 ROV 处理政策，任何 ROA 变更都应作为独立高风险操作审批。

### Q5：FlowSpec 为什么需要和单播路由做验证？

FlowSpec 可以携带丢弃、限速和重定向动作。如果任意邻居能对任意目标 Prefix 下发规则，就可能造成大范围拒绝服务。RFC 8955 的默认验证将 FlowSpec 目标前缀与对应单播路由的 Originator 和更具体路由关系绑定，并要求在单播路由变化时重新验证。

### Q6：FlowSpec 能否按 HTTP URL 或 TLS SNI 精准过滤？

标准 FlowSpec 的匹配对象是 IP 包字段，主要是 L3/L4 维度。它不能直接解析 HTTP URL、Header、Cookie，也不能读取加密 TLS 内容。此类攻击应结合 WAF、应用层防护和清洗服务。

### Q7：FlowSpec traffic-rate=0 是什么意思？

对 RFC 8955 的 traffic-rate-bytes 和 traffic-rate-packets，值为 0 表示丢弃该 Flow 的所有流量，不是不限速或关闭规则。

### Q8：FlowSpec redirect 是否等于重定向到清洗服务器 IP？

不等于。RFC 8955 的 rt-redirect 是将流量导向导入指定 Route Target 的 VRF。实际清洗服务可能用私有社区、专有 API、GRE/IPsec 或其他机制，必须在 Provider Capability Catalog 中单独建模。

### Q9：为什么不能在攻击期间直接撤告整个 Anycast 前缀？

撤告前缀会影响所有使用该前缀的 PoP，并将流量推向其他路由可达点；如果剩余 PoP 容量不足，可能造成全局故障。若仅某个 PoP 或某个流向受攻击，应先评估局部过滤、清洗和站点级切流。

### Q10：攻击流量被过滤后，是否就可以撤销 FlowSpec？

不能只看过滤流量计数。应结合攻击是否持续、合法业务恢复情况、规则是否仍有必要、其他攻击向量是否已切换，以及设备和上游是否准备好撤销。撤销后仍要观察实际流量和业务 SLI。

## 17. 设计自测

为一个拥有多个 Anycast PoP、两个 Transit Provider、若干 IX Peer 和自建 BGP 控制器的 CDN 设计 DDoS 缓解体系，至少回答：

1. 如何区分目标前缀攻击、可识别 L3/L4 Flow、源地址伪造、上游链路拥塞和 L7 攻击？
2. 如何选择 Destination RTBH、Source RTBH、FlowSpec 或清洗引流？
3. 如何管理 BLACKHOLE 65535:666、NO_EXPORT、Provider 前缀长度和授权邻居？
4. 如何防止 RPKI Max Length 配置与主机黑洞宣告相互冲突？
5. 如何按 RFC 8955/8956 验证 IPv4/IPv6 FlowSpec NLRI，并在单播路由变化时重新验证？
6. 如何限制 FlowSpec 组件、动作、Rate、Redirect Route Target 和传播范围？
7. 如何处理多条重叠规则、动作冲突、设备硬件不支持和 TCAM 预算？
8. 如何将攻击流量导入清洗 VRF，并验证回注路由、MTU、容量和防环？
9. 如何协调 GSLB 新连接迁移、Anycast PoP、DNS 缓存和剩余容量？
10. 如何实现具有审批、Lease、幂等执行、Partial/Unknown 状态和自动撤销的 Go 工作流？
11. 如何通过 BGP RIB、FIB、Provider 回执、接口计数和业务指标证明缓解有效？
12. 如何保证攻击结束后清洗、FlowSpec、黑洞路由和临时策略全部安全撤销？

## 18. 本课结论

BGP DDoS 缓解的核心链路是：

**Attack Evidence → Target/Scope Authorization → Mitigation Intent → RTBH / FlowSpec / Scrubbing → BGP/FIB Verification → Clean Traffic & Service Validation → Withdraw & Recovery。**

工程上最重要的七点：

1. Destination RTBH 是目标前缀整体丢弃，必须显式评估业务损失；Source RTBH 是源地址过滤，与 uRPF 和本地传播边界强相关。
2. RFC 7999 的 BLACKHOLE 是 advisory transitive community，不代表所有 Provider 都会执行；使用前必须协商、授权和限制传播。
3. FlowSpec 的匹配能力更细，但必须遵循 RFC 8955/8956 的 NLRI 验证、路由变化后的重新验证和严格的动作白名单。
4. FlowSpec 的 Rate=0 表示丢弃；动作组合、规则顺序和设备硬件能力必须进入编译期分析。
5. 清洗引流依赖 Provider 具体产品和回注设计；RFC 8955 的 RT Redirect 是 Route Target/VRF 语义，不是通用清洗 IP 重定向。
6. GSLB/Anycast 只能协助迁移入口和新连接，不能替代网络层过滤，也不能凭空创造剩余容量。
7. 所有临时缓解动作必须有 Lease、撤销流程、状态对账和业务恢复证据。

## 19. 参考标准与工程资料

- [RFC 5635 — Remote Triggered Black Hole Filtering with uRPF](https://www.rfc-editor.org/rfc/rfc5635.html)：Destination RTBH 与结合 uRPF 的 Source RTBH 运营模型。
- [RFC 7999 — BLACKHOLE Community](https://www.rfc-editor.org/rfc/rfc7999.html)：BLACKHOLE well-known transitive community 65535:666 及接受、授权和传播限制；Informational。
- [RFC 8955 — Dissemination of Flow Specification Rules](https://www.rfc-editor.org/rfc/rfc8955.html)：IPv4 FlowSpec NLRI、验证程序、流量过滤动作与安全考虑；Standards Track。
- [RFC 8956 — Dissemination of Flow Specification Rules for IPv6](https://www.rfc-editor.org/rfc/rfc8956.html)：IPv6 FlowSpec 组件、分片与硬件支持边界；Standards Track。
- [RFC 7454 — BGP Operations and Security](https://www.rfc-editor.org/rfc/rfc7454.html)：BGP 过滤、邻居保护和安全运维建议。
- [RFC 4271 — A Border Gateway Protocol 4 (BGP-4)](https://www.rfc-editor.org/rfc/rfc4271.html)：BGP-4 基础路由传播与路径选择。
- [RFC 7606 — Revised Error Handling for BGP UPDATE Messages](https://www.rfc-editor.org/rfc/rfc7606.html)：BGP UPDATE 错误处理背景。
- [RFC 8212 — Default External BGP Route Propagation Behavior without Policies](https://www.rfc-editor.org/rfc/rfc8212.html)：eBGP 显式 Import/Export Policy 默认行为。
- [RFC 9234 — Route Leak Prevention and Detection Using Roles in UPDATE and OPEN Messages](https://www.rfc-editor.org/rfc/rfc9234.html)：邻居角色和 OTC 的路由泄漏防护机制。
