# 第二十三课：HTTP/1.1、HTTP/2 与代理缓存

> 学习目标：理解 HTTP 从文本协议到二进制分帧、多路复用的演进；能够解释连接管理、队头阻塞、HPACK、代理转发与缓存语义；能结合 CDN、反向代理和 Go 服务定位性能问题。

## 1. HTTP 在网络架构中的位置

HTTP 是应用层协议，通常承载在 TCP 之上（HTTP/1.1、HTTP/2），也可以承载在 QUIC 之上（HTTP/3）。一次请求可能经过：

```text
Browser / SDK
    |
    | HTTP request
    v
DNS / GSLB
    |
    v
CDN Edge / Reverse Proxy
    |          \
    | cache hit \ cache miss
    v            v
Response       Parent Cache / Origin
    |            |
    +------------+
         |
         v
      Client
```

需要区分：
- **正向代理（Forward Proxy）**：代表客户端访问外部服务。
- **反向代理（Reverse Proxy）**：代表服务端接收客户端请求，再选择后端。
- **CDN Edge**：通常承担反向代理、缓存、TLS 终止、访问控制和回源等职责。
- **网关（Gateway）**：常结合路由、鉴权、限流、协议转换和流量治理。

HTTP 语义由方法、目标 URI、首部字段、状态码和消息内容共同构成。代理可以转发、修改或生成响应，但必须遵守协议语义和缓存约束。

## 2. HTTP/1.1 核心机制

### 2.1 请求与响应报文

HTTP/1.1 的典型报文结构：

```http
GET /assets/app.js HTTP/1.1
Host: www.example.com
Accept: */*
Accept-Encoding: gzip, br
Connection: keep-alive

```

响应示例：

```http
HTTP/1.1 200 OK
Content-Type: application/javascript
Content-Length: 1024
Cache-Control: public, max-age=3600

...response body...
```

关键组成：
- 起始行：请求行或状态行。
- 首部字段：描述目标、内容、缓存、协商、连接等元信息。
- 空行：分隔首部与消息内容。
- 消息内容：可以为空，也可以是任意媒体类型的数据。

HTTP/1.1 的消息边界需要依赖 Content-Length、Transfer-Encoding 等机制正确确定。错误处理消息边界可能引发请求走私（Request Smuggling）等安全问题。

### 2.2 持久连接 Keep-Alive

HTTP/1.0 时代常见请求完成后关闭 TCP 连接；HTTP/1.1 默认采用持久连接语义，允许同一连接承载多个请求/响应，除非明确关闭。

收益：
- 减少 TCP 三次握手和 TLS 握手成本。
- 降低连接建立带来的时延。
- 减少高并发场景下频繁创建/销毁连接的资源消耗。

注意：
- Keep-Alive 不等于无限期保持连接。
- 服务端和代理仍需设置空闲超时、最大请求数、连接上限等。
- 连接复用需要考虑服务端关闭、网络故障、负载均衡切换和连接池陈旧连接。
- HTTP/1.1 的持久连接不意味着请求可以任意并行交错。

### 2.3 Pipelining 与队头阻塞

HTTP/1.1 支持 Pipelining：客户端可以在同一连接上连续发送多个请求，而不必等待前一个响应。但响应必须按请求顺序返回。

如果第一个请求处理很慢，后续已完成的响应也可能被阻塞，这就是 HTTP/1.1 应用层队头阻塞（HOL Blocking）。

实际浏览器和中间设备对 Pipelining 的支持与使用有限。常见浏览器通常通过建立多个 TCP 连接来提升并发，而不是依赖 Pipelining。

### 2.4 消息体长度与分块传输

HTTP/1.1 常见消息体边界方式：
- `Content-Length`：明确消息体长度。
- `Transfer-Encoding: chunked`：分块传输，使用分块长度标记消息体，最后以零长度块结束。
- 某些响应可通过关闭连接表示消息结束，但这会影响连接复用。

`Content-Length` 与 `Transfer-Encoding` 同时出现时需要严格按规范处理；不同代理对歧义报文的解析不一致，可能形成请求走私风险。安全代理应拒绝或规范化有歧义的消息 framing，而不是猜测。

## 3. HTTP/2 的设计与机制

### 3.1 为什么需要 HTTP/2

HTTP/1.1 的持久连接降低了握手成本，但同一连接上的响应顺序和文本报文组织限制了并发效率。HTTP/2 的目标包括：
- 二进制分帧，统一消息表达。
- 多路复用，多个 Stream 在同一连接中并发传输。
- 首部压缩，减少重复字段开销。
- Stream 优先级相关机制（具体能力随规范版本演进）。
- 流量控制，管理连接和流级别的数据发送。

HTTP/2 不改变 HTTP 的基本语义：方法、状态码、首部字段和资源表示仍然存在。

### 3.2 二进制分帧

HTTP/2 将请求和响应拆分为 Frame。常见帧类型：
- HEADERS：承载首部块片段。
- DATA：承载消息体数据。
- SETTINGS：连接参数协商。
- WINDOW_UPDATE：流量控制窗口更新。
- RST_STREAM：重置单个流。
- PING：连接探测与往返时间测量辅助。
- GOAWAY：告知对端连接将关闭，不再接受新的流。
- CONTINUATION：延续首部块传输。

帧通过 Stream ID 关联到逻辑流。帧可以交错发送，接收端根据 Stream ID 重新组装各个流的数据。

### 3.3 多路复用

```text
                One TCP connection
+--------------------------------------------------+
| HEADERS(S1) | HEADERS(S3) | DATA(S1) | DATA(S3)  |
| DATA(S1)    | HEADERS(S5) | DATA(S5) | DATA(S3)  |
+--------------------------------------------------+
       |             |            |
       v             v            v
    Stream 1      Stream 3     Stream 5
```

多个 Stream 可以共享一个 TCP 连接，不需要为每个请求单独建立 TCP 连接。

优点：
- 减少连接数量和握手成本。
- 允许请求/响应在应用层并发交错。
- 更好地利用单连接的带宽与连接状态。

但要注意：HTTP/2 多路复用并没有消除 TCP 层队头阻塞。TCP 提供有序字节流；如果一个 TCP 段丢失，后续字节即使属于其他 HTTP/2 Stream，也必须等待缺失字节被恢复后才能交付给 HTTP/2 层。因此 HTTP/2 的多个 Stream 仍可能被同一 TCP 丢包影响。

HTTP/3 将 HTTP 映射到 QUIC，利用 QUIC 的独立流传输减少不同流之间由 TCP 有序交付造成的队头阻塞，但 QUIC 仍有连接级拥塞控制和共享路径容量约束。

### 3.4 HPACK 首部压缩

HTTP/2 使用 HPACK 压缩首部字段，降低重复传输的成本。其机制包含：
- 静态表：预定义常见首部名称和值。
- 动态表：连接内维护可复用的首部条目。
- Huffman 编码：对字符串进行编码压缩。

HPACK 的动态表状态与连接相关，代理在不同 HTTP/2 连接之间转发时通常需要分别维护解码和编码上下文。

安全注意：
- 首部压缩与跨请求秘密信息可能带来侧信道风险。
- 敏感字段可通过 Never Indexed 等策略避免进入动态表。
- 应限制首部总大小、字段数量和解码资源，防止恶意超大首部造成内存/CPU 消耗。

### 3.5 流量控制与优先级

HTTP/2 在应用协议层提供流量控制：
- 每个 Stream 有流级别窗口。
- 整个连接还有连接级别窗口。
- 接收方通过 WINDOW_UPDATE 增加可发送窗口。
- 发送方必须同时遵守流级别和连接级别的限制。

HTTP/2 流量控制与 TCP 流量控制不是同一个层次：
- HTTP/2 流量控制管理 HTTP/2 DATA 帧的发送。
- TCP 流量控制通过 rwnd 保护接收主机。
- TCP 拥塞控制通过 cwnd 管理网络路径拥塞。

发送受多层约束，不能把 HTTP/2 WINDOW_UPDATE 与 TCP Window 混为一谈。

HTTP/2 早期规范定义了依赖树式优先级机制，但其复杂性和部署差异导致实际效果并不一致。RFC 9218 定义了更简化的可扩展优先级方案。面试时应避免把优先级机制描述为所有实现都一致支持、且必然按优先级严格调度。

### 3.6 HTTP/2 连接建立

常见 HTTPS 场景下，HTTP/2 通常通过 TLS ALPN 协商协议标识 `h2`。明文 HTTP/2（h2c）也有定义，但部署场景和支持情况不同。

- TLS ALPN：在 TLS 握手中协商应用层协议。
- HTTP/2 连接前言与 SETTINGS：用于确认 HTTP/2 通信并交换参数。
- 客户端与服务端需要对协议协商结果保持一致。

抓包排查时先确认是否真正协商到 h2，而不是仅凭 URL 使用 https 就认定走 HTTP/2。

## 4. HTTP/1.1 与 HTTP/2 对比

| 维度 | HTTP/1.1 | HTTP/2 |
|---|---|---|
| 表达方式 | 文本报文 | 二进制分帧 |
| 并发模型 | 常见为多个连接；单连接响应顺序受限 | 单连接多 Stream 多路复用 |
| 首部 | 文本字段，重复内容较多 | HPACK 压缩 |
| 连接复用 | Keep-Alive | 多 Stream 共享连接 |
| 应用层 HOL | Pipelining 存在顺序阻塞 | Stream 间可交错传输 |
| TCP 层 HOL | 存在 | 仍存在 |
| 流量控制 | 主要依赖 TCP | HTTP/2 Stream/Connection + TCP |
| TLS | 可用 TLS | 浏览器部署通常通过 TLS + ALPN |
| 适用性 | 兼容性好、简单 | 并发请求多、连接复用收益明显 |

不能简单地说 HTTP/2 一定比 HTTP/1.1 快。实际收益取决于请求模式、RTT、丢包、服务器实现、代理链路、TLS、资源调度和客户端行为。

## 5. 代理与反向代理工作模型

### 5.1 正向代理与反向代理

| 类型 | 代理代表谁 | 常见用途 |
|---|---|---|
| 正向代理 | 客户端 | 出口访问控制、缓存、审计、匿名访问 |
| 反向代理 | 服务端 | 负载均衡、TLS 终止、缓存、路由、鉴权 |

反向代理典型链路：

```text
Client --HTTP/2--> Edge Proxy --HTTP/1.1 or HTTP/2--> Origin
                         |
                         +--> Cache
```

客户端到代理、代理到源站是两段独立连接，可以使用不同 HTTP 版本、TLS 配置、连接池和超时策略。

### 5.2 代理不等于透明转发

代理可能执行：
- TLS 终止与证书管理。
- Host/路径路由。
- 鉴权、限流、WAF、安全策略。
- 缓存查找、缓存写入与回源。
- 请求/响应首部规范化。
- 压缩、解压缩或内容转换。
- 日志、指标、链路追踪。
- 超时、重试、熔断和负载均衡。

任何修改都应考虑 HTTP 语义、缓存键、安全边界和端到端可观测性。

### 5.3 Hop-by-hop 与 End-to-end 首部

- **End-to-end** 首部：原则上沿转发链路传递到最终接收方，除非协议语义允许代理处理。
- **Hop-by-hop** 首部：只对当前连接的一跳有效，代理不能简单地原样转发到下一跳。

HTTP/1.1 中常见逐跳字段包括：
- Connection
- Keep-Alive
- Proxy-Authenticate
- Proxy-Authorization
- TE（需按规范语义处理）
- Trailer
- Transfer-Encoding
- Upgrade

如果 `Connection` 字段列出了其他字段名，这些被列出的字段也按逐跳字段处理。代理应解析并移除逐跳字段及 Connection 指定的字段，再按下一跳协议重新生成必要字段。

HTTP/2 禁止使用多数 HTTP/1.1 逐跳字段；将 HTTP/1.1 与 HTTP/2 互转时必须做正确的字段映射和清理。

### 5.4 代理连接池与超时

代理通常维护到上游的连接池。关键参数：
- 最大连接数、每个上游的连接数。
- 最大空闲连接数。
- 空闲连接超时。
- 建连超时、TLS 握手超时。
- 首字节超时、响应超时、整体请求 deadline。
- 最大请求数或连接生命周期。
- 重试次数、重试预算和可重试条件。

连接池过小会排队，过大则可能耗尽源站连接、文件描述符、内存和端口资源。应结合并发、RTT、源站容量和请求耗时测算。

## 6. HTTP 缓存语义

缓存不是简单的 URL 到内容映射。缓存是否可存储、能否复用、是否需要重新验证，都由 HTTP 缓存语义和缓存策略共同决定。

### 6.1 Cache-Control 常见指令

| 指令 | 含义 |
|---|---|
| max-age=N | 响应在指定秒数内保持新鲜 |
| s-maxage=N | 共享缓存（如 CDN）使用的最大新鲜时间，优先于 max-age |
| public | 显式允许共享缓存存储（仍需满足其他规则） |
| private | 响应仅供私有缓存存储，不应被共享缓存存储 |
| no-cache | 可以存储，但复用前必须验证 |
| no-store | 不应存储响应 |
| must-revalidate | 过期后必须成功验证，不能随意使用过期响应 |
| stale-while-revalidate | 允许在指定窗口内先返回陈旧响应，同时后台验证 |
| stale-if-error | 满足条件时，源站错误可允许返回陈旧响应 |

重要区别：
- `no-cache` 不等于 `no-store`。
- `private` 不等于完全禁止浏览器本地缓存。
- `max-age` 与 `s-maxage` 的作用对象不同。
- CDN 的业务控制台规则可能覆盖或补充源站首部，但必须明确优先级和安全边界。

### 6.2 新鲜度与 Age

共享缓存可能通过 `Age` 表示响应在缓存中驻留的估计秒数。缓存判断不能只看当前时间与 Last-Modified，还要结合响应生成时间、Age、Cache-Control、Date、验证器等信息。

缓存新鲜度判断是协议规则与实现细节的结合，不能简单认为每次命中都会重新从 max-age 开始计时。

### 6.3 条件请求与再验证

常见验证器：
- `ETag`：资源版本标识。
- `Last-Modified`：资源最后修改时间。

请求端可发送：
- `If-None-Match`：基于 ETag 验证。
- `If-Modified-Since`：基于修改时间验证。

资源未变化时，服务端可返回 304 Not Modified，客户端或缓存复用已有响应内容。ETag 通常比时间戳更精确，但其强弱验证语义需要正确处理：
- 强 ETag：字节级表示相同。
- 弱 ETag（W/）：表示语义等价，不保证字节完全相同。

### 6.4 Vary 与缓存键

`Vary` 指定哪些请求首部会影响响应表示。缓存需要把这些维度纳入变体选择逻辑，例如：

```http
Vary: Accept-Encoding
```

表示不同 Accept-Encoding 请求可能对应不同响应变体。

CDN Cache Key 常见维度：
- Scheme、Host、Path。
- Query String（全部、白名单、忽略特定参数）。
- 指定请求首部（例如 Accept-Encoding）。
- Cookie（通常应谨慎，避免缓存碎片化）。
- 业务租户、语言、设备类型等经明确设计的维度。

缓存键设计原则：
1. 影响响应内容的维度必须正确区分。
2. 不影响内容的随机参数应避免无意义地打散缓存。
3. 用户身份、权限、Cookie 等敏感维度必须明确隔离。
4. 规范化规则在缓存查找、回源和鉴权之间保持一致。
5. 不能把未经验证的客户端字段直接当作可信缓存维度。

## 7. CDN 缓存代理中的关键问题

### 7.1 Cache Hit、Miss 与 Revalidation

- Hit：缓存对象可用且满足新鲜度/策略要求，直接返回。
- Miss：本地无对象，需要向上游获取。
- Revalidation：已有对象但需要向源站验证，可能通过 304 复用实体。
- Bypass：按策略绕过缓存，不存储或不复用。
- Stale：对象已过期；是否可返回取决于指令和策略。

### 7.2 缓存击穿与请求合并

热点对象过期后，大量请求同时回源，可能形成缓存击穿。

常见手段：
- Request Coalescing / Singleflight：同一缓存键只允许一个请求回源，其余等待或复用结果。
- 软过期与后台刷新。
- stale-while-revalidate。
- 热点预热。
- 上游并发限制和回源排队保护。

请求合并需要定义超时、失败传播、取消语义和不同租户隔离，不能让一个慢回源无限阻塞所有等待者。

### 7.3 Range 请求与分片缓存

Range 请求允许客户端请求资源的一部分，常见于大文件下载、视频拖动和断点续传。

相关字段：
- `Range: bytes=...`
- `Content-Range`
- `Accept-Ranges`
- `206 Partial Content`
- `416 Range Not Satisfiable`

CDN 需要明确：
- 是否缓存完整对象后切片响应。
- 是否缓存部分对象。
- 多个 Range 是否合并。
- 源站不支持 Range 时如何处理。
- Range 与压缩、内容编码、ETag 的一致性。

不能把不同 Range 响应当成完整对象直接缓存，也不能忽略 Content-Range 语义。

### 7.4 压缩与内容协商

`Accept-Encoding` 与 `Content-Encoding` 影响响应表示。代理若压缩或解压缩内容，需要同步处理：
- Content-Length。
- Content-Encoding。
- ETag（表示发生变化时验证器可能需要调整）。
- Vary: Accept-Encoding。
- Range 与压缩表示之间的兼容性。

如果缓存键未区分编码变体，可能出现客户端收到不兼容内容的问题。

### 7.5 缓存刷新与失效

常见刷新方式：
- URL 精确刷新。
- 目录/前缀刷新。
- Tag/Surrogate-Key 类标签刷新（需产品或实现支持）。
- 版本化资源（文件名带 hash）。
- 短 TTL 与主动失效组合。

刷新系统应具备权限控制、任务幂等、速率限制、状态追踪、失败重试和结果验证。大范围刷新可能造成回源洪峰，应结合预热、限速和分批执行。

## 8. HTTP/2 在 CDN 与代理中的设计考量

### 8.1 客户端协议与回源协议解耦

客户端到 Edge 可以是 HTTP/2，Edge 到源站可以是 HTTP/1.1，也可以是 HTTP/2。协议选择需要考虑：
- 源站支持能力。
- 上游连接复用。
- TLS/ALPN。
- 代理实现成熟度。
- 请求体流式转发。
- 超时、重试与错误映射。
- 观测和排障能力。

不能认为客户端使用 HTTP/2 就意味着整条链路每一跳都使用 HTTP/2。

### 8.2 多路复用与慢请求

HTTP/2 多路复用降低连接数量，但一个 TCP 连接承载多个 Stream，也意味着连接级故障可能同时影响多个请求。

应关注：
- 单连接 Stream 并发上限。
- 慢 Stream 是否占用连接级流量控制窗口。
- 大响应是否挤占小请求发送机会。
- TCP 丢包对同连接所有 Stream 的影响。
- 连接级与流级超时、取消和资源释放。

可通过连接池建立多个 HTTP/2 连接分散风险，但这会增加连接和资源成本，不能简单地越多越好。

### 8.3 重试与幂等

代理重试必须考虑请求语义：
- GET、HEAD 通常具备安全/幂等语义，但仍需考虑业务实现。
- PUT、DELETE 在 HTTP 语义上具有幂等性，但业务副作用仍要核实。
- POST 默认不能假设幂等，除非业务有幂等键或明确协议。
- 请求体是否可重放、是否已发送到上游、是否收到部分响应，都会影响重试安全性。

重试策略应有总 deadline、次数上限、退避、抖动和重试预算，避免重试风暴。

## 9. 性能指标与排障方法

### 9.1 关键指标

| 层次 | 指标 | 诊断价值 |
|---|---|---|
| 客户端 | DNS、连接、TLS、TTFB、下载耗时 | 还原用户感知延迟 |
| HTTP | 状态码、请求速率、响应大小、协议版本 | 识别协议与业务异常 |
| 代理 | 上游连接耗时、排队时间、缓存状态、重试 | 区分代理内部与上游瓶颈 |
| 缓存 | 命中率、字节命中率、回源请求/带宽 | 判断缓存效率和源站压力 |
| 连接 | 活跃连接、复用率、建连失败、空闲连接 | 判断连接池和连接治理 |
| HTTP/2 | 活跃 Stream、RST_STREAM、GOAWAY、窗口阻塞 | 定位多路复用与流控问题 |
| 资源 | CPU、内存、FD、网络带宽、GC | 排除端系统瓶颈 |

缓存命中率与字节命中率含义不同：小对象命中很多不代表大流量被缓存；需要结合业务流量结构分析。

### 9.2 常见故障与排查路径

| 现象 | 可能原因 | 排查方向 |
|---|---|---|
| HTTP/2 请求延迟整体升高 | TCP 丢包、连接拥塞、连接级窗口受限 | RTT、重传、连接级流控、抓包 |
| 多个请求同时卡住 | 共用 TCP 连接丢包、连接级流控、代理阻塞 | 连接与 Stream 指标、GOAWAY、RST_STREAM |
| 缓存命中率突然下降 | Cache Key 变化、TTL 变化、刷新、源站首部变化 | 对比请求键、响应首部、缓存规则版本 |
| CDN 回源流量暴增 | 大面积过期、击穿、绕过缓存、变体碎片化 | Miss/Bypass、对象热度、请求合并 |
| 用户拿到错误压缩内容 | Vary/Cache Key/Content-Encoding 处理错误 | 请求 Accept-Encoding、响应头、缓存变体 |
| 代理出现 502/504 | 上游不可达、连接池耗尽、超时、源站过载 | 上游建连/首字节/整体耗时 |
| 刷新后源站被打满 | 刷新范围过大、缺少预热和回源限速 | 刷新任务、并发回源、热点对象 |
| 大文件 Range 下载异常 | Range/Content-Range/缓存分片处理错误 | 206/416、ETag、对象完整性 |

推荐排查步骤：
1. 明确客户端到 Edge、Edge 到 Parent、Parent 到 Origin 哪一段异常。
2. 对比 HTTP 版本、TLS 协商、连接复用和请求耗时分布。
3. 检查状态码、缓存状态、Cache Key、Vary 和 Cache-Control。
4. 分解代理耗时：排队、上游建连、TLS、首字节、响应传输。
5. 检查 HTTP/2 Stream 状态、连接级窗口和 TCP 重传。
6. 对照配置变更、刷新任务和流量变化，确定触发点。
7. 先限流/降级/保护源站，再逐步恢复并验证。

## 10. Linux 与常用工具实战

### 10.1 curl 查看协议协商

```bash
# 查看详细请求过程，包含 ALPN 协商信息
curl -v --http2 https://example.com/

# 强制 HTTP/1.1 做对照
curl -v --http1.1 https://example.com/

# 查看响应头
curl -sS -D - -o /dev/null https://example.com/
```

注意：curl 是否支持 HTTP/2 取决于构建时使用的 TLS/HTTP2 库，可用 `curl -V` 查看功能。

### 10.2 查看 TLS ALPN

```bash
openssl s_client -connect example.com:443 -servername example.com -alpn h2
```

观察服务端是否选择 `h2`。测试环境和生产环境可能存在不同的代理链路或 TLS 配置。

### 10.3 抓包

```bash
sudo tcpdump -i eth0 -nn -s 0 -w http-test.pcap host <server-ip> and port 443
```

HTTPS 抓包默认无法直接看到明文 HTTP/2 内容；需要在合法授权的测试环境中使用 TLS 会话密钥日志或在代理终止 TLS 的位置观测。不得把未解密的 TLS 报文误判为 HTTP/2 帧内容。

### 10.4 代理日志建议字段

建议记录：
- request_id / trace_id。
- client_ip（按隐私与合规要求处理）。
- host、path（敏感参数脱敏）。
- downstream_protocol、upstream_protocol。
- status_code、response_bytes。
- cache_status、cache_key_hash。
- upstream_addr、upstream_connect_time、upstream_header_time、upstream_response_time。
- total_request_time、retry_count。
- TLS version、ALPN、连接复用信息。

避免记录 Cookie、Authorization、完整敏感 Query 等凭证信息。

## 11. Go 服务实现与工程实践

Go 标准库 `net/http` 提供 HTTP 客户端和服务端能力。实践中需要理解：
- `http.Client` 与 `Transport` 应复用，不要每个请求创建一个全新 Transport。
- 配置连接池、空闲连接超时、TLS 握手超时、响应头超时和整体 deadline。
- 读取并关闭响应体，确保连接有机会复用。
- 请求取消应通过 Context 传播。
- 服务端设置合理的 ReadHeaderTimeout、IdleTimeout、MaxHeaderBytes 等。
- 反向代理要正确处理 hop-by-hop 首部、转发头和上游错误。
- 处理请求体时考虑大小限制、流式读写、背压和客户端断连。

示意代码：

```go
transport := &http.Transport{
    MaxIdleConns:          500,
    MaxIdleConnsPerHost:   100,
    MaxConnsPerHost:       200,
    IdleConnTimeout:       90 * time.Second,
    TLSHandshakeTimeout:   5 * time.Second,
    ResponseHeaderTimeout: 10 * time.Second,
}

client := &http.Client{
    Transport: transport,
    Timeout:   30 * time.Second,
}
```

这是参数配置示意，不是适用于所有生产环境的推荐值。应结合请求时延、上游容量、并发和连接复用率压测确定。

HTTP/2 支持取决于 Go 版本、Transport 配置、TLS/ALPN 和部署方式。需要通过日志或抓包确认实际协商协议，不应只根据代码推断。

## 12. 高频面试问题

### Q1：HTTP/1.1 Keep-Alive 解决了什么问题？

答题要点：复用 TCP 连接，减少握手和连接创建开销；但同一连接请求响应顺序、并发模型仍有局限，需要管理空闲超时、连接池和陈旧连接。

### Q2：HTTP/1.1 的队头阻塞是什么？

答题要点：Pipelining 下响应必须按请求顺序返回，前面慢请求会阻塞后续响应；浏览器常通过多个 TCP 连接缓解，但增加连接成本。

### Q3：HTTP/2 多路复用如何工作？

答题要点：将消息拆分成带 Stream ID 的二进制帧，多个 Stream 的帧可以在一个 TCP 连接中交错发送，接收端按 Stream ID 重组。

### Q4：HTTP/2 是否彻底解决了队头阻塞？

答题要点：解决了 HTTP/1.1 应用层单连接响应顺序阻塞，但底层 TCP 仍是有序字节流，一个 TCP 段丢失可能阻塞同连接后续数据。HTTP/3 基于 QUIC 的独立流减少跨流传输阻塞。

### Q5：HPACK 有什么作用？

答题要点：通过静态表、动态表和 Huffman 编码压缩首部，减少重复字段开销；动态表状态与连接相关，并需考虑敏感字段和资源限制。

### Q6：HTTP/2 流量控制和 TCP 流量控制有什么区别？

答题要点：HTTP/2 有 Stream 与 Connection 两级 DATA 流控；TCP 的 rwnd 保护接收端，cwnd 约束网络拥塞。多层约束共同决定实际发送。

### Q7：HTTP/2 是否必须使用 TLS？

答题要点：协议本身定义了 TLS 上的 h2 和明文 h2c；浏览器生态中的 HTTP/2 通常通过 HTTPS 与 ALPN 协商 h2。部署应以实际客户端和服务端支持为准。

### Q8：代理为什么不能原样转发所有 HTTP 首部？

答题要点：逐跳首部只对当前连接有效，Connection 指定的字段也需按逐跳处理；代理跨协议转发时要清理和重建首部，避免语义错误和安全问题。

### Q9：no-cache 与 no-store 有什么区别？

答题要点：no-cache 允许存储但复用前必须验证；no-store 要求缓存不要存储响应。private 限制共享缓存存储，s-maxage 专门控制共享缓存新鲜度。

### Q10：Vary 为什么重要？

答题要点：表示响应受哪些请求首部维度影响，缓存必须区分相应变体。遗漏 Vary 或缓存键维度可能导致返回错误编码或错误内容。

### Q11：CDN 缓存命中率高，为什么回源带宽仍可能很高？

答题要点：请求命中率与字节命中率不同；大文件可能未命中，热点过期、Range、缓存绕过、Key 碎片化或刷新也会增加回源。

### Q12：HTTP/2 为什么可能让多个请求一起变慢？

答题要点：多个 Stream 共享一个 TCP 连接，TCP 丢包会阻塞后续字节交付；连接级流量控制窗口耗尽、慢 Stream 或代理资源竞争也会影响同连接其他请求。

### Q13：代理重试为什么可能造成故障放大？

答题要点：上游已收到请求但响应丢失时，重试可能重复执行；大量重试会放大源站负载。需要幂等判断、deadline、退避、抖动和重试预算。

### Q14：Go HTTP 客户端如何提高连接复用效率？

答题要点：复用 Client/Transport，合理配置连接池和超时；完整读取并关闭响应体；使用 Context 取消；观察实际协议协商和连接复用情况。

## 13. 故障场景演练

### 场景一：升级 HTTP/2 后，部分用户请求延迟反而升高

分析框架：
1. 对比升级前后的 HTTP 版本、连接数、请求并发和 RTT。
2. 检查 TCP 丢包与重传是否造成同连接多个 Stream 阻塞。
3. 检查 HTTP/2 连接级/流级窗口、最大并发 Stream 和优先级策略。
4. 检查代理实现、上游协议、连接池与慢请求。
5. 按地域、运营商、客户端版本分组验证，保留 HTTP/1.1 对照组。

### 场景二：CDN 缓存命中率突然下降，源站流量翻倍

分析框架：
1. 对比 Cache Key 规则、Query 处理、Vary、Cookie 和 Host 变化。
2. 检查 TTL、Cache-Control、s-maxage 和源站响应首部。
3. 检查是否发生大面积刷新、预热或配置发布。
4. 区分 Miss、Bypass、Expired、Revalidated 等缓存状态。
5. 对热点 Key 做请求合并、回源限速和必要的缓存恢复。

### 场景三：HTTP/2 下某个大文件下载拖慢同连接小请求

分析框架：
1. 判断是 TCP 层丢包、连接级流控还是应用调度问题。
2. 检查 DATA 帧发送、Stream/Connection WINDOW_UPDATE。
3. 检查代理的写队列、缓冲策略和优先级实现。
4. 对比多个 HTTP/2 连接与单连接实验。
5. 评估连接隔离、并发上限、响应分片和 HTTP/3 的适用性。

### 场景四：代理偶发 502，源站日志却没有对应请求

分析框架：
1. 区分代理连接源站失败、TLS 握手失败、连接池失效和请求未到达源站。
2. 检查 upstream connect time、TLS 错误、DNS、连接复用与超时。
3. 检查代理与源站之间的网络、FD 和端口资源。
4. 用 request_id 串联代理、负载均衡和源站日志。
5. 不要在未确认幂等性前简单增加重试。

## 14. 实验与动手练习

### 实验 A：比较 HTTP/1.1 与 HTTP/2

1. 选择支持 HTTP/2 的测试站点或自建服务。
2. 使用 curl 分别指定 `--http1.1` 和 `--http2`。
3. 对比协议协商、连接复用、请求耗时和资源并发。
4. 在低 RTT 与高 RTT 条件下重复测试。
5. 说明为什么单次请求不一定能体现 HTTP/2 的优势。

### 实验 B：观察 ALPN

1. 使用 `curl -V` 检查本地 HTTP/2 支持。
2. 使用 `openssl s_client -alpn h2` 观察协商结果。
3. 对比支持 h2 与只支持 http/1.1 的服务端。
4. 记录 TLS 握手、ALPN 和最终应用协议。

### 实验 C：理解缓存语义

构造一个测试源站，依次返回：
- `Cache-Control: public, max-age=30`
- `Cache-Control: public, s-maxage=120`
- `Cache-Control: no-cache`
- `Cache-Control: no-store`
- `ETag` 与条件请求支持

观察浏览器或代理的缓存行为，记录 Age、304、请求验证头和回源次数。

### 实验 D：构造 Vary 变体

1. 源站根据 Accept-Encoding 返回不同表示。
2. 配置 `Vary: Accept-Encoding`。
3. 分别使用 gzip、br、identity 请求。
4. 检查缓存是否正确区分表示。
5. 移除 Vary 做对照，理解错误缓存风险（仅在自有测试环境）。

### 实验 E：Go 连接池

1. 用 Go 编写并发 HTTP 客户端。
2. 对比每次创建 Transport 与复用 Transport。
3. 记录 TCP 建连次数、活跃连接、吞吐、延迟和 FD。
4. 调整 MaxIdleConnsPerHost、MaxConnsPerHost 和 IdleConnTimeout。
5. 找到吞吐、延迟、连接资源之间的平衡点。

## 15. 课后自测与验收标准

- [ ] 能画出 HTTP/1.1 请求响应报文结构，并说明消息体边界。
- [ ] 能解释 Keep-Alive、Pipelining 和 HTTP/1.1 队头阻塞。
- [ ] 能说明 HTTP/2 Frame、Stream、Multiplexing 与 HPACK。
- [ ] 能解释 HTTP/2 为什么仍有 TCP 层队头阻塞。
- [ ] 能区分 HTTP/2 流量控制与 TCP rwnd/cwnd。
- [ ] 能说明 HTTP/1.1 与 HTTP/2 的连接建立和 ALPN 协商。
- [ ] 能区分正向代理、反向代理和 CDN Edge 的职责。
- [ ] 能解释 hop-by-hop 与 end-to-end 首部。
- [ ] 能区分 no-cache、no-store、private、s-maxage。
- [ ] 能解释 ETag、Last-Modified、条件请求、304 和 Vary。
- [ ] 能设计 Cache Key、Range 缓存与刷新保护策略。
- [ ] 能使用 curl、openssl、tcpdump 验证协议与链路。
- [ ] 能给出 CDN 缓存命中下降、回源暴增和 HTTP/2 延迟升高的排查方案。

**验收要求：** 5 分钟讲清 HTTP/1.1 到 HTTP/2 的演进；10 分钟画出 CDN 代理缓存链路；能独立解释一次缓存错误命中或回源流量暴增的定位过程。

## 16. 规范与延伸阅读

- RFC 9110：HTTP Semantics。
- RFC 9111：HTTP Caching。
- RFC 9112：HTTP/1.1。
- RFC 9113：HTTP/2。
- RFC 7541：HPACK: Header Compression for HTTP/2。
- RFC 9218：Extensible Prioritization Scheme for HTTP。
- RFC 9114：HTTP/3，可作为下一课拓展。
- RFC 8446：TLS 1.3，理解 TLS 与 ALPN 的基础。
- Go 官方文档：`net/http`、`http.Transport`、`httputil.ReverseProxy`。

---

## 本课核心结论

1. HTTP/1.1 Keep-Alive 复用连接，但 Pipelining 存在应用层顺序阻塞。
2. HTTP/2 通过二进制分帧和多路复用提升单连接并发，但 TCP 层队头阻塞仍然存在。
3. HTTP/2 流控、TCP 流控和拥塞控制分属不同层次，必须区分。
4. 代理是协议语义的参与者，不是无脑转发器；逐跳首部、重试和连接池都需要正确治理。
5. CDN 缓存的核心是正确的缓存键、新鲜度、验证、变体、安全隔离和回源保护。
