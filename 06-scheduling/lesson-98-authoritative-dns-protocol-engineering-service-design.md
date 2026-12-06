# 第九十八课：GSLB 调度系统的 DNS 协议工程与权威解析服务设计

> **课程定位：**资深 Go 后端 / DNS / CDN 调度系统设计。承接第 79～97 课。本课聚焦权威 DNS 服务的数据面协议工程：如何正确解析 DNS 报文、生成权威响应、管理 UDP/TCP 与 EDNS 行为、发布区域数据，并在高 QPS、热点域名和故障场景下保持正确性与可用性。

## 1. 职责边界：权威 DNS 服务不等于 GSLB 策略引擎

权威 DNS 服务的核心职责是接收符合协议的 DNS 查询，根据已发布的 zone/record 与调度决策快照，返回合法、可验证、延迟可控的 DNS 响应。GSLB 策略引擎负责候选集、健康、容量、网络质量和策略计算；权威 DNS 数据面不应在每个查询上同步调用供应商 API、探测系统或数据库。

建议分层：

~~~text
                 控制面
策略 / 健康 / 容量 / 网络观测
          |
          v
策略编译与调度快照构建
          | 版本化、校验、原子发布
          v
      权威数据快照
          |
          v
客户端 -> UDP/TCP DNS Listener -> 报文校验与解析
                              -> Zone / Record 查找
                              -> 调度决策快照
                              -> 响应构造与发送
~~~

必须区分：
- **Authoritative DNS：**对所托管 zone 的数据给出权威回答。
- **Recursive Resolver：**代表客户端递归查询其他 DNS 服务器，并维护缓存。
- **GSLB Policy Engine：**根据业务上下文与运行状态计算目标答案或候选集合。
- **DNS Publisher：**将已校验的 zone 与策略快照发布到权威数据面。

权威服务通常不负责替客户端递归解析任意域名。若产品同时提供递归服务，必须使用独立的安全边界、缓存和资源池，避免开放递归造成 DNS 放大与滥用风险。

## 2. DNS 报文结构与协议正确性

DNS 消息由 Header、Question、Answer、Authority、Additional 五部分构成。Header 中的 ID、QR、Opcode、AA、TC、RD、RA、RCODE 和计数器具有明确语义；权威服务器不能把递归解析器的标志位逻辑照搬过来。

### 2.1 Header 与响应标志

| 字段 | 权威服务处理要点 |
|---|---|
| ID | 响应关联查询；UDP 查询响应必须匹配请求 ID |
| QR | 查询为 0，响应为 1 |
| Opcode | 普通查询通常为 QUERY；不支持的操作码按协议返回相应错误 |
| AA | 对所托管 zone 的权威回答设置；不能对非权威数据伪造权威性 |
| TC | 响应因传输报文长度限制被截断时设置 |
| RD | 表示请求方希望递归；权威服务不因 RD=1 就承担递归查询 |
| RA | 表示服务器是否提供递归能力；纯权威服务通常不宣告递归可用 |
| RCODE | 正确区分 NOERROR、FORMERR、SERVFAIL、NXDOMAIN、NOTIMP、REFUSED 等 |

AA 的含义取决于回答是否来自权威 zone；不能简单地对所有响应无条件置位。NXDOMAIN 表示名称不存在；NOERROR/NODATA 表示名称存在但所请求类型没有记录；两者的负缓存语义不同。

### 2.2 Question 与名称编码

DNS Name 采用标签编码，线上报文不是简单的 UTF-8 字符串。解析时必须处理：
- 标签长度限制：单个 label 最长 63 octets，完整 wire-format 名称最长 255 octets（包含长度字节和根标签）。
- 压缩指针：指针偏移必须位于报文范围内；解析器必须防止越界、循环指针和恶意递归链。
- 大小写：DNS 名称比较不区分 ASCII 字母大小写，但响应可以保留规范化后的展示形式。
- 根域名：wire format 以零长度根标签结束。
- QTYPE/QCLASS：不能把未知类型误解析成 A 或 AAAA。

不要通过字符串切分、正则表达式或自制不完整解析器处理不可信 DNS 报文。优先使用经过维护、经过协议测试的 DNS 库，并在业务层限制报文大小、解析复杂度和资源消耗。

### 2.3 RCODE 与业务语义

| 场景 | 常见响应 | 注意事项 |
|---|---|---|
| 报文格式非法 | FORMERR | 不能把所有解析错误都伪装成 NXDOMAIN |
| zone 内名称不存在 | NXDOMAIN | 负缓存需要 SOA 等权威信息 |
| 名称存在但类型不存在 | NOERROR，Answer 为空 | 与 NXDOMAIN 不同 |
| 服务内部暂时不可用 | SERVFAIL | 不应把内部故障误报成名称不存在 |
| 操作码不支持 | NOTIMP | 明确协议能力边界 |
| 策略或访问规则拒绝 | REFUSED | 不泄漏内部租户或策略信息 |

对同一名称，A 与 AAAA 查询可能得到不同结果；空 AAAA 回答不意味着名称不存在。CNAME 存在时还要遵循 CNAME 与其他数据共存限制及查询类型相关语义，不能任意拼接记录。

## 3. UDP、TCP 与报文尺寸治理

### 3.1 UDP 是常见入口，但不是唯一传输

DNS over UDP 适合低开销查询，但响应可能丢失、乱序或被路径 MTU 限制。权威服务器必须同时理解 DNS over TCP；TCP 并非只用于 zone transfer。客户端可能在 UDP 响应截断、响应尺寸或网络策略要求下回退 TCP。

### 3.2 TC 与 TCP fallback

当响应无法在协商的 UDP 尺寸内完整放入时，服务器应按协议构造截断响应并设置 TC，不能静默丢弃尾部字节后仍声称响应完整。客户端收到 TC 后通常会尝试 TCP，但具体行为取决于解析器实现与网络条件。

TCP 服务需要处理连接建立、长度前缀、半关闭、读写超时、连接复用和慢客户端。DNS over TCP 每条消息前有 2-octet 长度字段；读取时必须先读完整长度字段，再按长度读取完整 DNS 消息。不能假设一次 Read 就能得到一个完整 DNS 报文。

### 3.3 EDNS(0) 与 UDP payload size

EDNS(0) 通过 OPT pseudo-RR 扩展 DNS 的能力协商，例如声明 UDP payload size、传递扩展 RCODE 与 DNSSEC 相关标志。注意：
- OPT 不是普通 zone 记录，不应作为普通 Answer 数据发布。
- 请求方声明的 UDP payload size 是接收能力提示，不代表路径一定能无分片承载该尺寸。
- 实际响应大小还受网络 MTU、隧道、IPv6、路径设备和丢包率影响。
- 不应一味把 UDP 响应放大到理论上限；大 UDP 报文可能触发 IP 分片并降低可靠性。
- 未知 EDNS option 应按协议要求安全处理，不能让异常 option 导致解析器崩溃。

### 3.4 DNSSEC 与响应尺寸

DNSSEC 的 RRSIG、DNSKEY、DS 等记录会增加响应体积。权威服务必须正确发布签名数据和相关记录；不能为了减少报文而随意删掉验证所需的 RR。DNSSEC 验证通常由递归解析器完成，但权威数据面仍需确保签名、TTL、key rollover 和 zone 发布版本一致。

## 4. Zone 与记录模型：权威数据的生命周期

Zone 数据应具备明确的 owner name、type、class、TTL、RDATA、来源版本和发布版本。记录模型必须遵循类型语义，例如 A/AAAA 地址记录、CNAME 别名、NS 委派、SOA zone 元信息、TXT 文本和 SRV 服务定位记录。

### 4.1 Zone cut 与委派

父 zone 中的 NS 记录用于委派子 zone；子 zone 是独立权威区。权威服务需要正确处理 zone cut，避免将子区数据误当成父区普通数据。Glue 记录用于在特定委派场景中帮助解析权威服务器地址，其权威性和附加区语义不能与普通 Answer 混淆。

### 4.2 SOA 与负缓存

SOA 包含 MNAME、RNAME、SERIAL、REFRESH、RETRY、EXPIRE 和 MINIMUM 等字段。SOA SERIAL 用于 zone 版本比较与传送机制，不应被当成全局策略版本的唯一标识。

RFC 2308 定义负缓存语义：NXDOMAIN 和 NODATA 响应可以携带 SOA，递归解析器据此计算负缓存 TTL。权威服务必须确保 SOA 与 zone 版本一致，避免在 zone 已更新后继续发布错误的负缓存元数据。

### 4.3 TTL 的准确含义

TTL 是缓存有效期，不是权威服务承诺在 TTL 到期时主动通知客户端更新。降低当前记录 TTL 不能追溯改变递归解析器已经缓存的旧 TTL。不同记录、负缓存和委派链上的 TTL 也可能不同。

对于 GSLB，TTL 影响新解析请求的更新速度，但并不等同于真实用户流量迁移时间；客户端缓存、连接复用和应用连接池仍会延长旧路径的流量残留。

## 5. 权威数据发布：快照、原子切换与回滚

权威 DNS 查询热路径应读取不可变或只读快照，避免每次请求访问数据库。推荐发布流程：

1. 控制面生成候选 zone/record 与调度策略快照。
2. 校验 zone 语法、记录冲突、委派、CNAME 约束、TTL、签名和版本依赖。
3. 执行差异审查、必要的离线查询回放和影子评估。
4. 将完整快照分发到权威节点并校验内容哈希。
5. 节点预加载并完成本地校验，确认资源和索引准备就绪。
6. 通过原子指针或等价机制切换活动快照。
7. 回报激活版本、时间和节点状态；未确认节点继续服务旧快照或进入明确降级。
8. 回滚发布一个新的受控版本，而不是原地修改运行中数据。

### 5.1 快照原子性

同一查询处理过程必须使用同一版本的 zone 与策略快照，不能在解析名称后切换版本、构造 Answer 时又读取另一版本的策略。可将相关数据封装为不可变 RuntimeSnapshot，通过原子指针发布；更新者构造新对象，校验完成后一次性激活。

多节点发布还要处理版本落后、重复事件、乱序事件、节点重启、分发中断和回滚。激活确认必须包含版本号与内容摘要，不能只报告“收到配置”。

### 5.2 Zone transfer 边界

AXFR/IXFR 是权威 DNS zone transfer 机制，通常用于主从权威数据同步。它与 GSLB 运行时快照分发不是同一件事。若实现 AXFR/IXFR，必须限制来源、认证传输、校验 serial 和完整性，并防止未授权 zone 枚举。不要将 zone transfer 暴露给任意客户端。

## 6. 查询路径：低延迟、有限资源和确定性

典型查询路径：

~~~text
Read datagram / TCP frame
        |
        v
Bounded parse + validation
        |
        v
Normalize QNAME / QTYPE / client context
        |
        v
Zone lookup + delegation / record semantics
        |
        v
Read one RuntimeSnapshot
        |
        v
Apply bounded GSLB decision
        |
        v
Construct authoritative response
        |
        v
Size / TC / EDNS / DNSSEC checks
        |
        v
Write response + low-cost telemetry
~~~

性能关键点：
- 使用有界报文缓冲与解析路径，避免不可信输入触发大额分配。
- 对 QNAME 规范化和 zone 查找采用适合读多写少的索引结构。
- 不在查询热路径执行网络 I/O、数据库查询、锁竞争严重的全局操作或同步日志落盘。
- 为查询处理设置 CPU、内存和时间预算；复杂策略不应使单个请求占用无界资源。
- 尽量减少每查询分配，但不要以不安全的零拷贝或复用方式引入数据竞争和响应污染。
- 对异常 QTYPE、超长名称、畸形压缩指针和异常 EDNS option 做快速拒绝。

## 7. 热点域名与缓存：权威服务也需要过载治理

热点域名会让查询集中到少量 zone/record，常见于直播活动、热门下载、软件更新和重大事件。保护措施包括：
- 热点域名与普通域名分级容量预算，避免单租户或单域名耗尽服务资源。
- 只读快照和本地缓存，避免热点查询放大到数据库。
- 对重复、畸形和明显滥用查询做速率控制，但避免将合法递归解析器误判为攻击源。
- 基于来源网络、QNAME、QTYPE、响应码和流量特征做异常检测；注意 NAT 与大型递归解析器会聚合大量用户。
- 对查询日志采样或异步化，禁止同步写日志成为尾延迟瓶颈。
- 通过 anycast、多地域权威节点和容量隔离提升抗故障能力，但要评估路由收敛、运营商路径和地域故障相关性。

权威 DNS 通常不应通过降低 TTL 来解决权威服务过载；TTL 由缓存行为和业务收敛目标共同决定。对于权威服务自身的容量保护，优先考虑横向扩展、缓存友好的答案、流量清洗、速率限制和过载降级。

## 8. Go 实现边界：协议库、并发模型和生命周期

Go 服务可采用独立 UDP 与 TCP listener，使用经过维护的 DNS 协议库处理 wire-format 解析和打包。业务层只负责 zone/record 查找、快照读取、调度决策和策略响应。

示例展示不可变快照的原子读取，不是完整 DNS 服务器：

~~~go
package authority

import (
    "errors"
    "sync/atomic"
)

type RuntimeSnapshot struct {
    Version string
    // ZoneIndex 与 PolicyView 在发布后只读。
    ZoneIndex *ZoneIndex
    PolicyView *PolicyView
}

type SnapshotStore struct {
    current atomic.Pointer[RuntimeSnapshot]
}

func (s *SnapshotStore) Load() (*RuntimeSnapshot, error) {
    snapshot := s.current.Load()
    if snapshot == nil {
        return nil, errors.New("runtime snapshot not initialized")
    }
    return snapshot, nil
}

func (s *SnapshotStore) Activate(next *RuntimeSnapshot) error {
    if next == nil || next.ZoneIndex == nil || next.PolicyView == nil || next.Version == "" {
        return errors.New("invalid runtime snapshot")
    }
    // 调用方必须保证 next 及其引用对象在发布后不可变。
    s.current.Store(next)
    return nil
}
~~~

注意事项：
- `atomic.Pointer` 只保证指针发布/读取的并发语义，不会自动让被引用的 map、slice 或对象变成不可变。
- 构造快照时完成深拷贝、索引构建和校验；发布后禁止原地修改其内部对象。
- 查询处理函数开始时只 Load 一次快照，并在整个请求中使用同一指针。
- 关闭流程要停止接收新连接、设置 deadline、等待有限时间内的 handler 退出，再释放资源。
- UDP listener 的并发模型要控制 goroutine 与缓冲区上限；TCP 连接必须限制空闲时间、单连接查询速率和最大并发连接。
- 不要用 `sync.Pool` 保存跨请求可变状态，除非能证明归还前完全清理且不存在引用逃逸。

## 9. 可观测性：协议层、服务层与业务层分开

| 指标 | 维度 | 目的 |
|---|---|---|
| dns_queries_total | transport、opcode、qtype | 查询规模与类型分布 |
| dns_responses_total | rcode、aa、tc | 响应语义与错误分布 |
| dns_query_duration_seconds | transport、qtype、rcode | 查询延迟 |
| dns_udp_truncated_total | qtype、response_size_bucket | UDP 截断情况 |
| dns_tcp_fallback_total | 受控来源或聚合维度 | TCP 回退趋势 |
| dns_parse_errors_total | error_class | 畸形报文与解析失败 |
| dns_snapshot_version | node、version | 节点激活版本 |
| dns_snapshot_age_seconds | node | 运行快照时效 |
| dns_zone_lookup_errors_total | error_class | zone/索引异常 |
| dns_overload_rejections_total | reason | 过载保护行为 |
| dns_response_size_bytes | transport、qtype | 报文尺寸分布 |

不要把完整 QNAME、用户 IP、租户 ID 或请求 ID 无约束地作为 Prometheus 标签。可通过采样日志、脱敏追踪或专门分析存储做高维排障。

需要分别观测：协议处理成功率、权威答案正确率、快照发布收敛、递归缓存后的真实新连接分布，以及最终请求/字节流量分布。DNS 服务返回 NOERROR 不代表业务内容可访问。

## 10. 安全边界与滥用防护

权威 DNS 服务需防范 DNS amplification、随机子域名攻击、NXDOMAIN flood、反射流量、畸形压缩指针、资源耗尽、未授权 zone transfer 和配置投毒。

核心控制：
- 仅对托管 zone 提供权威回答，不开放任意递归。
- 对 UDP 响应大小、EDNS 行为和异常流量设置合理护栏；必要时采用响应速率限制（RRL）等机制，并评估误伤风险。
- 对 AXFR/IXFR 做 ACL、认证和审计。
- 对控制面发布做身份鉴权、签名/摘要校验、版本回滚和审批。
- 对随机 QNAME、异常 QTYPE、异常来源和 NXDOMAIN 比例建立检测。
- 对 DNSSEC 密钥、签名流程和密钥轮换建立专门生命周期管理。
- 在多租户环境中隔离 zone、操作权限、查询统计和审计数据。

RRL、源地址校验和 anycast 等措施有各自适用边界，不能单独视为 DDoS 防护的充分条件。应结合上游清洗、网络容量、运营商协作和应急预案。

## 11. 测试矩阵：协议一致性比 happy path 更重要

| 场景 | 输入/故障 | 验证目标 |
|---|---|---|
| 基础查询 | A、AAAA、CNAME、TXT | Answer、AA、TTL 和 RCODE 正确 |
| NXDOMAIN/NODATA | 不存在名称与不存在类型 | 两种语义和负缓存 SOA 正确 |
| 大响应 | 多记录、DNSSEC RRset | TC、EDNS 与 TCP fallback 正确 |
| TCP 分帧 | 长度字段或 DNS body 分多次到达 | 完整读取，不依赖单次 Read |
| 压缩指针异常 | 越界、循环、非法偏移 | 有界失败，不 panic 或死循环 |
| EDNS 异常 | 重复 OPT、未知 option、异常长度 | 协议处理正确且资源有界 |
| zone 委派 | zone cut、glue、子区数据 | 权威边界与附加区语义正确 |
| 快照切换 | 查询期间激活新版本 | 单个查询只观察一个版本 |
| 发布乱序 | 旧版本事件晚到 | 不回退到过期快照 |
| 热点域名 | 单 QNAME 高并发 | 尾延迟受控，普通租户不被饿死 |
| 过载 | goroutine、连接或队列逼近上限 | 有界拒绝与恢复行为正确 |
| DNSSEC | 签名过期、key rollover、记录不一致 | 发布校验阻止错误快照 |
| 安全攻击 | NXDOMAIN flood、随机子域名、放大请求 | 检测与限流有效 |
| 网络故障 | UDP 丢包、TCP 建连失败 | 客户端重试与服务降级符合预期 |

## 12. 面试设计题

**题目：**设计一套面向全球 CDN 的权威 DNS 服务，峰值查询量达到百万 QPS 级别，托管数百万域名，支持 GSLB 动态答案、DNSSEC、IPv4/IPv6、UDP/TCP、灰度发布和多地域容灾。控制面可能短时不可用，某些热点域名流量突增。

回答应覆盖：
1. 权威服务与递归解析器、GSLB 策略引擎的职责边界。
2. DNS 报文解析、压缩指针、EDNS、TC 和 TCP fallback。
3. Zone 数据模型、委派、SOA、负缓存与 TTL。
4. 不可变快照、版本一致性、原子发布和回滚。
5. 百万 QPS 下的 UDP/TCP 并发、内存分配、热点与过载保护。
6. DNSSEC 发布、密钥轮换和大响应治理。
7. 控制面不可用时的数据面自治与快照陈旧策略。
8. 多地域部署、anycast、故障隔离和恢复验证。
9. 协议正确率、业务可用性与真实流量迁移如何分别观测。

## 13. 设计验收清单

- [ ] 权威服务不意外承担开放递归。
- [ ] DNS Header、RCODE、AA、TC、RD、RA 语义正确。
- [ ] 名称标签、压缩指针、QTYPE/QCLASS 解析有界且经过协议测试。
- [ ] A/AAAA、CNAME、NXDOMAIN、NODATA、委派和 glue 语义正确。
- [ ] UDP 响应尺寸、EDNS、TC 与 TCP fallback 正确。
- [ ] TCP 使用长度前缀完整读取，并设置连接与读写预算。
- [ ] SOA、负缓存和 TTL 语义正确。
- [ ] DNSSEC 记录、签名与快照版本保持一致。
- [ ] 查询路径只读取单一版本的不可变快照。
- [ ] Zone 发布支持校验、摘要、原子激活、灰度和回滚。
- [ ] AXFR/IXFR 若启用，具备访问控制、认证和审计。
- [ ] 热点域名、随机子域名和过载场景有隔离与保护。
- [ ] 指标低基数，协议、快照和真实业务效果分别观测。
- [ ] 协议模糊测试、故障注入和多地域恢复演练已覆盖。

## 14. 本课结论

权威 DNS 是 GSLB 的在线协议数据面，不是简单的 UDP socket 加一张记录表。可靠实现必须同时满足 DNS 协议语义、传输行为、zone 生命周期、快照一致性、性能预算和安全边界。调度决策再聪明，如果响应报文不正确、发布版本不一致或热点查询拖垮服务，最终仍会表现为用户访问故障。

工程上应坚持：控制面异步构建和发布，数据面只读快照；协议解析使用成熟实现并严格限制资源；UDP/TCP、EDNS、TC、DNSSEC 与负缓存按标准处理；通过协议测试和真实流量观测证明服务正确性。