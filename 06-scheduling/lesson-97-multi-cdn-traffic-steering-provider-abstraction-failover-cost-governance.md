# 第九十七课：Multi-CDN 流量调度：供应商抽象、跨平台选路与故障治理

> **课程定位：**资深 Go 后端 / CDN 调度系统设计。承接第 79～96 课的用户到 Edge 调度、GSLB 控制面、容量自治、反馈控制与全局流量工程。本课将调度边界从单一 CDN 服务商扩展到多个 CDN 提供商，讨论如何建立统一决策模型，同时保留各供应商能力差异。

## 1. 问题定义：多 CDN 是跨运营域的流量治理

Multi-CDN 常见于大流量业务、全球业务、直播与关键下载分发。业务方通过统一流量入口，将请求分配给不同 CDN 服务商或独立 CDN 网络，以改善覆盖、可用性、成本和冗余能力。

引入多个供应商后，调度对象、数据源和控制边界均发生变化：
- 候选对象不再只是自有 Edge 节点，而是供应商、产品、区域或可独立调度的资源池。
- 健康与容量信息来自不同监控体系，指标定义、采样周期、可信度和可见粒度可能不同。
- 流量切换可能依赖 DNS、CNAME、HTTP 重定向或客户端路由，控制能力和收敛时间不同。
- 计费模型、带宽承诺、请求费用、超额阶梯和合同约束会影响选路。
- 故障可能只影响特定地域、运营商、协议、产品或账户，不一定是供应商全局故障。
- 切换流量会改变缓存命中率、回源压力和成本，不能只比较供应商公布的 SLA。

~~~text
业务 / 租户 / 用户请求
        |
        v
统一接入与 Multi-CDN 调度层
        |
        +---- 策略与成本约束
        +---- 供应商适配器
        +---- 健康 / 性能 / 容量归一化
        +---- 流量预算与迁移控制
        |
        +----------+-----------+
        v          v           v
      CDN A      CDN B       CDN C
        |          |           |
      Edge 网络  Edge 网络    Edge 网络
        +----------+-----------+
                   |
                 Origin
~~~

本课目标：建立供应商无关的决策模型；统一健康、性能、容量、成本与服务范围语义；理解 DNS/CNAME 切换边界；治理跨供应商故障；将合同和预算纳入约束；设计迁移、回滚和审计。

## 2. 领域模型：抽象共同语义，不抹平供应商差异

建议区分以下实体：

| 实体 | 含义 | 关键属性 |
|---|---|---|
| Provider | CDN 服务商或独立网络运营域 | provider_id、合同、账户、支持区域 |
| Product | 供应商提供的产品或服务档位 | 协议、功能、SLA、计费维度 |
| ServicePool | 供应商内可独立调度的区域/资源池 | region、ISP、capacity、health |
| Endpoint | 业务实际接入的域名或 CNAME 目标 | hostname、TLS、证书、回源配置 |
| RoutePolicy | 业务可用范围与选路约束 | tenant、region、protocol、priority |
| TrafficAllocation | 一段时间内的分配目标与实际流量 | requests、bytes、cost、window |
| ProviderObservation | 供应商观测数据及其来源 | metric、unit、timestamp、confidence |

Provider 不等于单一 hostname。一个供应商可能有多个产品、区域、服务等级和独立故障域。调度粒度应与可观测、可隔离、可计费的实际边界匹配。

### 2.1 统一能力模型

将能力分为三层：
- **Common Capability：**共同能力，如区域覆盖、协议支持、基础健康状态和流量统计。
- **Optional Capability：**部分供应商支持，如实时带宽配额、细粒度运营商数据、边缘日志、预热 API 和即时刷新。
- **Provider Extension：**供应商特有参数与操作，封装在适配器中，不泄漏到核心策略表达式。

不要把“不支持”“未知”“暂时不可用”和“明确不满足”压成同一个布尔值。能力声明也要带版本、作用域和更新时间；某 API 曾经可用，不代表当前账户、产品和区域仍支持。

~~~go
type Capability string

const (
    CapRegionalHealth Capability = "regional_health"
    CapRealtimeCapacity Capability = "realtime_capacity"
    CapPurge Capability = "purge"
    CapPrewarm Capability = "prewarm"
    CapRequestTelemetry Capability = "request_telemetry"
)

type ProviderCapabilities struct {
    Supported map[Capability]bool
    Version string
    UpdatedAt time.Time
}
~~~

## 3. 供应商适配层：控制面统一，执行面保留差异

Provider Adapter 负责鉴权、签名、凭证轮换、API 限速、原始数据归一化、错误码映射、异步任务状态、能力发现和供应商控制操作。核心调度器不应直接依赖供应商 SDK 或原始字段。

管理 API 不应进入 DNS 查询热路径。推荐链路：
1. Adapter 周期性拉取或接收供应商数据。
2. Normalizer 校验单位、时间戳、范围和数据质量。
3. Observation Store 保存版本化观测快照。
4. 调度数据面读取本地或近端快照完成选路。
5. 异步控制任务执行供应商配置变更，并通过状态机确认生效。

管理 API 不可用时，数据面可以使用仍在有效期内的快照；超过有效期后进入保守策略，不能把陈旧数据伪装成 Healthy。

### 3.1 幂等、限流和结果未知

供应商控制 API 可能超时，但超时不代表操作未执行。刷新、预热和配置发布等操作应：
- 使用内部 operation_id 和幂等键（若供应商支持）。
- 记录请求参数摘要、供应商请求 ID、响应状态和最终查询结果。
- 显式建模 Pending、Accepted、Running、Succeeded、Failed、Unknown。
- 对结果未知的操作先查询状态或对账，不盲目重复提交。
- 按供应商、账户和 API 类别设置独立并发与速率预算。
- 凭证错误、权限错误和参数错误不得进入无界重试。

## 4. 数据归一化：可比较不等于完全等价

内部观测至少包含：provider_id、product_id、region、ISP、metric_name、value、unit、observed_at、received_at、source、source_version、sample_count、confidence、quality 和 aggregation_window。

必须区分 observed_at 与 received_at，避免把延迟到达的数据当作当前状态。跨供应商对比时统一单位、统计窗口、分位数定义和请求口径。

“带宽利用率”可能是 1 分钟平均值、5 分钟峰值、计费带宽或端口利用率；“可用容量”可能是合同承诺、配置上限、实时估计或供应商给出的软限制。这些值不能直接混合。每项指标都应定义业务语义、单位、采样窗口、作用域、最大陈旧时间、缺失值语义、置信度和是否可用于硬约束。

RTT、TTFB、吞吐、错误率和缓存命中率受地域、运营商、协议、对象大小、缓存状态和业务类型影响。应按地域/ISP/ASN、IPv4/IPv6、HTTP 版本、对象类别、HIT/MISS、租户和业务优先级分层比较。样本量不足时输出 Unknown 或低置信度，不因少量偶然样本将某供应商升为全局首选。

缺失数据不是零，也不等于健康。容量等安全关键指标 Unknown 时，通常应阻止自动扩张流量。

## 5. 跨供应商选路：硬约束先行，成本和质量共同优化

### 5.1 候选集硬约束

候选 Provider/Product 必须满足业务合同和账户授权、地域与合规要求、协议/证书/TLS/回源兼容、对象类型和产品能力匹配、最低健康门槛、剩余容量和租户配额，以及供应商未处于隔离或维护状态。

硬约束失败的候选不能靠低成本或高权重重新进入候选集。

### 5.2 多目标评分

在可行候选集中评估用户体验（分层 RTT、TTFB、尾延迟和错误率）、承载能力（带宽、请求数、并发、回源能力）、成本（流量单价、请求费、区域差异、超额阶梯）、稳定性（故障、变更风险、数据质量）和业务份额偏好。

~~~text
Score(provider) = quality_benefit - cost_penalty - risk_penalty
~~~

各项必须归一化并标明样本可信度。评分不能替代硬约束；综合分数不能抵消容量超限、合规失败或业务不兼容。

### 5.3 合同与成本曲线

合同可能包含最低承诺消费、带宽承诺、超额流量阶梯、请求费用、区域差异、回源费用和结算周期。成本不一定随流量线性变化。

优化目标应是满足业务质量与可用性约束下的周期成本治理，而不是每个请求都选择当前单价最低的供应商。短期低价可能导致承诺消费无法消化，或把流量推向容量不足的供应商。成本模型必须明确币种、汇率、计费周期和估算误差。

## 6. 接入与流量切换：DNS 不是瞬时开关

| 模式 | 控制位置 | 优点 | 主要限制 |
|---|---|---|---|
| 权威 DNS 直接返回供应商域名 | 自有 GSLB | 控制集中 | 受递归缓存与 TTL 影响 |
| CNAME 到供应商域名 | DNS 链路 | 可利用供应商内部调度 | 解析链路更长，部分控制权下放 |
| HTTP 302 / 应用重定向 | HTTP 接入层 | 可按请求精细决策 | 增加跳转，客户端和缓存语义复杂 |
| SDK / 客户端多域名 | 客户端 | 可感知应用状态 | 客户端版本、缓存和行为不可控 |
| Anycast / 自有接入网络 | 网络层 | 对客户端透明 | 网络工程复杂，并非普通 DNS 权重切换 |

修改权威 DNS 答案只影响后续解析，不会自动迁移递归解析器缓存、客户端缓存、已有 HTTP/2/HTTP/3/QUIC 长连接、连接池和正在进行的下载。迁移需分别观测策略生效、权威 DNS 生效、递归答案变化、新连接分布、请求分布和字节流量分布。

供应商间缓存键、忽略参数、压缩策略、刷新传播范围和 Range 行为可能不同。切流后目标供应商冷缓存会引发回源尖峰。预热任务提交成功不等于所有边缘节点均已命中；预热也受 API 限流、回源预算和缓存淘汰影响。

## 7. 故障治理：按真实故障域隔离

故障范围包括 Provider 控制面、账户、产品、区域、ISP/ASN、IPv4/IPv6、协议、TLS/证书、回源配置、数据采集链路、容量耗尽和 API 限流。只有证据表明影响覆盖整个供应商服务域时，才执行 Provider 级摘除。

~~~text
Healthy -> Suspected -> Degraded -> Quarantined
   ^                         |
   |                         v
   +------ Recovering <- Observe
~~~

状态转移应定义进入/退出阈值、最小保持时间、样本要求和数据时效。控制 API 超时不能直接等同于供应商数据面故障；单一探测点异常也不能触发全局摘除。

切流前检查目标供应商剩余容量及可信度、冷缓存回源负载、租户配额和合同约束、地域/ISP/协议覆盖、证书/Host/回源 ACL，以及共同依赖。多个品牌可能共享底层云、骨干网络、DNS 服务或上游运营商，供应商数量增加不意味着故障域天然独立。

## 8. 渐进迁移与回滚：让流量变化受预算约束

~~~text
Draft -> Precheck -> Canary -> RampUp -> Soak -> Completed
                         |       |
                         v       v
                       Pause <- Guardrail
                         |
                         v
                      Rollback
~~~

每个迁移任务定义源和目标 Provider/Product/Region、业务/租户/ISP/协议范围、目标份额、单步最大变化、最大迁移速率、观察窗口、最大任务时长、质量/容量/成本护栏、数据陈旧时的暂停策略、回滚目标和回滚预算。

每步可迁移量受目标差距、步长上限、速率预算、目标剩余容量和全局预算共同约束，不能仅按 DNS 权重变化计算。

回滚不是把旧 DNS 权重恢复到历史值。源供应商可能已缩容、合同份额已变化或缓存已冷却，回滚必须重新校验容量和业务条件。目标供应商故障时，也不能自动回滚到未经验证的候选。

## 9. 安全与治理：供应商接入是权限边界

供应商适配器持有高权限 API 凭证，必须按供应商、账户、环境和操作类别隔离凭证；使用 Secret Manager/KMS；读指标与改配置使用不同凭证；对高风险配置变更实施审批；Webhook 验证签名、时间戳和重放窗口；限制 API 请求目标以防 SSRF；对 SDK 和依赖做版本治理与漏洞扫描。

审计记录操作者、授权依据、参数摘要、供应商请求 ID 和最终结果。日志不得记录访问令牌、私钥、完整签名 URL 或敏感用户标识。供应商原始数据按租户隔离。

## 10. Go 服务架构：领域接口与 Provider Adapter 分离

建议拆分 Provider Adapter、Normalizer、Observation Store、Policy Engine、Traffic Controller、DNS Publisher、Reconciler 和 Audit/Event Pipeline。适配器负责供应商协议；调度器消费归一化快照；Reconciler 对账供应商配置、DNS 发布状态和真实流量。

~~~go
type ProviderID string

type Scope struct {
    Region string
    ISP string
    Protocol string
    Product string
}

type Observation struct {
    Provider ProviderID
    Scope Scope
    Healthy *bool // nil means Unknown
    Capacity float64
    Used float64
    CostRate float64
    ObservedAt time.Time
    SampleCount int64
    Quality string
}

type ProviderAdapter interface {
    ID() ProviderID
    Capabilities(ctx context.Context) (ProviderCapabilities, error)
    Observe(ctx context.Context, scope Scope) (Observation, error)
}

type Candidate struct {
    Provider ProviderID
    Scope Scope
    Weight float64
    MaxShare float64
}

type Decision struct {
    Candidates []Candidate
    SnapshotVersion string
    ReasonCodes []string
}
~~~

示例仅表达领域边界，生产实现还需校验容量/成本单位与范围、观测时效、来源版本、置信度、context deadline、并发限制和错误分类。Healthy 为 nil 表示 Unknown，不能当作 true。DNS 查询路径不得同步调用 ProviderAdapter.Observe；适配器运行在异步控制面。

## 11. 可观测性与 SLI：既看调度结果，也看真实承载

| 指标 | 维度 | 用途 |
|---|---|---|
| provider_request_share | provider/product/region/ISP | 实际请求分布 |
| provider_bytes_share | provider/product/region | 实际带宽分布 |
| provider_cost_estimate | provider/product/billing_window | 成本预测 |
| provider_error_ratio | provider/product/region/protocol | 质量判断 |
| provider_latency_p95/p99 | provider/region/ISP | 用户体验 |
| provider_capacity_headroom | provider/product/region | 承载余量 |
| observation_age_seconds | provider/source/metric | 数据陈旧 |
| provider_api_error_ratio | provider/API class | 适配器健康 |
| migration_progress | migration_id/state | 迁移进度 |
| traffic_plan_actual_gap | provider/scope | 计划与真实流量偏差 |
| cache_hit_ratio | provider/region/content class | 冷缓存与回源影响 |

高基数用户标识、完整 URL 和请求 ID 不应作为 Prometheus 标签。必须同时报告供应商 API 可用性与真实数据面可用性：控制台正常不代表用户请求正常；控制 API 不可用也不必然意味着现有数据面中断。

## 12. 测试矩阵与面试设计题

| 场景 | 注入条件 | 验证目标 |
|---|---|---|
| Provider 全局故障 | 多地域探测与真实请求异常 | 目标候选有容量，切流受预算约束 |
| 单 ISP 故障 | 仅一个运营商错误率升高 | 只隔离对应作用域 |
| 指标单位不一致 | Mbps 与 bps 混入 | 归一化校验拒绝错误数据 |
| 数据延迟 | 观测超过最大时效 | 不使用陈旧值自动扩张 |
| 控制 API 超时 | 操作结果未知 | 查询对账，不重复执行危险操作 |
| 供应商限流 | 返回限流错误 | 退避、隔离和预算生效 |
| 冷缓存切换 | 目标供应商缓存为空 | 回源预算和渐进放量生效 |
| 证书不匹配 | Host/TLS 配置错误 | 发布前检查阻止切流 |
| 共同依赖故障 | 多供应商共享上游异常 | 识别相关故障域 |
| 成本阶梯变化 | 进入超额计费区间 | 成本预测与份额约束正确 |
| DNS 缓存滞后 | 递归解析器保留旧答案 | 区分权威生效与真实流量收敛 |
| 回滚容量不足 | 原供应商容量下降 | 回滚暂停或选择已验证路径 |
| Webhook 重放 | 重复或过期事件 | 签名、时间戳和幂等检查生效 |
| 观测系统故障 | 指标采集停止 | 状态转 Unknown，禁止盲目调权 |

**面试设计题：**某全球业务同时使用三家 CDN。A 成本最低但亚太晚高峰容量紧张；B 的亚太体验最好但有最低消费承诺；C 覆盖部分地区且 API 数据延迟较大。设计统一 GSLB，支持按地域和运营商选路、成本优化、故障切流和供应商替换。

回答至少覆盖 Provider/Product/ServicePool/Endpoint 建模、共同能力与扩展能力、指标归一化、Unknown 与陈旧数据、最低消费与超额价格、局部故障隔离、DNS/CNAME 收敛、冷缓存预热、渐进迁移和共同依赖分析。

## 13. 设计验收清单

- [ ] Provider、Product、ServicePool、Endpoint 的边界明确。
- [ ] 共同能力与供应商扩展分离，能力声明有版本和作用域。
- [ ] 供应商 API 不进入 DNS 查询热路径。
- [ ] 观测数据包含单位、时间、来源、窗口、样本量和质量。
- [ ] Unknown、缺失、陈旧与明确失败语义不同。
- [ ] 硬约束过滤先于质量和成本评分。
- [ ] 合同最低承诺、超额阶梯与区域成本已建模。
- [ ] 故障按供应商、产品、地域、ISP、协议等真实故障域隔离。
- [ ] DNS/CNAME 切换考虑递归缓存、客户端缓存和连接复用。
- [ ] 冷缓存、回源预算与预热完成语义得到验证。
- [ ] 迁移有预算、步长、观察窗口、暂停和容量校验后的回滚。
- [ ] 控制 API 超时、限流、重复事件和结果未知均有处理。
- [ ] 凭证最小权限、操作审计和租户数据隔离有效。
- [ ] 计划份额、真实请求、字节流量、质量和成本分别可观测。
- [ ] 多供应商共同依赖已纳入故障域分析。

## 14. 本课结论

Multi-CDN 的核心不是把多个供应商放进一个轮询列表，而是建立跨供应商的统一决策与治理体系：共同语义负责可比较，适配器负责差异隔离，硬约束负责安全边界，质量和成本负责候选排序，迁移状态机负责变化节奏，真实流量与成本对账负责验证结果。

多供应商只有在故障域、容量、接入链路和运营依赖上具备足够独立性，才形成有效冗余。忽略数据质量、合同约束、冷缓存和真实流量收敛的方案，可能把单点风险转换成更复杂的跨供应商级联故障。