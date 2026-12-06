# 第一百一十二课：GSLB BGP 流量工程自动化：策略编译、灰度执行与观测反馈闭环

> **课程定位：**面向多 PoP、多 Transit Provider、多 Peer 的 CDN 网络，将流量工程目标转换为可验证、可审批、可分阶段执行、可回滚的 BGP 策略变更，并基于路由传播与真实业务流量反馈评估效果。本课聚焦 BGP TE 自动化控制闭环，不重复第 108 课的 Route Adapter/Reconcile、第 109 课的故障收敛、第 110 课的 RIB 规模治理和第 111 课的 BGP 属性及运营商社区语义。

> **实现边界：**本课 Go 示例只实现控制面策略计划编译与护栏校验，不实现 BGP 协议栈，不连接 GoBGP/FRR，不向真实路由设备下发配置。策略编译通过、设备 API 返回成功、路由在本地 RIB 可见、上游已接收、互联网路径发生变化、用户流量达到目标，是不同验证层级。

## 1. 学习目标与问题边界

完成本课后，应能够：

- 将业务目标建模为结构化的 BGP TE Intent，并明确服务前缀、地址族、方向、Provider、Peer、PoP 和作用范围。
- 建立从 Intent、Provider Capability Catalog、Policy Compiler、Change Plan 到 Route Action 的受控转换链路。
- 将前缀授权、RPKI/ROA、Provider 能力、Community 版本、Peer 白名单、变更窗口和动作上限纳入策略编译。
- 区分静态校验、离线回放、影子计算、真实 Canary 和正式 Rollout 的证据价值。
- 将策略执行状态与路由观察状态、远端传播状态和真实流量结果分开建模。
- 设计基于观测置信度、数据新鲜度、样本量和反馈延迟的自动调优门槛。
- 处理 BGP 控制量离散、路径选择非线性和流量份额不可精确承诺的问题。
- 使用死区、滞回、冷却期、最大步长、单变量实验和容量护栏抑制自动调优振荡。
- 设计控制器单写者、策略版本、epoch、审计证据和未知结果读回机制。
- 区分常规调优回滚与紧急撤告，避免将所有恢复动作塞进同一条自动化流程。

本课主要讨论 **CDN 用户到 Edge 的入向流量工程**。出向策略可以复用计划、审批、执行、审计和反馈框架，但出口选择通常由本 AS 内部路由策略控制，不能把 Provider 入向 Community、AS_PATH Prepend 和 LOCAL_PREF 当作同一类旋钮。

本课不试图构建一个可以根据单个百分比目标任意修改路由属性的“自动调流量机器人”。自动化系统必须先有可信观测和明确授权，再决定是否允许执行有限的路由动作。

## 2. 闭环全景：目标、证据、计划、动作与结果

### 2.1 端到端处理链路

建议将 BGP TE 自动化拆成以下阶段：

1. **Intent Intake：**接收业务目标、作用范围、约束条件、期望时间窗口和责任人。
2. **Evidence Snapshot：**冻结输入证据，包括前缀授权、当前策略、Provider Catalog、Peer 状态、路由快照、容量和流量观测。
3. **Policy Compilation：**把业务意图编译为受限的、与设备实现无关的路由动作。
4. **Static Validation：**校验语法、类型、权限、前缀、地址族、社区目录、动作冲突、风险预算与有效期。
5. **Plan Review：**输出差异、风险、目标设备、传播范围、回滚动作和审批记录。
6. **Simulation / Shadow：**进行策略回放或影子计算，评估候选路径变化；此阶段不修改生产路由。
7. **Canary Execution：**在明确授权的前缀、Provider、Peer 或 PoP 范围内执行小规模变更。
8. **Route Verification：**检查设备 RIB、Adj-RIB-Out、可用的 BMP/Route Collector 视图及外部观察点。
9. **Traffic Verification：**检查真实流量、容量、时延、丢包、错误率和用户体验是否符合预期。
10. **Rollout / Hold / Rollback：**满足门槛才继续扩大范围；证据不足时暂停；违反护栏时恢复到已知安全策略。
11. **Audit & Learning：**保存输入快照、策略版本、动作、设备回执、路由证据、流量效果和最终决策。

可以概括为：

~~~text
Business Goal
     |
     v
BGP TE Intent ---- Evidence Snapshot
     |                    |
     +---------+----------+
               v
        Policy Compiler
               |
        Static Guardrails
               |
         Immutable Plan
               |
       Review / Approval
               |
       Replay / Shadow
               |
          Canary
               |
    +----------+-----------+
    |                      |
    v                      v
Route Verification    Traffic Verification
    |                      |
    +----------+-----------+
               |
       Guardrail Decision
        /      |       \
     Rollout  Hold   Rollback
               |
          Audit Record
~~~

### 2.2 不要把“执行成功”当成“调优成功”

至少应建立以下独立结果：

| 层次 | 需要回答的问题 | 典型证据 | 不能证明什么 |
|---|---|---|---|
| Plan | 计划是否合法、是否在授权范围 | 编译结果、策略快照、审批 | 不能证明设备接受 |
| Device | 设备 API 是否执行、配置是否存在 | RPC 回执、配置读回 | 不能证明路由对外传播 |
| Local Routing | 本地 BGP 路径是否按预期变化 | Loc-RIB、Adj-RIB-Out、设备状态 | 不能证明所有上游或互联网一致 |
| Remote Visibility | 目标上游或外部观察点是否看到变化 | BMP、Route Collector、第三方观测 | 不能证明真实用户流量已转移 |
| Traffic | 用户流量、质量与容量是否变化 | IPFIX/NetFlow/sFlow、接口计量、RUM、业务指标 | 仍需排除归因偏差和同期变量 |

**结论：**自动化流程必须使用分层证据推进状态。任意一层缺少必要证据，都不能通过“前一层成功”推定后一层成功。

## 3. BGP TE Intent：先把业务目标结构化

### 3.1 Intent 不是设备配置片段

业务方可能提出：

- 降低某个区域从 Provider A 进入的流量吸引力。
- 将某服务前缀的部分入口流量引导到另一个 PoP。
- 在链路逼近容量上限前，降低某个上游的入口份额。
- Provider 维护期间停止向其发布指定服务前缀。
- 在质量异常时恢复上一个已经验证的路由策略。

这些描述不能直接变成任意 Route Map、社区字符串或设备 CLI。必须转换成结构化目标，并把“希望发生什么”与“允许使用哪些控制杠杆”分开。

### 3.2 推荐 Intent 字段

| 字段 | 说明 | 校验重点 |
|---|---|---|
| intent_id | 意图唯一标识 | 全局唯一、不可复用 |
| revision | 意图修订号 | 乐观并发控制 |
| service_id | CDN 服务或业务标识 | 必须属于授权服务 |
| prefix | 服务宣告前缀 | 规范化、授权范围 |
| afi_safi | 地址族与 SAFI | 与前缀、Peer 能力一致 |
| direction | inbound / outbound | 明确流量方向 |
| provider_id | 上游或对等互联 Provider | 必须存在且启用 |
| peer_id | 目标 BGP 邻居 | 必须属于 Provider |
| pop_id | 生效 PoP | 必须属于服务拓扑 |
| objective | 目标类型 | 目标区间或定性目标 |
| constraints | 容量、质量、成本和安全约束 | 不允许省略硬约束 |
| allowed_actions | 允许的路由控制动作 | 最小权限 |
| catalog_version | Provider 能力目录版本 | 必须精确匹配 |
| valid_window | 生效时间窗口 | 时钟、时区、有效期 |
| owner / approver | 责任人与审批人 | 职责分离 |
| evidence_ref | 证据快照引用 | 可追溯、不可变 |

Intent 不应该只存一个目标流量百分比。流量份额是观测结果，不是 BGP 属性可以精确写入的值。目标更适合表达为可接受区间、最大容量、质量阈值或“降低/提高相对吸引力”等有边界的优化目标。

### 3.3 把业务目标与路由控制量分开

例如：

- **业务目标：**降低 Provider A 的入口流量占比，避免其链路超过安全容量。
- **允许控制量：**Provider A 文档明确支持的某个降偏好 Community，或有限次数的 AS_PATH Prepend。
- **不可越过的约束：**其他 Provider 的 N-1 承接容量、ROA 授权、前缀过滤规则、Provider 的最大前缀长度政策、维护窗口。
- **验证结果：**目标观察点的路由变化与真实流量变化是否一致。

不要把“目标流量占比 30%”直接翻译成“prepend 2 次”或“设置某个数值 Community”。二者没有通用的定量映射。

## 4. Provider Capability Catalog：外部策略契约必须版本化

### 4.1 把 Provider 能力当成外部 API

第 111 课已说明，Provider Community 并无可跨运营商通用的数值语义。对自动化系统而言，应把 Provider 能力目录作为受版本控制的外部契约，而不是在代码里散落字符串常量。

Catalog 至少应记录：

- Provider、文档来源、文档版本或发布日期。
- 社区值的实际语义、作用范围和方向。
- 生效对象：全网、区域、某个 Peer、某个入口或其他范围。
- 是否允许客户使用、是否需要人工开通。
- 支持的 AFI/SAFI、前缀长度、最大动作幅度。
- 预计生效时延及其可信程度。
- 例外、限制和已知失效场景。
- 最近验证时间、验证环境和验证责任人。
- Catalog 生效时间、失效时间和审批记录。

### 4.2 Catalog 失效时应拒绝自动编译

以下情况应阻止自动执行：

- Catalog 已超过有效期。
- 目标 Peer 与 Provider 的归属关系发生变化。
- Provider 文档版本改变，但尚未完成差异审核。
- 社区值存在歧义或作用范围无法确认。
- Provider 只在合同或工单中承诺支持，但系统没有可追溯证据。
- 该动作仅在特定区域、前缀长度或维护窗口有效，而 Intent 未满足限制。

自动化系统不能以“之前用过”代替当前有效的 Provider 能力证据。

### 4.3 Community Catalog 与路由动作要解耦

编译器可以接受语义化动作，例如：

- RequestLowerPreference
- RequestRegionalPreference
- RequestNoAdvertiseToScope
- RequestProviderMaintenanceDrain

再由对应版本的 Provider Catalog 将其解析为真实 Community 或受限动作。编译器不直接接受任意数值 Community，以避免用户拼错、误用其他 Provider 的值或调用越权的特殊社区。

特殊 Community 可能触发范围性传播行为。必须对 NO_EXPORT、NO_ADVERTISE、Provider 特殊社区等设置高风险分类，不允许因为字符串校验通过就自动执行。

## 5. Policy Compiler：从意图生成受限路由计划

### 5.1 编译步骤

建议将编译器分成明确阶段：

1. **Parse：**读取结构化 Intent，拒绝未知字段和不支持的枚举值。
2. **Normalize：**规范化 Prefix、Provider、Peer、PoP、时间窗口和动作参数。
3. **Resolve：**加载对应服务、Provider、Peer、Catalog 和授权快照。
4. **Authorize：**确认操作者、服务、前缀与目标范围均具备执行权限。
5. **Validate：**校验 RPKI/ROA、最大前缀长度、AFI/SAFI、Peer 能力及策略冲突。
6. **Lower：**把语义化目标映射为有限的 Route Action。
7. **Budget：**计算本次变更的前缀数量、Peer 数量、PoP 数量、风险等级和动作幅度。
8. **Diff：**与当前生效策略比较，生成明确的新增、修改和删除差异。
9. **Seal：**绑定策略版本、Catalog 版本、授权快照摘要和执行 epoch，生成不可变 Plan。

编译器的输入应是不可变快照；不要在编译过程中混用不同时刻读取的服务目录、Peer 清单和 Provider Catalog，否则可能产生“部分新、部分旧”的计划。

### 5.2 计划的关键字段

~~~text
ChangePlan
  plan_id
  intent_id
  intent_revision
  plan_revision
  policy_version
  provider_catalog_version
  evidence_snapshot_id
  evidence_digest
  authorization_snapshot
  target_scope
    service_id
    prefix
    afi_safi
    provider_id
    peer_id
    pop_id
  compiled_actions[]
  preconditions[]
  expected_observations[]
  guardrails[]
  rollout_stages[]
  rollback_actions[]
  owner
  approvers[]
  created_at
  expires_at
  execution_epoch
~~~

Plan 必须描述它基于哪一版事实编译而来。执行前若 Peer 状态、Provider Catalog、前缀授权、容量余量或当前策略版本已经变化，就应重新编译，而不是带着过期计划继续执行。

### 5.3 编译错误要有稳定分类

例如：

- INVALID_PREFIX：前缀语法或规范化失败。
- PREFIX_NOT_AUTHORIZED：前缀不在可宣告授权范围。
- AFI_SAFI_UNSUPPORTED：地址族与目标 Peer 不匹配。
- PROVIDER_UNKNOWN：Provider 不存在或不在服务关系中。
- PEER_OUT_OF_SCOPE：Peer 不属于目标 Provider/PoP。
- CATALOG_EXPIRED：Provider 能力目录已失效。
- CATALOG_VERSION_MISMATCH：Intent 指定版本与当前批准版本不一致。
- ACTION_NOT_SUPPORTED：Provider 或设备不支持目标动作。
- ACTION_LIMIT_EXCEEDED：动作幅度超过已批准上限。
- POLICY_CONFLICT：与现有策略或其他活动 Plan 冲突。
- EVIDENCE_STALE：容量、路由或流量证据过期。
- CHANGE_WINDOW_CLOSED：当前不在获准变更窗口。
- APPROVAL_REQUIRED：风险等级要求人工审批。

稳定错误码便于告警、审计、API 调用方处理和自动化测试。不要把所有失败折叠成一个无法分类的“策略错误”。

## 6. 编译前的安全校验：哪些条件必须硬拒绝

### 6.1 前缀与路由安全

每次 BGP 宣告动作至少校验：

- 前缀属于被授权的服务地址空间。
- Prefix 的 Origin ASN、ROA 与 maxLength 符合预期。
- 地址族和 Peer 能力匹配。
- 前缀长度满足 Provider 和上游过滤政策。
- 不会因更具体路由宣告意外扩大吸引范围。
- 不会突破该 Peer、Provider、PoP 和 AFI/SAFI 的前缀数量上限。
- 当前策略不存在冲突的宣告、撤回或属性覆盖操作。

ROA 验证通过不等于 Provider 必然接受该前缀；它也不能代替合同、IRR、Provider Filter 和实际邻接验证。具体范围仍需依赖第 107 课所述路由安全授权链。

### 6.2 方向与属性语义

编译器必须明确区分：

- **本 AS 出向：**LOCAL_PREF、IGP 代价、出口设备和 ECMP 等内部决策。
- **互联网入向：**Provider Community、AS_PATH Prepend、MED、Selective Advertisement 等外部路径影响杠杆。

如果 Intent 要求控制入向流量，却编译成内部 LOCAL_PREF 变化，应直接拒绝，而不是产生一个看似成功但对目标路径无效的动作。

### 6.3 动作冲突与作用范围

需要检测：

- 同一前缀、同一 Peer 上同时存在宣告与撤回。
- 同一动作在父级和子级策略上产生相反结果。
- 同一前缀的多个策略竞争写入不同 Provider Community。
- 选择性公告与全局公告在同一执行批次互相覆盖。
- 两个不同控制器同时修改同一 Peer 的 Export Policy。
- 多个 Plan 对相同 Prefix/Peer/PoP 的执行窗口重叠。
- 回滚计划所依赖的旧配置已被其他变更覆盖。

动作冲突不只是配置语法问题，还包括执行时序和控制权问题。编译器必须能够识别“谁有权写、写的是哪个版本、执行时旧版本是否仍然有效”。

## 7. 证据快照：让决策可重现

### 7.1 最小证据闭包

每次计划都应绑定以下快照：

- Intent 与目标版本。
- 当前生效路由策略与最后一次执行状态。
- Prefix 授权与 RPKI/ROA 验证结果。
- Provider Catalog 与 Peer 能力。
- 目标 Peer 的 Session、AFI/SAFI 和最近路由更新状态。
- 设备 Loc-RIB/Adj-RIB-Out 等可用路由状态。
- 外部 Route Collector 或多视角可见性结果。
- Provider/链路/PoP 的容量和健康状态。
- 流量测量窗口、采样率、归因维度和质量标识。
- 当前活动 Plan、审批记录和最近变更。

快照要有采集时间、来源、版本和缺失字段说明。不能只存一份 JSON 结果却不知道它来自哪个设备、哪个时间窗口和哪个查询口径。

### 7.2 证据新鲜度要按信号类型分别定义

路由状态、接口流量、用户体验和容量数据的更新周期不同。不能使用一个通用 TTL 判断全部证据是否新鲜。

| 证据 | 重点检查 |
|---|---|
| Peer/Session | 最近状态更新时间、重连和 flap |
| RIB/Adj-RIB-Out | 数据是否完整、是否包含目标 AFI/SAFI |
| Route Collector | 观察点位置、采集延迟、是否覆盖目标网络 |
| 接口流量 | 时间窗口对齐、计数器重置、采样率 |
| 用户体验 | ASN/地域归因覆盖、样本量、异常样本 |
| 容量 | 采集时间、预留量、故障承接预算 |
| Provider Catalog | 文档版本、有效期、最近验证 |

任何关键证据缺失或过期，都应降低自动化权限：可继续生成只读分析，但不能自动推广生产动作。

## 8. Simulation、Shadow、Canary：四种证据不能混淆

### 8.1 静态校验

静态校验回答“这个计划是否符合规则”，不回答“真实网络会如何选路”。它可以发现未授权前缀、错误 Peer、过期 Catalog、超限动作和互斥策略。

### 8.2 离线回放

离线回放使用历史路由和流量快照重算候选策略，主要用于：

- 比较策略差异。
- 检查受影响的前缀、Provider 和 PoP。
- 判断是否存在明显的路由黑洞、覆盖扩大或路径吸引力反转。
- 估算目标范围和容量约束是否可能被违反。

回放结果取决于快照完整度、设备策略语义和上游行为建模。它不能模拟所有互联网 AS 的私有策略，也不能证明 Provider 一定按假设处理 Community。

### 8.3 Shadow

Shadow 模式使用真实输入计算“如果采用新策略，控制器会输出什么”，但不将动作发送到生产设备。

Shadow 适合验证编译器、规则冲突和决策差异；它不能证明真实 BGP 宣告、远端接收或用户流量变化。

### 8.4 Canary

Canary 是实际生产路由变更，但必须限制在明确授权的范围。例如：

- 一个批准的测试前缀。
- 一个受控 Provider/Peer。
- 一个具备独立容量余量的 PoP。
- 一组可单独观测的服务或地址族。

不要默认使用更具体前缀作为灰度方式。More-specific 宣告可能改变全球路由吸引范围，只有在地址资源、ROA maxLength、上游过滤、容量和回滚路径均明确时才可使用。

Canary 不是“只改一个配置项”这么简单。它必须有真实流量可观测性、停止条件、恢复动作和责任人。

## 9. 分阶段发布：从单点验证到扩大范围

### 9.1 发布阶段

推荐状态机：

~~~text
Draft
  |
Validated
  |
Approved
  |
Shadow
  |
Canary
  |
Rollout
  |
Completed

Any active state
  |-- guardrail violation --> Paused
  |-- explicit rollback ----> RollingBack --> RolledBack
  |-- execution unknown ----> Reconciling --> Paused / Continue
  |-- evidence unavailable -> Paused
~~~

各状态的进入条件必须明确。例如：

- Validated：编译和硬性校验全部通过。
- Approved：所需审批已完成，审批对象与 Plan Digest 一致。
- Shadow：影子差异已生成并完成检查。
- Canary：Canary 范围和退出条件已经批准。
- Rollout：Canary 的路由与流量指标均通过，且执行 epoch 仍有效。
- Completed：最终路由状态与目标一致，真实流量效果达到验收标准。
- Paused：数据不足、状态未知、风险阈值触发或外部依赖异常。
- RollingBack：恢复动作已执行并在读回确认。
- RolledBack：安全基线恢复且证据完整。

### 9.2 灰度维度与顺序

可按以下维度组合灰度：

- Prefix：从专门授权的低风险服务前缀开始。
- Provider：单个上游验证后再扩展到其他上游。
- Peer：避免一次将多个邻居一起改写。
- PoP：先在有足够备用容量的 PoP 验证。
- AFI/SAFI：IPv4/IPv6 分开观察，不假设双栈行为一致。
- Time Window：在业务低风险窗口执行，但仍需容量和监控保障。

灰度粒度越细，越容易定位问题；但过多分段会增加状态复杂度和执行窗口。需要在风险隔离与操作复杂度之间权衡。

### 9.3 每阶段只验证有限假设

例如某次变更只验证“Provider A 对语义化降偏好动作是否按文档生效”。不应在同一批次同时变更 Community、Prepend、Peer 范围和 PoP 容量分配，否则即使流量变化，也很难识别因果来源。

## 10. Route Verification：确认路由实际发生了什么

### 10.1 从近到远的验证层次

1. 控制器本地 Plan 与动作状态。
2. 路由设备配置读回。
3. 本地 BGP Loc-RIB 是否符合预期。
4. Adj-RIB-Out 是否向目标 Peer 发布预期路由和属性。
5. 目标 Peer 或 Provider 是否实际接收（通常需要对端证据或协作验证）。
6. 多个外部 Route Collector 是否观察到路径变化。
7. 目标用户 ASN/地域是否出现符合预期的路径或流量变化。

不同厂商、软件和部署模式提供的观测能力不同。某些设备没有完整保存 Adj-RIB-Out；某些 Peer 无法提供对端接收证据；Route Collector 也只是特定观察点。

### 10.2 BMP 的证据边界

BMP 是获取 BGP 路由视图的监控协议，不是路由控制协议：

- RFC 7854 定义 BMP 监控机制，包括 Peer 状态、Adj-RIB-In 视图和路由监控消息。
- RFC 9069 扩展了对 Loc-RIB 的监控能力。
- RFC 8671 扩展了 Adj-RIB-Out 监控能力，使设备可以向 BMP Collector 提供本地对邻居宣告的路由视图。

这些能力是否可用，仍取决于设备实现、版本、配置和具体 BMP 会话。即使 Collector 看见本地 Adj-RIB-Out，也不能据此推断远端 Provider 已经接受路由，或互联网所有观察点都已收敛。

### 10.3 路由变化判定应按预期差异

不要只比较“前缀是否存在”。还需要检查：

- 目标 Prefix、Peer、AFI/SAFI 是否正确。
- 属性是否准确，包括 AS_PATH、Community、MED 等。
- 是否意外向非目标 Peer 扩散。
- 是否出现未预期的撤回、路径替换或更具体路由。
- 更新时间是否落在允许窗口。
- 路由状态是否在稳定窗口内持续满足条件。
- 是否存在 Peer flap、路由震荡或更新积压。

## 11. Traffic Verification：路由变更是否改善业务

### 11.1 观察维度

CDN 入向流量工程至少需要结合：

- Provider/Peer 入向带宽、PPS、连接数和峰值。
- PoP 资源利用率及故障承接余量。
- 用户 ASN、运营商、地域和接入类型。
- RTT、丢包、重传、连接成功率和业务错误率。
- CDN 命中率、回源压力及热点影响。
- 服务等级、成本约束和业务优先级。
- 用户体验/RUM 及样本覆盖程度。

路由选择改变后，用户流量不一定立即变化。DNS 缓存、长连接、客户端重试、运营商网络策略、Anycast catchment 和应用层连接复用都会造成反馈延迟。

### 11.2 测量口径必须统一

流量对比至少固定：

- 同一统计窗口长度和时区。
- 同一接口/设备/Provider 的计数口径。
- 同一方向定义：Ingress/Egress 不混淆。
- 同一业务前缀与服务集合。
- 同一 ASN/地域归因逻辑。
- 同一采样率或可校正的采样权重。
- 明确计数器 reset、缺样、延迟和补数状态。

不能将接口总流量的下降直接归因到某个策略，除非已经排除了业务请求量变化、缓存命中率变化、链路故障、容量迁移和其他同期路由变更。

### 11.3 观测覆盖不足时不允许自动调参

例如：

- 目标 Provider 的流量归因缺失。
- 外部路由观察点无法覆盖目标用户网络。
- 采样率变更导致前后窗口不可比较。
- 测量链路延迟超过控制器允许的反馈时延。
- 监控系统正在补数或存在大面积丢样。
- RUM 仅覆盖少量用户，不能代表整个 ASN/区域。

此时正确动作是 Hold/Pause，并标记 Evidence Degraded，而不是把“观测不到目标效果”解释为“路由偏好还不够强”，继续叠加 Prepend 或 Community。

## 12. 自动调优控制器：面对离散路由控制量和非线性网络

### 12.1 不要把 BGP TE 当作连续控制系统

BGP 控制量通常是离散的：

- 某个 Community 是否添加。
- AS_PATH 是否增加一个或几个 ASN。
- 某个前缀是否向指定 Peer 宣告。
- 某个 Peer 的策略是否启用。
- 某条路由是否撤回。

而实际流量份额是多个网络决策叠加后的结果，受远端 LOCAL_PREF、AS_PATH、MED、策略过滤、拓扑和路径收敛影响。输入动作与流量变化之间通常不是线性关系，甚至可能在不同网络出现相反效果。

因此控制器的任务不是精确追踪一个连续百分比，而是在可观测、有约束的离散动作集合中选择下一步，并检查结果是否进入安全目标区间。

### 12.2 推荐控制器护栏

| 护栏 | 作用 |
|---|---|
| Deadband | 目标区间内不再继续调节 |
| Hysteresis | 上调和下调采用不同触发阈值，避免边界来回切换 |
| Cooldown | 一次动作后等待路由传播和流量反馈 |
| Max Step | 限制每轮最多改变一个控制档位或一个动作单位 |
| Single Variable | 一轮只改变一个主要控制变量 |
| Min Sample | 样本数不足不做自动决策 |
| Data Freshness | 观测超过最大延迟则暂停 |
| Confidence Threshold | 结果置信度不足不推进 |
| Capacity Guard | 任何候选路径都必须有容量承接余量 |
| Blast Radius | 限制单次涉及的 Prefix、Peer、PoP 和 Provider 数量 |
| Max Iterations | 连续多轮未改善后转人工分析 |
| Circuit Breaker | 发生异常震荡、错误率或路由异常时停止自动变更 |

### 12.3 简化决策逻辑

例如，目标是将某 Provider 的入口流量保持在安全区间：

1. 检查当前测量数据是否新鲜、样本是否充足。
2. 检查其他 Provider 和 PoP 是否具备承接容量。
3. 检查最近一次策略动作是否已超过冷却时间。
4. 若观测流量处于目标区间，保持当前策略。
5. 若超过上边界，且有经验证的降低吸引力动作，则提出一个最小步长变更。
6. 若低于下边界，不应无条件反向加流；先验证目标 Provider 的容量和质量。
7. 新动作通过 Canary 后，再等待完整传播和观察窗口。
8. 连续若干窗口未达目标或观测质量下降，停止自动调节并请求人工诊断。

每轮动作都必须保存“为什么调整”的输入证据和判定结果，不能只存最终动作。

### 12.4 不能用控制器隐藏策略不确定性

自动控制需要明确的不确定性边界：

- Provider 是否真的执行了 Community 语义。
- 远端 AS 是否忽略或覆盖了路径属性。
- Route Collector 是否看到目标用户所使用的真实路径。
- 业务流量变化是否由路由动作导致。
- 观测窗口是否足以覆盖 DNS 缓存和长连接的迁移时延。

如果这些问题没有被解决，控制器应降低自动化级别，而不是通过更复杂的算法掩盖缺少证据。

## 13. 变更执行：幂等、单写者和未知结果

### 13.1 使用唯一写入权威

同一个 Prefix/Peer/PoP 的出站策略应有唯一写入权威。可以用以下组合定位受控资源：

~~~text
PolicyKey = Service + Prefix + AFI/SAFI + Provider + Peer + PoP + Direction
~~~

控制器执行时需要：

- Owner：哪个控制器或工作流拥有写入权。
- Epoch：本次有效领导权或 fencing token。
- Revision：策略对象版本。
- ExpectedVersion：计划编译时看到的旧版本。
- IdempotencyKey：动作重试时识别同一逻辑操作。
- Lease/Lock：必要时限制并发写入，但不能只依赖租约而没有 fencing。

新控制器获得更高 epoch 后，旧执行者的迟到动作应被拒绝。若设备 API 不支持 fencing，Adapter 需要在写入前后做版本校验和读回，并将残余竞态风险纳入设计。

### 13.2 超时结果未知不能直接重复下发

设备 RPC 超时可能意味着：

- 请求未到达设备。
- 设备已接收但尚未处理。
- 设备已完成动作但回执丢失。
- 设备完成了部分动作。
- 设备状态已变化，但观察流尚未更新。

正确流程是标记 Unknown，读取设备配置、RIB 和相关观察状态，根据实际结果决定继续、补偿或人工介入。不能把网络超时等价为动作失败，也不能盲目重复 Add/Withdraw。

### 13.3 变更状态与观测状态分离

执行状态可以是：

- Pending
- Submitted
- Applied
- Unknown
- Rejected
- Compensating
- Compensated
- Failed

观测状态则应独立记录：

- LocalRouteExpected
- AdjRIBOutExpected
- ExternalVisibilityExpected
- TrafficEffectExpected
- EvidenceStale
- EvidenceMissing

不要用一个枚举同时表示设备写入进度和互联网传播效果，否则状态转换会出现无法解释的跳跃。

## 14. Rollback 与紧急撤告：两条不同的恢复通道

### 14.1 常规回滚

常规回滚恢复的是上一个已知安全的策略版本：

- 读取当前策略和设备状态。
- 比较变更前快照与当前状态。
- 生成反向 Plan，而不是简单反转请求参数。
- 校验旧版本所依赖的 Provider Catalog 和授权是否仍然有效。
- 执行补偿动作并读回。
- 重新观察外部路由和真实流量。
- 记录回滚后业务是否恢复。

如果原 Provider Catalog 已过期，不应盲目恢复其中的 Community 值；应先重新确认语义和可用性。

### 14.2 紧急撤告

紧急撤告可能用于路由劫持、严重黑洞、错误扩散或安全事故。它与常规调优回滚不同：

- 触发条件、授权和优先级应独立定义。
- 执行路径应尽可能短，避免被普通调优任务排队阻塞。
- 应明确影响范围和可能的流量转移风险。
- 撤告后仍要验证本地状态、上游视图和用户流量。
- 紧急动作完成后需要事后复盘和补齐审批证据。

紧急撤告不是一个可以被普通自动优化器频繁调用的降流量手段。它可能影响全网可达性，必须与常规 TE 动作进行权限隔离。

## 15. 多控制器协同与策略冲突

常见冲突来源：

- 容量控制器希望降低某 Provider 的流量。
- 成本控制器希望增加某低成本 Provider 的流量。
- 体验控制器希望把特定 ASN 导向低延迟路径。
- 维护控制器正在排空一个 PoP。
- 运维人员正在执行临时策略。

解决方式不是让多个控制器同时修改路由属性，而是：

1. 各控制器提交 Intent，不直接写设备。
2. 由 Policy Arbiter 汇总目标、约束和优先级。
3. 先执行不可违反的硬约束：路由安全、授权、容量、维护状态。
4. 再评估体验、成本和流量分配目标。
5. 对冲突给出明确原因和被抑制的目标。
6. 仅由一个执行器提交最终 Plan。
7. 使用策略 revision 与 epoch 防止过期控制器覆盖新决策。

策略仲裁应输出可审计的解释，例如“成本目标未执行，因为候选 Provider 容量余量不足”，而不是只输出一个最终权重或 Community 列表。

## 16. 可观测性、审计和运营看板

每次自动调优至少应记录：

- Intent ID、revision、目标和约束。
- Evidence Snapshot ID、时间、数据源、采样率和质量标签。
- Provider Catalog 版本与过期时间。
- 编译器版本和策略版本。
- 旧策略与新策略的完整差异。
- 风险评分、影响范围和审批链。
- Canary/正式执行的每一步状态。
- 设备 RPC 回执、超时和读回结果。
- 本地 RIB、Adj-RIB-Out 与外部路由视图。
- 流量窗口、容量变化、质量指标和样本量。
- 自动控制器每轮判定、动作、冷却期和停止原因。
- Rollback/紧急撤告记录及最终业务恢复证据。

运营看板建议分成四个区域：

1. **Intent/Plan：**目标、计划版本、风险、审批、执行阶段。
2. **Routing：**设备状态、RIB、Adj-RIB-Out、Peer、外部可见性。
3. **Traffic/Service：**Provider/PoP 流量、容量、质量、RUM。
4. **Control Loop：**当前控制量、上一动作、冷却倒计时、数据质量、下一轮决策和停止原因。

最重要的是展示证据之间的时间线。策略提交时间、路由更新可见时间、用户连接变化时间必须分开记录，否则很容易对因果关系做出错误判断。

## 17. Go 实现：编译一个受限的 BGP TE 计划

本示例演示一个窄范围的入向策略编译器，校验以下内容：

- Prefix 格式、掩码规范化和 AFI 匹配。
- Provider、Peer 白名单关系。
- Provider Catalog 版本和有效期。
- 语义化降偏好 Community 是否有目录映射。
- Prepend 次数是否在 Provider 允许范围内。
- 生效窗口是否有效。
- 所有动作均生成受限的 Plan Action，而不是设备 CLI 或原始配置。

示例刻意不支持任意 Community、任意 Route Map、任意配置片段和自动撤告。生产实现还必须增加身份授权、ROA/前缀授权服务、审批、容量检查、并发 fencing、持久化审计和设备读回。

~~~go
package teplan

import (
	"errors"
	"fmt"
	"net/netip"
	"time"
)

type ActionKind string

const (
	ActionProviderCommunity ActionKind = "provider-community"
	ActionASPathPrepend     ActionKind = "as-path-prepend"
)

type Intent struct {
	ID           string
	Revision     uint64
	Prefix       string
	Direction    string
	AFI          string
	ProviderID   string
	PeerID       string
	PoPID        string
	CatalogVer   string
	Action       ActionKind
	Semantic     string
	PrependCount int
	NotBefore    time.Time
	ExpiresAt    time.Time
}

type CommunityRule struct {
	Value   string
	AFI     string
	Enabled bool
}

type Catalog struct {
	ProviderID  string
	Version     string
	ExpiresAt   time.Time
	Peers       map[string]bool
	PoPs        map[string]bool
	MaxPrepend  int
	Communities map[string]CommunityRule
}

type CompiledAction struct {
	Kind         ActionKind
	Prefix       netip.Prefix
	PeerID       string
	PoPID        string
	Community    string
	PrependCount int
}

type Plan struct {
	IntentID       string
	IntentRevision uint64
	CatalogVersion string
	Actions        []CompiledAction
	ValidUntil     time.Time
}

var (
	ErrInvalidIntent   = errors.New("invalid intent")
	ErrCatalogMismatch = errors.New("provider catalog mismatch")
	ErrOutOfScope      = errors.New("target out of provider scope")
	ErrActionDenied    = errors.New("action denied")
)

func Compile(in Intent, cat Catalog, now time.Time) (Plan, error) {
	if in.ID == "" || in.Revision == 0 || in.ProviderID == "" ||
		in.PeerID == "" || in.PoPID == "" || in.CatalogVer == "" ||
		in.Direction != "inbound" {
		return Plan{}, ErrInvalidIntent
	}

	prefix, err := netip.ParsePrefix(in.Prefix)
	if err != nil || !prefix.IsValid() || prefix != prefix.Masked() {
		return Plan{}, fmt.Errorf("%w: prefix must be canonical", ErrInvalidIntent)
	}
	if (prefix.Addr().Is4() && in.AFI != "ipv4") ||
		(prefix.Addr().Is6() && in.AFI != "ipv6") {
		return Plan{}, fmt.Errorf("%w: AFI mismatch", ErrInvalidIntent)
	}
	if in.NotBefore.IsZero() || in.ExpiresAt.IsZero() ||
		!in.NotBefore.Before(in.ExpiresAt) ||
		now.Before(in.NotBefore) || !now.Before(in.ExpiresAt) {
		return Plan{}, fmt.Errorf("%w: invalid execution window", ErrInvalidIntent)
	}

	if cat.ProviderID != in.ProviderID ||
		cat.Version != in.CatalogVer ||
		cat.ExpiresAt.IsZero() || !now.Before(cat.ExpiresAt) {
		return Plan{}, ErrCatalogMismatch
	}
	if !cat.Peers[in.PeerID] || !cat.PoPs[in.PoPID] {
		return Plan{}, ErrOutOfScope
	}

	action := CompiledAction{
		Kind:   in.Action,
		Prefix: prefix,
		PeerID: in.PeerID,
		PoPID:  in.PoPID,
	}

	switch in.Action {
	case ActionProviderCommunity:
		rule, ok := cat.Communities[in.Semantic]
		if !ok || !rule.Enabled || rule.Value == "" || rule.AFI != in.AFI {
			return Plan{}, ErrActionDenied
		}
		action.Community = rule.Value

	case ActionASPathPrepend:
		if in.PrependCount < 0 || in.PrependCount > cat.MaxPrepend {
			return Plan{}, ErrActionDenied
		}
		if in.PrependCount == 0 {
			return Plan{}, ErrActionDenied
		}
		action.PrependCount = in.PrependCount

	default:
		return Plan{}, ErrActionDenied
	}

	return Plan{
		IntentID:       in.ID,
		IntentRevision: in.Revision,
		CatalogVersion: cat.Version,
		Actions:        []CompiledAction{action},
		ValidUntil:     minTime(in.ExpiresAt, cat.ExpiresAt),
	}, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
~~~

### 17.1 单元测试重点

测试不应只覆盖正常编译，还应覆盖安全拒绝：

~~~go
package teplan

import (
	"errors"
	"testing"
	"time"
)

func fixture() (Intent, Catalog, time.Time) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	in := Intent{
		ID: "intent-1", Revision: 3,
		Prefix: "203.0.113.0/24", Direction: "inbound", AFI: "ipv4",
		ProviderID: "provider-a", PeerID: "peer-a",
		PoPID: "pop-a", CatalogVer: "v7",
		Action: ActionProviderCommunity,
		Semantic: "lower-preference",
		NotBefore: now.Add(-time.Minute),
		ExpiresAt: now.Add(time.Hour),
	}
	cat := Catalog{
		ProviderID: "provider-a", Version: "v7",
		ExpiresAt: now.Add(2 * time.Hour),
		Peers: map[string]bool{"peer-a": true},
		PoPs: map[string]bool{"pop-a": true},
		MaxPrepend: 3,
		Communities: map[string]CommunityRule{
			"lower-preference": {
				Value: "64500:100", AFI: "ipv4", Enabled: true,
			},
		},
	}
	return in, cat, now
}

func TestCompileCommunity(t *testing.T) {
	in, cat, now := fixture()
	plan, err := Compile(in, cat, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Actions) != 1 || plan.Actions[0].Community != "64500:100" {
		t.Fatalf("unexpected plan: %+v", plan)
	}
}

func TestCompileRejectsNonCanonicalPrefix(t *testing.T) {
	in, cat, now := fixture()
	in.Prefix = "203.0.113.7/24"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("want ErrInvalidIntent, got %v", err)
	}
}

func TestCompileRejectsAFIMismatch(t *testing.T) {
	in, cat, now := fixture()
	in.AFI = "ipv6"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("want ErrInvalidIntent, got %v", err)
	}
}

func TestCompileRejectsExpiredCatalog(t *testing.T) {
	in, cat, now := fixture()
	cat.ExpiresAt = now
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrCatalogMismatch) {
		t.Fatalf("want ErrCatalogMismatch, got %v", err)
	}
}

func TestCompileRejectsCatalogVersionMismatch(t *testing.T) {
	in, cat, now := fixture()
	in.CatalogVer = "v6"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrCatalogMismatch) {
		t.Fatalf("want ErrCatalogMismatch, got %v", err)
	}
}

func TestCompileRejectsPeerOutsideProvider(t *testing.T) {
	in, cat, now := fixture()
	in.PeerID = "peer-b"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("want ErrOutOfScope, got %v", err)
	}
}

func TestCompileRejectsPoPOutsideProvider(t *testing.T) {
	in, cat, now := fixture()
	in.PoPID = "pop-b"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("want ErrOutOfScope, got %v", err)
	}
}

func TestCompileRejectsOutboundIntent(t *testing.T) {
	in, cat, now := fixture()
	in.Direction = "outbound"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("want ErrInvalidIntent, got %v", err)
	}
}

func TestCompileRejectsUnknownCommunitySemantic(t *testing.T) {
	in, cat, now := fixture()
	in.Semantic = "arbitrary-value"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrActionDenied) {
		t.Fatalf("want ErrActionDenied, got %v", err)
	}
}

func TestCompileRejectsPrependAboveProviderLimit(t *testing.T) {
	in, cat, now := fixture()
	in.Action = ActionASPathPrepend
	in.PrependCount = 4
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrActionDenied) {
		t.Fatalf("want ErrActionDenied, got %v", err)
	}
}

func TestCompileRejectsExpiredIntent(t *testing.T) {
	in, cat, now := fixture()
	in.ExpiresAt = now
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrInvalidIntent) {
		t.Fatalf("want ErrInvalidIntent, got %v", err)
	}
}

func TestCompileRejectsUnsupportedAction(t *testing.T) {
	in, cat, now := fixture()
	in.Action = "raw-device-config"
	if _, err := Compile(in, cat, now); !errors.Is(err, ErrActionDenied) {
		t.Fatalf("want ErrActionDenied, got %v", err)
	}
}
~~~

### 17.2 示例的适用边界

- 示例只说明如何把已授权 Intent 编译成受限动作。
- 示例没有验证 ROA、IRR、Provider 合同或真实前缀授权；这些必须来自独立、可信的授权快照。
- 示例中的 Community 是测试数据，不代表任何真实运营商的社区语义。
- 示例没有连接 GoBGP、FRR 或路由设备。
- 示例没有实现策略数据库、审批、fencing、执行重试、BMP 或流量分析。
- Compile 的成功只代表本示例定义的静态条件通过，不代表生产变更可执行。

## 18. 测试与验证体系

### 18.1 分层测试

| 层级 | 测试对象 | 主要验证 |
|---|---|---|
| Unit | Intent Parser / Compiler / Guardrail | 边界条件、拒绝逻辑、稳定错误码 |
| Property | Prefix/Action/Version 组合 | 不变量、非法输入拒绝 |
| Replay | 历史路由与流量快照 | 结果可复现、策略差异 |
| Shadow | 生产只读输入 | 计划输出、规则冲突、决策解释 |
| Adapter Integration | GoBGP/FRR 适配器 | API、幂等、读回、异常语义 |
| Lab Protocol | 模拟 Peer/路由器 | 宣告、撤回、属性编码和传播 |
| Provider Validation | 真实上游邻接 | Community 语义、过滤与实际接收 |
| Production Canary | 有授权的真实流量 | 路由可见性、容量、质量与回滚 |

这些测试层不能互相替代。Go 单元测试通过不等于 BGP 协议集成通过；实验室 Peer 通过不等于运营商策略验证通过；Provider 接收路由也不等于目标用户流量一定迁移。

### 18.2 必须覆盖的故障注入

- Provider Catalog 变更或突然过期。
- Peer 会话中断、路由刷新和重新收敛。
- 设备 API 超时但动作实际成功。
- BMP/Route Collector 中断或数据积压。
- 流量采集延迟、丢样、采样率改变和计数器 reset。
- Canary 目标流量没有变化。
- 目标 Provider 流量下降但其他 Provider 容量不足。
- PoP 健康状态变化或故障域容量下降。
- 两个控制器并发提交同一 PolicyKey。
- 旧 Plan 在新 epoch 生效后迟到执行。
- 回滚时旧策略依赖的 Provider 能力已经失效。
- 变更完成后业务指标恶化但路由状态看似正常。

### 18.3 Go 本地检查命令

将示例代码放入独立临时模块后，可执行：

~~~bash
gofmt -w .
go test -race ./...
go vet ./...
~~~

这些命令只验证 Go 代码质量与本地逻辑，不构成 GoBGP/FRR API 集成、BGP 协议互通、真实 Provider Community 生效或生产流量效果验证。

## 19. 典型设计误区

| 误区 | 问题 | 正确做法 |
|---|---|---|
| 把流量目标百分比直接转成 Prepend 次数 | 不存在稳定线性映射 | 以受限动作试探，并测量实际效果 |
| 只看配置 RPC 返回成功 | 设备接受不代表路由传播 | 读回设备状态并观察 RIB/Adj-RIB-Out |
| 只看 BMP 或 Route Collector | 观察点不代表全部互联网路径 | 结合多个路由视图和真实流量 |
| 把 Shadow 结果当作生产验证 | Shadow 没有真正发送路由 | 必须有受控 Canary |
| 数据没达到目标就继续加动作 | 可能是观测延迟或采集异常 | 先判断数据质量和反馈窗口 |
| 多个控制器同时改同一 Peer | 策略覆盖和震荡 | 单写者、仲裁、revision 和 epoch |
| 超时就重试设备命令 | 可能重复执行或覆盖新策略 | 标记 Unknown，读回后决策 |
| 回滚只是反向操作 | 当前状态可能已经被其他策略修改 | 基于当前状态和安全快照生成补偿 Plan |
| 普通自动调优执行撤告 | 可能造成更大范围的业务不可达 | 紧急撤告独立授权和执行通道 |
| 仅依靠 RPKI Valid 就认为 Provider 会接受 | Provider 过滤、合同和配置仍可能拒绝 | 同时验证前缀授权、过滤政策和上游证据 |

## 20. 面试回答框架：如何设计 BGP TE 自动化闭环

建议按以下顺序表达：

1. **先定义目标与方向：**明确是用户到 Edge 的入向 TE，还是本 AS 出向选路，确定 Prefix、Provider、Peer、PoP 和地址族。
2. **建立意图与外部能力目录：**业务只提交语义化目标，Provider Community 和动作限制由带版本的 Catalog 解析。
3. **进行策略编译：**加载前缀授权、ROA、Peer、容量、策略版本和观测快照，生成不可变 Change Plan。
4. **执行静态校验与审批：**检查范围、冲突、动作上限、变更窗口、影响面和回滚路径。
5. **先回放/影子，再 Canary：**离线与 Shadow 验证计划，只有 Canary 才能证明真实生产路由动作及其有限范围内的结果。
6. **分层验证：**分别检查设备回执、本地 RIB、Adj-RIB-Out、外部可见性和真实用户流量。
7. **用护栏控制自动调优：**依赖样本质量和数据新鲜度，使用死区、滞回、冷却期、最大步长、容量保护和最大迭代次数。
8. **通过单写者和版本控制保证执行安全：**使用 PolicyKey、revision、epoch 和幂等键处理并发、过期计划与超时未知。
9. **区分常规回滚与紧急撤告：**前者恢复已知安全版本，后者拥有独立授权与快速执行路径。
10. **保存证据闭环：**从业务目标、编译计划、设备回执到外部路由和真实流量均可审计、可复盘。

高质量回答的重点不是某个算法能否“自动调到 30%”，而是能否解释 **控制权限、Provider 契约、证据可信度、路由与流量分层验证、反馈延迟和失败恢复**。

## 21. 设计自测

1. 一个业务要求将 Provider A 的流量从 60% 降低到 40%，你会如何把目标转成可执行 Intent？为什么不能直接指定 Prepend 次数？
2. Provider 更新了 Community 文档，但 Catalog 还未审批，自动化系统应如何处理已编译但未执行的 Plan？
3. 设备 API 返回成功，但 Adj-RIB-Out 没有出现目标 Community，你如何区分配置成功、策略生效和观测延迟？
4. 本地路由与外部 Collector 都看到变化，但真实流量占比没有变化，可能有哪些原因？下一步应如何采证？
5. 流量采集延迟突然变大，控制器连续几轮认为目标未达到。如何阻止它继续叠加 Prepend？
6. 两个控制器同时针对相同 Prefix/Peer 提交变更，如何保证只有一个有效写入者？
7. 某次动作执行超时，但设备可能已经完成。如何避免盲目重试？
8. Canary 阶段路由变化正常，但其他 Provider 的 N-1 容量余量不满足。是否允许扩大 Rollout？为什么？
9. 回滚所依赖的 Provider Catalog 已经失效，应如何恢复？
10. 发生路由泄漏或前缀劫持时，紧急撤告流程与常规 TE 回滚有何不同？

## 22. 参考标准与资料

- [RFC 4271 - A Border Gateway Protocol 4 (BGP-4)](https://www.rfc-editor.org/rfc/rfc4271)：BGP 路由信息与路径属性基础。
- [RFC 7854 - BGP Monitoring Protocol (BMP)](https://www.rfc-editor.org/rfc/rfc7854)：BMP 监控 BGP Peer 和路由视图；BMP 是监控接口，不是路由控制协议。
- [RFC 8671 - Support for Adj-RIB-Out in BMP](https://www.rfc-editor.org/rfc/rfc8671)：扩展 BMP 对 Adj-RIB-Out 的监控能力。
- [RFC 9069 - Support for Local RIB in BMP](https://www.rfc-editor.org/rfc/rfc9069)：扩展 BMP 对 Loc-RIB 的监控能力。
- [RFC 9234 - Route Leak Prevention and Detection Using Roles in UPDATE and OPEN Messages](https://www.rfc-editor.org/rfc/rfc9234)：BGP Role 与 OTC 的路由泄漏预防和检测机制。
- [RFC 7454 - BGP Operations and Security](https://www.rfc-editor.org/rfc/rfc7454)：BGP 运营和安全最佳实践。

> **最终边界：**BGP TE 自动化是一个跨越业务意图、策略编译、路由控制、外部传播和真实流量观测的分布式控制系统。任何自动化程度都必须受限于可验证的 Provider 契约、可信证据、清晰授权、容量护栏和可执行的恢复路径。