# 第一百一十三课：GSLB BGP 路由策略冲突治理与全局策略仲裁

> **课程定位：**面向多 PoP、多 Provider、多控制器的 CDN 网络，解决容量控制、用户体验优化、成本优化、维护排空、安全处置和人工运维同时影响同一 BGP 策略资源时的冲突问题。本课聚焦 BGP 路由策略资源的作用域建模、冲突图、优先级语义、全局约束仲裁、人工覆盖和单写者决策，不重复第 88 课的一般 GSLB 规则冲突分析，也不重复第 108 课的设备对账和第 112 课的 TE 计划编译与执行闭环。

> **核心原则：**先判断候选策略是否满足不可覆盖的授权与路由安全约束，再对可行候选做业务目标仲裁。不得使用简单的“最后写入者获胜”、数值优先级相加或多个控制器直接覆盖设备配置来解决冲突。无法得到唯一、可解释且满足全局约束的结果时，应保持当前已知安全状态并转人工处理。

## 1. 学习目标与问题边界

完成本课后，应能够：

- 定义 BGP Policy Resource Key，精确描述某个策略动作影响的服务、前缀、方向、Provider、Peer、PoP 和地址族。
- 识别完全相同、前缀包含、目标维度重叠、时间窗口相交和跨控制器的策略冲突。
- 区分硬约束、运营保护、业务目标和优化偏好，避免把所有策略压成一个可互相覆盖的 priority 数字。
- 为容量、质量、成本、维护、安全事件和人工操作建立可解释的优先级语义。
- 将重叠作用域切分为互斥的原子策略单元，避免宽范围策略意外覆盖局部例外。
- 构造冲突图和冲突连通分量，识别可以独立仲裁的策略集合。
- 设计确定性仲裁：相同动作可合并，优先级明确时按既定规则选择，最高优先级仍冲突时暂停而不是随机决胜。
- 在候选策略选择后执行容量、前缀传播、Provider/Peer 关系和全局资源约束的二次检查。
- 处理人工临时覆盖、紧急处置、维护冻结、过期 Intent 和过期审批。
- 通过 revision、epoch、单写者、幂等键和决策审计保证仲裁结果可执行、可重现。

本课讨论的是**控制面如何决定哪一个路由策略意图有权生效**，不是 BGP Speaker 收到多条路径后如何运行标准路径选择算法。BGP Best Path 决策和策略仲裁是不同层次：

- BGP 路径选择处理同一前缀的候选路径及其属性。
- 本课的策略仲裁处理不同控制器、运维人员和业务目标提交的配置意图。
- Route Adapter/设备执行器负责把已批准的唯一决策落实到设备，见第 108 课。
- 第 112 课负责将已仲裁的 TE Intent 编译成受限 Change Plan，并完成灰度与观测闭环。

## 2. 为什么多控制器会发生 BGP 策略冲突

### 2.1 同一条路由可能同时被多个目标影响

例如，某个 CDN 前缀在 Provider A 的入口策略可能同时受到以下请求影响：

- 容量控制器：Provider A 的带宽接近上限，希望降低其入口吸引力。
- 体验控制器：某些 ASN 访问 Provider A 的时延较低，希望保留该入口。
- 成本控制器：Provider A 的单位流量成本较高，希望减少使用。
- 维护控制器：Provider A 的某个 Peer 正在维护，希望临时排空。
- 安全控制器：发现某个前缀传播异常，希望阻止该前缀向特定邻居发布。
- 人工运维：正在执行故障处置，希望冻结自动化策略或临时回退到已知版本。

这些请求单独看都可能合理，但不能同时写入同一个 Export Policy。比如一方添加 Provider 降偏好 Community，另一方又要求恢复正常吸引力；一个控制器向指定 Peer 撤告，另一个控制器却重新发布相同前缀。

### 2.2 冲突不是简单的“两个值不一样”

需要区分：

- **写入冲突：**两个执行者同时修改同一个策略对象。
- **动作冲突：**同一资源上同时存在互斥动作，例如 Advertise 与 Withdraw。
- **语义冲突：**两个动作表面上不同，但最终效果相反，例如一个 Community 请求降偏好，另一个请求提高偏好。
- **范围冲突：**一个宽范围策略覆盖了更具体的 Provider、Peer 或 PoP 例外。
- **时间冲突：**两个有效期重叠的计划在同一维护窗口内竞争。
- **目标冲突：**成本、容量、质量和业务可用性要求不能同时满足。
- **安全冲突：**候选动作违反前缀授权、Import/Export 过滤、Peer 关系或路由安全约束。
- **版本冲突：**候选计划基于不同的策略版本、Provider Catalog 或设备状态编译。

把这些问题都归结为一个“优先级高的覆盖低的”，会遗漏范围、时序和安全语义。

### 2.3 不要将策略仲裁与 BGP Best Path 混为一谈

策略仲裁决定“控制器允许向路由设备提交什么配置”。BGP Best Path 决定“路由进程在符合本地策略的候选路径中选择哪一条”。

例如：

- LOCAL_PREF 是本 AS 内部路径偏好的一部分，不是多个业务控制器之间的仲裁优先级。
- Provider Community 是运营商定义的外部策略接口，不应被当成全网通用的业务优先级。
- AS_PATH 长度影响路径比较，但不代表本系统中某个 Intent 的优先级。
- MED 的比较范围和对端策略受 BGP 规则及实现配置约束。

仲裁器不能用 BGP 属性值替代控制面策略优先级，也不能因为某个动作生成了“更高的 LOCAL_PREF”就认为它有权覆盖另一个业务目标。

## 3. 策略仲裁的领域对象

建议将输入拆成 Intent、Claim、Constraint、Decision 和 Execution Plan 五类对象。

| 对象 | 职责 | 关键字段 |
|---|---|---|
| PolicyIntent | 控制器或人工表达的目标 | intent_id、source、revision、owner、valid_window |
| PolicyClaim | Intent 对某个资源提出的具体动作 | resource_key、action、value、priority_class |
| HardConstraint | 不允许被普通策略覆盖的条件 | authorization、ROA、filter、capacity_floor、peer_role |
| ArbitrationDecision | 仲裁结果及理由 | winners、coalesced、held、rejected、reason_codes |
| ExecutionPlan | 供第 112 课编译器和执行器消费的结果 | policy_revision、epoch、approved_scope、diff |

### 3.1 Intent 与 Claim 必须分开

一个 Intent 可能影响多个前缀、多个 Provider 和多个 Peer。仲裁时不能简单地把整个 Intent 视为一个不可拆分的对象，否则某个局部冲突会导致完全无关的其他动作也被阻塞。

建议处理顺序：

1. Intent 描述业务目标与约束。
2. Planner 将 Intent 展开为针对明确路由资源的 Claim。
3. Scope Resolver 将重叠作用域切分为互斥的原子单元。
4. Arbiter 在每个原子单元及其全局约束下做决定。
5. Decision Composer 将兼容决策重新组合成可执行 Plan。

这样既能局部处理冲突，也能避免不相关的前缀被一起阻断。

### 3.2 Claim 的最小字段

- claim_id：单个策略声明唯一标识。
- intent_id / intent_revision：来源 Intent 及其版本。
- source_type：Capacity、Quality、Cost、Maintenance、Security、Operator 或 Experiment。
- owner：负责该目标的控制器或责任人。
- resource_key：明确的 BGP 策略资源范围。
- action：语义化动作，不是任意设备 CLI。
- priority_class：由系统定义的优先级类别，不允许调用方自由传入任意整数。
- constraints：动作的前置条件和不可违反条件。
- evidence_ref：输入数据快照与质量标识。
- valid_from / expires_at：生效时间窗口。
- approval_ref：需要人工审批时的审批记录。
- override_ref：人工覆盖所针对的 Intent/Claim。
- policy_revision / epoch：策略版本与有效写入任期。

## 4. Resource Key：先说清楚到底在争什么

### 4.1 BGP Policy Resource Key

推荐的资源键：

~~~text
PolicyResourceKey =
  Service
  + Prefix
  + AFI/SAFI
  + Direction
  + Provider
  + Peer
  + PoP
  + PolicyStage
~~~

其中：

- Service：服务或业务标识。
- Prefix：被操作的前缀。
- AFI/SAFI：IPv4/IPv6 与单播等地址族语义。
- Direction：Inbound TE 或 Outbound TE。
- Provider：运营商或互联服务对象。
- Peer：具体 BGP 邻居。
- PoP：执行策略的边缘站点。
- PolicyStage：Import、Export 或特定的策略处理阶段。

不能只用 Prefix 作为锁键。相同前缀在不同 Provider、Peer、PoP、方向和策略阶段可能是独立资源；反过来，不同前缀也可能通过覆盖关系和共享容量预算产生关联。

### 4.2 Policy Key 与物理配置对象并非一一对应

设备上的一个 Route Map、Policy Statement 或 Peer Group 可能服务多个前缀和邻居；一个业务 Claim 也可能编译到多个设备对象。

因此要维护两套映射：

- **逻辑资源键：**业务意图和仲裁使用，表达语义作用域。
- **物理配置键：**Route Adapter 使用，表达设备上的实际配置对象。

多个逻辑资源映射到同一物理对象时，执行前仍需合并成单一配置变更，避免两个逻辑上不冲突的 Plan 在设备层覆盖彼此。

### 4.3 方向和策略阶段必须显式化

Inbound 与 Outbound 不能混用；Import Policy 与 Export Policy 也不能用一个模糊的“路由策略”字段代替。

特别是多上游 CDN 场景，控制器可能同时管理：

- 从 Provider 接收的候选路由及其本地偏好。
- 向 Provider 发布的服务前缀和属性。
- 面向客户、Peer、Transit 或 Route Server 的不同公告范围。

Resource Key 必须包含策略方向与阶段，才能避免内部出口选择动作误覆盖外部入口发布策略。

## 5. 冲突检测：从同键判断扩展到作用域相交

### 5.1 作用域相交条件

两个 Claim 只有在以下维度都可能相交时，才需要进入同一个冲突分析：

- Service 相同或一个作用域覆盖另一个。
- Prefix 相同，或一个 CIDR 包含另一个 CIDR。
- AFI/SAFI 兼容。
- Direction 和 PolicyStage 相同。
- Provider、Peer、PoP 范围相同或存在通配/继承关系。
- 有效时间窗口存在交集。

Prefix 包含关系很重要。例如一个策略作用于 203.0.113.0/24，另一个作用于其中的 203.0.113.128/25；它们不是相同字符串，但对后者的路由策略存在覆盖关系。

### 5.2 将重叠作用域切分成原子单元

不要直接对宽范围 Claim 进行“谁优先级高谁覆盖全部”的决策。建议：

1. 收集同一服务与地址族下所有相关 Prefix 边界。
2. 使用 Prefix Trie 或等效 CIDR 分段算法生成互斥、可覆盖的原子前缀集合。
3. 对 Provider、Peer、PoP 等父子范围做同样的显式展开。
4. 对时间窗口按起止边界切分为互不重叠的时间片。
5. 将每个 Claim 投影到它覆盖的原子单元。
6. 在每个原子单元上进行仲裁，再将结果合并。

原子化之后，仲裁输入中的 Resource Key 应代表一个明确且互不重叠的策略范围。这样某个 /25 的人工例外不会无意覆盖同一 /24 下的其他 /25。

### 5.3 不能把“更具体”当作自动获胜

前缀更具体只能说明作用范围更窄，不表示它天然更有权覆盖父级策略。一个未经授权的 /25 不能因为更具体就越过前缀授权和 Export Filter。

可以允许业务策略中的显式局部例外，但必须有：

- 明确的父策略引用。
- 允许覆盖的动作类型。
- 审批人与有效期。
- 不可覆盖的硬约束列表。
- 单独的路由传播和容量验证。

## 6. 冲突分类与检测结果

| 冲突类型 | 示例 | 默认处理 |
|---|---|---|
| Identical Claim | 两个控制器提出相同 Community 动作 | 合并来源与审计，不重复写设备 |
| Write-Write | 两个执行器更新同一 Peer Export Policy | 单写者拒绝并发执行 |
| Opposite Action | 同一前缀同时 Advertise 与 Withdraw | 按硬约束和优先级仲裁；不明确则 Hold |
| Attribute Conflict | 对同一 Peer 设置不同 Community/Prepend | 检查语义与优先级；同级不唯一则 Hold |
| Scope Overlap | /24 策略覆盖 /25 特例 | 原子化后局部仲裁 |
| Time Overlap | 维护排空与成本优化时间窗口重叠 | 按时间片和维护状态处理 |
| Objective Conflict | 低成本 Provider 容量不足但成本控制器希望加流 | 全局容量约束否决不可行方案 |
| Policy-Stage Conflict | Import 调整意图误作用于 Export | 类型/方向校验拒绝 |
| Version Conflict | 计划基于旧 Catalog 或旧策略版本 | 重新编译或拒绝 |
| Propagation Conflict | 新公告导致违反 Provider/Peer 路由传播关系 | 安全约束硬拒绝 |
| Physical Mapping Conflict | 不同逻辑 Claim 最终修改同一个设备策略对象 | 合并物理配置计划后再提交 |

检测结果不应只有 conflict=true。至少需要保存冲突对象、相交范围、冲突类别、阻断原因、责任主体、涉及版本与下一步处理建议。

## 7. Hard Constraint：不可参与普通优先级竞争的约束

### 7.1 先过滤，再排序

安全与授权条件不应参与普通目标之间的“竞价”。如果前缀未经授权，即使人工审批或紧急控制器提出发布动作，也不能通过提高优先级使其合法化。

建议将校验分成两组：

**不可覆盖的硬约束：**

- 服务、前缀和 Origin ASN 的发布授权。
- ROA/最大长度与地址资源约束。
- Provider、Peer、PoP 和 AFI/SAFI 的能力与作用域。
- Import/Export Filter 及 max-prefix 安全阈值。
- BGP Role / OTC 对路由传播关系的限制。
- 不允许出现的路由泄漏、意外 more-specific 和越权公告。
- 设备能力、动作白名单和策略签名要求。
- 必须维持的安全容量下限与故障承接余量。
- 变更执行所需的身份、审批、有效 epoch 和策略版本。

**可在硬约束内权衡的业务目标：**

- Provider 成本优化。
- 质量和时延优化。
- 容量分布偏好。
- 普通维护排空目标。
- 实验性流量工程。
- 非关键服务的性能优化。

容量余量需要特别区分：运营定义的最小故障承接水位应当是硬约束；在安全水位之上的容量偏好才可以作为软目标进行仲裁。

### 7.2 RFC 8212 与“默认拒绝”的工程含义

RFC 8212 更新 BGP-4 的 eBGP 默认策略行为：未应用显式 Import Policy 时，从该 eBGP 邻居收到的路由不具备进入决策过程的资格；未应用显式 Export Policy 时，路由不得加入该邻居的 Adj-RIB-Out。该规则支持将“没有明确批准的策略”视为不可发布，而不是默认为允许。<Cite refs={["turn220768search3"]}/>

因此，策略仲裁器输出的动作还必须落入显式的 Import/Export Policy 模型中。不能把“没有冲突”解释为“允许默认传播”。

### 7.3 BGP Role / OTC 是传播约束，不是业务优先级

RFC 9234 定义了 BGP Role 协商和 Only to Customer（OTC）属性，以帮助阻止和检测违反 Provider/Customer/Peer 关系的路由泄漏。它约束路由传播行为，而不是给容量、成本或体验控制器分配优先级。<Cite refs={["turn220768search0","turn220768search1"]}/>

仲裁器应在生成最终公告范围时检查这些传播约束，不能让某个更高优先级的业务 Claim 绕过它们。

### 7.4 边界过滤必须独立于仲裁器

RFC 7454 建议在 BGP 边界配置 Import/Export 过滤，降低误配置对本 AS 和 Peer 的影响。即使控制面仲裁有缺陷，边界过滤仍应形成独立的纵深防御。<Cite refs={["turn220768search2"]}/>

仲裁器不是唯一安全边界；路由设备上的明确过滤、前缀限制和邻居关系仍应独立存在。

## 8. 优先级模型：使用语义类别，不使用任意整数

### 8.1 推荐的优先级层次

硬约束检查通过后，可按以下语义类别仲裁：

| 类别 | 典型来源 | 典型处理 |
|---|---|---|
| Emergency Containment | 路由泄漏、劫持、严重黑洞或安全事故 | 优先进入受控隔离/撤告流程 |
| Maintenance / Freeze | 已审批维护、设备升级、明确的策略冻结 | 在维护范围和时间窗内阻止普通优化覆盖 |
| Approved Operator Override | 有责任人、有理由、有审批、有范围和过期时间的人工覆盖 | 可覆盖普通业务优化意图，但不能绕过硬约束 |
| Service Availability / Capacity | 可用性、故障承接和容量保护目标 | 优先于一般体验与成本优化 |
| Quality / Experience | 时延、丢包、连接质量和 RUM 目标 | 在容量、安全约束内优化 |
| Cost Optimization | Transit 成本、流量价格和结算约束 | 不得使服务违反容量/质量安全边界 |
| Experiment | A/B、探索和策略实验 | 最低优先级，受实验预算和范围限制 |

这是推荐的默认仲裁语义，不是 BGP 协议规定的优先级。组织可以调整部分类别的业务顺序，但必须版本化、经过评审并保持可解释。

### 8.2 紧急处置不等于绕过授权

Emergency Containment 表示在既有授权范围内优先采取安全隔离动作，不表示任何自动化服务都可以任意撤告全网前缀。

紧急通道仍应校验：

- 发起主体身份与角色。
- 动作是否在预授权紧急动作集合内。
- Prefix、Peer 和 PoP 作用域是否允许。
- 影响范围和回滚/恢复责任人。
- 执行后的设备读回与外部路由验证。

如果紧急动作本身没有明确授权，应进入人工紧急审批，而不是让程序默认放行。

### 8.3 人工覆盖不能成为隐形最高优先级

人工 Override 应具备：

- override_id 与关联的 Intent/Claim。
- 操作人、审批人和业务责任人。
- 覆盖原因与证据。
- 精确资源范围。
- 可覆盖的目标类别。
- 生效时间与自动过期时间。
- 不可覆盖的安全约束。
- 事后复核状态。

“人工配置”不天然等于安全；没有审批、范围和期限的手工变更需要被识别为 Drift，并纳入统一策略对账。

## 9. 仲裁算法：确定性决策的处理流水线

### 9.1 推荐阶段

1. **Collect：**从容量、质量、成本、维护、安全和人工入口收集有效 Intent。
2. **Snapshot：**冻结当前策略、Peer/Provider 关系、容量和路由观察证据。
3. **Normalize：**统一 Prefix、AFI/SAFI、方向、Peer、PoP、动作语义和时间。
4. **Expand：**将 Intent 拆为 Claims，并将宽范围作用域投影到原子资源单元。
5. **Authorize：**校验身份、服务权限、前缀授权和动作白名单。
6. **Hard Filter：**应用路由传播、容量安全线、设备能力及策略冻结等硬约束。
7. **Deduplicate：**合并效果相同的 Claims，保留所有来源和审计引用。
8. **Build Conflict Graph：**建立互斥 Claim 之间的冲突边，划分可独立处理的连通分量。
9. **Resolve Component：**按语义优先级、明确覆盖关系及全局约束确定候选结果。
10. **Validate Combined State：**对所有已选动作联合检查容量、前缀数量、传播范围和设备配置冲突。
11. **Explain：**生成胜出、合并、拒绝和 Hold 的原因。
12. **Seal：**绑定输入快照、策略 revision、仲裁规则版本和 epoch。
13. **Execute：**只有封存且通过审批的 Decision 才进入第 112 课执行闭环。

### 9.2 冲突图

将每个 Claim 看作一个节点。两个节点在作用域相交且动作不能共存时建立边：

~~~text
Capacity-A ---- Cost-A
     |              |
     |              |
Quality-A ------ Maintenance-A

Capacity-B       Cost-B
   (separate component)
~~~

图中的一个连通分量可独立仲裁；互不相连的分量可以并行分析。但如果多个分量共享同一个全局容量预算、Peer Group 或物理设备策略对象，最终仍必须通过全局约束阶段联合验证。

### 9.3 优先级不是简单累加分数

不要使用：

- priority 100 + freshness 20 + owner weight 10 这类没有明确业务含义的总分。
- 最新时间戳覆盖旧请求。
- 最后到达的 Intent 自动获胜。
- 更具体的 Prefix 自动覆盖父级硬约束。
- 请求次数越多权重越高。

这些方式会让结果随事件顺序、采集抖动或控制器重启而变化，导致决策难以复现。

推荐使用**词典序优先级 + 显式覆盖关系 + 硬约束过滤**。只有规则明确、结果唯一时才自动选出一个 Claim；最高类别仍存在不同动作时，返回 HOLD_CONFLICT。

### 9.4 仲裁结果必须包含未决状态

Decision 结果至少包括：

- SELECTED：单一候选获胜。
- COALESCED：多个等价 Claim 合并为一个动作。
- SUPERSEDED：低优先级 Claim 被明确覆盖。
- REJECTED：违反硬约束或授权。
- HOLD_CONFLICT：最高优先级仍存在互斥候选。
- HOLD_EVIDENCE：证据过期、缺失或不一致。
- HOLD_GLOBAL_CONSTRAINT：局部候选看似可行，但合并后违反全局预算。
- HOLD_VERSION：执行前策略、Catalog、Peer 或设备版本已经变化。

HOLD 不是系统失败，而是缺少安全、唯一决策时的正确结果。

## 10. 多目标约束：局部最优不等于全局可行

### 10.1 先检查硬约束，再优化目标函数

例如两个 Provider：

- Provider A 价格较低，但当前已接近安全容量上限。
- Provider B 价格较高，但有足够 N-1 故障承接余量。
- 成本控制器希望把更多流量送到 A。
- 容量控制器希望把更多流量送到 B。

即使成本 Claim 在某个单独 Prefix 上获胜，合并到所有 Prefix 后也可能突破 A 的容量安全线。因此需要在局部仲裁后做全局约束检查。

### 10.2 约束优先于软目标

可将问题分成两类：

**硬约束可行性：**

- 每个 Provider/PoP 的预测负载不超过安全容量。
- 关键故障域具备 N-1 或约定的承接余量。
- 前缀宣告数量与最大前缀限制不超限。
- 路由传播符合授权和 Peer Role。
- 维护中的设备或 Peer 不接受普通新配置。
- 变更总影响范围不超出批准预算。

**软目标优化：**

- 降低网络成本。
- 改善用户时延与丢包。
- 均衡 Provider/PoP 的负载。
- 减少路由策略变更频率。
- 维持特定业务的质量偏好。

### 10.3 不可行时不要偷偷降级安全阈值

若所有候选组合都不能满足容量、安全和可达性约束，应该返回 HOLD_GLOBAL_CONSTRAINT，并给出最小冲突集合或关键约束说明。

不能为了让成本目标“有解”就临时降低故障承接比例、忽略 Peer 状态或绕过前缀过滤。硬阈值变更应由独立的容量/风险治理流程审批，而不是在策略仲裁时隐式修改。

## 11. 人工覆盖、维护冻结和紧急处置

### 11.1 人工覆盖应作用于明确的目标类别

例如运维人员可以在批准后要求“在 30 分钟内冻结 Provider A 的普通成本优化”，但这不表示维护冻结范围内任何路由安全动作都不能执行。

需要明确覆盖关系：

- Freeze 是否阻止成本、质量和实验控制器。
- Freeze 是否允许容量控制器执行安全保护。
- Emergency Containment 是否可以打破普通 Freeze。
- Manual Override 能否覆盖某一类软目标。
- 哪些动作仍然必须走独立紧急授权。

建议将 Freeze 表达为对特定 SourceType/ActionClass 的禁入规则，而不是一个全局布尔值。

### 11.2 运维手工改设备后的 Drift 处理

发现设备上的配置与控制面期望不同，不应立即自动覆盖。处理流程：

1. 检测设备读回与期望策略差异。
2. 判断是否来自已登记的人工操作、自动化执行或设备侧恢复。
3. 对未登记变更标记 DRIFT_DETECTED。
4. 冻结相关策略键的普通自动写入。
5. 读取当前 RIB、Adj-RIB-Out、配置和外部可见性。
6. 由责任人确认保留、吸收为新基线或恢复旧策略。
7. 更新 Policy Revision 和审计来源。
8. 恢复唯一写者之后再继续自动化。

### 11.3 紧急处置不应与普通优化队列竞争

紧急撤告或隔离要拥有独立的高优先级执行通道，但结果仍必须写回策略状态机，避免恢复后被普通控制器自动“纠正”回危险配置。

紧急动作结束后，应创建一个受控的恢复 Intent，确认当前前缀授权、Provider 过滤、Peer 状态和容量，再决定是否恢复公告。

## 12. 多控制器架构：意图可以多写，设备配置必须单写

### 12.1 推荐架构

~~~text
Capacity Controller ----\
Quality Controller ------\
Cost Controller ----------> Intent API
Maintenance Controller --/       |
Security Controller -----/        v
Operator Console --------> Intent Registry
                                   |
                              Scope Resolver
                                   |
                             Conflict Graph
                                   |
                            Policy Arbiter
                                   |
                         Global Constraint Check
                                   |
                          Decision & Audit Log
                                   |
                          BGP Policy Compiler
                                   |
                          Single Route Executor
                                   |
                           GoBGP / FRR / Router
                                   |
                         RIB / BMP / Telemetry
                                   |
                           Feedback Controllers
~~~

多个控制器可以提交 Intent，但不能直接持有同一设备策略对象的写权限。一个资源域必须有一个有效执行权威。

### 12.2 单写者边界

可按 Policy Resource Key 或设备策略对象分区：

- 同一资源键只有一个仲裁决策序列。
- 同一物理配置对象只有一个 Route Executor。
- 多个控制器通过 Intent API 发布期望，而不是调用设备 Adapter。
- Leader/Lease 用于协调执行者，epoch/fencing 用于拒绝旧执行者迟到请求。
- Decision Log 使用单调 revision，避免因事件重放重建出不同结果。

### 12.3 分布式仲裁一致性

如果多个仲裁器副本同时运行，需要明确哪些状态必须强一致：

- 当前有效策略 revision。
- 资源键的 owner/epoch。
- 当前活动 Plan 与人工 Freeze。
- 已审批 Override 的有效期和范围。
- 设备执行权与幂等键。
- Decision 的最终提交顺序。

遥测指标可以最终一致，但最终写入授权不能依赖多个副本各自的本地缓存。仲裁决策应先持久化并完成条件提交，再进入执行器。

## 13. Decision Explainability：不仅要告诉用户谁赢了

每次仲裁都应能够回答：

- 哪些 Intent/Claim 参与了本次决策？
- 它们的作用域交集是什么？
- 哪些 Claim 被认定为相同动作并合并？
- 哪些 Claim 因硬约束被拒绝？
- 哪个优先级类别获胜，依据的规则版本是什么？
- 是否存在人工 Override，谁审批、何时过期？
- 哪些 Claim 被 Hold，缺少什么证据或全局可行性？
- 该决策基于哪一版 Provider Catalog、路由状态和容量快照？
- 决策提交后是否被设备接受，是否在 RIB/Adj-RIB-Out 可见？

建议使用稳定的 reason code：

| Reason Code | 含义 |
|---|---|
| HARD_AUTH_DENY | 缺少前缀或目标资源授权 |
| HARD_ROUTE_POLICY_DENY | 违反 Import/Export 或路由传播规则 |
| HARD_CAPACITY_FLOOR | 违反安全容量下限 |
| SCOPE_OVERLAP | 作用域重叠，需拆分或仲裁 |
| PRIORITY_SUPERSEDED | 被明确更高类别策略覆盖 |
| SAME_EFFECT_COALESCED | 等价动作已合并 |
| TOP_PRIORITY_AMBIGUOUS | 最高优先级存在不同动作 |
| OVERRIDE_EXPIRED | 人工覆盖已过期 |
| MAINTENANCE_FROZEN | 目标资源处于维护冻结 |
| EVIDENCE_NOT_FRESH | 输入证据过期或缺失 |
| GLOBAL_BUDGET_UNSAT | 合并结果不满足全局约束 |
| STALE_POLICY_REVISION | 计划基于过期策略版本 |
| STALE_EXECUTION_EPOCH | 执行者已失去写入权 |

审计记录应保留原始 Intent、归一化 Claim、原子作用域、冲突关系、约束判定、最终 Decision 和执行后证据。不要只记录 winner 字段，否则无法解释其他候选为什么没有生效。

## 14. Go 实现：同一原子资源键的确定性仲裁器

本示例聚焦一个已经完成 Scope Partitioning 的原子资源单元。它实现：

- 资源键规范化与前缀掩码检查。
- 过期 Claim、未授权 Claim 和陈旧证据拒绝。
- 固定语义优先级，而不是由调用者提交任意数值。
- 相同动作合并来源。
- 低优先级 Claim 被明确标记为 Superseded。
- 最高优先级存在不同动作时返回 Hold，不随机选取。
- 输出排序稳定，避免 map 遍历顺序影响仲裁结果。

完整系统还需要在调用该仲裁器前完成 Prefix/Provider/Peer/PoP/时间窗口的重叠作用域切分，并在多个原子单元仲裁后进行全局容量与物理设备配置约束检查。

~~~go
package arbiter

import (
	"fmt"
	"net/netip"
	"sort"
	"time"
)

type Priority uint8

const (
	PriorityExperiment           Priority = 10
	PriorityCost                 Priority = 20
	PriorityQuality              Priority = 30
	PriorityAvailability         Priority = 40
	PriorityOperatorOverride     Priority = 50
	PriorityMaintenance          Priority = 60
	PriorityEmergencyContainment Priority = 70
)

type ScopeKey struct {
	Service   string
	Prefix    string
	AFI       string
	Direction string
	Provider  string
	Peer      string
	PoP       string
	Stage     string
}

func (k ScopeKey) Normalize() (ScopeKey, error) {
	if k.Service == "" || k.Provider == "" || k.Peer == "" || k.PoP == "" || k.Stage == "" {
		return ScopeKey{}, fmt.Errorf("incomplete resource key")
	}
	p, err := netip.ParsePrefix(k.Prefix)
	if err != nil || !p.IsValid() || p != p.Masked() {
		return ScopeKey{}, fmt.Errorf("prefix must be canonical")
	}
	if (p.Addr().Is4() && k.AFI != "ipv4") || (p.Addr().Is6() && k.AFI != "ipv6") {
		return ScopeKey{}, fmt.Errorf("AFI mismatch")
	}
	if k.Direction != "inbound" && k.Direction != "outbound" {
		return ScopeKey{}, fmt.Errorf("invalid direction")
	}
	k.Prefix = p.String()
	return k, nil
}

type Claim struct {
	ID                 string
	Source             string
	Key                ScopeKey
	Priority           Priority
	Action             string
	Value              string
	Authorized         bool
	EvidenceFresh      bool
	NeedsApproval      bool
	Approved           bool
	ApprovalRef        string
	OverrideRef        string
	EmergencyPermitRef string
	ExpiresAt          time.Time
}

type Rejection struct{ ClaimID, Reason string }

type Resolution struct {
	Key        ScopeKey
	Status     string
	WinnerID   string
	Coalesced  []string
	Superseded []string
	Deferred   []string
	Reason     string
}

type Result struct {
	Resolutions []Resolution
	Rejected    []Rejection
}

func validate(c Claim, now time.Time) string {
	if c.ID == "" || c.Source == "" || c.Action == "" {
		return "INVALID_CLAIM"
	}
	switch c.Priority {
	case PriorityExperiment, PriorityCost, PriorityQuality, PriorityAvailability,
		PriorityOperatorOverride, PriorityMaintenance, PriorityEmergencyContainment:
	default:
		return "INVALID_PRIORITY"
	}
	if _, err := c.Key.Normalize(); err != nil {
		return "INVALID_RESOURCE_KEY"
	}
	if !c.Authorized {
		return "HARD_AUTH_DENY"
	}
	if !c.EvidenceFresh {
		return "EVIDENCE_NOT_FRESH"
	}
	if c.ExpiresAt.IsZero() || !now.Before(c.ExpiresAt) {
		return "CLAIM_EXPIRED"
	}
	if c.NeedsApproval && (!c.Approved || c.ApprovalRef == "") {
		return "APPROVAL_REQUIRED"
	}
	switch c.Priority {
	case PriorityOperatorOverride:
		if !c.Approved || c.ApprovalRef == "" || c.OverrideRef == "" {
			return "OVERRIDE_NOT_APPROVED"
		}
	case PriorityMaintenance:
		if !c.Approved || c.ApprovalRef == "" {
			return "MAINTENANCE_NOT_APPROVED"
		}
	case PriorityEmergencyContainment:
		if !c.Approved || c.ApprovalRef == "" || c.EmergencyPermitRef == "" {
			return "EMERGENCY_AUTH_REQUIRED"
		}
	}
	return ""
}

func actionKey(c Claim) string { return c.Action + "\x00" + c.Value }

func lessScope(a, b ScopeKey) bool {
	left := [...]string{a.Service, a.Prefix, a.AFI, a.Direction, a.Provider, a.Peer, a.PoP, a.Stage}
	right := [...]string{b.Service, b.Prefix, b.AFI, b.Direction, b.Provider, b.Peer, b.PoP, b.Stage}
	for i := range left {
		if left[i] != right[i] {
			return left[i] < right[i]
		}
	}
	return false
}

func Arbitrate(claims []Claim, now time.Time) Result {
	groups := make(map[ScopeKey][]Claim)
	result := Result{}
	for _, c := range claims {
		if reason := validate(c, now); reason != "" {
			result.Rejected = append(result.Rejected, Rejection{ClaimID: c.ID, Reason: reason})
			continue
		}
		key, _ := c.Key.Normalize()
		c.Key = key
		groups[key] = append(groups[key], c)
	}
	for key, group := range groups {
		maxPriority := PriorityExperiment
		for _, c := range group {
			if c.Priority > maxPriority {
				maxPriority = c.Priority
			}
		}
		var top []Claim
		var superseded []string
		for _, c := range group {
			if c.Priority == maxPriority {
				top = append(top, c)
			} else {
				superseded = append(superseded, c.ID)
			}
		}
		actions := make(map[string][]Claim)
		for _, c := range top {
			actions[actionKey(c)] = append(actions[actionKey(c)], c)
		}
		if len(actions) != 1 {
			result.Resolutions = append(result.Resolutions, Resolution{
				Key: key, Status: "HOLD_CONFLICT",
				Deferred: sorted(superseded), Reason: "TOP_PRIORITY_AMBIGUOUS",
			})
			continue
		}
		var equivalent []Claim
		for _, sameAction := range actions {
			equivalent = sameAction
		}
		sort.Slice(equivalent, func(i, j int) bool {
			return equivalent[i].ID < equivalent[j].ID
		})
		coalesced := make([]string, 0, len(equivalent)-1)
		for _, c := range equivalent[1:] {
			coalesced = append(coalesced, c.ID)
		}
		result.Resolutions = append(result.Resolutions, Resolution{
			Key: key, Status: "SELECTED", WinnerID: equivalent[0].ID,
			Coalesced: coalesced, Superseded: sorted(superseded),
			Reason: "UNIQUE_HIGHEST_PRIORITY_EFFECT",
		})
	}
	sort.Slice(result.Resolutions, func(i, j int) bool {
		return lessScope(result.Resolutions[i].Key, result.Resolutions[j].Key)
	})
	sort.Slice(result.Rejected, func(i, j int) bool {
		if result.Rejected[i].ClaimID == result.Rejected[j].ClaimID {
			return result.Rejected[i].Reason < result.Rejected[j].Reason
		}
		return result.Rejected[i].ClaimID < result.Rejected[j].ClaimID
	})
	return result
}

func sorted(values []string) []string {
	sort.Strings(values)
	return values
}

~~~

### 14.1 单元测试

~~~go
package arbiter

import (
	"testing"
	"time"
)

func fixture(now time.Time) Claim {
	return Claim{
		ID: "claim-cost", Source: "cost-controller",
		Key: ScopeKey{
			Service: "svc-live", Prefix: "203.0.113.0/24",
			AFI: "ipv4", Direction: "inbound",
			Provider: "provider-a", Peer: "peer-a",
			PoP: "pop-a", Stage: "export",
		},
		Priority: PriorityCost,
		Action: "set-provider-community",
		Value: "semantic:lower-preference",
		Authorized: true, EvidenceFresh: true,
		ExpiresAt: now.Add(time.Hour),
	}
}

func TestAvailabilityBeatsCost(t *testing.T) {
	now := time.Now()
	cost := fixture(now)
	availability := cost
	availability.ID = "claim-capacity"
	availability.Source = "capacity-controller"
	availability.Priority = PriorityAvailability
	availability.Value = "semantic:protect-capacity"
	got := Arbitrate([]Claim{cost, availability}, now)
	if len(got.Resolutions) != 1 ||
		got.Resolutions[0].WinnerID != "claim-capacity" ||
		got.Resolutions[0].Superseded[0] != "claim-cost" {
		t.Fatalf("unexpected resolution: %+v", got)
	}
}

func TestEqualPriorityDifferentActionsHold(t *testing.T) {
	now := time.Now()
	a := fixture(now)
	b := a
	b.ID = "claim-cost-2"
	b.Value = "semantic:raise-preference"
	lower := a
	lower.ID = "claim-experiment"
	lower.Priority = PriorityExperiment
	got := Arbitrate([]Claim{a, b, lower}, now)
	if len(got.Resolutions) != 1 ||
		got.Resolutions[0].Status != "HOLD_CONFLICT" ||
		len(got.Resolutions[0].Deferred) != 1 ||
		got.Resolutions[0].Deferred[0] != "claim-experiment" {
		t.Fatalf("want HOLD_CONFLICT with deferred lower claim, got %+v", got)
	}
}

func TestEquivalentClaimsCoalesce(t *testing.T) {
	now := time.Now()
	a := fixture(now)
	b := a
	b.ID = "claim-cost-2"
	b.Source = "second-cost-controller"
	got := Arbitrate([]Claim{b, a}, now)
	if len(got.Resolutions) != 1 ||
		got.Resolutions[0].WinnerID != "claim-cost" ||
		len(got.Resolutions[0].Coalesced) != 1 ||
		got.Resolutions[0].Coalesced[0] != "claim-cost-2" {
		t.Fatalf("unexpected coalescing: %+v", got)
	}
}

func TestUnauthorizedClaimRejected(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.Authorized = false
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "HARD_AUTH_DENY" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestStaleEvidenceRejected(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.EvidenceFresh = false
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "EVIDENCE_NOT_FRESH" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestOperatorOverrideRequiresApproval(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.Priority = PriorityOperatorOverride
	c.Approved = true
	c.ApprovalRef = "approval-123"
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "OVERRIDE_NOT_APPROVED" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestArbitraryPriorityRejected(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.Priority = Priority(11)
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "INVALID_PRIORITY" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestEmergencyClaimRequiresPermit(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.Priority = PriorityEmergencyContainment
	c.Approved = true
	c.ApprovalRef = "approval-incident"
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "EMERGENCY_AUTH_REQUIRED" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestExpiredClaimRejected(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.ExpiresAt = now
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "CLAIM_EXPIRED" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestNonCanonicalPrefixRejected(t *testing.T) {
	now := time.Now()
	c := fixture(now)
	c.Key.Prefix = "203.0.113.1/24"
	got := Arbitrate([]Claim{c}, now)
	if len(got.Rejected) != 1 ||
		got.Rejected[0].Reason != "INVALID_RESOURCE_KEY" {
		t.Fatalf("unexpected rejection: %+v", got)
	}
}

func TestAmbiguousResultIsInputOrderIndependent(t *testing.T) {
	now := time.Now()
	a := fixture(now)
	b := a
	b.ID = "claim-b"
	b.Value = "semantic:raise-preference"
	first := Arbitrate([]Claim{a, b}, now)
	second := Arbitrate([]Claim{b, a}, now)
	if first.Resolutions[0].Status != second.Resolutions[0].Status ||
		first.Resolutions[0].Reason != second.Resolutions[0].Reason {
		t.Fatalf("arbitration depends on input order: %+v / %+v", first, second)
	}
}

~~~

### 14.2 示例的适用边界

- 示例只仲裁已经完成作用域原子化的同一资源键；没有实现 Prefix Trie、时间窗口切分和 Provider/Peer/PoP 继承展开。
- 示例中的 Authorized、EvidenceFresh 和 Approved 是上游校验结果，不是自行可信的调用方布尔值；生产系统必须从权限服务、证据服务和审批记录中加载。
- 示例只输出仲裁结果，不负责持久化 Decision Log、不负责全局容量求解，也不连接 GoBGP/FRR。
- 同优先级不同动作时进入 HOLD；较低优先级候选标记为 Deferred，而不是在未确定 Winner 时错误地记成 Superseded。
- Priority 使用严格枚举；维护、人工覆盖和紧急处置需要各自的审批引用或授权凭据。
- 等价动作的合并只合并逻辑 Claim；物理设备配置仍需在 Route Executor 侧合并生成单一设备事务。

## 15. 全局约束验证：局部胜出之后还要再验一次

### 15.1 选中 Claim 不代表最终 Plan 可执行

多个原子资源键的局部 winner 可能共同导致：

- 某个 Provider 的预计带宽超过安全容量。
- 某个 Peer 的公告前缀数量突破 max-prefix。
- 某个 PoP 被多个服务同时导入，失去 N-1 承接余量。
- 同一个物理 Route Map 被多个逻辑 Plan 生成互相覆盖的配置。
- 同一个社区动作在不同 Peer 上产生不一致的传播范围。
- 维护中的链路被另一个策略意图重新吸引流量。

因此 Arbiter 输出后必须再执行一次全局约束检查。

### 15.2 组合约束校验

可以按以下顺序：

1. 聚合所有选中动作对 Provider/Peer/PoP 的预测负载影响。
2. 计算正常、单故障和维护场景下的容量余量。
3. 聚合前缀数量与地址族配额。
4. 将逻辑动作映射到设备物理策略对象。
5. 检测同一设备对象上的不兼容配置片段。
6. 重新检查 Import/Export Filter、Peer Role 和 Prefix Authorization。
7. 对不满足约束的冲突分量统一 Hold，或在预先定义的求解规则内重新选择可行组合。
8. 记录最小冲突集合与触发的约束 ID。

### 15.3 约束求解与业务偏好

简单场景可使用确定性的规则引擎和有界搜索；多资源、多目标场景可以使用整数规划、约束规划或其他优化方法。

不论采用什么算法，都必须明确：

- 哪些条件是硬约束。
- 哪些目标允许权衡。
- 每个目标的权重或词典序关系由谁批准。
- 相同输入是否保证相同结果。
- 求解超时或找不到可行解时如何处理。
- 是否允许返回多个等价解，以及如何进入人工审批。

不能把优化器输出的一个数值解直接当作可执行策略。结果仍需经过授权、设备能力、路由传播和执行前版本校验。

## 16. 与第 108、111、112 课的接口关系

| 课程 | 负责的问题 | 与本课的交界 |
|---|---|---|
| 第 108 课：Controller/Reconcile | 设备接入、状态读回、单写者和 Fencing | 本课输出唯一 Decision；108 负责执行与对账 |
| 第 111 课：Multi-upstream TE | LOCAL_PREF、Prepend、MED、Provider Community 等控制杠杆 | 本课仲裁这些动作由哪个目标、在哪个范围使用 |
| 第 112 课：TE Automation | Intent 编译、灰度、路由/流量验证和回滚 | 本课把冲突解决后的 Intent/Claims 交给 112 的编译与执行闭环 |
| 第 113 课：Policy Arbitration | 多目标、多控制器和人工操作的最终决策权 | 不实现 BGP Speaker，不直接写设备 |

推荐接口：

- 上游控制器提交 Intent，不提交设备命令。
- Scope Resolver 展开资源键及原子作用域。
- Arbiter 输出 Winner/Coalesced/Hold/Rejected 与理由。
- Global Constraint Validator 检查组合可行性。
- Decision Store 以 revision/epoch 条件提交。
- 第 112 课 Compiler 接收唯一决策，重新检查 Catalog 和证据版本。
- 第 108 课 Executor 执行单一设备计划并读回状态。

如果第 112 课编译时发现 Provider Catalog、Peer 状态或路由状态已变化，应使 Decision 失效并重新仲裁，而不是只重新发送旧动作。

## 17. 运行时状态、幂等与失效策略

### 17.1 Decision 状态机

~~~text
COLLECTING
    |
NORMALIZED
    |
ARBITRATED
    |----> HOLD_CONFLICT
    |----> HOLD_EVIDENCE
    |----> HOLD_GLOBAL_CONSTRAINT
    |
VALIDATED
    |
APPROVED
    |
COMMITTED
    |
EXECUTING
    |
OBSERVING
    |
EFFECTIVE

COMMITTED / EXECUTING
    |----> STALE_REVISION
    |----> STALE_EPOCH
    |----> EXECUTION_UNKNOWN
    |----> ROLLBACK_REQUIRED
~~~

### 17.2 幂等键与仲裁输入摘要

建议生成：

~~~text
DecisionInputDigest =
  Hash(
    SortedIntentRevisions
    + SortedClaimSet
    + ScopePartitionVersion
    + ArbitrationRuleVersion
    + HardConstraintSnapshot
    + PolicyRevision
    + ProviderCatalogVersions
  )
~~~

同一摘要在相同策略规则版本下应生成相同的逻辑仲裁结果。若相同输入产生不同赢家，应视为实现缺陷或隐藏状态泄漏。

### 17.3 失效条件

以下情况应使 Decision 失效或重新验证：

- 有新的高优先级 Intent 到达。
- 人工 Freeze/Override 生效或过期。
- 资源授权、ROA 或 Provider Catalog 发生变化。
- Peer、PoP 或服务拓扑改变。
- 容量证据过期或安全水位变化。
- Policy Revision 已更新。
- 执行 epoch 已被新领导者取代。
- 设备上出现未经登记的 Drift。
- 决策提交到执行之间超过有效时间窗口。

执行器不得将“以前通过的仲裁”视为永久授权。

## 18. 可观测性与运营审计

运营看板应至少提供：

1. **Intent Queue：**按来源、优先级、有效期和作用域展示候选目标。
2. **Conflict Graph：**显示冲突连通分量、互斥边和受影响的原子资源。
3. **Decision Timeline：**显示收集、归一化、仲裁、审批、提交和执行时间。
4. **Constraint Panel：**列出触发的硬约束、容量预算、Peer/Provider 关系和证据新鲜度。
5. **Override Registry：**展示人工覆盖的操作者、审批人、范围和过期时间。
6. **Drift Panel：**比较控制面期望、设备配置读回和路由观察结果。
7. **Execution Status：**关联第 108 课设备执行和第 112 课路由/流量验证结果。

核心指标建议：

- intents_received_total / claims_expanded_total。
- conflicts_detected_total，按类别统计。
- arbitration_hold_total，按原因统计。
- claims_coalesced_total / claims_superseded_total。
- hard_constraint_rejection_total。
- arbitration_duration_seconds，按冲突分量大小分桶。
- stale_decision_total。
- manual_override_active / manual_override_expired_total。
- global_constraint_unsat_total。
- policy_drift_detected_total。
- decision_replay_mismatch_total。

不要只监控仲裁耗时和成功率。仲裁器“很快做出选择”不一定是好事；HOLD 比错误地选出一个危险赢家更安全。

## 19. 测试与故障演练

### 19.1 单元测试与性质测试

- 同一个 Claim 重复到达，仲裁结果保持幂等。
- 输入列表顺序不同，仲裁结果相同。
- 相同优先级、相同动作时结果合并。
- 相同最高优先级、不同动作时必须 HOLD。
- 低优先级 Claim 不得覆盖高优先级 Claim。
- 未授权、过期、审批缺失和陈旧证据均被拒绝。
- Prefix 掩码不规范或 AFI 不匹配时拒绝。
- Override 到期后不能继续参与仲裁。
- 作用域切分后，各原子单元互斥且覆盖范围完整。
- 同一物理策略对象的逻辑 Plan 在设备层不会互相覆盖。

### 19.2 集成与并发测试

- 多控制器同时提交相同 Policy Key。
- 仲裁事务提交时出现 revision 竞争。
- Leader 切换后旧 epoch 的迟到 Decision 被拒绝。
- 执行器超时但设备已修改配置。
- 决策已提交但事件总线重复投递。
- 设备人工修改导致策略 Drift。
- Provider Catalog 更新导致旧 Decision 失效。
- 一个冲突分量 Hold，不应阻塞无关分量。
- 局部仲裁通过，但全局容量校验失败。
- 前缀过滤策略和 Peer Role 变化导致动作重新评估。

### 19.3 专项验收

必须证明：

- 不存在相同物理资源的并发写入者。
- 任何硬约束失败都不能被优先级覆盖。
- 同级互斥策略不会因时间戳或 map 遍历顺序随机决胜。
- 人工 Override 有明确范围、审批、有效期和审计记录。
- 旧 revision/epoch 的请求不能覆盖新状态。
- Decision 能够重放，并解释为什么选择、合并、拒绝或 Hold。
- 仲裁输出经过第 112 课编译和第 108 课执行边界，而不是直接写设备。

## 20. 典型设计误区

| 误区 | 风险 | 正确方式 |
|---|---|---|
| Last Write Wins | 结果取决于事件到达顺序 | 使用 revision、优先级语义和条件提交 |
| 任意整数 priority | 调用方可伪造高优先级 | 使用系统定义的受控类别 |
| 一个 Intent 失败就全局阻塞 | 不相关前缀互相影响 | 拆分 Claim 和原子作用域 |
| 更具体 Prefix 自动获胜 | 局部策略可能越过授权或过滤 | 显式例外 + 硬约束检查 |
| 人工修改一律最高优先级 | 手工错误可长期覆盖安全策略 | 限定审批、范围和 TTL |
| 只做局部仲裁 | 多个局部 Winner 合并后超容量 | 增加全局约束验证 |
| 多个控制器直接调设备 | 配置覆盖和不可解释的 Drift | 多写 Intent、单写设备 |
| 最高优先级相同就按时间决胜 | 观测抖动改变赢家 | 不同动作进入 HOLD |
| 仲裁通过后永久有效 | 环境与 Catalog 可能已经变化 | Decision 版本化和执行前失效检查 |
| 用 BGP 属性值表示业务优先级 | 混淆路径选择与控制器仲裁 | 独立的 Priority Class 与 Route Action |

## 21. 面试回答框架：如何设计多控制器 BGP 策略仲裁

建议按以下顺序表达：

1. **定义资源键：**Service、Prefix、AFI/SAFI、Direction、Provider、Peer、PoP 和 Policy Stage。
2. **将 Intent 展开为 Claim：**不要让一个大 Intent 因局部冲突而全局失败。
3. **处理作用域重叠：**对 Prefix、Provider/Peer/PoP 和时间窗口做原子化切分。
4. **先执行硬约束：**授权、ROA、Import/Export Filter、Peer Role、容量安全线和设备能力不能被业务优先级覆盖。
5. **建立冲突图：**识别同动作、互斥动作、目标冲突和全局资源约束。
6. **按语义类别仲裁：**紧急安全处置、维护冻结、批准的人工覆盖、可用性/容量、质量、成本和实验目标依次处理。
7. **确定性处理平局：**相同动作合并；最高类别存在不同动作则 HOLD，不用时间戳或随机顺序决胜。
8. **检查全局可行性：**局部赢家合并后再次检查 Provider/PoP 容量、前缀数量、传播关系和物理配置对象。
9. **单写者与版本提交：**使用 revision、epoch、Decision Digest 和幂等键，只有一个执行器接收最终计划。
10. **解释和审计：**记录 winner、coalesced、superseded、rejected、held、约束和证据快照。

面试回答的关键是说明**优先级不能替代硬约束，作用域不能只按字符串比较，局部仲裁不能替代全局容量校验，多个控制器不能共同拥有同一设备配置的写权限**。

## 22. 设计自测

1. 容量控制器要求降低 Provider A 的入口流量，质量控制器要求保留低时延路径，成本控制器要求减少该 Provider 使用。如何区分硬约束和软目标？
2. 一个 /24 级别策略与其中一个 /25 的人工例外冲突。你会如何做作用域原子化，避免 /25 规则影响 /24 的其他地址？
3. 两个最高优先级 Claim 都经过审批，但动作相反。为什么不应采用最新时间戳获胜？
4. 某个局部 Claim 仲裁成功，但所有 Winner 合并后 Provider 容量超过安全线。应该如何处置？
5. 人工 Freeze 生效期间出现路由泄漏风险，应如何划分普通优化冻结与紧急安全处置？
6. 两个控制器提交不同逻辑 Claim，却最终修改同一个物理 Route Map。如何避免设备层配置互相覆盖？
7. 仲裁结果已持久化，但执行前 Provider Catalog 发生变化。原 Decision 是否仍然有效？
8. Leader 发生切换，旧执行器迟到提交。如何使用 epoch/fencing 阻止旧写入？
9. 如何证明同一输入快照和规则版本会产生相同仲裁结果？
10. 仲裁器连续产生 HOLD，如何区分这是安全保护正常工作，还是优先级规则设计不完整？

## 23. 参考标准与资料

- [RFC 4271 - A Border Gateway Protocol 4 (BGP-4)](https://www.rfc-editor.org/rfc/rfc4271)：BGP 路径属性、决策过程与路由信息交换基础。
- [RFC 8212 - Default External BGP (EBGP) Route Propagation Behavior without Policies](https://www.rfc-editor.org/rfc/rfc8212)：没有显式 Import/Export Policy 时的 eBGP 默认路由传播行为。
- [RFC 9234 - Route Leak Prevention and Detection Using Roles in UPDATE and OPEN Messages](https://www.rfc-editor.org/rfc/rfc9234)：BGP Role 协商与 OTC 属性，用于路由泄漏预防与检测。
- [RFC 7454 - BGP Operations and Security](https://www.rfc-editor.org/rfc/rfc7454)：BGP 运维安全、边界过滤和前缀控制最佳实践。
- [RFC 7908 - Problem Definition and Classification of BGP Route Leaks](https://www.rfc-editor.org/rfc/rfc7908)：BGP Route Leak 问题定义与分类。

> **最终边界：**策略仲裁器的职责不是替代 BGP 路由选择，也不是直接修改设备配置，而是在明确的资源作用域、硬约束、优先级语义和全局预算下，为多控制器与人工操作产生唯一、可解释、可审计的策略决策。没有唯一安全结果时，保持已知安全状态并进入 Hold，是正确的控制行为。