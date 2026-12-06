# 第一百课：DNS 调度的多运营商、多地域实测与解析质量评估

> **课程定位：**承接第 99 课 DNS 缓存体系，进一步解决 GSLB 在真实网络环境中的观测与评估问题。重点不是再讲一遍调度算法，而是建立从权威响应、递归解析结果、用户网络路径到真实业务体验的测量闭环。

## 1. 学习目标与问题边界

完成本课后，应能够：

- 设计覆盖多地域、多运营商、IPv4/IPv6、不同递归解析器的 DNS 测量体系。
- 区分权威 DNS 答案、递归解析器答案、终端实际解析结果和真实连接落点。
- 识别探测点偏差、样本偏差、缓存污染、NAT/Anycast 和 ECS 对测量的影响。
- 建立 DNS 解析质量、网络质量和业务体验分层指标。
- 通过统一时间窗口、请求关联和流量归因分析调度策略效果。
- 设计主动探测、被动观测、真实用户遥测和合成测试的组合方案。

**核心原则：**DNS 测量结果只能说明某个观测位置、某个解析链路、某个时间点看到的答案；不能直接等同于终端用户实际访问的 Edge，更不能直接等同于业务成功率。

## 2. 端到端测量对象与观测层次

一次用户访问至少涉及以下层次：

```text
User / Client
  |
  | DNS query (stub / DoH / DoT / OS resolver)
  v
Recursive Resolver
  |
  | cache hit or upstream recursion
  v
Authoritative DNS / GSLB
  |
  | A / AAAA / CNAME answer
  v
Client address selection & connection
  |
  | TCP / TLS / QUIC
  v
CDN Edge
  |
  v
HTTP response / playback / business outcome
```

需要分别观测：

| 层次 | 关键事实 | 典型数据来源 |
|---|---|---|
| 权威服务 | 实际收到的查询、返回的 RRset 和 RCODE | 权威 DNS 查询日志、服务指标 |
| 递归解析 | 递归侧缓存命中、上游刷新、Serve-Stale 等 | 自有 resolver 遥测、合作解析器数据 |
| 终端解析 | 用户设备实际得到的 A/AAAA/CNAME 结果 | SDK、浏览器遥测、客户端诊断 |
| 网络连接 | 实际连接的目标 IP、协议、握手与 RTT | 客户端、Edge、网络探测 |
| 业务结果 | HTTP 状态、首包、下载、播放和错误 | CDN 日志、业务埋点、RUM |

**重要限制：**权威 DNS 查询日志只包含到达权威服务的查询。递归缓存命中不会产生新的权威查询，因此权威日志不是终端 DNS 请求的完整样本。

## 3. 多地域、多运营商探测点设计

### 3.1 探测维度

探测点应覆盖多个独立维度，而不是只部署在少数云机房：

- 地域：核心城市、区域中心、边缘城市和跨境区域。
- 运营商：当地主要固网、移动网络、企业网络及可获得的其他接入网络。
- 地址族：IPv4 与 IPv6 分开测量。
- 接入方式：家庭宽带、移动蜂窝、企业出口、云主机和数据中心。
- 解析方式：运营商默认 DNS、企业 DNS、自建递归 DNS、公共 DNS、DoH/DoT。
- 终端环境：不同 OS、浏览器、容器运行环境和应用内 DNS 库。

不能把云厂商某个地域的探测节点视为该城市所有用户的代表。云网络出口、运营商互联和真实用户接入路径可能不同。

### 3.2 探测点分层

建议采用三层探测体系：

1. **固定合成探测点：**可控、长期在线、用于趋势对比和故障回归。
2. **运营商/网络边界探测点：**用于验证不同网络出口、递归解析器和互联路径。
3. **真实用户遥测（RUM）：**反映真实终端解析和连接行为，但需要隐私治理、采样和样本质量控制。

探测点必须记录自己的网络上下文：地域、ASN/运营商归属、出口类型、地址族、递归解析器身份（若可识别）、探测版本和采样时间。归属识别本身也可能不准确，应保留 Unknown，而不是强行分类。

### 3.3 探测覆盖率与代表性

覆盖率至少要回答：
- 目标地域/运营商组合中有多少被有效探测点覆盖？
- 每个组合有多少独立网络出口，而不是同一云网络内的多个容器？
- 探测点在线率、采样成功率和数据新鲜度如何？
- 真实用户流量中有多少能映射到已知运营商和地域？
- IPv6、移动网络和企业出口是否存在明显样本缺口？

一个城市有 10 个探测进程，不代表有 10 个独立网络样本。需要区分进程数、主机数、出口数和独立 ASN/接入网络数。

## 4. 递归解析器识别与缓存行为差异

### 4.1 为什么同一用户可能观察到不同 DNS 答案

常见原因：
- 用户配置了不同递归解析器。
- 递归解析器部署位置、Anycast 路由和出口位置不同。
- 不同递归解析器缓存了不同时间获取的 RRset。
- ECS 是否启用、前缀精度和 scope 处理不同。
- 不同解析器的 TTL 最小/最大值、预取和 Serve-Stale 策略可能不同；但解析失败缓存并非完全自由实现：RFC 9520 要求递归解析器缓存无法完成的 DNS 解析失败，缓存至少 1 秒且不得超过 5 分钟，失败缓存键和不同失败类别的具体处理可由实现定义。
- DoH/DoT 客户端绕过系统默认 DNS，使用应用指定解析器。

因此，不能只按用户 IP 推断递归解析器位置，也不能只通过权威日志中的源 IP 还原终端用户网络。

### 4.2 递归解析器身份识别

可用线索包括：
- 客户端配置的 resolver 地址（需要客户端授权采集）。
- 权威侧看到的递归查询源地址。
- 递归服务商公开的地址范围或 ASN 信息。
- ECS 中携带的客户端子网（如果存在且可信）。
- 客户端诊断上报的 DoH/DoT endpoint。

这些线索都存在局限：
- Anycast 地址的实际服务节点由路由决定，不等于固定地理位置。
- NAT、转发器和企业 DNS 会隐藏终端来源。
- ECS 可能缺失、被截断或被解析器改写。
- 权威侧源地址通常是递归出口，不是终端地址。

数据模型中应保留 `resolver_identity_confidence` 或 `resolver_identity_source`，不能把推断值伪装成确定事实。

### 4.3 缓存状态不可直接观测时的处理

外部递归解析器通常不会向权威 DNS 暴露完整缓存状态。可通过重复查询、TTL 剩余值、权威侧查询间隔和客户端采样推断部分行为，但不能仅凭 TTL 值断言解析器内部命中或刷新算法。

测量结果应区分：
- **Observed：**直接采集到的事实。
- **Inferred：**依据多条证据推断的行为。
- **Unknown：**缺少足够证据。

## 5. DNS 测量用例与采样方法

### 5.1 基础解析用例

每个探测点至少覆盖：
- A 与 AAAA 查询。
- CNAME 链完整解析。
- NXDOMAIN 与 NODATA 的区分。
- TTL 返回值和递减趋势。
- UDP 与 TCP 回退行为（在测试条件允许时）。
- DNSSEC 验证相关结果（按测试域和解析器能力选择）。
- 不同递归解析器之间的答案差异。
- 解析超时、SERVFAIL、REFUSED 和格式异常。
- 解析失败缓存命中及失败类别（若 resolver 提供遥测）；仅凭客户端收到 SERVFAIL 不能反推出递归器内部缓存键或是否命中失败缓存。

### 5.2 采样策略

采样不能只追求高频。对每个测量任务定义：
- 采样周期和随机抖动，避免所有探测点同时查询。
- 每个点的并发上限、超时和重试预算。
- 解析器、QNAME、QTYPE、ECS/视图上下文。
- 采样窗口、探测版本和配置版本。
- 失败样本保留策略，避免只记录成功答案造成幸存者偏差。

主动探测应使用受控域名和专用测试记录，避免对生产热点域名造成额外查询压力。探测频率需要纳入权威 DNS 容量预算。

### 5.3 冷缓存与热缓存实验

可使用独立测试名称或测试 Zone 构造冷缓存实验；不要通过频繁随机化生产用户域名制造无意义的 NXDOMAIN 流量。

- 热缓存实验：观察缓存命中情况下客户端解析延迟和 TTL 剩余值。
- 冷缓存实验：观察递归链路首次查询的延迟、上游查询和失败率。
- TTL 到期实验：观察到期刷新时延、并发请求合并和上游负载。
- 故障实验：在隔离环境模拟权威超时，观察 Serve-Stale 和失败响应策略。

需要记录测试前提；不同解析器的缓存状态不能仅凭一次查询确认。

## 6. DNS 答案质量指标

DNS 指标应与业务体验分开定义。

| 指标 | 定义建议 | 注意事项 |
|---|---|---|
| Resolve Success Rate | 成功获得可用 DNS 结果的请求占比 | 明确 NXDOMAIN 是否属于预期结果 |
| Resolve Latency | 客户端观察到的解析耗时分位数 | 分开报告缓存命中与递归 miss（若可识别） |
| RCODE Rate | 按 RCODE 分类的响应占比 | SERVFAIL、NXDOMAIN、REFUSED 不可合并 |
| Answer Freshness | 返回记录 TTL 剩余值或距发布版本的观测时间 | TTL 剩余值不等于权威版本新鲜度 |
| Answer Correctness | 返回 RRset 是否符合当前策略允许集合 | 需要知道策略版本和允许候选集 |
| Answer Diversity | 不同探测点/网络上下文返回答案的分布差异 | 多样性本身不一定是坏事 |
| Stale Answer Rate | 可识别的 stale 答案占比 | 外部解析器通常无法完整暴露该信息 |
| IPv6 Resolution Rate | AAAA 查询成功率与可用性 | 解析成功不代表 IPv6 连接可达 |

### 6.1 答案正确性不能只比较单个 IP

GSLB 可能返回多个 Edge 地址，或按地域/运营商采用不同候选集。判断正确性应基于当时生效的策略版本、用户网络上下文、健康状态和容量约束，验证答案是否属于当时允许的结果集合。

不要用“必须等于某一个固定 IP”作为通用断言，否则会误报合法的负载均衡结果。

### 6.2 解析延迟分位数

至少关注 p50、p90、p95、p99，并按地域、运营商、解析器和地址族分层。全局平均值容易掩盖某个运营商或 IPv6 路径的尾延迟恶化。

同时报告样本数、有效样本率和置信区间。低样本量的 p99 可能没有统计意义。

## 7. 从 DNS 答案到真实连接质量

DNS 结果只是客户端选择目标的输入。连接质量需要独立测量：

- 实际连接的目标 IP 与 DNS 返回集合是否匹配。
- TCP connect、TLS handshake、QUIC handshake 的耗时。
- 首包时间、HTTP 状态码、重试和连接失败率。
- 下载吞吐、首帧时间、卡顿率等业务指标。
- 连接复用、连接迁移和长连接残留。
- Edge 侧实际接入地域、运营商、节点和资源池。

### 7.1 目标 IP 与实际连接 IP 不一致

可能原因包括：
- 客户端从多条 A/AAAA 记录中选择了另一地址。
- Happy Eyeballs 在 IPv4/IPv6 间选择了不同路径。
- 应用或代理使用自定义 DNS、HTTP CONNECT 或连接池。
- CDN Anycast 地址在网络中被路由到不同 PoP。
- 中间代理、NAT 或企业网络改变了连接路径。

因此，需要将 DNS answer set 与实际 socket peer 分开采集。不能将“DNS 返回了某 Edge IP”直接作为“用户连接到了该 Edge”的证据。

### 7.2 Anycast 与 PoP 归因

Anycast IP 可能在不同网络位置落到不同 PoP。仅凭目的 IP 无法确定最终服务节点，需要结合 Edge 侧连接日志、PoP 标识、网络路由观测和时间戳关联。

对 Anycast 场景，DNS 层可能没有改变，但网络路由变化已经改变实际接入 PoP；反之，DNS 地址变化也不一定意味着 PoP 变化。

## 8. 调度效果评估与归因

### 8.1 分层评估

建议分成四层：

1. **决策层：**策略版本、候选集、过滤原因、评分和输出答案。
2. **解析层：**不同递归解析器和客户端观察到的答案、解析延迟和错误。
3. **连接层：**实际连接 IP/PoP、握手、RTT、丢包和失败率。
4. **业务层：**HTTP 成功率、首包、吞吐、播放质量和用户投诉。

每层都要有独立 SLI，避免用权威 DNS 响应成功率替代业务可用性。

### 8.2 对照实验

评估调度策略变化时，尽可能采用：
- 固定探测点和相同探测计划。
- 同一时间窗口内的基线组与实验组。
- 按地域、运营商、地址族、解析器类型分层。
- 策略版本、健康快照和容量快照一致性记录。
- 预先定义主要指标、护栏指标和停止条件。

DNS 查询级别的实验分组不必然等于真实用户流量分组。递归缓存会让同一解析器后续请求复用旧答案；多个用户共享递归缓存，实验组之间可能相互污染。

### 8.3 归因要考虑混杂因素

业务质量变化可能由以下因素造成：
- Edge 节点负载或故障。
- ISP 路由、互联链路和网络拥塞变化。
- 用户设备、无线网络和接入信号变化。
- 热点内容、对象大小和缓存命中率变化。
- 客户端版本、连接复用策略或协议栈变化。
- 递归解析器缓存与答案更新时序。

不能把实验窗口内的全部业务改善都归因于 DNS 策略变更。应使用分层对照、时间序列和多源证据，明确结论置信度。

## 9. 数据模型与关联设计

测量数据建议保留原始观测与归因结果分离：

```text
DnsProbeObservation
  probe_id
  observed_at
  region
  network_type
  asn
  address_family
  resolver_endpoint
  resolver_identity_source
  resolver_identity_confidence
  qname / qtype
  ecs_scope (if observed)
  rcode
  answer_rrsets
  ttl_values
  latency
  timeout / retry
  probe_version

ConnectionObservation
  client_or_probe_id
  connected_at
  destination_ip
  address_family
  transport
  edge_pop_id (if known)
  connect_latency
  handshake_latency
  first_byte_latency
  result

BusinessObservation
  request_or_session_id (privacy-safe)
  observed_at
  service_id
  edge_pop_id
  business_outcome
  latency / throughput / playback_metrics
```

关联键应采用经过隐私评估的 request/session 标识或受控 trace context。DNS 查询通常发生在连接之前，未必能与某一条 HTTP 请求一一对应；需要通过时间窗口、客户端会话、解析缓存生命周期等信息建立弱关联，并标记关联置信度。

避免在全局指标标签中使用完整 QNAME、用户 IP、原始 session ID 等高基数或敏感字段。明细数据应设置访问控制、保留周期和脱敏策略。

## 10. Go 侧探测任务编排示例

下面示例展示有限并发的探测任务执行框架。它不包含 DNS wire parser，也不代表完整探测系统；DNS 查询应由经过验证的 DNS 客户端库实现。

```go
package probe

import (
	"context"
	"errors"
	"sync"
	"time"
)

type Target struct {
	ProbeID string
	Region  string
	Network string
	Resolver string
	Name    string
	Type    uint16
}

type Result struct {
	Target     Target
	StartedAt  time.Time
	FinishedAt time.Time
	Latency    time.Duration
	Err        error
	// RCode、RRset、TTL、DNSSEC 状态等由具体 DNS client 填充。
}

type Runner interface {
	Query(ctx context.Context, target Target) Result
}

func RunBatch(
	ctx context.Context,
	runner Runner,
	targets []Target,
	workers int,
	timeout time.Duration,
) ([]Result, error) {
	if runner == nil {
		return nil, errors.New("runner is nil")
	}
	if workers <= 0 || timeout <= 0 {
		return nil, errors.New("invalid worker or timeout")
	}
	if len(targets) == 0 {
		return nil, nil
	}

	if workers > len(targets) {
		workers = len(targets)
	}

	jobs := make(chan Target)
	results := make(chan Result, len(targets))

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for target := range jobs {
				queryCtx, cancel := context.WithTimeout(ctx, timeout)
				result := runner.Query(queryCtx, target)
				cancel()
				results <- result
			}
		}()
	}

	go func() {
		defer close(jobs)
		for _, target := range targets {
			select {
			case <-ctx.Done():
				return
			case jobs <- target:
			}
		}
	}()

	go func() {
		wg.Wait()
		close(results)
	}()

	out := make([]Result, 0, len(targets))
	for result := range results {
		out = append(out, result)
	}
	if err := ctx.Err(); err != nil {
		return out, err
	}
	return out, nil
}
```

审查要点：
- Worker 数量和单次超时必须受配置约束，不能让探测任务无限并发。
- 生产系统还需限制每个 resolver、每个地域和每个域名的速率，避免探测流量集中冲击目标。
- Runner 必须遵守 context 取消；如果底层 DNS 客户端不响应取消，Worker 仍可能被阻塞。
- 批次结果需要保留失败样本、采样时间、配置版本和探测版本。
- 大批量任务不应将所有目标和结果长期保存在内存中；可采用分页、流式写入和有界队列。
- 示例只用于说明并发边界，不构成性能承诺；应通过竞态检测、取消测试和压力测试验证。

## 11. 故障诊断工作流

当某运营商用户反馈访问异常时，建议按以下顺序排查：

1. **确认用户上下文：**时间、地域、运营商/ASN、IPv4/IPv6、客户端版本、使用的 DNS 解析器。
2. **验证权威答案：**查询所有权威节点，检查 Zone/策略版本、A/AAAA/CNAME、TTL、RCODE。
3. **复现递归答案：**从相同或相近网络环境使用用户实际 resolver 查询；记录 TTL、响应差异和时间。
4. **检查缓存因素：**判断是否可能命中旧缓存、负缓存或 Serve-Stale；没有 resolver 内部证据时标记推断。
5. **检查连接落点：**采集实际 peer IP、协议、PoP、握手和首包时间。
6. **检查 Edge 与网络：**对照节点健康、容量、运营商路由、丢包和互联质量。
7. **归因与处置：**明确问题属于权威发布、递归缓存、客户端解析、网络路由、Edge 资源还是业务应用。
8. **验证恢复：**从同一网络样本重复测量，确认 DNS、连接和业务三层均恢复。

不要在没有定位问题层次前直接全局缩短 TTL 或全量切换 DNS 答案。错误操作可能使权威查询量激增，或把流量迁移到容量不足的备用节点。

## 12. 测试矩阵与验收

| 测试场景 | 关注点 | 验收标准 |
|---|---|---|
| 多地域多运营商采样 | 样本覆盖、独立出口、数据新鲜度 | 覆盖缺口可见，不把探测进程数当网络多样性 |
| IPv4 / IPv6 | 查询成功率、连接可达性 | DNS 成功和连接成功分开统计 |
| 不同递归解析器 | 答案、TTL、RCODE 差异 | 差异可追踪到 resolver 上下文 |
| Anycast resolver | 出口与服务节点变化 | 不将 Anycast IP 误当固定地理位置 |
| ECS 有/无 | 答案范围与缓存隔离 | 不发生跨 scope 错误复用 |
| TTL 到期与缓存刷新 | miss burst、刷新时延 | 观测采样不会造成生产权威过载 |
| Serve-Stale / 上游故障 | stale 答案和错误响应 | 观测事实与推断明确区分 |
| CNAME 与多记录答案 | RRset 与目标链 | 正确记录完整链路和各自 TTL |
| Happy Eyeballs | IPv4/IPv6 实际连接选择 | DNS 答案集与最终连接地址分开记录 |
| CDN Anycast Edge | 同 IP 不同 PoP | 通过 Edge 侧证据归因实际 PoP |
| 探测系统过载 | worker、队列、超时、取消 | 资源有界，失败可见，不拖垮业务 |
| 调度策略对照 | 缓存污染、样本偏差、混杂因素 | 分层结果和停止条件完整 |
| 隐私与数据治理 | IP、QNAME、session 等敏感数据 | 最小化采集、访问控制、保留期限明确 |

## 13. 面试设计题

**题目：**某 CDN 在三个地域、多个运营商部署了 GSLB。发布新策略后，权威 DNS 日志显示答案已切换，合成探测也全部正常，但某移动运营商用户的首包延迟明显上升，部分用户仍接入旧 PoP。请设计完整测量和归因方案。

回答至少覆盖：

1. 如何确认探测点是否代表真实移动用户网络？
2. 如何区分递归解析器缓存、ECS 缺失、DoH/DoT、自定义 DNS 和 Anycast resolver 的影响？
3. 如何采集终端实际 A/AAAA 结果与 socket peer？
4. 如何识别 DNS 地址与 Anycast PoP 的映射差异？
5. 如何将 Edge 连接日志、网络质量和业务首包指标关联？
6. 如何排除热点内容、节点负载、无线网络和客户端版本等混杂因素？
7. 如何设计分运营商灰度、守护指标、停止条件与回滚验证？

**高质量回答的核心：**把测量证据按权威、递归、终端、连接、业务分层；区分直接观测和推断；用真实用户数据校正合成探测代表性；不以权威日志或单一探测点替代真实流量结论。

## 14. 课程验收清单

- [ ] 能设计多地域、多运营商、IPv4/IPv6 和多 resolver 的探测矩阵。
- [ ] 能解释权威日志为何不能代表终端 DNS 查询全量。
- [ ] 能识别 Anycast、NAT、转发器和 ECS 对解析器定位的限制。
- [ ] 能区分 Observed、Inferred 和 Unknown。
- [ ] 能设计热缓存、冷缓存、TTL 到期和故障场景测量。
- [ ] 能区分 DNS 答案、实际连接 IP/PoP 与业务结果。
- [ ] 能建立分层解析质量指标和样本置信度。
- [ ] 能设计策略对照实验并控制缓存污染和混杂因素。
- [ ] 能在故障中沿权威、递归、终端、连接和业务链路定位根因。

## 15. 参考规范与工程资料

- RFC 1034 / RFC 1035：DNS 概念与报文基础。
- RFC 2308：DNS 查询负缓存（NXDOMAIN / NODATA）。
- RFC 9520：DNS 解析失败缓存（更新 RFC 2308 / 4035 / 4697）。
- RFC 6891：EDNS(0)。
- RFC 7871：ECS。
- RFC 8767：Serve-Stale。
- RFC 4033 / RFC 4034 / RFC 4035：DNSSEC。
- RFC 8305：Happy Eyeballs Version 2。

工程实践中应把协议规范、递归解析器具体行为、网络运营商特性和 CDN 产品实现分开描述；测量结论必须附带采样范围、时间窗口和证据置信度。
