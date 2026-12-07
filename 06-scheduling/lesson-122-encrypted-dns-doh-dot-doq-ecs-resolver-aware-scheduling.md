# 第一百二十二课：加密 DNS 与智能调度：DoH、DoT、DoQ、ECS 和 Resolver 感知

> **课程定位：**面向 CDN/GSLB、DNS 平台、网络测量与资深 Go 后端研发。讨论加密 DNS 改变传统 DNS 流量可见性后，如何正确识别递归解析器、理解 ECS 的位置提示与隐私代价、发现加密 DNS Resolver、评估缓存和传输差异，并构建可解释、具备置信度和隐私护栏的 Resolver-aware 调度模型。
>
> **与已有课程的边界：**
> - 第 98 课负责权威 DNS 协议和服务端数据面；本课从客户端、递归解析器与权威服务之间的传输和身份关系出发。
> - 第 99 课负责 DNS 缓存层级、ECS 缓存隔离和 TTL；本课重点解释 DoH 的 HTTP 缓存如何与 DNS TTL 协同，以及加密 DNS 下 ECS 的隐私和归因边界。
> - 第 100 课负责多运营商、多地域 DNS 实测和递归解析器识别；本课不重复测量框架，而是补充 DoH/DoT/DoQ、DDR/DNR 和加密链路下的识别限制。
> - 第 101 课负责 RUM 与真实体验反馈；本课只定义 Resolver 感知调度所需的客户端证据，不重复体验反馈控制系统。
> - 第 119 课的 DNSSEC 是 DNS 数据的来源认证与完整性保护；本课的 TLS/QUIC 加密是传输机密性和端点认证，两者不能互相替代。
> - 第 120 课讨论权威 DNS 抗 DDoS；本课只分析加密传输和 Resolver 迁移对可观测性、缓存与调度的影响，不重复 DDoS 防护。
>
> **核心原则：**DoH/DoT/DoQ 隐藏的是传输链路中的 DNS 消息，不会自动让递归解析器不知道查询内容，也不会自动把终端用户地址传给权威服务器。GSLB 必须区分客户端、递归解析器、Resolver 出口、ECS 客户网段和真实 Edge 落点，不得将其中任何一个推断值伪装成确定的用户位置。

## 1. 为什么加密 DNS 会改变 CDN 调度的观测模型

传统 DNS 场景中，操作系统或网络配置的递归解析器通常是可预期的；权威 DNS 看到递归解析器的源地址，并可能收到 ECS，从而估算查询所代表的客户端网络。

加密 DNS 普及后，客户端可以绕过网络默认 Resolver，直接使用应用或系统配置的 DoH、DoT、DoQ 服务。一次访问可能变成：

~~~text
Application / Browser / OS
          |
          | DoH / DoT / DoQ
          v
Encrypted Recursive Resolver
          |
          | Classic DNS or encrypted upstream transport
          | Optional ECS
          v
Authoritative DNS / GSLB
          |
          v
Edge Candidate Answer
          |
          v
Client connects to selected Edge
~~~

变化不只是 DNS 报文被加密：
- 客户端实际使用的 Resolver 可能不再是 DHCP/RA 下发的网络默认 Resolver。
- DoH 可以通过 HTTPS 端点提供服务，应用可自行选择服务商和 Endpoint。
- DoT/DoQ 可能通过独立端口和不同的连接管理方式工作。
- 不同 Resolver 的缓存、ECS、DNSSEC、Serve-Stale 和答案策略不同。
- 权威侧通常仍然看到递归查询的网络源地址；若 Resolver 发送 ECS，权威侧还可能看到客户端子网前缀。
- Anycast Resolver 的出口地址可能映射到多个实际服务 PoP，不能简单按出口地址的 GeoIP 推断用户位置。
- 多个终端用户可能共享一个递归缓存和答案，权威侧查询日志不能代表每个用户的一次 DNS 查询。

因此，调度系统应从单一的“DNS Query Source IP → GeoIP → Edge”模型，升级为多证据、多身份层级和置信度模型。

## 2. DoH、DoT、DoQ：传输层语义不能混为一谈

### 2.1 三种协议对照

| 维度 | DoH | DoT | DoQ |
|---|---|---|---|
| 规范 | RFC 8484 | RFC 7858 / RFC 8310 | RFC 9250 |
| 基础承载 | HTTPS | TLS over TCP | QUIC over UDP |
| 默认端口 | HTTPS 通常为 443；由 URI/服务配置决定 | TCP 853 | UDP 853 |
| DNS 消息映射 | HTTP 请求/响应，一次 DNS 交换对应一个 HTTP Exchange | TLS 连接中的 DNS 消息，带 2-octet 长度前缀 | 每次 DNS 查询/响应映射到独立 QUIC Stream |
| 多路复用 | 使用 HTTP/2 或支持的 HTTP 版本能力 | TLS/TCP 连接可复用，但 TCP 存在字节流队头阻塞 | QUIC 多 Stream，避免单个 Stream 丢包阻塞其他 DNS 事务 |
| 常见部署优势 | 可与 HTTPS 基础设施、HTTP/2/HTTP/3 复用 | 语义简单，默认 853 端口 | QUIC 连接迁移、并发 Stream 与丢包恢复 |
| 识别边界 | 网络侧较难仅凭 443 区分 DoH 与普通 HTTPS | TCP/853 通常较易识别 | UDP/853 和 ALPN doq 可作为识别线索 |
| 主要风险 | HTTP 代理/缓存/日志/头字段带来额外隐私与缓存语义 | TCP 与 TLS 建连和连接复用成本 | QUIC/UDP 穿越中间设备、连接迁移和实现兼容性 |

默认端口不是协议的全部定义。RFC 9461 允许 DNS SVCB 为 Resolver 提供 ALPN、Port 和 DoH Path 等服务参数；双方协商并正确配置后，实际端点可以使用非默认端口。

### 2.2 DoH：DNS 消息被映射为 HTTPS Exchange

RFC 8484 定义 DNS Queries over HTTPS：
- DoH Server 必须支持 POST 和 GET 两种请求方法。
- DNS Message 使用 application/dns-message Media Type。
- DoH Client 使用已配置的 URI Template 构造请求；DoH Server 的身份通过 HTTPS 证书校验。
- HTTP/2 是 RFC 8484 推荐的最低 HTTP 版本，以支持并行请求和更适合 DNS 的传输特性；实际服务可根据端点能力支持后续 HTTP 版本。
- HTTP 连接复用、HTTP Header、代理和缓存行为都会进入 DNS 服务的运行边界。

不要把 DoH 简化成“DNS over 443”：
- 一个 HTTPS Endpoint 可以承载 DoH，也可以承载普通 Web/API。
- DoH 有明确的 URI、HTTP 方法、Content-Type 和 DNS Message 编码。
- 端口 443 不足以证明某条连接就是 DoH。
- DoH Server 的 URI Path 也是服务配置的一部分，不能任意替换。
- DoH over HTTP/3 仍然是基于 HTTP 语义的 DoH，不是 DNS over QUIC（DoQ）。

### 2.3 DoH GET / POST 与缓存

GET 请求通常把 DNS Message 编码进 URI 参数，POST 把 DNS Message 放入请求体。两者都会在 TLS 终止后的 DoH Server 处理路径中恢复 DNS Query；HTTPS 并不意味着 Resolver 运营者看不到查询。

HTTP Cache 和 DNS Cache 是两套缓存：
- HTTP Cache 不理解 DNS RRset、DNSSEC 和 ECS 的完整语义。
- DoH Server 应设置显式 HTTP Freshness Lifetime。
- DoH HTTP Response 的 Freshness Lifetime 不得超过 Answer Section 中最小 TTL；推荐与最小 TTL 一致。
- 若没有 Answer、Authority 中有 SOA，则 HTTP Freshness Lifetime 不得超过 SOA MINIMUM。
- DoH Client 计算剩余 DNS TTL 时必须考虑 Age Header。
- 若回答基于客户端身份、租户或其他非全局上下文变化，需要限制共享 HTTP 缓存，或正确使用 Vary 等机制。

例如，一个 DoH Response 含有三个 RRset，TTL 分别为 30、600 和 300 秒，HTTP Cache Freshness 不应超过 30 秒。若该答案根据 Resolver/用户视图变化，还必须额外检查 HTTP Cache Key 是否包含足够的作用域。

工程建议：
- 对按客户端身份定制的答案，默认不要让公共中间缓存跨身份共享。
- 避免把完整 DNS Query、用户标识或敏感域名无意写进 HTTP Access Log。
- 共享缓存必须同时遵守 DNS TTL、HTTP Freshness、ECS Scope 和 View/Tenant 隔离。
- 不应将 DoH GET URI 中经过编码的查询参数视为不敏感日志字段。
- POST 不能自动消除服务端日志泄露，只是避免把 DNS Message 直接放入 URL。

### 2.4 DoT：DNS over TLS

RFC 7858 默认使用 TCP/853：
- 客户端首先建立 TCP 连接，再进行 TLS Handshake。
- DNS Message 使用 TCP DNS Framing，即 2-octet 消息长度前缀后跟 DNS Message。
- 一条 TLS/TCP 连接上可以承载多个查询。
- 不能在 TLS 握手失败后，把明文 DNS 消息继续发送到 TCP/853；协议要求不能在 DoT 端口混用明文 DNS。
- RFC 8310 更新 RFC 7858，定义 Strict Privacy 与 Opportunistic Privacy 等使用 Profile。

Strict Privacy：
- 要求对 Resolver 进行认证，并维持加密传输。
- 无法完成认证或安全连接时，应按严格策略失败，而不是悄悄降级到明文 DNS。
- 适合将隐私/抗篡改要求置于可用性优先级之上的客户端策略。

Opportunistic Privacy：
- 尽可能使用加密，但在某些失败场景下允许回退。
- 最坏情况下可能退化为明文 DNS，保护水平不稳定。
- 不能将“配置启用了 DoT”直接等同于“所有查询都经过认证加密”。

### 2.5 DoQ：DNS over Dedicated QUIC Connections

RFC 9250 定义 DoQ：
- 使用 QUIC 承载 DNS，默认 UDP/853。
- TLS 1.3 的安全能力由 QUIC 集成使用。
- 使用 ALPN Token doq 标识 DoQ。
- 每个 DNS Query/Response 使用独立 QUIC Stream，允许多个查询并发处理。
- 相较 TCP，单个 Stream 的丢包不会造成其他 Stream 的字节流队头阻塞。
- QUIC 连接迁移和路径变化行为可影响移动网络下的连接持续性。
- 0-RTT 可选支持，但需要评估重放风险与 DNS 查询语义。

不要混淆：
- DoQ：DNS Message 原生映射到 QUIC Stream，ALPN 为 doq。
- DoH over HTTP/3：DNS Message 是 HTTPS/HTTP 请求的内容，使用 HTTP/3 语义，ALPN 为 h3。
- 二者都可能运行在 UDP/443 或 UDP/853 等部署环境，但协议识别和服务端处理路径不同。
- DoQ 默认 UDP/853，不是“把 DoH 的 HTTP 请求放到 QUIC”。

### 2.6 加密 DNS 的保护范围

DoH/DoT/DoQ 只保护连接两端之间的传输：
- Stub → Recursive：是最常见的加密 DNS 客户端链路。
- Recursive → Authoritative：也可以采用加密传输，但不应假定每个 Resolver 都如此。
- 一个查询在 Stub → Recursive 经过 DoH 加密后，Resolver 仍能读取完整 QNAME、QTYPE 和 DNS 内容。
- 权威 DNS 通常仍会看到递归查询的源地址；如有 ECS，还会看到 ECS 所携带的客户端子网。
- TLS/QUIC 不会自动为 DNS RRset 提供 DNSSEC 数据签名；DNSSEC 仍是独立的数据认证机制。

## 3. DNSSEC、传输加密和端点认证的边界

| 能力 | 主要保护对象 | 不解决的问题 |
|---|---|---|
| TLS / DoH / DoT | 两端之间 DNS Message 的传输机密性与完整性；可认证服务端 | Resolver 本身是否可信、权威数据是否有签名、用户位置是否准确 |
| QUIC / DoQ | 加密 DNS 传输、并发 Stream 与传输层连接能力 | Resolver 是否遵守隐私政策、ECS 是否泄露、权威数据是否经过 DNSSEC |
| DNSSEC | DNS 数据来源认证、完整性与否定证明 | 不加密 QNAME，不隐藏客户端 IP，也不保护被攻陷的递归 Resolver |
| Resolver Authentication | 客户端确认连接到预期的 Resolver 服务 | 不证明该 Resolver 的运营策略、日志保留和答案选择符合用户期望 |
| ECS | 向权威侧提供较粗粒度的客户端网络提示 | 不是身份认证，也不是可信的精确用户 GPS/地理位置 |

运营上必须分别评估：
1. 传输是否加密；
2. Resolver 端点是否经认证；
3. DNS 数据是否经过 DNSSEC 验证；
4. ECS 是否启用、裁剪到什么精度；
5. Resolver 是否保留完整查询日志；
6. GSLB 是否把 Resolver 出口误当成用户位置。

加密 DNS 可以减少网络路径上的被动窃听和篡改，但查询仍对所选 Resolver 可见。Resolver Operator 的隐私政策、日志最小化、数据保留和内部访问控制依然重要。

## 4. ECS：Client Subnet 与 Resolver Egress 不是同一信息

### 4.1 ECS 的作用

RFC 7871 定义 EDNS Client Subnet（ECS），它允许递归解析器在 DNS Query 中附加客户端网络前缀，使权威 DNS 可以根据更接近客户端的网络位置生成答案。

ECS 的核心字段：
- ADDRESS FAMILY：IPv4 或 IPv6。
- SOURCE PREFIX-LENGTH：查询携带的客户端前缀长度。
- ADDRESS：客户端网络地址前缀。
- SCOPE PREFIX-LENGTH：响应所表示答案适用的地址范围，用于缓存复用判断。

**ECS 表达的是网络前缀提示，不是完整终端 IP，也不是 GPS 位置。**

ECS 的典型流向：

~~~text
Client
  |
  | Encrypted DoH / DoT / DoQ
  v
Recursive Resolver
  |
  | DNS Query + optional ECS
  v
Authoritative DNS / GSLB
  |
  | Answer + ECS Scope
  v
Recursive Cache
  |
  v
Clients covered by the cached scope
~~~

### 4.2 ECS 与加密 DNS 的关系

加密 Stub-to-Resolver 不会自动禁止 ECS：
- 客户端到 Resolver 的 DoH/DoT/DoQ 可以加密。
- Resolver 解密 Query 后，可以依据自己的策略决定是否附加 ECS。
- Resolver 到权威 DNS 的查询若带 ECS，权威侧仍可看到客户端网络前缀。
- 如果 Resolver 不发送 ECS，权威侧通常只能依据递归出口地址等信号判断网络上下文。
- 如果使用 Oblivious DoH，Proxy 与 Target 的职责分离，但 ECS 作为 DNS Message 内容可以被 Target 解密并读取。

所以，“用户启用了加密 DNS”不等于“权威 DNS 无法获知任何用户网络位置”。

### 4.3 ECS 隐私边界

RFC 7871 明确指出 ECS 会让客户端网络地址信息对参与解析的服务器可见，也可能被沿途网络观察。其隐私建议包括：
- Resolver 通常应裁剪 IPv4 客户端地址到不超过 /24 的粒度。
- IPv6 通常建议裁剪到 /56。
- 若运营商能够以更粗粒度网络前缀准确完成区域划分，可以进一步裁剪，以提升缓存复用率和隐私。
- 希望尽可能隐藏完整客户端地址的使用者，可以让客户端使用 Source Prefix Length 为 0 的 ECS 提示（若客户端支持且 Resolver 采用）。

这些值是 RFC 的隐私建议，不是所有 Resolver 必须遵循的强制配置，也不是全球统一的地理定位精度。

ECS 不应被用作：
- 用户精确位置或家庭地址；
- 用户身份认证；
- 运营商网络的绝对真实性证明；
- 可以无限期存储的用户画像字段；
- 对所有用户都始终存在的客户端上下文。

### 4.4 ECS 缓存语义

递归解析器必须正确使用 ECS Response 中的 Scope Prefix Length：
- 如果答案只适用于一个细粒度客户端网段，不能将它跨网段无条件共享。
- 若 Scope 覆盖更大的网络区域，缓存可以在该范围内共享答案。
- ECS Source Prefix 和 Scope Prefix 是不同字段，不能把 Query 的源前缀长度直接当作 Response 缓存作用域。
- ECS 可能提高调度位置精度，但也会增加缓存分片数量和 Miss QPS。
- 只有在确认递归 Resolver 的 ECS 行为和缓存语义后，才能判断回答会影响哪些客户端。

缓存隔离与第 99 课的 ECS 缓存 Key 设计衔接；本课重点在于调度侧如何理解 ECS Scope，而不是重新设计 Resolver 缓存引擎。

## 5. Resolver 感知：从单一源 IP 变成多维身份模型

### 5.1 至少区分五种地址/身份

| 身份/地址 | 含义 | 可信度边界 |
|---|---|---|
| Client Access IP | 终端对当前 Resolver 发起连接时的源地址 | Resolver 侧可见，但权威 DNS 通常不可见 |
| ECS Client Prefix | Resolver 代客户端提供的网络前缀 | 可能被裁剪、缺失或由 Resolver 策略决定 |
| Resolver Endpoint | 客户端配置的 DoH/DoT/DoQ 服务端名称、IP、URI/端口 | 最接近客户端选择的 Resolver 配置，但可能是 Anycast |
| Resolver Egress IP | Resolver 向权威 DNS 发起查询时的源地址 | 权威端可见，可能经过 NAT、Anycast 或多级 Forwarder |
| Resolver Operator / ASN | Resolver 运营者与网络归属 | 可辅助判断服务商，不代表具体用户所在网络 |

任何一个都不能单独替代其他字段。

### 5.2 Resolver Egress IP 的局限

权威 DNS 看到的 Query Source IP 通常是：
- 公共 Resolver 的递归出口。
- 运营商 Resolver 的出口地址。
- 企业 DNS 转发器或 Forwarder 的地址。
- 某个 Anycast Resolver 在当前路由下使用的出口地址。
- 经 NAT、代理或中间递归层转发后的地址。

因此：
- GeoIP 查询 Resolver Egress IP 得到的是出口地址的地理归属，不一定是终端用户所在地。
- 一个 Resolver Anycast 地址可能在多个 PoP 提供服务，出口地址不能唯一映射 PoP。
- 多个运营商、企业和家庭用户可以共享同一个 Resolver 出口。
- 一个终端也可能切换到不同 Resolver Endpoint，或在不同网络使用不同 Resolver。
- 同一递归系统的不同 PoP 可能访问权威 DNS 时使用不同出口网段。

### 5.3 Resolver Identity Registry

建议建立版本化 Resolver Registry，而不是散落在代码中的 IP 段判断：

~~~yaml
resolver_service:
  service_id: resolver-example
  operator: example-operator
  asns: [64510]
  endpoint_names:
    - dns.example.net
    - doh.example.net
  transport_profiles:
    - doh-h2
    - dot
    - doq
  egress_prefixes:
    ipv4:
      - 192.0.2.0/24
    ipv6:
      - 2001:db8:100::/48
  anycast: true
  known_egress_regions:
    - region: east-asia
      evidence: probe-and-operator-data
  ecs_policy:
    supported: true
    source_prefix_policy: operator-defined
  registry_version: resolver-registry-v12
~~~

示例中的 ASN、地址段和域名均为文档示例，不是现实 Resolver 服务信息。

Registry 每条信息必须记录：
- 数据来源：客户端配置、运营商发布、公开资料、主动探测或权威日志推断。
- 更新时间和过期时间。
- 地址前缀是否为 Anycast。
- 是否为实际 Resolver Endpoint 还是递归出口。
- 是否为多级 Forwarder。
- DoH URI/DoT/DoQ 协议能力与认证名称。
- ECS 支持、裁剪和 Scope 行为（若能观测）。
- 归属置信度。
- 是否允许参与自动化调度决策。

### 5.4 NSID 与 Resolver 诊断

EDNS NSID（RFC 5001）可以让 DNS Server 在响应中提供可选的服务器识别信息。它可以帮助运维诊断实际命中的 Resolver 实例或权威节点，但：
- NSID 不等于客户端网络身份。
- 不是所有 Resolver 或 Authoritative Server 都支持或启用。
- NSID 值可能揭示内部拓扑、机房或软件部署细节，发布前应评估信息泄露。
- 权威侧不能要求所有外部 Resolver 返回 NSID。
- 观测到的 NSID 应标记为自声明的诊断信息，不作为唯一可信的地理位置证明。

## 6. DDR、DNR 和 SVCB：如何发现加密 Resolver

加密 DNS 客户端除了知道 Resolver IP，还可能需要 Resolver Authentication Domain Name（ADN）、协议、端口、DoH Path 和备用 IP 地址。IETF 定义了几种发现途径。

### 6.1 DDR：Discovery of Designated Resolvers

RFC 9462 定义 Discovery of Designated Resolvers（DDR）：
- 当客户端只配置了明文 Resolver IP 时，可以向该 Resolver 查询 _dns.resolver.arpa. 的 SVCB 记录。
- Resolver 通过 SVCB 记录告诉客户端它指定的加密 Resolver Endpoint。
- 客户端必须验证该指定关系，通常通过 TLS 证书和 Resolver Identity 验证。
- 该机制面向同一实体运营或相互协作的明文 Resolver 与 Designated Resolver。
- 若验证不通过，不应自动切换到未认证的 Resolver。
- 客户端还要避免 Resolver 名称解析或证书撤销检查依赖于正在发现的同一个 Resolver 而产生启动循环。

DDR 不是“任何明文 DNS 返回一个 DoH 地址，客户端就信任它”。必须先验证 Designation 与服务端身份。

### 6.2 DNR：Network-designated Resolvers

RFC 9463 定义 DHCP 与 IPv6 Router Advertisement（RA）选项，用于网络直接向客户端提供加密 Resolver 信息，包括：
- Authentication Domain Name。
- IPv4/IPv6 Resolver 地址。
- 服务参数和优先级。
- DoH、DoT、DoQ 等加密传输能力。

DNR 的信息来自网络配置渠道，与 DDR 通过 DNS SVCB 查询发现指定 Resolver 的路径不同。客户端处理多个来源的配置冲突时，需要遵循配置来源优先级和对应的标准规则。

### 6.3 DNS SVCB 与 DNS Server Service Binding

RFC 9460 定义 SVCB/HTTPS Resource Record；RFC 9461 定义 DNS Server 的 SVCB Mapping。
- Service Name 与 Authentication Name 可能不同。
- ALPN 用于说明支持的应用协议，例如 dot、doq、h2 或 h3。
- port 可以声明非默认端口。
- dohpath 为 DoH 提供 URI Template Path。
- 若 ALPN 声明 HTTP 协议，RFC 9461 要求提供 dohpath。
- SVCB 中不能理解的 Mandatory 参数会影响客户端是否能安全使用该记录。

要注意：
- DNS Server SVCB 用于 Resolver 服务发现，不应和网站 HTTPS RR 的业务 Endpoint 调度混为一谈。
- DNS SVCB 的 Service Binding 是服务端点发现与参数表达，不是用户到 CDN Edge 的 GSLB 答案。
- 客户端必须对服务端身份进行适当认证，不能因 SVCB 记录指向另一个 TargetName 就忽略证书验证。
- 不可信明文 DNS 查询路径上的 SVCB 可能面临篡改、降级和重定向攻击。

### 6.4 启动和回退流程

建议将客户端 Resolver 选择拆分成：
1. 获取网络或用户配置的 Resolver。
2. 按配置选择是否进行 DDR 或使用 DNR。
3. 发现 SVCB 服务能力和端点参数。
4. 校验 Authentication Name 与 TLS Certificate。
5. 建立 DoH/DoT/DoQ 连接并确认实际 ALPN。
6. 按 Strict 或 Opportunistic Profile 决定失败后的行为。
7. 对协议失败、网络切换、证书异常和 Resolver 不可达设置受控状态。
8. 记录当前 Resolver 配置与选择原因，避免把应用层配置误认为系统默认 DNS。

严格隐私 Profile 不应在认证失败后自动降级到明文。Opportunistic Profile 可以按策略回退，但其隐私保证会下降。

## 7. 隐私、可见性和 ODoH

### 7.1 每一跳能看到什么

| 参与方 | 通常可见的信息 | 通常不可见的信息 |
|---|---|---|
| Stub 到 Resolver 的网络路径观察者 | Resolver Endpoint IP、传输元数据、流量时间和大小；部分部署还能识别协议 | TLS/QUIC 内部 DNS Message |
| Recursive Resolver | 完整 Query、客户端连接源地址、Resolver 内部缓存和解析上下文 | 客户端之后访问的完整 HTTP 内容（DNS 本身不包含） |
| Authoritative DNS | Resolver Egress IP、Query 内容、可选 ECS、到达时间 | Stub 原始 Socket IP（除非用户直接查询权威或有其他传递信息） |
| DoH/DoT/DoQ Endpoint 运营者 | DNS Query、连接来源、Endpoint 认证上下文和可能的客户端元数据 | 终端设备内部其他未发送的信息 |
| CDN Edge | 实际连接源地址、目标 PoP、协议与业务请求上下文 | 未经客户端/递归日志关联时，不一定知道此前使用的 DNS Resolver |

加密 DNS 并不会隐藏 Resolver Endpoint IP、通信时间和流量量级。DoH 可能与常规 HTTPS 共用 443，但这不意味着链路侧必然无法识别其 Endpoint 或流量特征。

### 7.2 DoH 的 HTTP 元数据隐私

DoH 在 HTTP 层带来传统 DNS UDP/TCP 中不存在的元数据：
- User-Agent、Accept-Language 等 Header 可能描述客户端版本和语言。
- HTTP Cookie、连接标识和 Header 顺序可能增加跟踪与指纹识别能力。
- HTTP Server/Proxy 日志可能记录 URI、访问时间、响应状态和来源地址。
- GET Query 的 DNS Message 编码位于 URI 参数中。
- 使用共享 HTTP Cache 时，若缓存未正确区分视图/客户端上下文，可能导致答案跨用户复用。

RFC 9076 和 RFC 8932 建议 DNS Privacy Service Operator 尽量减少收集与留存的数据，日志应有明确保留期、访问控制和用途限制。GSLB 的 Resolver 识别与调度观测也应采用最小化原则。

### 7.3 ODoH：Oblivious DNS over HTTPS

RFC 9230 描述 Oblivious DoH（ODoH），属于 Experimental RFC，不是 Internet Standards Track 规范。

ODoH 通过 Proxy 和 Target 分离客户端 IP 与 DNS Query 内容：
- Client 将 DNS Query 加密给 Target。
- Proxy 知道客户端连接地址，但看不到加密的 DNS Query 内容。
- Target 解密并处理 Query，但不直接获得客户端网络连接地址。
- Proxy 和 Target 需要避免串通，否则隐私分离能力下降。
- ODoH Query 可携带 ECS 作为粗粒度位置提示，但该 ECS 会被 Target 解密读取。

对 Resolver-aware GSLB 的影响：
- Target 可能看不到 Client 原始 IP，只能看到 Proxy 作为传输来源。
- 若客户端或系统提供 ECS，Target 可以看到对应的客户端网络提示。
- 若没有 ECS，调度侧需要依靠客户端授权的粗粒度地域、RUM、合成探测或面向广泛覆盖的稳健答案。
- 不能因为 ODoH Target 看不到客户端 IP，就强行把 Proxy IP 当成用户位置。
- ODoH 对调度精度和隐私之间的权衡更严格，需要更保守的默认策略。

## 8. 加密 DNS 下的 Resolver-aware 调度模型

### 8.1 输入信号分层

建议把调度输入分为四组：

| 信号组 | 字段示例 | 证据属性 |
|---|---|---|
| Resolver Identity | Endpoint、认证名称、Operator、ASN、Transport | 说明查询由哪个 Resolver 服务处理 |
| Resolver Network | Egress IP、Anycast、出口地域、Peer/ASN | 说明权威侧看到的 Resolver 网络路径 |
| Client Network Hint | ECS Source Prefix、ECS Scope Prefix、客户端授权地域 | 提供粗粒度用户网络提示 |
| User/Service Evidence | RUM、连接实际 PoP、探测点网络、服务策略版本 | 描述真实用户或业务结果，需考虑采样和关联置信度 |

每个信号都需要携带：
- value。
- source。
- observed_at。
- expires_at。
- confidence。
- privacy_class。
- policy_version。
- whether it may participate in automated decisions。

### 8.2 Resolver Context

可以将一次权威查询的调度上下文定义为：

~~~yaml
resolver_context:
  resolver_service_id: public-resolver-a
  resolver_operator: resolver-operator
  resolver_asn: 64510
  resolver_egress:
    address: 192.0.2.8
    anycast: true
    region_hint: east-asia
    confidence: medium
  encrypted_transport:
    observed_by_client: doh
    authentication_name: doh.example.net
    alpn: h2
  ecs:
    present: true
    family: ipv4
    source_prefix: 198.51.100.0/24
    scope_prefix_length: 20
    confidence: high
  identity_confidence: high
  evidence_time: "2026-12-07T00:00:00Z"
~~~

示例数据仅描述结构，不代表真实 Resolver 或网络位置。

注意：
- Resolver Egress 的地理提示与 ECS 客户子网是两个字段。
- ECS Scope 比 Source Prefix 更宽时，不能将该答案视为对 Source Prefix 内每个精确用户地址的独占结果。
- Endpoint 的 Authentication Name 主要用于服务端身份校验，不等于客户端所在地区。
- resolver_identity_confidence=high 不意味着 client_location_confidence=high。

### 8.3 Resolver Identity 与 Client Location 的优先级

推荐采用分层推断，不做简单的“最后一个 IP 覆盖前一个 IP”：

1. **Explicit Client Context：**客户端授权上报的网络类型、粗粒度地域或当前接入信息，必须有隐私授权和采样质量标记。
2. **Trusted ECS：**仅在 Resolver 来源可信、ECS 策略已知、Scope 语义被正确处理时作为客户端网络提示。
3. **Observed Resolver Egress：**作为 Resolver 网络出口和查询路径的证据，不能直接等同于客户端位置。
4. **Resolver Operator / ASN：**可作为运营商和网络环境的分组维度，通常比精确地域可靠性更低或粒度更粗。
5. **Synthetic Probe / RUM：**用于补充不同网络、Resolver 和实际连接路径的经验分布，必须进行样本质量和关联置信度校验。
6. **Unknown：**缺少足够证据时保留 Unknown，不强行 GeoIP 推断为确定位置。

在 CDN 中，Resolver 位置可以影响“答案如何被缓存和共享”，但并不能代替客户端实际网络位置。最终决策还要考虑答案将在什么 ECS Scope 和 Resolver Cache 范围内复用。

### 8.4 Resolver-aware 的调度不是按 Resolver IP 静态映射 PoP

错误模型：

~~~text
Resolver Egress IP
      |
      v
GeoIP lookup
      |
      v
Pick nearest Edge
~~~

问题：
- Anycast Resolver 出口 IP 可能代表一个全球服务入口。
- Resolver 在一个地域收到查询，可能从另一个地域访问权威 DNS。
- Resolver 查询出口地址可能在不同时间动态变化。
- 一个 Resolver 可能代表多个运营商和跨区域用户。
- ECS 可能更接近客户端网络，但其 Source/Scope 粒度与可信度各不相同。
- DNS 答案可能在一个 Resolver Cache 内被许多客户端共享。

正确的概念模型是：

~~~text
Resolver Identity
       +
Resolver Egress / ASN
       +
Trusted ECS Source + Scope
       +
RUM / Probe / Network Quality
       +
Policy / Health / Capacity Snapshot
       |
       v
Evidence Normalization + Confidence
       |
       v
Resolver-aware Cohort / Answer Scope
       |
       v
Candidate Filtering + Scoring
       |
       v
Cache-safe DNS Answer
~~~

### 8.5 缺少 ECS 时的回退策略

当 ECS 不存在时：
- 不能把 Resolver Egress IP 当成客户端 IP。
- 可以使用 Resolver Operator、ASN、已观测出口和历史探测分布，推断其通常覆盖的网络群体，但需要低置信标记。
- 对 Anycast Resolver，优先使用多 PoP、多网络探测数据，而不是单一 GeoIP。
- 选择跨区域表现稳健、容量足够且故障域分散的候选集合。
- 避免根据单个 Resolver 出口做精细的运营商级答案差异。
- 对不确定结果采用更宽的答案适用范围，优先稳定性和缓存正确性。

### 8.6 ECS 存在但 Scope 比较宽时

例如 Query 携带 Source Prefix 为 /24，权威返回 Scope Prefix 为 /20：
- 该答案的缓存范围可能覆盖比请求 Source Prefix 更大的网络集合。
- 该答案不能被解释为“只为 Source Prefix 的这个 /24 用户群优化”。
- GSLB 需要确保 /20 Scope 内不同客户端子网都能接受该答案，或调整发布与 Scope 策略。
- 不应将某次 /24 探测的最佳 Edge 结果直接赋给整个 /20。
- 真实用户反馈可以检验该范围内的性能分布；若差异太大，应缩小共享范围或使用更稳健的候选集。

### 8.7 多 Resolver 共享缓存导致的调度约束

同一个 Resolver Cache 可能跨许多终端、运营商和用户重复使用 DNS 答案：
- 不同用户在缓存命中期间可能拿到同一个答案。
- ECS Scope 会影响哪些客户端能共享答案。
- DoH 客户端可以绕过网络默认 Resolver，使原有运营商调度流量发生迁移。
- 更短 TTL 可能增加权威查询量，但不保证所有用户立即获得新答案。
- 若不同 Resolver 使用不同缓存键和 ECS 策略，权威侧会看到不同的查询量和答案上下文。

因此答案选择必须是“对该 Resolver Cache 共享范围足够安全”的结果，而不是只对当前到达权威 DNS 的单个 Query 最优。

## 9. Resolver-aware GSLB 决策流程

建议把数据采集、上下文归一化、候选集过滤和答案发布分开：

1. **Resolve Resolver Identity：**根据已知 Egress Prefix、ASN、客户端配置/上报、服务 Registry 和可选诊断信息识别 Resolver。
2. **Determine Evidence Quality：**区分直接观测、可信 ECS、历史探测推断和 Unknown。
3. **Normalize Client Network Hint：**解析 ECS Source Prefix 与 Scope，映射到粗粒度地域/网络区域。
4. **Build Cache Cohort：**确定当前回答将在哪个 Resolver Cache/ECS Scope 内复用。
5. **Filter Candidates：**先执行服务授权、Edge 健康、容量、地域合规和网络可达性等硬约束。
6. **Score Candidates：**在可行集合中结合运营商实测、Resolver 路径、网络质量和 RUM 进行软评分。
7. **Check Answer Scope：**验证候选答案适用于 ECS Scope 或默认 Resolver Cohort 中的用户群体。
8. **Publish Versioned Answer：**发布 A/AAAA/CNAME 等符合策略的答案和 TTL；保留决策证据。
9. **Measure Actual Outcome：**关联实际连接 PoP、网络与体验，修正 Resolver/网络映射。
10. **Reassess Confidence：**证据过期、Resolver 出口变化或 ECS 行为变化时降低置信度，不能继续使用陈旧映射。

### 9.1 候选评分模型

可采用：

~~~text
Score(edge, context) =
    w1 * ClientNetworkQuality
  + w2 * ResolverPathQuality
  + w3 * RecentRUMQuality
  + w4 * EdgeServiceHealth
  - w5 * CapacityRisk
  - w6 * CostPenalty
  - w7 * MigrationRisk
~~~

其中：
- ClientNetworkQuality 需要可信客户端网络或 ECS/探测证据。
- ResolverPathQuality 描述递归器访问不同权威/Edge 服务的网络特征，不等同于用户到 Edge 的完整路径。
- RecentRUMQuality 需要按网络 Cohort 聚合并携带样本数和置信度。
- EdgeServiceHealth 和 CapacityRisk 是硬约束优先的状态，不可被软评分抵消。
- MigrationRisk 考虑 Resolver Cache、TTL、客户端连接复用和切流延迟。

### 9.2 置信度衰减与 Unknown

Resolver Registry、ECS 策略和探测数据都可能过期：
- Resolver Egress Prefix 有效期到期后，不要继续按旧 ASN/PoP 映射。
- ECS Source/Scope 无法解析时，回退为 Resolver Network Context。
- Resolver Anycast 改变出口时，重新采集和归因。
- RUM 样本量不足时，不将单个异常样本作为调度依据。
- 不同信号冲突时，使用保守候选集或人工审查，而不是任意选择一个信号。

## 10. 缓存、HTTP 与 GSLB 的交互

### 10.1 两套缓存必须同时正确

DoH 路径可能有：
- DNS RRset Cache。
- Resolver 内部缓存。
- DoH Client 的 DNS Cache。
- HTTP Client Cache。
- 中间 CDN / Proxy / Gateway 的 HTTP Cache。

HTTP Cache 不一定理解 DNS TTL、ECS Scope、DNSSEC 验证状态和 Resolver View。对于按 ECS、租户、客户端策略或网络视图产生差异的答案，HTTP Cache 必须避免跨范围复用。

### 10.2 DoH HTTP Freshness 与 DNS TTL

RFC 8484 对 HTTP Freshness 有明确边界：
- DoH Server 应显式提供 HTTP Freshness Lifetime。
- HTTP Freshness 不得超过 Answer 中最小 TTL。
- 若 Answer 为空且 Authority 中含 SOA，不得超过 SOA MINIMUM。
- DoH Client 应将 Age 计算进 DNS TTL 剩余值。
- 客户端身份导致答案不具备全局有效性时，要阻止全局复用或通过 Vary 等正确区分缓存键。

不要只检查 DNS TTL，而忽略 HTTP 代理缓存；也不要只检查 HTTP Cache-Control，而忽略 DNS 内部 RRset 和 ECS Scope 的语义。

### 10.3 ECS 使缓存共享域变复杂

- DoH Client HTTP Cache 的 key 不一定包含 ECS 的全部语义。
- Resolver 的递归缓存 key 和 Response Scope 决定上游答案能共享到哪一批 Client Subnet。
- 不同 DoH Endpoint 即便属于同一运营商，也可能是不同的 Resolver Cache 集群。
- 一个 HTTP/2 或 HTTP/3 长连接复用不代表 DNS Query 的答案上下文可以共享。
- 设计多租户 DoH 服务时，租户策略、视图、DNSSEC 状态和 ECS 应纳入缓存隔离。

## 11. 运营商与网络层面的影响

### 11.1 加密 DNS 可能绕过网络默认 Resolver

如果客户端配置了公共 DoH/DoT/DoQ Resolver：
- 运营商默认 DNS 的查询份额可能下降。
- 运营商原本依靠 ECS 或递归出口实现的本地调度可能受影响。
- 本地 DNS Filter、Split-horizon、企业域名和家长控制策略可能不再经过原 Resolver。
- 网络侧可见的明文 DNS 流量与实际 DNS 查询量会出现差异。
- 仅以 UDP/TCP 53 Query 估计用户 DNS 负载可能严重偏低。

但不能假设所有客户端都会启用加密 DNS，或都使用同一种公共 Resolver。需要按 OS、Browser、App、企业配置和接入网络进行测量。

### 11.2 企业和运营商的 Split DNS / Policy DNS

企业网络可能依赖内网域名、内部 Resolver、访问控制与审计。若客户端将所有域名交给外部公共 DoH：
- 内部域名可能无法解析。
- 私有 DNS View 可能丢失。
- 内网服务发现和安全策略可能失效。
- 访问审计与威胁防护的观测面可能变化。

Resolver Discovery、DNR、客户端策略和企业 DNS 配置需要共同设计。不能通过简单阻断所有加密 DNS 端口解决企业场景问题；也不能在未获授权时强制截获或降级用户的加密 DNS。

### 11.3 网络路径识别

- DoT 默认 TCP/853 较容易按端口识别，但客户端可使用双方约定的其他端口。
- DoQ 默认 UDP/853，客户端和服务端通过 ALPN doq 协商；部署也可能协商其他端口。
- DoH 可使用 HTTPS Endpoint，普通网络设备不一定能单凭 443 区分 DNS Query 与普通 Web 请求。
- DoH/HTTP3 的流量会使用 HTTP/3 over QUIC，但不能因此称为 DoQ。
- 基于端口识别会受非默认端口、代理、VPN、HTTP3、NAT 和流量隧道影响。

网络层 DPI 只能作为统计或粗粒度运维信号，不应把它当作完整用户 DNS Resolver 身份数据库。

## 12. 隐私治理：Resolver 感知不能变成用户追踪系统

### 12.1 最小化采集字段

建议优先采集：
- Resolver Operator / ASN / Endpoint Category。
- Resolver Egress Prefix 的聚合标识。
- ECS Prefix 与 Scope 的粗粒度摘要。
- Transport 类型与协议协商结果。
- 地域/运营商的聚合体验指标。
- 数据时间、置信度与采样率。

默认避免：
- 完整终端 IP 的长期持久化。
- 全量用户 QNAME 与 QTYPE 的长期明文日志。
- DoH URI 中未脱敏的用户/请求标识。
- Cookie、Authorization Header、DoH Query Body 等敏感数据。
- 将 ECS Prefix 直接拼进高基数监控标签。
- 把 Resolver Endpoint 与个人身份长期绑定。

### 12.2 保留策略

依照 DNS Privacy Service Operator 最佳实践：
- 只保留满足运维、故障分析和合规要求的最小数据。
- 实时检测可优先使用短期内存态或聚合数据。
- 必须保留的日志应限制访问、加密存储、设置明确保留期。
- 通过聚合、截断、去标识或伪名化降低隐私暴露。
- 对全量查询日志访问建立审计和用途限制。
- 对 RUM 和客户端 Resolver 配置采集提供透明说明与授权机制。

### 12.3 数据安全与调度正确性同时考虑

隐私约束可能降低可用调度信息，但不能通过无限收集用户 IP 来弥补。
- 若只得到 /24 或 /56 ECS，就按该粒度调度和缓存。
- 若 ECS 不存在，则采用 Resolver Cohort 或宽区域稳健答案。
- 若使用 ODoH，则不能假设 Target 可通过传输源 IP 获得客户端位置。
- 如果 RUM 不具备有效授权或样本质量不足，应使用合成探测和保守答案。
- 调度质量不是唯一目标，还必须满足隐私和数据最小化要求。

## 13. Go 控制面实现：Resolver Identity 与证据归一化

本节只展示调度控制面数据建模与决策边界，不实现 DoH/DoT/DoQ 协议栈、TLS、QUIC 或完整 DNS Resolver。

### 13.1 输入信号模型

~~~go
package resolverctx

import (
    "net/netip"
    "time"
)

type Transport string

const (
    TransportClassicDNS Transport = "dns"
    TransportDoH        Transport = "doh"
    TransportDoT        Transport = "dot"
    TransportDoQ        Transport = "doq"
    TransportODoH       Transport = "odoh"
    TransportUnknown    Transport = "unknown"
)

type EvidenceSource string

const (
    EvidenceClientConfig  EvidenceSource = "client-config"
    EvidenceResolverLog   EvidenceSource = "resolver-log"
    EvidenceAuthoritative EvidenceSource = "authoritative-source"
    EvidenceECS           EvidenceSource = "ecs"
    EvidenceRegistry      EvidenceSource = "resolver-registry"
    EvidenceRUM           EvidenceSource = "rum"
    EvidenceProbe         EvidenceSource = "synthetic-probe"
)

type Confidence uint8

const (
    ConfidenceUnknown Confidence = iota
    ConfidenceLow
    ConfidenceMedium
    ConfidenceHigh
)

type PrefixHint struct {
    Family       uint16
    SourceLength uint8
    ScopeLength  uint8
    Prefix       netip.Prefix
    ObservedAt   time.Time
}

type ResolverSignal struct {
    SourceIP           netip.Addr
    EndpointName       string
    AuthenticationName string
    OperatorID         string
    ASN                uint32
    Transport          Transport
    ECS                *PrefixHint
    IsAnycast          bool
    Source             EvidenceSource
    ObservedAt         time.Time
}

type ResolverContext struct {
    ResolverID         string
    ResolverOperator   string
    ResolverASN        uint32
    ResolverEgress     netip.Addr
    Transport          Transport
    ClientNetworkHint  *netip.Prefix
    AnswerScope        *netip.Prefix
    ResolverConfidence Confidence
    ClientConfidence   Confidence
    EvidenceExpiresAt  time.Time
}
~~~

结构说明：
- ResolverConfidence 衡量 Resolver 身份和运营者识别可信度。
- ClientConfidence 衡量终端网络位置推断可信度。
- 两种置信度独立维护，不能共用一个 confidence 字段。
- ECS 的 Source Prefix 与 Response Scope 分别保存。
- IsAnycast 表示 Resolver 地址属性，不代表终端用户也使用 Anycast。
- EndpointName 和 AuthenticationName 是不同语义，不能都被当成用户地理信息。

### 13.2 ECS 归一化

~~~go
func normalizeECS(h PrefixHint) (*netip.Prefix, *netip.Prefix, bool) {
    if !h.Prefix.IsValid() || h.Prefix != h.Prefix.Masked() {
        return nil, nil, false
    }

    addr := h.Prefix.Addr()
    switch h.Family {
    case 1: // AFI IPv4
        if !addr.Is4() {
            return nil, nil, false
        }
    case 2: // AFI IPv6
        if !addr.Is6() || addr.Is4In6() {
            return nil, nil, false
        }
    default:
        return nil, nil, false
    }

    bits := h.Prefix.Bits()
    if int(h.SourceLength) != bits || h.ScopeLength > h.SourceLength {
        return nil, nil, false
    }
    if int(h.ScopeLength) > addr.BitLen() {
        return nil, nil, false
    }

    source := h.Prefix.Masked()
    scope := netip.PrefixFrom(source.Addr(), int(h.ScopeLength)).Masked()

    // Scope 比 Source 更宽或相等；它不是客户端的精确位置。
    // 完整 Parser 还应校验 Query/Response 的 ECS 关联与地址字节长度。
    return &source, &scope, true
}
~~~

这段代码只展示本地数据模型的基本长度/地址规范化，不是完整 ECS Wire Parser，也不替代 RFC 7871 对 Query/Response 字段和缓存行为的全部校验。

### 13.3 决策护栏

~~~go
type Candidate struct {
    EdgeID       string
    Region       string
    Healthy      bool
    CapacityOK   bool
    Allowed      bool
    NetworkScore float64
}

type Decision struct {
    EdgeIDs        []string
    UsedClientHint bool
    Reason         string
}

func ChooseCandidates(
    ctx ResolverContext,
    candidates []Candidate,
) Decision {
    // 硬约束过滤必须先于网络评分。
    eligible := make([]Candidate, 0, len(candidates))
    for _, c := range candidates {
        if !c.Allowed || !c.Healthy || !c.CapacityOK {
            continue
        }
        eligible = append(eligible, c)
    }

    if len(eligible) == 0 {
        return Decision{Reason: "no candidate satisfies hard constraints"}
    }

    // 只有经过授权且置信度足够的 ECS Client Hint
    // 才能进入细粒度网络评分；未知时使用稳健候选集。
    useClientHint := ctx.ClientNetworkHint != nil &&
        ctx.ClientConfidence >= ConfidenceMedium

    // 生产实现应在此处按版本化 Resolver/Network Profile
    // 计算评分，并验证结果适用于 Answer Scope。
    _ = useClientHint

    result := Decision{
        UsedClientHint: useClientHint,
        Reason: "candidates passed hard constraints",
    }
    for _, c := range eligible {
        result.EdgeIDs = append(result.EdgeIDs, c.EdgeID)
    }
    return result
}
~~~

该示例刻意不提供真实 Edge 打分公式或运营商数值。实际实现还需要：
- Resolver Registry 的版本和过期治理。
- ECS Family / Source / Scope 的完整协议校验。
- 客户端授权上下文的隐私级别。
- RUM/Probe 采样率、样本量、时间新鲜度和关联置信度。
- Answer Scope 对应的候选集合一致性检查。
- A/AAAA、IPv4/IPv6 可达性及 Happy Eyeballs 影响。
- 硬约束优先级、租户隔离和容量预算。
- 策略快照版本、可解释决策 Trace 和回放输入闭包。
- Unknown/陈旧/冲突信号的保守回退，而不是强制补齐 GeoIP。

### 13.4 确定性与审计

每次 Resolver-aware 决策应记录：
- Resolver Registry Version。
- ECS Source/Scope 摘要（不必长期留存原始完整地址）。
- Client/Resolver 两类 Confidence。
- 使用了哪些信号、忽略了哪些信号及原因。
- Candidate Filtering 与过滤原因。
- Answer Scope、RRset Version 和 TTL。
- 策略版本、健康快照和容量快照。
- RUM/Probe 的数据窗口和样本质量。

回放时必须能复现“为什么选择这个答案”，同时保护敏感用户网络字段。

## 14. 监控指标：看得到 Resolver 分布，也要看到置信度

| 指标 | 维度 | 用途 |
|---|---|---|
| dns_resolver_queries_total | resolver_class、transport、region | Resolver 查询分布估算 |
| dns_encrypted_transport_total | doh/dot/doq/odoh/unknown | 加密传输使用趋势 |
| dns_resolver_identity_confidence | evidence_source、resolver_class | 识别结果可信度 |
| dns_resolver_egress_asn_total | ASN cohort、region | 出口网络分布 |
| dns_ecs_present_ratio | resolver_class、address_family | ECS 覆盖率 |
| dns_ecs_source_prefix_bucket | resolver_class、family、prefix_bucket | ECS 粒度分布 |
| dns_ecs_scope_prefix_bucket | resolver_class、family、scope_bucket | 答案缓存适用范围 |
| dns_unknown_resolver_ratio | transport、region | 未知 Resolver 占比 |
| dns_resolver_registry_age | source、operator | Registry 数据新鲜度 |
| dns_ddr_discovery_success_ratio | client_profile、resolver_class | DDR 发现成功率 |
| dns_dnr_configuration_success_ratio | access_network、address_family | DNR 配置覆盖 |
| dns_encrypted_transport_fallback_total | transport、fallback_reason | 加密连接回退原因 |
| dns_doh_http_cache_age_seconds | resolver_class、cache_outcome | HTTP Cache 影响 |
| dns_answer_scope_mismatch_total | resolver_class、scope_class | 答案适用范围错误 |
| dns_resolver_aware_decision_total | evidence_level、fallback_reason | 调度决策证据等级 |
| dns_resolver_aware_answer_success | resolver_class、edge_region | 结果质量 |
| dns_actual_edge_mismatch_ratio | resolver_class、region | DNS 答案与实际 PoP 归因差异 |

避免将完整用户 IP、完整 QNAME、DoH Cookie、ECS 原始地址或用户标识作为 Prometheus Label。高基数诊断应使用采样、聚合或受控事件存储。

### 14.1 需要重点观察的异常

- DoH/DoT/DoQ 使用量增加，但权威 DNS 查询来源 ASN/Resolver 结构发生突变。
- ECS Present Ratio 降低，且 Resolver Egress IP 的地理分布不能代表 Client Network。
- Resolver Anycast Egress Prefix 变更，导致旧 Resolver-to-Region 映射失效。
- Answer Scope 大于实际测量覆盖范围。
- DoH HTTP Cache Age 与 DNS TTL 发生不一致。
- DDR/DNR 发现失败率上升，客户端回退到其他 Resolver。
- RUM 所见实际 Edge 与 GSLB 根据 Resolver Egress 推断的 Edge 大量不一致。
- 通过 DoH 进入的查询与企业 Split DNS 策略不一致。

## 15. 测试矩阵：既测传输，也测位置与缓存正确性

### 15.1 传输协议测试

| 测试 | 输入/场景 | 目标 |
|---|---|---|
| DoH POST | 标准 DNS Message、application/dns-message | HTTP Request/Response 语义正确 |
| DoH GET | URI Template、Base64URL 编码 Query | 请求构造与 URI 处理正确 |
| DoH HTTP Cache | 多 RRset TTL、Age、Vary、ECS 视图 | HTTP Freshness 不超过 DNS TTL，避免错误共享 |
| DoT | TCP/853、TLS 身份校验、长度前缀 | 不混用明文；连接与 Framing 正确 |
| DoT Strict | 错误证书、TLS 失败、Resolver 不可达 | 不降级到明文 |
| DoT Opportunistic | TLS 失败、不同回退策略 | 记录实际保护级别及回退 |
| DoQ | UDP/853、ALPN doq、多 Stream | Query/Response Stream 映射正确 |
| DoH over HTTP/3 | HTTP/3 ALPN h3 与 DoH 内容类型 | 不与 DoQ 语义混淆 |
| QUIC Network Change | Client 地址/网络变化 | 连接迁移或重建行为正确 |
| Protocol Fallback | DoQ/DoT/DoH 不可用 | 按客户端 Profile 执行受控回退 |

### 15.2 Resolver Discovery 测试

- DDR 查询 _dns.resolver.arpa. 并返回有效 DoH/DoT/DoQ SVCB。
- 证书 Authentication Name 与绑定目标不匹配。
- SVCB 中存在客户端不支持的 Mandatory 参数。
- DNR 通过 DHCPv6 和 IPv6 RA 下发 Resolver 信息。
- DHCP/RA、DDR、手工设置和应用内 Resolver 配置发生冲突。
- Resolver Endpoint 变更但客户端缓存了旧 SVCB。
- Bootstrap DNS 依赖自身导致发现死锁。
- DoH Path、ALPN 和 Port 配置与服务实际监听不一致。
- 明文 DNS 中 SVCB 被篡改时，客户端不自动信任未经验证的 Endpoint。

### 15.3 ECS 与智能调度测试

- ECS 缺失。
- IPv4 /24、IPv6 /56 以及更粗粒度 ECS。
- ECS Source Prefix 与 Response Scope 不同。
- ECS Scope 覆盖多个不同运营商/网络区域。
- 未知 Resolver 但有 ECS。
- 已知 Resolver 但无 ECS。
- Anycast Resolver 具有多个 Egress PoP。
- ODoH Client/Proxy/Target + 可选 ECS。
- ECS 与 Resolver Egress 推断结果冲突。
- 旧 Resolver Registry 数据未及时更新。
- 多个用户共享同一个 Resolver Cache 的答案。
- ECS 缓存分片导致权威查询量升高。
- DoH HTTP Cache 错误跨用户/跨 ECS Scope 复用答案。

### 15.4 隐私与安全测试

- TLS 证书错误、Resolver Authentication Name 错误。
- Strict Profile 失败后被错误降级。
- DoH Access Log 保存了完整 Query 或可识别个人的 Header。
- ECS 原始地址被写入长期指标标签或普通业务日志。
- DDR SVCB 重定向到不相关 Resolver。
- ODoH Proxy 向 Target 转发客户端标识 Header。
- Resolver Registry 前缀被恶意或错误更新。
- Anycast Resolver 地址被错误映射到单一城市。
- 低样本 RUM 被用于自动精细调权。

### 15.5 结论的证据等级

- 规范解析和代码单测：证明本地数据模型/解析逻辑在测试样例下正确。
- DoH/DoT/DoQ Resolver 集成测试：证明指定版本、指定端点和测试配置可互通。
- DDR/DNR 实验：证明指定客户端、网络配置和 Resolver Discovery 组合可用。
- ECS 真实运营商测试：证明指定 Resolver 的 ECS 行为和 Scope 观察。
- RUM/生产观察：才能判断真实用户群体的 Resolver 选择、缓存和 Edge 落点。
- 跨地域/跨运营商对照：才能验证调度结果在多个网络场景下是否稳健。

文档模型、模拟器和单一 Resolver 的联通测试都不能证明所有浏览器、OS、公共 Resolver 或运营商的行为一致。

## 16. 典型设计追问

### Q1：DoH、DoT 和 DoQ 的最大区别是什么？

三者的 DNS Message 传输映射不同。DoH 把 DNS Query/Response 放进 HTTPS Request/Response；DoT 使用 TLS over TCP；DoQ 使用 QUIC Stream 承载 DNS 事务。DoH over HTTP/3 仍然是 DoH，不是 DoQ。

### Q2：DoH 使用 443，是否就无法被网络识别？

不能这么说。DoH 可以与普通 HTTPS 共用 443，端口本身无法区分；但网络仍可能观察目标 Resolver Endpoint、流量特征和其他连接元数据。能否识别取决于部署、TLS/QUIC 细节和网络观察能力。

### Q3：用户使用 DoH 后，权威 DNS 是否完全看不到用户网络信息？

不是。权威 DNS 通常看到递归 Resolver 的出口地址；Resolver 还可能在上游 Query 中携带 ECS。DoH 只保护 Stub 与 Resolver 之间的传输，Resolver 仍然能够看到 Query 内容。

### Q4：能否用 Resolver Egress IP 的 GeoIP 代替 ECS？

不应直接替代。Resolver 可能使用 Anycast、NAT、多地域出口和跨网络 Forwarder。Egress IP 适合描述 Resolver 网络位置或出口分布，不等于 Client Access Network。需要区分两个证据维度并设置不同置信度。

### Q5：ECS 是否等于客户端真实 IP？

不是。ECS 传递的是客户端网络前缀，可被截断、缺失或采用更粗粒度 Scope。RFC 7871 建议 IPv4 /24、IPv6 /56 作为常见隐私裁剪参考，但不同 Resolver 可能采用更粗粒度或不提供 ECS。

### Q6：DoH/DoT/DoQ 加密后，DNSSEC 是否还需要？

需要。传输加密保护链路和 Resolver 端点；DNSSEC 保护 DNS 数据的来源认证与完整性。它们解决的问题不同。

### Q7：DDR 与 DNR 有什么区别？

DDR 通过查询 _dns.resolver.arpa. 的 SVCB 记录，让客户端从已配置的明文 Resolver 发现其指定的加密 Resolver；DNR 通过 DHCP/IPv6 RA 将加密 Resolver 信息直接下发给客户端。两者都要进行正确的 Resolver 身份认证和配置冲突处理。

### Q8：ECS 缺失时，GSLB 应该怎么调度？

使用 Resolver Operator、ASN、Egress 网络和真实探测/RUM 聚合信息建立粗粒度 Resolver Cohort，采用更稳健的候选集。没有可信 Client Location 时，应保留 Unknown，而不是把 Resolver IP 的 GeoIP 当作终端用户位置。

### Q9：ECS Source 是 /24，Response Scope 是 /20，意味着什么？

响应可能适用于 /20 覆盖的网络范围，而不只是 Query 中的 /24。GSLB 必须确保该答案对 /20 内的共享用户群体都足够安全，不能把单个 /24 的最优 Edge 强行推广到整个 /20。

### Q10：ODoH 是否完全解决了 Resolver 的用户位置问题？

ODoH 将 Client IP 与 Query 内容分开暴露给 Proxy 和 Target，但 Target 仍能看到解密后的 DNS Query；如果 Query 携带 ECS，Target 仍可以看到该网络提示。ODoH 还是 Experimental RFC，不能把它假设为所有客户端的默认机制。

### Q11：DoH 是否可以像普通 HTTP 一样缓存？

可以存在 HTTP Cache，但必须同时遵守 DNS TTL 和 HTTP Freshness 约束。RFC 8484 要求 HTTP Freshness 不超过 Answer 中最小 TTL，并且客户端要考虑 Age。对按身份、ECS 或 View 定制的答案，必须防止共享缓存跨范围复用。

### Q12：一个 Resolver Anycast 地址来自华东，能否推断请求的用户在华东？

不能。它只能说明观测到的 Resolver Endpoint 或出口具备某种网络位置属性。Anycast 服务入口、递归器服务节点、出站查询路径和客户端接入地域是不同实体，需要更多证据关联。

## 17. 设计自测

为一个全球 CDN/GSLB 平台设计 Resolver-aware DNS 调度体系，至少回答：

1. 如何区分 DoH、DoT、DoQ 和 DoH over HTTP/3 的传输语义？
2. 如何分别建立 Stub-to-Resolver 与 Recursive-to-Authoritative 的加密/认证策略？
3. 如何通过 DDR、DNR、SVCB 发现并认证加密 Resolver？
4. 如何维护 Resolver Endpoint、Authentication Name、Operator、ASN、Egress Prefix 和 Anycast 属性的版本化 Registry？
5. 如何区分 Resolver Egress、ECS Source Prefix 和 Response Scope？
6. 如何在 ECS 缺失、ECS Scope 宽、Resolver Anycast 或多级 Forwarder 场景中构建稳健候选集？
7. 如何让 DoH HTTP Cache、DNS TTL、ECS Scope 和租户 View 保持缓存正确性？
8. 如何识别公共 DoH 绕过运营商默认 DNS 后的调度与测量偏差？
9. 如何使用 RUM/Probe 验证 DNS 答案是否真的对应用户连接 PoP？
10. 如何在加密 DNS 和 ECS 精细度之间做隐私与调度精度权衡？
11. 如何设计 ODoH 下的 Resolver 身份和 Client Location 证据模型？
12. 如何确保 Resolver Registry 过期、ECS 缺失或数据冲突时回退到安全答案？
13. 如何避免将 DNS Query、用户 IP、ECS 和 DoH HTTP 元数据变成长期用户追踪数据？
14. 如何在多运营商、多地域、多 Resolver 条件下验证调度收益和缓存影响？

## 18. 本课结论

加密 DNS 下的智能调度，核心不是尝试重新“看穿”所有 DNS 流量，而是建立明确的身份、位置、缓存和证据边界：

**Client / Resolver Endpoint → Encrypted Transport → Resolver Identity / Egress → Optional ECS Source & Scope → Resolver-aware Cohort → GSLB Answer Scope → Actual Edge / RUM Validation。**

工程上最重要的七点：

1. DoH、DoT、DoQ 的传输与映射不同；DoH over HTTP/3 仍是 DoH，不是 DoQ。
2. TLS/QUIC 保护传输，DNSSEC 保护 DNS 数据；Resolver 仍能看到自己处理的完整 Query。
3. ECS 是客户端网络前缀提示，Source Prefix 和 Response Scope 语义不同；DoH 加密不自动关闭 ECS。
4. Resolver Egress IP 可以描述递归器网络出口，但不能直接当成终端用户位置，尤其在 Anycast、NAT 和多级 Forwarder 场景。
5. DDR、DNR 和 SVCB 可以帮助发现加密 Resolver，但必须校验 Authentication Name、证书和服务参数，防止重定向与降级。
6. Resolver-aware GSLB 必须评估 Resolver Cache 的共享范围和 ECS Scope，答案需要对整个可能复用的客户端群体足够安全。
7. 调度证据应有来源、置信度、时间和隐私等级；Unknown 应回退到稳健候选集，而不是强行补齐位置。

## 19. 参考标准与工程资料

### 加密 DNS 传输

- [RFC 8484 — DNS Queries over HTTPS (DoH)](https://www.rfc-editor.org/rfc/rfc8484.html)：DoH HTTP Exchange、URI Template、GET/POST、application/dns-message 与 HTTP 缓存交互。
- [RFC 7858 — Specification for DNS over TLS (DoT)](https://www.rfc-editor.org/rfc/rfc7858.html)：DoT over TCP、默认 TCP/853 和 TLS 连接语义。
- [RFC 8310 — Usage Profiles for DNS over TLS and DNS over DTLS](https://www.rfc-editor.org/rfc/rfc8310.html)：Strict Privacy 与 Opportunistic Privacy Profile，更新 RFC 7858。
- [RFC 9250 — DNS over Dedicated QUIC Connections (DoQ)](https://www.rfc-editor.org/rfc/rfc9250.html)：DoQ over QUIC、UDP/853、ALPN doq 和 Stream 映射。
- [RFC 9230 — Oblivious DNS over HTTPS](https://www.rfc-editor.org/rfc/rfc9230.html)：ODoH Proxy/Target 隐私模型；Experimental RFC。

### Resolver Discovery 与 Service Binding

- [RFC 9460 — SVCB and HTTPS Resource Records](https://www.rfc-editor.org/rfc/rfc9460.html)：服务绑定与备用 Endpoint 发现。
- [RFC 9461 — Service Binding Mapping for DNS Servers](https://www.rfc-editor.org/rfc/rfc9461.html)：DNS Server 的 SVCB Mapping、ALPN、Port 与 dohpath。
- [RFC 9462 — Discovery of Designated Resolvers (DDR)](https://www.rfc-editor.org/rfc/rfc9462.html)：通过 resolver.arpa SVCB 发现加密 Resolver。
- [RFC 9463 — DHCP and Router Advertisement Options for the Discovery of Network-designated Resolvers (DNR)](https://www.rfc-editor.org/rfc/rfc9463.html)：通过 DHCP 与 IPv6 RA 发现网络指定加密 Resolver。

### ECS 与 DNS 隐私

- [RFC 7871 — Client Subnet in DNS Queries (ECS)](https://www.rfc-editor.org/rfc/rfc7871.html)：ECS Source Prefix、Scope Prefix、缓存与隐私注意事项；Informational。
- [RFC 9076 — DNS Privacy Considerations](https://www.rfc-editor.org/rfc/rfc9076.html)：DNS 隐私风险与保护设计。
- [RFC 8932 / BCP 232 — Recommendations for DNS Privacy Service Operators](https://www.rfc-editor.org/rfc/rfc8932.html)：DNS Privacy Service Operator 的日志最小化、数据保留和访问治理建议。
- [RFC 5001 — DNS Name Server Identifier (NSID) Option](https://www.rfc-editor.org/rfc/rfc5001.html)：可选 DNS Server 诊断标识，不是用户身份或地理位置证明。
- [RFC 7766 — DNS Transport over TCP](https://www.rfc-editor.org/rfc/rfc7766.html)：DNS over TCP 运行与连接行为。

## 20. 学习结论与证据边界

本课定义的是 Resolver-aware GSLB 设计模型，不代表所有浏览器、移动 OS、公共 Resolver、企业网络和运营商都使用相同的加密 DNS 配置。

真实平台评估仍需锁定：
- DoH/DoT/DoQ Resolver 实现与版本。
- 客户端 OS、Browser、App 和 Resolver 配置来源。
- DDR/DNR/SVCB 支持情况与证书身份验证策略。
- Resolver Egress、Anycast PoP、ASN 与缓存拓扑。
- ECS 支持、Source Prefix、Scope Prefix 与隐私裁剪策略。
- DNS TTL、DoH HTTP Cache、DNSSEC 和查询视图行为。
- RUM/Probe 样本质量与实际 Edge 连接归因。
- 数据留存、隐私授权、访问控制与用户告知。

协议互通测试、Resolver Discovery 测试、ECS 真实行为测量和生产用户体验观察是不同证据层级。只有对明确的客户端、Resolver、网络与策略组合完成验证，才能形成对应范围内的调度效果结论。