# 第九十九课：DNS 缓存体系与解析链路性能治理

> **课程定位：**在第 98 课权威 DNS 协议工程的基础上，进一步分析 DNS 答案在客户端、递归解析器和权威服务之间如何缓存、过期、刷新与失效。本课面向 CDN/GSLB 架构设计，不是 DNS 基础教程，也不把 DNS TTL 等同于 HTTP 对象缓存的 Cache-Control。

## 1. 学习目标与职责边界

完成本课后，应能够：

- 画出一次 DNS 查询经过的缓存层次，并明确每层缓存的所有者、键空间和失效机制。
- 准确解释正缓存、负缓存、CNAME 链、TTL 递减、Serve-Stale 的语义。
- 设计递归解析器缓存键，避免 ECS、DNSSEC、租户视图和策略差异导致错误复用。
- 分析 TTL 对权威查询 QPS、递归缓存命中率、故障收敛和真实业务流量迁移的影响。
- 识别热点域名、缓存击穿、随机子域名、NXDOMAIN flood 和缓存投毒风险。
- 建立可解释的缓存性能指标与故障测试矩阵。

**职责边界：**

| 组件 | 典型职责 | 不应混淆的职责 |
|---|---|---|
| Stub resolver / 应用 / OS | 发起查询；部分客户端或系统缓存结果 | 不负责替代递归解析器的完整缓存策略 |
| 递归解析器（Recursive Resolver） | 代表客户端递归查询；维护 RRset、负缓存、委派等缓存 | 不是权威数据的最终来源 |
| 权威 DNS（Authoritative DNS） | 对自己负责的 Zone 给出权威答案，提供 SOA/NS 等区域数据 | 通常不承担面向终端用户的递归缓存职责 |
| GSLB 策略与发布系统 | 生成、验证、发布地域/运营商/容量相关 DNS 答案 | 不直接控制外部递归解析器已经缓存的记录 |
| CDN Edge HTTP 缓存 | 缓存 HTTP 对象并依据 HTTP 缓存语义管理对象 | 与 DNS RRset 缓存不是同一缓存层 |

## 2. DNS 缓存层次与数据所有权

典型链路：

```text
Browser / Application
        |
        v
OS Stub Resolver / Local Cache
        |
        v
Recursive Resolver Cache
        |       (cache miss / refresh)
        v
Root -> TLD -> Authoritative DNS
                    |
                    v
               GSLB Answer
```

实际链路可能因 DoH/DoT、企业 DNS 转发器、运营商递归集群、容器 DNS、服务网格和应用内缓存而变化。不能假设每个请求都经过浏览器、OS 和公共递归 DNS 的全部层次。

### 2.1 缓存对象不是一个简单的域名字符串

递归解析器可能缓存：

- **正答案 RRset：**例如 A、AAAA、MX、TXT 等记录集合。
- **CNAME 及其目标解析结果：**CNAME 关系与目标名称的记录具有不同 owner name 和 TTL，链路上可能分别缓存。
- **负答案：**NXDOMAIN（名称不存在）或 NODATA（名称存在但没有所请求类型的记录）。
- **委派信息：**NS、Glue 等用于继续迭代查询的信息。
- **DNSSEC 相关材料：**例如 DNSKEY、DS、RRSIG 等，具体缓存与验证行为由解析器实现和协议规则决定。

缓存项需要携带来源、过期时间、记录类型、类、验证状态和适用视图等元数据。只用 `domain -> IP` 的 Map 无法表达完整 DNS 缓存语义。

### 2.2 不同缓存层的可控性

- 应用内缓存：应用开发者可能可以配置，但需确认运行时和语言库行为。
- OS 缓存：由操作系统服务和配置决定，应用通常不能精确控制其全局行为。
- 递归解析器缓存：由企业、运营商或公共 DNS 服务商控制；权威域名所有者无法远程清空。
- 权威服务：可以控制当前发布的 RRset 和 TTL，但不能撤销已经被外部解析器合法缓存的旧答案。

因此，权威 DNS 更新成功，只代表权威侧开始返回新数据；并不代表所有递归缓存、客户端缓存或已有连接立即切换。

## 3. 正缓存、负缓存与错误响应缓存

### 3.1 正缓存

正缓存通常以 RRset 为基本单位，而非只缓存单个 IP。一个 RRset 中的记录共享 TTL 语义。递归解析器从上游获得 TTL 后，缓存剩余有效时间，并在向客户端返回时按实现和协议要求呈现剩余 TTL。

需要注意：

- TTL 是缓存有效期建议/约束语义，不是业务连接的存活时间。
- 递归解析器缓存命中时，通常返回递减后的剩余 TTL，而不是每次重新返回权威记录的原始 TTL。
- 多条记录、CNAME 链和不同类型记录可能有不同 TTL。
- 客户端、操作系统和递归解析器可能有各自的上限、下限或实现策略；不能假设所有层都严格采用同一个 TTL。

### 3.2 负缓存：NXDOMAIN 与 NODATA

负缓存用于避免对不存在的名称或记录类型持续重复查询。RFC 2308 定义了 DNS 负缓存的基本语义：

- **NXDOMAIN：**被查询的名称不存在。
- **NODATA：**名称存在，但没有请求的 RR 类型。
- 负缓存信息通常与权威响应中的 SOA 记录相关，负缓存 TTL 按 RFC 2308 的规则从 SOA 字段计算，并受解析器策略约束。
- NXDOMAIN 与 NODATA 不能互相替代；前者针对名称存在性，后者针对名称下特定类型记录是否存在。

负缓存会影响发布变更。例如，某名称此前不存在，递归解析器已经缓存 NXDOMAIN；即使权威侧随后创建该记录，旧负缓存仍可能在其有效期内影响客户端。上线前应考虑名称预创建、负缓存 TTL 和验证窗口。

### 3.3 解析失败缓存：RFC 9520 与 SERVFAIL

SERVFAIL 表示服务器无法处理查询，不等同于 NXDOMAIN。还要区分“某一台上游服务器返回 SERVFAIL”和“递归解析器对该查询判定为解析失败”：若其他可用权威服务器仍返回有效数据、Referral 或明确的不存在结果，递归过程并不一定构成整体解析失败。

RFC 9520（2023）更新 RFC 2308、RFC 4035 和 RFC 4697，要求递归解析器实现 **DNS resolution failure cache**：
- 当对某个查询的可用服务器均未提供有用响应数据时，递归解析器应缓存该解析失败；匹配到仍有效的失败缓存时，不应继续向上游重复发起对应查询。
- 解析失败缓存至少保留 1 秒，且不得超过 5 分钟；解析器可按失败类型采用不同缓存键与时长，并可使用线性或指数退避。
- 具体失败缓存键由实现决定。例如 DNSSEC 验证失败可能按 QNAME/QTYPE/QCLASS 缓存，而不可达的上游服务器可能按服务器地址缓存。
- 解析失败缓存需要有容量与资源保护，避免攻击者用大量不同失败查询耗尽内存。

这与 RFC 2308 的 NXDOMAIN/NODATA 负缓存不是同一机制，也不等于 RFC 8767 Serve-Stale：
- NXDOMAIN/NODATA 是有用的权威否定结果，负缓存 TTL 通常由 SOA 相关字段确定。
- Resolution failure cache 用于抑制无法完成解析时的重复上游查询；其缓存时长受 RFC 9520 的边界约束。
- Serve-Stale 是在刷新过期数据失败时，递归解析器按策略返回已有的过期数据；是否存在可用 stale RRset、是否满足触发条件，取决于缓存内容和解析器实现。

设计时应区分上游失败分类、失败缓存命中、stale 响应和最终返回给客户端的 RCODE；不要把单次上游 SERVFAIL 等同于 NXDOMAIN，也不要把所有失败都按 SOA 负缓存 TTL 处理。

## 4. TTL 语义、递减与 Serve-Stale

### 4.1 TTL 不是全链路统一倒计时

权威返回 TTL=300 秒，递归解析器在收到答案后开始自己的缓存计时。之后客户端可能再次缓存递归解析器返回的剩余 TTL；应用也可能有独立缓存策略。因此不同层的缓存到期时间并不一定完全同步。

降低权威记录 TTL，只影响递归解析器下一次获取到该记录时可采用的新 TTL，**不能追溯缩短已经缓存的旧 TTL**。变更前预先降低 TTL，必须至少提前覆盖旧 TTL 的传播窗口，并考虑外部解析器的最小 TTL 策略和客户端额外缓存。

### 4.2 TTL 取值是性能与收敛之间的权衡

TTL 较长：
- 提高递归缓存命中率，降低权威查询量和解析链路依赖。
- 降低权威服务承压与上游网络开销。
- 故障或策略变更后的旧答案可能保留更久。

TTL 较短：
- 让递归解析器更频繁地刷新，通常有利于新查询更快观察到权威侧变更。
- 增加上游查询 QPS、权威服务负载和网络依赖。
- 不保证客户端连接立即迁移，也不保证每个递归解析器严格按 TTL 到期瞬间刷新。

TTL 应按记录稳定性、故障承受能力、权威容量、解析器行为和业务连接复用特征共同设计，而不是简单地“越短越好”。

### 4.3 Serve-Stale

RFC 8767 描述递归解析器在特定刷新失败场景下提供过期 DNS 数据的机制。典型目标是在权威链路不可用时维持解析可用性。

关键边界：
- Serve-Stale 是递归解析器侧的行为，是否启用、何时触发、过期数据可保留多久由标准边界与解析器策略共同决定。
- 它可能提高解析可用性，但也可能让已摘除的故障 Edge 继续被新解析结果引用。
- 权威 DNS 无法要求所有外部递归解析器立即丢弃 stale 数据。
- GSLB 需要把 Serve-Stale 作为故障收敛的不确定因素，结合健康摘除、备用容量和业务层重试共同治理。

不要把 Serve-Stale 理解为权威 DNS 自己延长 TTL，也不要把它等同于 HTTP stale-while-revalidate。

## 5. 缓存键、隔离与 ECS

缓存键决定两个查询是否可以安全共享答案。简单使用 QNAME 作为 key 会产生严重正确性问题。

一个概念性缓存键可表达为：

```text
CacheKey = (
  QNAME, QTYPE, QCLASS,
  ViewOrPolicyScope,
  DNSSECRelevantFlags,
  ECSRelevantScope
)
```

这是设计模型，不是要求所有字段都以同样方式拼接为字符串。具体缓存分区应遵循协议语义和解析器实现。

### 5.1 QNAME / QTYPE / QCLASS

- 同一域名的 A、AAAA、MX 查询不是同一个缓存项。
- IN 等 QCLASS 必须纳入查询语义。
- 名称比较需遵循 DNS 名称大小写不敏感语义，同时保留规范化和展示形式的边界。
- CNAME 目标的缓存应以目标名称和目标 RR 类型独立管理。

### 5.2 DNSSEC 相关状态

DO（DNSSEC OK）位于 EDNS OPT 中，CD（Checking Disabled）位于 DNS Header 控制位。它们不是可以随意忽略的普通业务标签。解析器应根据 DNSSEC 验证与返回语义正确处理缓存数据、验证状态和响应组装；不能把验证失败或验证上下文不同的结果不加区分地共享。

### 5.3 ECS：客户端子网扩展

RFC 7871 定义 EDNS Client Subnet（ECS），允许递归解析器在查询中携带客户端网络前缀信息，使权威服务能够按客户端网络位置返回更贴近用户的答案。

ECS 的影响：
- 同一 QNAME/QTYPE 可能因客户端子网不同而得到不同答案。
- 缓存需要正确处理响应中的 source prefix、scope prefix 和适用范围，不能把一个子网的答案无条件复用到所有用户。
- ECS 会增加缓存分片数量，可能降低命中率并增加内存占用。
- ECS 暴露客户端网络信息，涉及隐私与数据最小化；应限制精度、范围和保留周期。
- ECS 未启用、被递归解析器裁剪或采用不同策略时，权威端不应假设一定能得到终端用户真实网段。

因此，GSLB 基于 ECS 做精细调度时，必须同时评估缓存正确性、隐私和缓存碎片化成本。

### 5.4 View / Tenant / Policy 隔离

企业 DNS、分地域视图、租户专属域名或 split-horizon DNS 可能对相同名称返回不同数据。缓存键或缓存分区必须包含足以区分答案作用域的上下文，避免跨租户、跨视图泄漏答案。

## 6. 热点、缓存击穿与恶意查询流量

### 6.1 热点域名

大规模活动或直播开播时，少量域名可能承载大量查询。递归解析器缓存命中可以显著降低权威 QPS；但 TTL 到期、解析器重启或缓存驱逐可能造成上游查询集中爆发。

治理措施：
- 权威服务容量按缓存失效后的 miss burst 而不只按平均 QPS 规划。
- 多地域、多可用区部署权威服务，并验证故障时的剩余容量。
- 通过监控区分正常热点与异常随机名称流量。
- 对发布变更做分批和容量预估，避免大量热门 RRset 同时失效。

### 6.2 缓存击穿与请求合并

递归解析器通常可以对同一缓存键的并发 miss 做查询合并（query coalescing），减少同一时刻重复向上游发起请求。该能力属于递归解析器实现，不应误写成权威 DNS 或 GSLB 必然提供的能力。

对于自建解析缓存：
- 同一 key 的并发刷新可做 singleflight / request coalescing。
- 刷新应有超时、并发上限和失败退避。
- 需要防止不同 key 的恶意高基数查询耗尽 Worker、连接和内存。
- 过期项是否允许 stale 返回必须遵循明确策略，不能把“刷新失败”自动等同于“永远返回旧值”。

### 6.3 随机子域名与 NXDOMAIN Flood

攻击者持续请求随机生成的子域名，会让负缓存不断产生新条目，并触发大量上游递归查询。可能导致：
- 缓存命中率下降、驱逐加剧。
- 权威 DNS 收到大量不存在名称查询。
- CPU、内存、网络和日志写入被高基数流量拖垮。

治理：
- 对查询速率、并发递归、单客户端/网段异常模式做分层限制。
- 负缓存容量与 TTL 设置要兼顾正常 NXDOMAIN 与内存上限。
- 对随机标签、异常 QNAME 熵、NXDOMAIN 比例和上游放大进行检测。
- 日志和指标避免直接将完整 QNAME 作为高基数标签；可采样、聚合或脱敏。

### 6.4 缓存投毒与数据完整性

缓存投毒的核心风险是未授权数据进入共享缓存。防护需要组合使用随机化查询 ID/源端口、严格匹配响应 Question 与请求上下文、限制接受的附加记录、DNSSEC 验证以及安全的传输和访问控制。不能把 DNSSEC 当作所有部署场景下唯一的防护措施，也不能把“开启 DNSSEC”表述成对所有缓存投毒风险的自动免疫。

## 7. TTL、缓存命中率与真实流量收敛

DNS 调度链路至少存在四个不同观察面：

1. **权威发布面：**新策略和 RRset 已经发布。
2. **递归解析面：**不同递归解析器逐步刷新并返回新答案。
3. **客户端解析面：**Stub、OS、应用等缓存逐步更新。
4. **业务连接面：**新连接使用新解析结果，旧连接逐步结束或被业务机制迁移。

DNS 答案变化不等于连接迁移。HTTP/1.1 Keep-Alive、HTTP/2 多路复用、HTTP/3/QUIC 连接可能在 DNS TTL 到期后继续使用既有连接。DNS TTL 不能强制关闭客户端连接。

### 7.1 收敛时间预算

可用以下分项帮助建立预算：

```text
T_observed =
  T_authoritative_publish
  + T_recursive_cache_residual
  + T_client_cache_residual
  + T_new_connection_adoption
  + T_business_traffic_drain
```

该式是分阶段预算模型，不是严格串行的数学上界。部分过程并行发生；缓存层可能重叠，Serve-Stale、最小 TTL、应用缓存和长连接会使实际尾部时间更长。应通过多地域、多运营商真实观测验证分布，而不是只用配置 TTL 推断收敛 SLA。

### 7.2 TTL 与权威 QPS 的粗略关系

在查询分布、缓存层级和解析器行为相对稳定的简化模型下，TTL 增大通常会降低递归解析器向权威侧发起的重复查询频率。但不能简单用“终端 QPS / TTL”精确计算权威 QPS，因为：
- 缓存键基数、不同 QTYPE、ECS 分区和负缓存会改变有效键数量。
- 多个递归集群拥有独立缓存，缓存冷启动和驱逐会增加 miss。
- 热点和长尾域名分布差异巨大。
- TTL 到期刷新、预取、请求合并和 Serve-Stale 会改变查询时序。

容量规划应基于递归上游查询实测、缓存命中率和缓存冷启动压测。

## 8. 缓存性能指标与可观测性

建议至少建立以下指标，并在定义中明确统计范围、分母和时间窗口：

| 指标 | 建议定义 | 诊断价值 |
|---|---|---|
| Cache Hit Ratio | 命中请求数 / 可计入缓存判定的请求数 | 观察整体缓存效率 |
| Miss QPS | 触发上游查询的请求速率 | 估算递归上游压力 |
| Upstream QPS | 实际发往上游 DNS 的查询速率 | 反映权威链路负载 |
| Negative Hit Ratio | 命中 NXDOMAIN/NODATA 负缓存的请求占比 | 发现负缓存收益或随机子域名影响 |
| Stale Answer Ratio | 返回过期答案的请求数 / 可计入响应请求数 | 观察 Serve-Stale 使用情况 |
| TTL Remaining | 返回答案时 TTL 剩余值的分布 | 观察缓存新鲜度与到期行为 |
| Cache Eviction | 单位时间驱逐条目数 | 发现容量不足或高基数压力 |
| Resolve Latency | 从请求进入解析器到响应发出的延迟分位数 | 识别缓存命中与递归 miss 的性能差异 |
| RCODE Distribution | 按 RCODE 统计响应比例 | 发现 NXDOMAIN、SERVFAIL 等异常 |
| Upstream Failure | 上游超时、拒绝、截断、验证失败等分类计数 | 定位解析链路故障 |

指标应按 resolver 集群、地域、上游目标、QTYPE、RCODE 等受控维度聚合。不要将完整 QNAME、用户 IP 或任意 ECS 前缀直接作为 Prometheus 标签，避免高基数与隐私风险。

单一全局 Hit Ratio 可能掩盖问题：热门域名命中率很高，但长尾或特定租户可能持续 miss。应结合分层采样、Top-N 热点分析和低基数分组。

## 9. 递归解析器缓存的 Go 设计示例

以下示例只展示缓存项和 TTL 过期判断，不实现 DNS 协议解析器，也不代表完整 RFC 兼容缓存。实际实现还需要 RRset、负缓存、DNSSEC、ECS、视图隔离、容量淘汰和并发刷新策略。

```go
package dnscache

import (
	"errors"
	"strings"
	"sync"
	"time"
)

type CacheKey struct {
	Name  string
	Type  uint16
	Class uint16
	View  string
	// ECS scope / DNSSEC validation context 等字段
	// 应按真实语义纳入键或缓存分区，而不是一律忽略。
}

type Entry struct {
	Wire          []byte
	ExpiresAt     time.Time
	StaleUntil    time.Time
	Negative      bool
	ValidationTag string
}

type Cache struct {
	mu      sync.RWMutex
	entries map[CacheKey]Entry
	maxSize int
}

var ErrMiss = errors.New("dns cache miss")
var ErrExpired = errors.New("dns cache entry expired")

func NormalizeName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return "."
	}
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return "."
	}
	return strings.ToLower(name) + "."
}

func (c *Cache) Get(key CacheKey, now time.Time) (Entry, error) {
	key.Name = NormalizeName(key.Name)

	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()

	if !ok {
		return Entry{}, ErrMiss
	}
	if now.Before(entry.ExpiresAt) {
		return entry, nil
	}
	// 过期数据是否可用，必须由明确的 Serve-Stale 策略决定。
	// 普通 Get 不自动返回 stale，避免把过期当作新鲜答案。
	return Entry{}, ErrExpired
}

func (c *Cache) Put(key CacheKey, entry Entry) error {
	key.Name = NormalizeName(key.Name)
	if key.Name == "" || len(entry.Wire) == 0 {
		return errors.New("invalid cache entry")
	}
	if c.maxSize <= 0 {
		return errors.New("cache capacity is not configured")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxSize {
		// 示例不实现淘汰算法；生产实现必须采用有界、可观测的策略。
		return errors.New("cache capacity reached")
	}
	entry.Wire = append([]byte(nil), entry.Wire...)
	c.entries[key] = entry
	return nil
}
```

代码审查要点：
- DNS 名称规范化必须遵循 DNS 名称语义；生产实现应正确处理转义标签和 wire format，不能仅依赖字符串小写。
- CacheKey 示例故意保留 View 字段；ECS scope、DNSSEC 验证上下文等需按实际答案语义设计。
- `Wire` 做防御性复制，避免调用方修改已缓存字节。
- `Get` 不自动返回 stale；Serve-Stale 应由独立策略判断触发条件、最大 stale age、错误类型和响应 TTL。
- 示例使用单把锁且没有淘汰、并发刷新和分片，不能据此推断百万 QPS 性能。生产实现应通过基准测试选择分片锁、读写优化、内存布局和淘汰策略。

## 10. 关键设计决策与常见误区

| 误区 | 正确判断 |
|---|---|
| 改了权威 TTL，旧缓存会立即缩短 | 不会；已缓存 TTL 不能被权威端追溯修改 |
| TTL 到期，所有客户端会立即重新查询 | 不一定；客户端缓存、解析器策略和连接复用都会影响 |
| NXDOMAIN 与 NODATA 一样 | 不同；一个表示名称不存在，一个表示名称存在但无该类型记录 |
| SERVFAIL 与解析失败缓存 | RFC 9520 要求递归解析器缓存解析失败（1 秒至 5 分钟）；单台上游 SERVFAIL 不一定构成整体解析失败 |
| Serve-Stale 是权威 DNS 的功能 | RFC 8767 讨论的是递归解析器提供过期答案的行为 |
| 只用 QNAME 做缓存键即可 | 还需考虑 QTYPE、QCLASS、视图、ECS、DNSSEC 等答案作用域 |
| ECS 越精确，调度越准确且没有代价 | ECS 会增加隐私暴露与缓存碎片化，且递归解析器可能裁剪 |
| DNS 切流完成就代表业务流量完成迁移 | 旧连接可能继续存在，必须独立观测连接和业务流量 |
| 缓存命中率越高越好 | 错误复用、过期答案或视图串用也可能造成“高命中率下的错误” |

## 11. 测试矩阵与故障演练

| 场景 | 验证点 | 预期结果 |
|---|---|---|
| 正缓存 TTL 递减 | 多次命中同一 RRset | 返回 TTL 按解析器语义递减，不重置为原始 TTL |
| TTL 到期刷新 | 缓存项到期后查询 | 触发刷新或按策略处理，不静默延长新鲜期 |
| NXDOMAIN 负缓存 | 查询不存在名称后创建记录 | 负缓存有效期内可能仍观察到旧 NXDOMAIN；到期后重新解析 |
| NODATA | 名称存在但无请求类型 | 不错误转换成 NXDOMAIN |
| CNAME 链 | CNAME 与目标 RRset 使用不同 TTL | 分别缓存和过期，链路更新行为可解释 |
| SERVFAIL / 上游超时 | 分别注入单台上游失败与所有上游均无有用响应 | 验证 RFC 9520 解析失败缓存（至少 1 秒且不超过 5 分钟）、失败缓存键、重试抑制和退避；若有可用 stale RRset，再单独验证 RFC 8767 行为 |
| Serve-Stale | 刷新上游不可用 | 仅在配置条件满足时返回 stale，并观测 stale age |
| ECS 隔离 | 不同子网查询相同名称 | 不跨不兼容 scope 复用答案 |
| View / Tenant 隔离 | 不同视图查询相同名称 | 不发生跨租户或跨视图答案泄漏 |
| DNSSEC DO/CD | 验证状态和查询标志变化 | 缓存与响应组装遵循验证语义 |
| 热点 TTL 同时到期 | 大量热门键过期 | 上游查询合并有效，权威服务不被瞬时击穿 |
| 随机子域名 | 大量高基数 NXDOMAIN | 内存、上游 QPS、日志和 CPU 保持在保护预算内 |
| 缓存驱逐 / 重启 | 清空部分缓存或冷启动 | 上游容量与恢复过程可控 |
| 权威变更与长连接 | 切换 DNS 答案 | 新连接逐步迁移；旧连接单独排空和观测 |

测试应区分协议正确性、递归缓存实现行为、权威服务容量和业务流量收敛，不能用单元测试通过替代真实递归解析器互操作或多运营商验证。

## 12. 面试设计题

**题目：**某大型直播业务在开播前需要将一个域名从故障 Edge 池切换到备用池。权威 DNS 已发布新答案，但部分用户仍访问旧 Edge，且权威查询 QPS 在切换窗口显著上升。请设计排查和治理方案。

回答至少覆盖：

1. 如何确认权威发布正确，分别检查 A/AAAA、CNAME、SOA、TTL 和不同权威节点的一致性？
2. 如何区分客户端缓存、企业/运营商递归缓存、Serve-Stale 和已有连接复用？
3. 如何解释 TTL 降低后旧缓存仍存在，以及负缓存对新建记录的影响？
4. 如何验证 ECS、视图和不同递归解析器是否造成答案差异？
5. 如何估算缓存失效造成的 miss burst，并保护权威 DNS？
6. 如何分别观测 DNS 新答案比例、新建连接分布、旧连接残留和真实业务流量？
7. 若旧 Edge 已不可用，如何结合业务重试、连接排空、备用池容量和递归缓存行为降低影响？

**高质量回答的核心：**不要把“权威 DNS 已更新”当作“全网用户已切换”。先按缓存层定位旧答案来源，再把 DNS 解析收敛与连接/业务流量收敛分开测量；同时保护权威容量，避免通过极端缩短 TTL 把故障演变成解析链路过载。

## 13. 课程验收清单

- [ ] 能画出客户端、递归解析器、权威 DNS 的缓存层次与所有权。
- [ ] 能准确区分正缓存、NXDOMAIN、NODATA、单台上游 SERVFAIL 与递归解析失败缓存。
- [ ] 能解释 TTL 递减、预先降 TTL 和无法追溯缩短旧缓存。
- [ ] 能说明 RFC 8767 Serve-Stale 的职责边界和可用性/新鲜度权衡。
- [ ] 能设计包含 QNAME/QTYPE/QCLASS、视图、ECS 和 DNSSEC 语义的缓存隔离方案。
- [ ] 能分析热点、缓存击穿、随机子域名和负缓存容量风险。
- [ ] 能建立命中率、miss/upstream QPS、stale ratio、TTL remaining 和解析延迟指标。
- [ ] 能将 DNS 答案收敛、新连接收敛和业务流量收敛分开评估。
- [ ] 能设计多地域、多运营商递归解析器验证和故障演练。

## 14. 参考规范

- RFC 1034 / RFC 1035：DNS 概念、实现与报文基础。
- RFC 2308：DNS 查询负缓存（NXDOMAIN / NODATA）。
- RFC 9520：DNS 解析失败缓存（Negative Caching of DNS Resolution Failures，更新 RFC 2308 / 4035 / 4697）。
- RFC 6891：EDNS(0)。
- RFC 7871：Client Subnet in DNS Queries（ECS）。
- RFC 8767：Serving Stale Data to Improve DNS Resiliency。
- RFC 4033 / RFC 4034 / RFC 4035：DNSSEC 基本概念、记录与验证协议。

阅读规范时，应区分协议要求、可选扩展和具体递归解析器的产品策略；不要把某个 resolver 的默认行为推广为所有 DNS 实现的通用规则。
