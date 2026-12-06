# 第三十六课：Go 可观测性与 SRE 实战——Metrics、Logs、Traces、告警与 SLO

## 一、学习目标

完成本课后，应能够：
- 从服务、依赖、资源和业务结果四个层次设计可观测性。
- 正确选择 Counter、Gauge、Histogram 等指标类型，并理解分位数和聚合边界。
- 使用 Prometheus/PromQL 描述 RED、USE 和 Golden Signals。
- 使用 OpenTelemetry 在 Go HTTP、gRPC 和异步链路中传播 Trace Context。
- 建立结构化日志、告警分级、SLI/SLO、错误预算和 Burn Rate 告警。
- 设计事件响应、复盘和行动项闭环。
- 将上述方法应用到 CDN 控制面与边缘节点配置发布链路。

本课关注服务级和分布式系统级可观测性；Go runtime、pprof、trace 和 runtime/metrics 的底层诊断已在前序课程介绍，这里不重复展开。

**课程边界：**本课主责 Go 服务侧埋点、Prometheus 指标建模/PromQL、OpenTelemetry SDK 接入、服务 SLI/SLO、告警和事件响应；跨系统 Collector/Agent 部署、遥测缓冲与存储管道、数据 Schema 治理和平台级多租户成本控制见 [监控第七十七课](../07-monitoring/lesson-77-observability-platform-architecture.md)。Go Runtime 的 pprof、execution trace 和 runtime/metrics 底层诊断仍由第二十九课负责。业务模块只定义其服务/业务指标，不各自重复建设一套遥测平台。

## 二、可观测性三支柱

### 2.1 Metrics、Logs、Traces 的职责

| 信号 | 擅长回答 | 典型用途 |
|---|---|---|
| Metrics | 是否异常、影响范围多大、趋势如何 | 告警、容量、SLO、仪表盘 |
| Logs | 某个时间点发生了什么、具体错误上下文是什么 | 错误分析、审计、业务事件 |
| Traces | 一次请求经过哪些服务、时间消耗在哪里 | 跨服务调用链、依赖瓶颈 |

三者互补，不应互相替代：
- 指标用于发现异常和量化影响。
- Trace 用于定位一次请求的跨服务路径。
- 日志用于补充具体事件、错误原因和业务上下文。
- 通过 trace_id/span_id 将日志与链路关联；不要把 request_id、用户 ID 等高基数字段作为指标标签。

### 2.2 RED、USE 与 Golden Signals

RED 适合面向请求的服务：
- Rate：请求速率。
- Errors：错误率。
- Duration：请求耗时分布。

USE 适合资源：
- Utilization：资源利用率。
- Saturation：排队或饱和程度。
- Errors：资源错误。

常见 Golden Signals：
- Latency：延迟，尤其关注尾延迟。
- Traffic：流量。
- Errors：错误。
- Saturation：饱和度。

不能只看 CPU。服务可能在 CPU 很低时因连接池耗尽、下游超时、队列积压或锁竞争而不可用。

## 三、Prometheus 指标建模

### 3.1 四类常用指标

- Counter：只增不减的累计量，如请求总数、失败总数。进程重启后可归零。
- Gauge：可增可减的瞬时值，如活跃连接、队列长度、当前 Goroutine 数。
- Histogram：记录观测值落入各个 bucket 的累计计数，并提供总和与样本数；适合延迟、大小分布。
- Summary：客户端侧计算分位数并暴露样本数/总和；预计算分位数通常难以跨实例正确聚合。

延迟指标通常优先考虑 Histogram，因为可以在 Prometheus 侧按服务实例聚合 bucket，再计算分位数。

### 3.2 Histogram 与分位数

Histogram 的 bucket 是累计桶。例如 le="0.1" 表示小于等于 100ms 的观测数量。Prometheus 的 histogram_quantile 根据 bucket 估算分位数，结果是近似值，精度受 bucket 边界影响。

注意：
- Histogram 不会自动保存一个精确的 P99 数值；它保存 bucket 计数和样本总量等数据。
- 不能对各实例的 P99 直接求平均，来得到集群 P99。
- 应先聚合 bucket，再计算分位数。
- Bucket 边界应围绕业务 SLO 和实际延迟分布设计，过少会损失精度，过多会增加时序成本。

### 3.3 标签基数治理

适合做标签的维度：
- service、method、route 模板、status_class、region、cluster、dependency。
- 有限集合的业务类型或结果状态。

通常不适合做标签：
- user_id、tenant_id（租户规模大时）、request_id、trace_id、完整 URL、原始错误文本、任意资源 ID。

高基数会导致时序数量膨胀、内存和查询成本上升。需要租户维度分析时，可使用日志或 Trace；若确有指标需求，应使用有界分组、Top-K 或离线分析方案。

## 四、PromQL 常用模式

以下示例假设指标命名为 http_server_requests_total 和 http_server_request_duration_seconds_bucket。

### 4.1 请求速率

```promql
sum by (service) (rate(http_server_requests_total[5m]))
```

Counter 使用 rate 观察单位时间增长速率；increase 用于观察窗口内的累计增长量。窗口应结合抓取间隔和告警目标选择。

### 4.2 错误率

```promql
sum by (service) (rate(http_server_requests_total{status_class="5xx"}[5m]))
/
sum by (service) (rate(http_server_requests_total[5m]))
```

需要处理分母为零的情况，并确认指标标签和状态分类定义一致。

### 4.3 P95 延迟

```promql
histogram_quantile(
  0.95,
  sum by (service, le) (
    rate(http_server_request_duration_seconds_bucket[5m])
  )
)
```

必须保留 le 维度用于 histogram_quantile 计算。不同服务的延迟分布应先按服务聚合，避免把不相关服务混在一起。

### 4.4 饱和度和队列

```promql
max by (service) (worker_queue_depth)
```

```promql
sum by (service) (rate(worker_tasks_rejected_total[5m]))
```

队列长度要与处理速率、任务等待时间、拒绝数一起看。单一队列长度无法说明系统是否正在恢复或持续恶化。

## 五、OpenTelemetry 与分布式追踪

### 5.1 Trace、Span 与 Context

- Trace：一次端到端请求的完整调用轨迹。
- Span：Trace 中一个操作单元，具有名称、开始/结束时间、属性、事件和状态。
- Parent/Child：表达调用关系。
- Context Propagation：在进程边界传播 Trace Context，使上下游 Span 归属同一条链路。

跨 HTTP 服务通常使用 W3C Trace Context 标准头传递 traceparent；baggage 用于传播有限的跨服务上下文。不要把秘密、个人敏感信息或无限制业务字段放进 baggage。

### 5.2 Go 服务埋点原则

- 在 HTTP/gRPC 入口创建或提取上下文。
- 下游 HTTP、gRPC、数据库、Redis、消息生产/消费操作传播 context。
- 异步消息应在消息元数据中注入/提取 Trace Context。
- 使用稳定、低基数的 Span 属性，例如 route 模板、依赖类型、操作名。
- 错误应记录 Span Status 和必要事件，不要把完整请求体或凭证写入属性。
- 对关键业务操作埋点，避免每个函数都创建 Span，造成噪声和成本。

### 5.3 采样策略

- Head Sampling：入口处决定是否采样，成本可控，但无法根据后续错误情况改变决定。
- Tail Sampling：收集完整 Trace 后再决定保留，能优先保留错误、慢请求，但需要 Collector 缓冲和更高资源成本。
- 生产环境可组合使用：入口概率采样控制基线，Tail Sampling 保留错误和高延迟链路。
- 采样会影响观测数据的统计代表性；不要把采样后的 Trace 数量直接当作真实请求总量。

### 5.4 组件职责

- OpenTelemetry SDK：应用内产生 Metrics、Logs、Traces 并进行上下文传播。
- OpenTelemetry Collector：接收、处理、批量、过滤、采样并导出遥测数据。
- Prometheus：抓取和存储指标，支持 PromQL。
- Grafana：统一仪表盘和告警展示。
- Loki：日志聚合与查询。
- Tempo：分布式 Trace 存储与查询。

实际选型可按团队现有平台替换组件，重点是统一语义、关联 ID、采样和保留策略。

## 六、结构化日志工程

### 6.1 日志字段

推荐使用结构化 JSON，字段包括：
- timestamp、level、service、version、environment。
- trace_id、span_id（存在时）。
- operation、route、status、duration_ms。
- error_type、error_code、retry_count。
- 必要的业务上下文，但需控制基数和敏感信息。

### 6.2 日志级别与错误处理

- DEBUG：开发诊断信息，生产默认关闭或受控采样。
- INFO：关键生命周期、业务状态变化。
- WARN：可恢复异常、降级、重试或接近阈值的情况。
- ERROR：请求或任务失败，需要关注和排查。
- FATAL：进程无法继续运行的严重错误，使用前应谨慎。

同一个错误不要在每一层重复打印完整堆栈。底层添加错误上下文并向上返回，边界层负责记录一次完整错误事件。

### 6.3 安全与成本

- 密码、Token、Cookie、密钥、身份证件等不得写入日志。
- 对手机号、邮箱等个人信息按策略脱敏或不采集。
- 对高频成功日志采样，对错误日志保留足够上下文。
- 限制单条日志大小，避免把大请求体、响应体直接写入。
- 通过日志保留周期、冷热分层和采样控制存储成本。

## 七、告警设计

### 7.1 症状告警优先

症状告警描述用户或业务已经受到影响，例如：
- SLO 错误预算消耗过快。
- 关键 API 错误率持续升高。
- 请求延迟超过用户可感知阈值。
- 配置发布成功率下降或传播时延超标。

原因告警用于辅助定位，例如 CPU、内存、连接池、队列深度异常。不要让大量原因告警淹没真正的业务故障。

### 7.2 告警治理

每条告警应包含：
- 清晰的触发条件、严重等级和影响对象。
- 业务影响说明和 Dashboard 链接。
- 初步排查步骤、Runbook 和责任团队。
- 持续时间、恢复条件和抑制规则。

治理机制：
- 去重：同一故障避免重复通知。
- 分组：按服务、集群、故障域聚合。
- 抑制：上游根因告警触发时抑制大量下游次生告警。
- 静默：维护窗口或已知事件期间临时静默，并设置过期时间。
- 分级：区分需要立即响应、工作时间处理和仅记录观察的事件。

避免只设置瞬时阈值。使用持续时间、变化速率和多窗口判断降低抖动。

## 八、SLI、SLO、SLA 与错误预算

### 8.1 定义

- SLI：衡量服务质量的指标，例如成功请求比例、延迟达标比例。
- SLO：在约定时间窗口内 SLI 应达到的目标。
- SLA：面向客户的服务承诺，通常包含责任和补偿条款。
- Error Budget：在 SLO 允许范围内可接受的失败额度。

示例：一个月内可用性 SLO 为 99.9%，则允许的不合格比例为 0.1%。实际计算必须明确请求口径、排除规则、统计窗口和分母。

### 8.2 错误预算

错误预算消耗速度可以帮助判断发布和变更风险：
- 预算充足：按正常流程发布。
- 消耗加快：加强监控，缩小灰度范围。
- 预算快速耗尽：暂停非必要变更，优先恢复可靠性。
- 预算耗尽：按组织策略进入发布冻结或专项治理。

错误预算不是简单的“故障次数”，应基于定义清晰的 SLI 计算。

### 8.3 Burn Rate 多窗口告警

Burn Rate 表示当前错误消耗速度相对 SLO 允许速度的倍数。多窗口组合可同时判断近期异常和持续影响，减少短暂尖峰误报。

设计原则：
- 长窗口确认持续性，短窗口快速发现突发。
- 快速燃烧触发高优先级通知。
- 慢速燃烧进入较低等级或工单。
- 告警阈值应结合 SLO 周期、响应时间和业务风险校准，不要机械复制模板。

## 九、Dashboard 设计

建议按排障路径分层：
1. 业务总览：成功率、关键业务量、SLO 和错误预算。
2. 服务总览：RED、实例分布、版本分布。
3. 依赖视图：RPC、数据库、Redis、MQ 的延迟、错误和饱和度。
4. 资源视图：CPU、内存、GC、Goroutine、FD、连接池、队列。
5. 发布视图：版本、灰度批次、发布进度、失败节点和回滚状态。

Dashboard 应回答具体问题，避免堆砌所有可采集指标。统一时间范围、服务标签和链接跳转，支持从服务总览钻取到 Trace 和日志。

## 十、Incident Management 与复盘

### 10.1 事件处理流程

1. Detect：通过告警或用户反馈发现问题。
2. Triage：确认影响范围、严重级别和故障域。
3. Mitigate：优先止血，例如回滚、限流、关闭故障功能或切换降级。
4. Recover：确认核心 SLI 恢复并观察稳定性。
5. Communicate：向相关方同步事实、影响和下一次更新时间。
6. Review：复盘时间线、技术原因、检测缺口和行动项。

恢复业务优先于立即找出所有根因。止血操作必须有负责人、风险评估和回退路径。

### 10.2 复盘要求

复盘应关注系统和流程，不以寻找个人责任为目标。输出：
- 影响范围和持续时间。
- 时间线与关键决策。
- 直接原因、促成因素和检测缺口。
- 哪些措施有效、哪些无效。
- 有负责人、优先级和截止时间的改进项。
- 后续验证方式，确保行动项真正关闭。

## 十一、CDN 控制面案例：配置发布可观测性

配置发布链路可拆成：
- 控制面接收发布请求。
- 生成发布任务并分发。
- 边缘节点接收配置并执行。
- 节点 ACK 回报。
- 控制面汇总状态并完成对账。

建议指标：
- 发布任务创建成功率、任务处理耗时。
- 配置传播时延的 Histogram。
- 边缘节点 ACK 成功率、失败率和延迟。
- 发布覆盖率：成功确认节点数 / 本次目标节点数。
- 长时间未 ACK 节点数、离线节点数。
- 控制面 RPC 的请求速率、错误率和尾延迟。
- MQ 积压、重试量、死信量和消费延迟。
- 按发布批次统计的成功、失败、进行中数量。

标签建议：
- service、region、cluster、发布阶段、结果类型等有界维度。
- 不要将 request_id、配置 ID、节点 ID、租户 ID 等直接作为无界指标标签。
- 需要定位具体节点时，使用发布详情、日志和 Trace 查询。

排障路径：
1. 先确认发布成功率和受影响区域。
2. 判断任务是否创建、分发、消费正常。
3. 查看控制面 RPC 与 MQ 延迟、错误和积压。
4. 通过 Trace 追踪单次发布任务的关键阶段。
5. 通过结构化日志定位具体失败节点和错误码。
6. 确认节点 ACK、状态对账和最终覆盖率。
7. 必要时按 Runbook 回滚或重试，并持续观察 SLI。

本案例聚焦指标、日志、Trace 和告警设计，不展开此前暂缓的缓存一致性代码实现。

## 十二、面试高频问题

### Q1：Metrics、Logs、Traces 分别解决什么问题？

Metrics 用于发现异常、量化趋势和告警；Logs 提供具体事件和错误上下文；Traces 还原跨服务调用路径。三者通过统一的服务标识和 trace_id 关联。

### Q2：为什么延迟分位数不能直接跨实例求平均？

分位数不是可线性合并的统计量。应聚合 Histogram bucket，再计算整体分位数；直接平均各实例 P99 会得到错误结果。

### Q3：Histogram 和 Summary 如何选择？

Histogram 暴露 bucket 计数，适合服务端聚合和跨实例计算分位数；Summary 在客户端计算分位数，通常不适合跨实例聚合。选择需结合查询需求、bucket 设计和成本。

### Q4：为什么不建议把 user_id 或 request_id 放进 Prometheus 标签？

它们取值空间巨大，会产生大量时序，增加内存、存储和查询成本。高基数定位应转向日志、Trace 或离线分析。

### Q5：如何让 Go 服务的 Trace 跨 RPC 和消息队列传播？

入口提取或创建 Trace Context；HTTP/gRPC 调用通过标准传播器注入上下文；消息生产时将上下文写入消息元数据，消费时提取并建立关联 Span。所有异步边界都要明确传播约定。

### Q6：Head Sampling 和 Tail Sampling 有什么区别？

Head Sampling 在链路开始时决定采样，成本低但无法根据后续结果选择；Tail Sampling 在收集到完整链路后决策，可以优先保留错误和慢请求，但需要额外缓冲、资源和架构支持。

### Q7：如何避免告警风暴？

以用户影响和 SLO 症状为主告警；通过分组、去重、抑制、静默和分级减少重复通知；为每条告警提供 Runbook 和明确责任人。

### Q8：SLO 与 SLA 有什么区别？

SLO 是内部或服务目标，SLI 是衡量目标的指标；SLA 是对客户的正式服务承诺，可能附带补偿条款。三者不能混为一谈。

### Q9：错误预算如何指导发布？

错误预算反映在 SLO 下允许的失败空间。消耗正常时按常规发布；消耗加快时收紧灰度和观察；快速耗尽时暂停高风险变更并优先恢复可靠性。

### Q10：CDN 配置发布应该重点观测什么？

发布成功率、覆盖率、传播时延、ACK 延迟、未确认节点数、控制面 RPC、MQ 积压和重试情况。通过指标发现范围，通过 Trace 还原链路，通过日志定位具体节点和错误。

## 十三、两分钟面试表达

我会从业务结果出发建设可观测性，而不是简单堆监控项。首先用 SLI/SLO 定义服务质量，例如成功率和延迟达标率；其次用 RED 观察请求服务，用 USE 观察资源饱和；指标侧使用 Counter、Gauge 和 Histogram，并控制标签基数。分布式链路通过 OpenTelemetry 传播 Trace Context，结构化日志携带 trace_id，形成指标发现、Trace 定位、日志分析的闭环。告警以用户影响和错误预算消耗为主，辅以资源原因告警，并配置分级、去重、抑制和 Runbook。故障发生后先止血恢复，再基于时间线复盘并跟踪行动项。对于 CDN 配置发布，我会重点观测任务成功率、节点覆盖率、传播时延、ACK、MQ 积压和状态对账结果。

## 十四、自测清单

- [ ] 能解释 RED、USE 和 Golden Signals 的适用场景。
- [ ] 能区分 Counter、Gauge、Histogram、Summary。
- [ ] 能解释 Histogram bucket 和 histogram_quantile 的计算边界。
- [ ] 能写出请求速率、错误率和 P95/P99 的 PromQL。
- [ ] 能说明高基数标签的风险与替代方案。
- [ ] 能解释 Trace、Span、Context Propagation 和 W3C Trace Context。
- [ ] 能比较 Head Sampling 与 Tail Sampling。
- [ ] 能设计结构化日志字段、脱敏和采样策略。
- [ ] 能设计症状告警、告警分级和抑制规则。
- [ ] 能解释 SLI、SLO、SLA、Error Budget 和 Burn Rate。
- [ ] 能描述一次生产故障的响应与复盘流程。
- [ ] 能为 CDN 配置发布设计可观测性指标和排障路径。

## 十五、参考资料

- Prometheus 文档：https://prometheus.io/docs/introduction/overview/
- PromQL 文档：https://prometheus.io/docs/prometheus/latest/querying/basics/
- Prometheus Histogram：https://prometheus.io/docs/practices/histograms/
- OpenTelemetry 文档：https://opentelemetry.io/docs/
- OpenTelemetry Go：https://opentelemetry.io/docs/languages/go/
- W3C Trace Context：https://www.w3.org/TR/trace-context/
- Google SRE Workbook：https://sre.google/workbook/table-of-contents/
- Grafana 文档：https://grafana.com/docs/
