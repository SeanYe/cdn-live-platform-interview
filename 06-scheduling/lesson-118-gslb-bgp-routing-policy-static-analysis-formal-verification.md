# 第一百一十八课：GSLB BGP 路由策略静态分析与形式化验证

> **课程定位：**面向资深 Go 后端、网络控制面与 CDN 流量工程研发。讨论如何把 BGP Import/Export Policy、前缀资产、邻居关系和路由传播约束转换为可分析模型，在配置下发前发现错误放行、越权宣告、路由泄漏、策略覆盖和跨厂商语义偏差。
>
> **与已有课程的边界：**
> - 第 87 课解决 GSLB 自有 DSL 的解析、类型检查、IR 编译和执行；本课消费已编译的 BGP 策略意图及设备配置，不再设计通用 DSL。
> - 第 88 课解决一般调度规则的作用域冲突、可解释性与审计；本课面向 BGP 路由对象、邻居关系、Import/Export 方向和路由传播不变量。
> - 第 113 课解决多个控制器/业务目标对同一策略资源的全局仲裁；本课不决定容量、成本、维护等策略谁优先，而是验证最终策略集合是否满足路由安全属性。
> - 第 107 课介绍 Route Leak、Origin Hijack、ROA/ROV、BGP Role/OTC 等风险和协议机制；本课将其中可表达的授权与传播要求转成自动化静态检查。
> - 第 112 课覆盖 TE 计划编译、灰度和执行闭环；本课提供其发布前的静态安全门禁。
>
> **核心原则：**静态分析不是“搜索配置里有没有 deny”，而是对策略在明确模型与假设下的实际路由语义进行分析。无法建模、求解超时或证据不足时，结果必须是 UNKNOWN，不能伪装成通过。

## 1. 为什么配置语法正确仍可能泄漏路由

BGP 配置通常由 Prefix List、AS_PATH Filter、Community List、Route Map、Policy Statement、Import/Export Policy 等多个对象组合而成。单个对象语法正确，并不代表它们组合后的传播结果正确。

典型问题包括：

- eBGP 邻居缺失 Import 或 Export Policy，设备沿用宽松默认行为。
- Import 允许了不属于该邻居授权范围的前缀，或者只检查 Origin AS，却没有限制更具体前缀。
- Export Policy 仅匹配“允许宣告”的前缀，却没有限定路由来源，导致从上游学到的路由被再次转发给其他上游或 Peer。
- Prefix List 的 permit/deny 顺序、隐式末尾拒绝、Route Map 的 continue/call、Junos term 顺序等语义被统一模型错误解释。
- 一条宽泛 permit 规则遮蔽了后续 deny；或者 deny 只覆盖 IPv4，没有覆盖 IPv6。
- Community 被错误添加、删除或覆盖，使上游 Provider Community 意图失效。
- RPKI Origin Validation 结果是 Valid，但这不表示路由可以被任意邻居接收或向任意方向传播。
- 多厂商配置文本看起来等价，实际默认动作、匹配顺序、属性修改或策略调用语义不同。

静态分析要回答的不是“配置有没有某条规则”，而是：

1. 对某一类输入路由，策略最终会接受还是拒绝？
2. 若接受，哪些属性被保留、修改或删除？
3. 被接受的路由是否有权从该邻居进入，是否有权向目标邻居传播？
4. 是否可能产生比授权范围更具体的宣告？
5. 每个 eBGP 会话、地址族和方向是否有明确策略？
6. 不同厂商对同一策略意图是否得出相同结果？
7. 如果分析不通过，能否给出一条最小、可复现的反例？

## 2. 分析对象与语义边界

### 2.1 路由不是只有一个 Prefix

静态分析中的 Route 应至少携带以下字段：

| 维度 | 建议字段 | 说明 |
|---|---|---|
| 地址族 | AFI / SAFI | 至少区分 IPv4 Unicast、IPv6 Unicast；其他 SAFI 单独建模 |
| NLRI | Prefix | 规范化网络地址与前缀长度 |
| 来源 | SourcePeer / SourceProtocol | 邻居、静态路由、聚合、本地生成或其他协议 |
| 路径 | AS_PATH | 保留 AS_SEQUENCE、AS_SET 等段语义，不把路径简化成无序 ASN 集合 |
| 起源 | Origin / OriginAS | BGP Origin 属性与 RPKI Origin ASN 概念不可混为一谈 |
| 社区 | Standard / Extended / Large Community | 多值集合，明确添加、删除、替换和 well-known 语义 |
| 属性 | LOCAL_PREF、MED、NEXT_HOP、Origin Code 等 | 区分入站可修改属性和出站策略动作 |
| RPKI | Valid / Invalid / NotFound + 本地数据状态 | 标准验证结果与 VRP 数据新鲜度分开记录 |
| 传播标记 | OTC、内部 provenance metadata | provenance 是控制面旁路元数据，不是通用 BGP Path Attribute |
| 作用域 | Neighbor、Role、VRF、Service、PoP | 用于确定策略在哪个会话和实例上生效 |

**重要区分：**
- BGP ORIGIN 属性是 IGP/EGP/Incomplete 三种路径起源类型之一；RPKI 的 Origin Validation 则用路由前缀、长度和 Origin ASN 对照 VRP。两者不是同一个字段。
- RPKI 的 Valid/Invalid/NotFound 是核心验证结果；验证器不可用、缓存过期或数据链路中断，应在控制面另记为 Unknown/Stale/Unavailable 等数据状态，不能混成 NotFound。
- AS_PATH 不能总是被当作简单字符串处理；正则表达式的厂商方言、AS_SET、联盟段及路径规范化都可能影响匹配。
- Community 是多值属性；set community 在不同平台和命令形式下可能表示替换而不是追加，必须以设备版本语义为准。
- 一个 Prefix 的来源、Origin ASN 和传播关系是不同维度。仅看 Prefix 与 Origin ASN 不足以证明它被授权传播给某个邻居。内部 provenance 应由控制面与设备路由状态关联维护；它不是通用 BGP Path Attribute，也不能假设会自动跨外部 AS 传播。

### 2.2 策略分析的输入闭包

一次可审计的分析必须保存输入闭包（Analysis Input Closure），至少包括：

- 设备配置快照、配置版本、厂商和软件版本。
- 邻居清单、Neighbor Role、远端 ASN、本地 ASN、地址族和 VRF。
- Prefix Asset Inventory：授权前缀、允许的最小/最大长度、Origin ASN、允许的出口集合和生效时间。
- Import/Export Policy 及其引用的 Prefix List、AS_PATH List、Community List、Policy Chain。
- RPKI/ROA/VRP 快照版本、产生时间和过期状态（若策略依赖 ROV）。
- BGP Role/OTC 配置及邻居协商能力（若将其纳入验证模型）。
- 控制器生成的目标策略意图、设备适配器版本与能力清单。
- 分析器版本、规则库版本、模型假设和求解预算。

输入闭包应有稳定摘要（例如 SHA-256）。否则同一个分析报告无法确定对应哪份配置、哪份授权数据和哪版分析器。

### 2.3 静态模型不能假装拥有运行时事实

静态分析通常可以证明“给定输入模型，某条策略路径必然/可能产生某种结果”，但不能直接证明：

- 设备当前实际运行的配置与提交的快照完全一致；
- 邻居已经建立、能力已协商、路由已经完成传播；
- 设备没有实现缺陷、软件 Bug 或未建模的厂商特性；
- 运营商真实过滤了路由，或者互联网各观察点已经完成收敛；
- 当前 RPKI Repository、Validator、RTR Cache 和设备使用的是同一份最新数据。

因此应把 **静态配置结论**、**设备配置回读结论**、**协议会话/路由状态结论**、**外部观测结论** 分层记录，不将静态检查通过描述成端到端网络验证通过。

## 3. 总体架构：意图、配置与传播模型分层

建议将静态分析放在策略编译与设备下发之间，并允许对设备已生成/已回读配置执行同一套分析。

~~~text
业务/网络策略意图
    |
    v
授权资产 + 邻居关系 + Provider Capability
    |
    v
策略编译 / 厂商配置生成
    |
    +---------------------> 目标设备配置快照
    |                                |
    v                                v
规范化解析器 <---------------- 厂商配置适配器
    |
    v
Typed Policy IR
    |
    +--> 规则级检查：缺失策略、默认动作、未引用对象
    |
    +--> 语义分析：匹配顺序、覆盖、属性修改、调用链
    |
    +--> 前缀/路径分析：包含关系、路径约束、传播来源
    |
    +--> 不变量验证：Import/Export、授权、泄漏、地址族覆盖
    |
    +--> 多厂商差分：相同输入路由的动作与属性比较
    |
    v
结论：PASS / FAIL / UNKNOWN
    |
    +--> 反例路由、命中链、违反的不变量
    |
    v
发布门禁 -> Replay / Shadow / Canary -> 设备执行
                                       |
                                       v
                             回读 + RIB/Adj-RIB 观测
~~~

**建议保留三个不同对象：**

1. **Intent IR：**描述期望允许什么、拒绝什么、允许向谁传播，以及哪些属性可被修改。
2. **Device Policy IR：**从厂商配置中解析出的实际策略语义，包含顺序、默认动作、调用关系和属性动作。
3. **Propagation Model：**描述路由从哪个来源进入、经过哪些邻居关系、最终可能向哪些邻居导出的模型。

不要只对 Intent IR 做自我验证。必须对生成后的 Device Policy IR 再分析一次，避免编译器或厂商适配器引入语义偏差。适用时还应对设备回读配置做第三次分析。

## 4. 统一 IR：保留顺序、作用域和动作语义

### 4.1 邻居与会话模型

每个 eBGP Session 至少建模：

~~~yaml
session:
  local_as: 64500
  remote_as: 64496
  peer_id: transit-a
  peer_role: provider
  address_families:
    - ipv4-unicast
    - ipv6-unicast
  import_policy: import-transit-a
  export_policy: export-transit-a
  policy_mode:
    import: explicit
    export: explicit
  vendor:
    platform: frr
    version: pinned-by-inventory
~~~

Role 必须从本地视角定义，并与对端角色成对验证。例如本端 Provider 对应远端 Customer；本端 Peer 对应远端 Peer。不能只存一个未声明视角的 peer_type 字符串。

RFC 9234 的 BGP Role/OTC 面向正常 eBGP 邻接关系。若一个会话承担按前缀变化的复杂关系，不应强行套用单一 Role；模型应明确标记为 complex，再使用逐前缀策略模型验证。不要将 Role 的存在视为所有传播安全问题都已解决。

### 4.2 Policy IR 必须显式保留控制流

~~~yaml
policy:
  id: export-transit-a
  direction: export
  address_family: ipv4-unicast
  default_action: reject
  terms:
    - id: export-authorized-service-prefixes
      sequence: 10
      match:
        source: locally-originated
        prefix_set: cdn-service-prefixes
        origin_as_set: owned-origin-asns
      actions:
        - set_community:
            mode: additive
            values: ["64500:100"]
        - accept
    - id: deny-all-remaining
      sequence: 10000
      match: {}
      actions:
        - reject
~~~

上例只是一种规范化表示，不是某厂商配置语法。生产 IR 还需要表达：

- Term 顺序与同一 Term 内 match 的组合逻辑。
- accept/reject/next/continue/call/return 等控制流。
- Policy Chain 调用关系、调用参数及返回语义。
- 属性动作的执行时机、替换/追加/删除模式。
- 未命中所有 Term 时的默认动作。
- 隐式默认规则与显式配置规则的来源。
- 地址族、VRF、邻居、方向等策略绑定位置。
- 对无法解析的命令或扩展特性的保留标记。

**不要把所有厂商策略简单摊平成“条件列表 + permit/deny”。** 当源配置包含控制流、策略链、动作顺序或平台特有默认行为时，扁平化可能改变语义。不能无损转换的部分必须显式标为 UNKNOWN 或 UNSUPPORTED。

### 4.3 正则表达式和前缀集合要有受限语义

- Prefix Set 统一存为规范化 CIDR 集合或前缀树；明确 ge/le 对最大、最小前缀长度的含义。
- AS_PATH 表达式要绑定具体厂商/版本语法，再转换为受限自动机或保留为不可证明的谓词。
- Community 匹配应区分“至少包含某值”“完全相等”“匹配任意一个”“匹配全部”等不同语义。
- 数值属性匹配要明确无值、缺省值和范围边界。
- 地址族、VRF 和策略引用必须在解析期完成存在性校验。

正则自动机、前缀树、区间分析等方法有适用范围。不能因为能将表达式解析成 AST，就宣称可以完整证明所有策略等价。

## 5. 规则级检查：先排除确定性错误

建议按风险优先级执行以下检查。

### 5.1 eBGP Import/Export 双向覆盖

对每个启用的 eBGP 邻居和地址族分别检查：

- 是否存在显式 Import Policy。
- 是否存在显式 Export Policy。
- 两个方向策略是否确实绑定到该邻居和该地址族。
- 绑定的策略对象是否存在、可解析、版本匹配。
- 是否存在意外继承的全局策略或共享策略。
- 是否存在配置生成器只覆盖 IPv4、遗漏 IPv6 的情况。

RFC 8212 定义了未配置 Import Policy 时，来自 eBGP 邻居的路由不能进入 Decision Process；未配置 Export Policy 时，路由不能加入相应 eBGP 邻居的 Adj-RIB-Out。具体实现和历史兼容模式仍需检查设备版本与配置选项。平台级发布门禁应采用更明确的工程约束：**每个启用的 eBGP AFI/SAFI 都必须声明 Import 与 Export 意图，不能依赖厂商隐式默认行为。**

### 5.2 Default Action 与隐式放行

逐条检查：

- Policy Chain 是否有明确且可确定的最终默认动作。
- Prefix List / AS_PATH List 的空集合、未匹配和末尾动作语义是否明确。
- Route Map 中未匹配任何 Clause 时，设备的默认处理是否已建模。
- 多级策略调用返回后，是继续下一项、终止还是返回调用者。
- 一个早期 permit 是否遮蔽后续安全 deny。
- continue 是否跳过了必须执行的拒绝项。
- 平台默认策略是否被某个适配器覆盖或替换。
- 空策略、引用缺失或解析不完整时，是否可能退化成 permit。

需要强调：RFC 8212 的 Default Reject 只解决“缺少显式策略”的默认传播问题，并不能证明一条已经配置的显式策略正确。显式写出 permit any 仍然是显式的错误策略。

### 5.3 前缀授权与长度约束

对每个导入、导出集合与 Prefix Asset Inventory 做集合比较：

- 未授权前缀：策略允许但资产目录未授权。
- 未授权更具体：授权了聚合前缀，但允许的最具体长度超过资产定义。
- 未授权 Origin ASN：前缀合法但允许了不受授权的 Origin ASN。
- 方向越权：前缀允许发给 Provider，却被错误地发给 Peer 或另一个 Provider。
- 过期授权：临时迁移/清洗前缀在授权期外仍可宣告。
- 地址族遗漏：IPv4 和 IPv6 授权不一致。
- 前缀集合漂移：设备配置中的 Prefix Set 与控制面权威清单不一致。

集合运算要按 IP 前缀包含关系处理，不能把字符串前缀或文本匹配当作正确的 CIDR 比较。

### 5.4 属性动作检查

重点验证以下动作：

- LOCAL_PREF 是否只在本地选路语义中使用，是否被错误地向 eBGP 出口依赖。
- MED 是否仅在预期的邻居/路径范围内设置，避免误判为全局一致排序保证。
- AS_PATH Prepend 是否作用于正确出口和前缀集合。
- Community / Large Community 是否被无意替换、删除或丢失。
- NEXT_HOP 改写是否符合拓扑和下一跳可达性设计。
- OTC 是否在适用的传播过程中按 RFC 9234 的处理要求保留和设置，避免把它作为普通可随意改写的业务标签。
- 出站策略是否意外修改 Origin、AS_PATH 或关键安全标记。
- 一项动作是否被后续策略再次覆盖。

属性动作检查应输出“输入属性 → 命中链 → 输出属性”的差异，而不只是报告命中了哪个 Rule ID。

## 6. 传播约束：从单条策略扩展到邻居关系图

### 6.1 建立 AS/Peer 传播图

将每个本地 eBGP 邻居建模成带角色的边：

~~~text
                 Provider-A
                     |
                     | Customer -> Provider
                     |
                +----+----+
                |  CDN AS  |
                +----+----+
                     |
              Peer / Customer
                     |
             +-------+-------+
             |               |
           Peer-B         Customer-C
~~~

该图表示会话关系和本地视角，不表示 BGP Best Path 选择或互联网真实拓扑的完整可见性。传播验证至少需要考虑：

- 路由从哪个邻居学习，或者是否为本地起源。
- 目标邻居的 Role。
- 该路由经过哪些策略和属性变换。
- 路由是否携带来自上游/Peer 的 provenance 信息。
- 同一服务是否允许按前缀、上游或时间窗口定义例外。

### 6.2 使用来源标签验证 Export Policy

最容易遗漏的是“前缀被允许”不代表“路由来源被允许”。

例如，CDN AS 同时连接 Provider-A、Provider-B 和 Peer-C。某个公网前缀既可能是本地起源，也可能是从 Provider-A 学习到的路由。若 Export Policy 只检查 Prefix：

~~~text
if prefix in allowed-prefixes:
    accept
else:
    reject
~~~

则从 Provider-A 学到的路由可能被转发给 Provider-B 或 Peer-C，形成错误传播。

更可靠的授权条件必须至少区分：

~~~text
accept export(route, target_peer) only if
    route.prefix is authorized
    AND route.source is permitted for target_peer.role
    AND route.origin_as is authorized for route.prefix
    AND route.address_family is enabled
    AND route.policy_version is active
~~~

在工程实现中，route.source 不一定能从设备当前策略字段直接读取。可以利用控制面 provenance、邻居来源元数据和设备可见路由信息共同建立抽象状态。若信息缺失，不能默认认定为本地起源。

### 6.3 邻居关系传播矩阵

矩阵可作为策略生成和验证的基线。以下为典型正常关系，实际策略还可以进一步缩小传播集合：

| 路由学习来源 | 向 Provider | 向 Peer | 向 Customer |
|---|---:|---:|---:|
| 本地起源 | 允许 | 允许 | 允许 |
| Customer 学习 | 允许 | 允许 | 允许 |
| Provider 学习 | 拒绝 | 拒绝 | 允许 |
| Peer 学习 | 拒绝 | 拒绝 | 允许 |
| Route Server Client 学习 | 按 RS 关系规则 | 按关系规则 | 按本地策略 |
| Unknown / 来源丢失 | 拒绝或人工审查 | 拒绝或人工审查 | 拒绝或人工审查 |

这张表是常见 Provider/Peer/Customer 关系下的安全基线，不是覆盖所有复杂关系、付费对等、混合业务、IXP 特殊安排的万能规则。若某个会话为复杂关系，必须显式建模其 per-prefix 传播边界，而不是套用单一 Role。

RFC 9234 定义 BGP Role 协商和 OTC 属性，为正常 eBGP 关系提供路由泄漏预防/检测机制；它不能代替本地 Import/Export Policy，也不能保护所有任意配置错误。对于 Complex Peering Relationship，RFC 9234 明确不应强制配置单一 BGP Role，应由逐前缀关系进行建模。

### 6.4 Import 与 Export 的联合验证

检查不能只单独评估 Import 或 Export。联合分析流程：

1. 构造来源类别和授权前缀的抽象路由集合。
2. 将每类路由送入对应邻居的 Import Policy。
3. 计算通过后的属性状态与 provenance。
4. 将每种可达的抽象路由状态分别送入每个目标邻居 Export Policy。
5. 计算所有可达输出集合。
6. 与传播矩阵、资产授权、客户合同和服务出口约束比较。
7. 对违反约束的路径生成最小反例。

例如，Import-A 允许 Provider-A 的默认路由进入本地 RIB，不代表这条路由就能被 Export-B 发送到 Provider-B。必须验证 Export-B 对 source=provider-a 的处理。

### 6.5 RPKI 与传播授权必须分开验证

RPKI Origin Validation 回答的是某个前缀与 Origin ASN 是否匹配当前 VRP 集合；它不回答：

- 这个邻居是否应该向本 AS 宣告该前缀；
- 该路由是否能转发给另一个 Provider 或 Peer；
- 该前缀是否属于当前 CDN 服务/PoP 的发布范围；
- AS_PATH 的传播关系是否合理；
- 运营商是否按合同执行了出口过滤。

因此建议把以下判断分开输出：
- origin_authorization: Valid / Invalid / NotFound / Unknown。
- neighbor_import_authorization: Allowed / Denied / Unknown。
- export_propagation_authorization: Allowed / Denied / Unknown。
- policy_semantics: Determinate / Unsupported / Unknown。

不能将 RPKI Valid 自动等同于 policy safe。

## 7. 形式化验证：把安全要求写成不变量

形式化验证不意味着必须将完整 BGP 协议和全部厂商配置建模成一个巨型定理证明。更务实的做法是选择可表达、可计算、可回归的安全不变量，并明确其模型边界。

### 7.1 典型不变量

| ID | 不变量 | 失败意味着 |
|---|---|---|
| INV-01 | 每个启用的 eBGP AFI/SAFI 均具有显式 Import 和 Export 策略 | 依赖隐式默认或策略绑定遗漏 |
| INV-02 | Export 集合是授权前缀、授权长度、授权 Origin 和目标邻居许可范围的子集 | 可能宣告未授权前缀 |
| INV-03 | 从 Provider/Peer 学习的路由不得违反目标关系传播约束 | 可能形成 Route Leak |
| INV-04 | Unknown provenance 不得被推断为 locally-originated | 来源丢失导致错误放行 |
| INV-05 | 安全关键策略路径不存在未建模的宽泛 permit 或隐式 fallback | 存在分析盲区 |
| INV-06 | Import/Export 的默认动作符合声明意图且可确定 | 未命中路径的处置不明确 |
| INV-07 | IPv4 与 IPv6 的策略绑定、前缀授权和关键硬约束均有覆盖 | 地址族策略遗漏 |
| INV-08 | 关键安全属性在策略调用和后续动作中不会被意外清除或覆盖 | 社区/OTC/来源信息丢失 |
| INV-09 | 同一 Intent 在目标厂商语义模型下产生等价的允许集合与属性变换 | 多厂商行为不一致 |
| INV-10 | 任何求解超时、未支持命令和模型缺口均可见，不伪装成 PASS | 误报安全通过 |

### 7.2 谓词表达

可把策略建模为一个确定或部分确定的函数：

~~~text
Evaluate(
    route,
    direction,
    neighbor,
    config_snapshot,
    policy_context
) -> {
    disposition: ACCEPT | REJECT | UNKNOWN,
    output_route,
    matched_trace
}
~~~

传播安全不变量可以写成：

~~~text
For every route r and eBGP neighbor n:

  Evaluate(r, EXPORT, n).disposition == ACCEPT
  implies
    AuthorizedPrefix(r.prefix)
    AND AuthorizedOrigin(r.prefix, r.origin_as)
    AND PropagationAllowed(r.provenance, Role(n))
~~~

跨厂商等价性可以写成：

~~~text
For every route r in the supported analysis domain D:

  Normalize(
    Evaluate_vendor_A(r)
  ) == Normalize(
    Evaluate_vendor_B(r)
  )
~~~

这里的 D 必须明确范围：地址族、属性子集、支持的正则方言、策略调用深度、邻居关系和抽象路由类别。不能把有限测试域内的等价结论夸大成所有可能 BGP 输入下的普遍等价。

### 7.3 Prefix 集合证明

Prefix 集合适合基于 Trie 或区间分解做包含与交集检查：

- AllowedExport ⊆ AuthorizedPrefixSet：确保策略放行范围没有超出授权集合。
- ActualExport ∩ ForbiddenPrefixSet = ∅：确保禁止集合不会通过。
- 对每个授权聚合前缀，同时验证最小和最大允许前缀长度。
- 对 IPv4、IPv6 分开构造集合并验证，禁止混用地址族。
- 对授权有效期做时间切片：在每个策略生效区间内检查授权是否覆盖。

**反例示例：**

~~~text
授权：
  198.51.100.0/24
  max-length = 24

设备策略：
  198.51.100.0/24 le 32 permit

分析反例：
  198.51.100.128/25
  结论：策略允许，但授权长度不允许
~~~

198.51.100.0/24 在示例中使用文档专用地址段，不能被视为真实可宣告前缀。

### 7.4 条件可满足性与不确定结果

可以按复杂度选择分析算法：

| 问题 | 推荐方法 | 主要限制 |
|---|---|---|
| Prefix 包含/重叠 | CIDR Trie / 前缀集合 | 必须处理长度上下界 |
| 数值范围条件 | Interval Analysis | 非线性表达式需要扩展 |
| 枚举与 Community 条件 | 有限集合分析 | Community 组合数量可能膨胀 |
| AS_PATH 子集 | 受限正则自动机 | 厂商方言和 AS_SET 需要专门语义 |
| 多字段布尔约束 | SAT/SMT | 需要公式规模、时间和内存预算 |
| 策略调用/控制流 | CFG + 数据流分析 | 动态/厂商扩展可能不支持 |
| 厂商语义差异 | 有界输入域差分 | 只证明支持域内的等价性 |

求解器结果至少区分：

- SAT：找到满足条件的输入，说明存在一条潜在路径。
- UNSAT：在当前模型、假设和约束下，没有找到满足条件的输入。
- UNKNOWN：超时、资源预算耗尽、表达式不支持或模型信息不足。

UNKNOWN 不能解释成 UNSAT。在安全关键门禁中，UNKNOWN 需要阻止自动发布或进入有审批记录的人工审查流程。

## 8. 反例生成：让失败报告可以被工程师复现

每个 FAIL 结果应尽量生成一条反例路由，并包含：

- 最小化后的 Prefix、地址族、Origin ASN、AS_PATH、Community 和来源 Peer。
- 进入哪个 Import Policy、匹配哪个 Term。
- 经过哪些策略调用、动作和默认分支。
- Import 后属性如何变化。
- 哪个 Export Policy 对哪一个目标邻居执行了 ACCEPT。
- 违反了哪一条资产授权或传播不变量。
- 相关策略、配置、授权快照和分析器版本。

### 8.1 示例：Provider-to-Provider 泄漏

场景：

- 本 AS 与 Provider-A、Provider-B 和 Peer-C 建立 eBGP。
- Provider-A 宣告某个 CDN 并不拥有的前缀。
- Import-A 因为过宽规则接受该前缀。
- Export-B 只按 Prefix 白名单执行，没有保留或检查路由来源。
- 该路由被错误地发给 Provider-B。

反例报告应明确说明：

~~~text
Finding: BGP-PROPAGATION-LEAK-001
Severity: BLOCKER

Route:
  Prefix: 203.0.113.0/24
  Source: provider-a
  Origin-AS: 64496
  AFI/SAFI: ipv4-unicast

Trace:
  import-provider-a / term 20 -> ACCEPT
  export-provider-b / term 10 -> ACCEPT

Violated invariant:
  INV-03: route learned from Provider must not be
          advertised to another Provider under the
          modeled normal peering relationship.

Root cause:
  export-provider-b matched prefix-set only;
  source provenance was not constrained.

Recommended repair:
  Add source/role-aware export condition,
  or use a dedicated locally-originated prefix set;
  then regenerate and re-run the policy analysis.
~~~

示例中的 ASN 和前缀仅用于说明报告格式。反例不应只输出“策略疑似错误”，而应给出可以在离线执行器中直接重放的最小输入。

### 8.2 反例缩减

多约束反例可能包含很多无关属性。可使用 delta debugging：

1. 固定违反的不变量和目标 Export Policy。
2. 逐步移除无关 Community、AS_PATH 段和属性。
3. 逐步扩大/缩小前缀，保留仍能触发错误的最小集合。
4. 简化策略调用链，保留实际决定 ACCEPT 的节点。
5. 每次缩减后重新执行语义判断，确保反例仍然成立。

反例缩减必须保持路由语义。不能为了让报告简短而把来源邻居、地址族或关键路径段删除。

## 9. 多厂商语义一致性：比较行为，而不是比较配置文本

### 9.1 厂商适配器的职责

每个适配器应明确声明：

- 支持的平台与软件版本范围。
- 可解析的配置对象类型。
- Import/Export 绑定的语义。
- 策略 Term 顺序与默认动作。
- Policy Chain/Call/Continue 的控制流。
- Prefix List、AS_PATH、Community 语法和匹配模式。
- 属性动作的替换/追加/删除语义。
- 不支持的命令、扩展和默认行为。
- 已知语义差异与能力测试结果。

未知命令不能被静默丢弃。适配器必须将其转为诊断项，按风险决定阻止分析、要求人工处理，或在明确隔离的非关键策略域中降级。

### 9.2 语义差分流程

推荐流程：

1. 将同一份 Intent IR 编译到目标厂商配置。
2. 分别解析生成的配置，构造 Device Policy IR。
3. 从各 IR 构造统一的有限抽象输入域。
4. 生成边界输入、随机输入和针对性反例输入。
5. 在各厂商语义执行器中计算 Accept/Reject/Unknown。
6. 比较 disposition、关键属性和传播结果。
7. 对差异生成 route witness 和双方匹配链。
8. 将差异归因于生成器、适配器、平台版本能力或策略意图本身。

比较维度至少包括：
- 是否接受路由；
- 输出属性是否一致；
- Community 的添加/删除结果；
- Prefix 长度边界；
- 地址族覆盖；
- 默认动作；
- 传播来源判断；
- RPKI/OTC 等安全标记处理。

**配置字符串不同不一定代表策略语义不同；配置字符串相同也不代表设备行为一定相同。**验证对象应是规范化后的策略行为。

### 9.3 等价性结论必须带范围

建议报告中使用：

- EQUIVALENT_WITHIN_PROFILE：在声明的分析 Profile 和输入域内等价。
- DIVERGENT：已找到两侧行为不同的反例。
- UNKNOWN：有未建模语义、求解超时或设备能力信息不足。

不要输出没有范围说明的 FULLY_EQUIVALENT。尤其不能把基于仿真器的策略比较当成真实设备互操作测试。设备版本、厂商实现和邻居会话行为还需要专门的集成测试验证。

## 10. Go 控制面实现：分析器应是可重复的纯计算服务

### 10.1 推荐模块拆分

~~~text
policy-analysis/
  parser/
    vendor_a/
    vendor_b/
  ir/
    route.go
    policy.go
    session.go
  normalize/
    prefix.go
    community.go
    aspath.go
  semantics/
    evaluator.go
    controlflow.go
    attributes.go
  propagation/
    graph.go
    provenance.go
    matrix.go
  invariant/
    registry.go
    checks.go
  solver/
    prefixset/
    interval/
    sat/
  differential/
    corpus.go
    compare.go
  report/
    finding.go
    counterexample.go
~~~

模块职责：
- parser：解析厂商配置，保留原始位置和版本信息。
- ir：承载统一且有类型的语义对象。
- normalize：规范化 Prefix、Community、属性和受限路径表达。
- semantics：模拟策略命中、控制流和属性变换。
- propagation：按邻居关系传播抽象路由及 provenance。
- invariant：执行可版本化安全规则。
- solver：处理集合、区间和受限约束。
- differential：比较跨厂商或不同配置快照行为。
- report：输出机器可读 Finding 和人可读反例。

### 10.2 核心接口示意

~~~go
type Disposition uint8

const (
    Unknown Disposition = iota
    Accept
    Reject
)

type Finding struct {
    ID          string
    Severity    string
    Disposition Disposition
    InvariantID string
    Message     string
    WitnessID   string
}

type Evaluation struct {
    Disposition Disposition
    Output      Route
    Trace       []TraceStep
    Diagnostics []Diagnostic
}

type PolicyEvaluator interface {
    Evaluate(
        route Route,
        direction Direction,
        session Session,
        snapshot PolicySnapshot,
    ) Evaluation
}

type Analyzer interface {
    Analyze(ctx context.Context, input AnalysisInput) AnalysisReport
}
~~~

接口仅表达职责边界。实际实现还需要：
- 不可变输入快照，避免分析过程中数据被并发修改。
- 对 Prefix、Community、ASN、AFI/SAFI 使用类型化表示。
- 为每条 Policy Node 保留源文件/行号或设备配置路径。
- 给求解器、正则执行和策略调用设置预算。
- 对每个分析任务设置 Context 超时和取消传播。
- 对结果附带 input_digest、分析器版本、规则集版本和 profile_id。
- 将解析错误、Unsupported、Timeout 和安全违规分开统计。

### 10.3 伪代码：安全门禁

~~~go
func Gate(report AnalysisReport) GateDecision {
    if report.HasCriticalUnsupported {
        return ManualReview
    }
    if report.HasUnknownOnSecurityInvariant {
        return Block
    }
    if report.HasBlockerFindings() {
        return Block
    }
    if report.HasApprovalRequiredWarnings() {
        return RequireApproval
    }
    return AllowNextStage
}
~~~

伪代码强调策略，不代表完整的生产实现。尤其要避免在 Unknown 结果上简单采用默认通过。

### 10.4 确定性、隔离与性能

- 同样的输入闭包和 Analyzer Profile，应得到相同的 Finding 集合与稳定排序。
- 不依赖 Go map 遍历顺序生成报告或选择反例。
- 对前缀集合使用高效索引，避免对所有规则和所有前缀做无界两两比较。
- 共享只读快照，避免在并行评估中复制大量配置树。
- 每个 Policy、Regex、SAT/SMT 求解都设置 CPU/内存/时间预算。
- 大规模任务按邻居、地址族和策略作用域分片，但最终结果应保留全局授权与传播约束。
- 用输入快照 Hash 缓存分析结果；授权数据、适配器版本或分析器规则变化时必须失效。
- 分析器崩溃、超时、取消、输入不完整都不能回落成 PASS。

## 11. 测试体系：从单元规则到端到端门禁

### 11.1 测试层次

| 层级 | 测试内容 | 能证明什么 |
|---|---|---|
| Parser Unit | 配置语法、引用解析、源位置、错误处理 | Parser 对样例配置的解析行为 |
| Semantic Unit | Term 顺序、默认动作、控制流、属性操作 | 语义执行器对已建模能力的解释 |
| Invariant Unit | 前缀授权、长度、来源/邻居传播约束 | 不变量对定义好的模型输入是否正确 |
| Property Test | Prefix 包含、社区集合、随机策略组合 | 一般性边界条件是否被覆盖 |
| Fuzz Test | 配置解析、受限正则、嵌套调用和异常输入 | 健壮性与崩溃风险 |
| Differential Test | 两个适配器/版本的相同输入路由 | 声明输入域内是否存在语义差异 |
| Golden Config | 经人工核对的厂商配置与期望输出 | 关键策略样例不会意外回归 |
| Device Integration | FRR/BIRD/GoBGP/商业设备实际配置与 RIB/Adj-RIB 验证 | 对指定版本和实验拓扑的集成行为 |
| Production Observation | 配置回读、BMP/设备状态、外部路由视角 | 真实环境中的运行结果与传播证据 |

文档和本地模拟器测试不等于设备互操作测试。没有设备版本、测试拓扑、对端会话和观测证据时，只能报告到对应软件层级。

### 11.2 必须覆盖的负向用例

1. eBGP Import 缺失，Export 存在。
2. eBGP Export 缺失，Import 存在。
3. IPv4 有策略、IPv6 没有策略。
4. 宽泛 Prefix Permit 遮蔽安全 Deny。
5. ge/le 边界允许了未授权更具体路由。
6. 同一 Prefix 的 Origin ASN 未授权。
7. 从 Provider-A 学到的路由被 Export 到 Provider-B。
8. 从 Peer 学到的路由被 Export 到另一个 Peer。
9. 来源缺失的路由被错误归为 locally-originated。
10. Policy Chain 在不同厂商上出现默认动作差异。
11. set community 被错误解释为追加，实际上是替换。
12. AS_PATH 正则语法在设备版本间存在差异。
13. OTC 在不适用的策略动作中被意外清除或改写。
14. 复杂邻居关系被错误归类成普通 Peer。
15. 分析器遇到未知命令或求解超时却返回 PASS。
16. 授权前缀已经过期，但配置仍允许宣告。

### 11.3 属性测试与模糊测试

可构造属性：

- 对任意 Prefix P，若 P 不属于授权集合，则 Export 不得 ACCEPT。
- 若来源为 Provider，目标为 Provider/Peer，且会话关系属于本模型的正常关系，则不得 ACCEPT。
- 给策略追加一个明确的末尾 reject all，不得扩大可接受集合。
- 删除一条拒绝规则可能扩大允许集合，但不能由此产生“安全性提升”的结论。
- 对同一输入执行两次评估，结果与 Trace 顺序必须稳定。
- Prefix 规范化前后，集合语义保持一致。
- Community 集合的添加/删除操作满足定义好的幂等性。

随机测试要有可复现 seed，并记录导致失败的输入。Fuzz 主要检查健壮性，不应将“Fuzz 没有找到问题”解释为形式化证明。

## 12. 发布门禁：按风险和证据等级处理

建议使用明确的三态/四态门禁，而不是简单 boolean：

| 结果 | 含义 | 建议动作 |
|---|---|---|
| PASS | 在已声明模型和 Profile 内，全部强制不变量满足 | 进入 Replay/Shadow 阶段 |
| FAIL | 找到明确违反不变量的反例 | 阻止发布，修复后重新分析 |
| UNKNOWN | 模型缺失、配置无法解析、求解超时或能力不明 | 安全关键变更阻止自动发布 |
| REVIEW | 仅存在可审批的非阻断 Warning | 记录责任人、理由、有效期和审批证据 |

### 12.1 变更阶段

~~~text
Intent Review
     |
Compile + Vendor Render
     |
Static Analysis
     |
PASS ? ---- no ----> Block / Review
     |
    yes
     |
Offline Replay
     |
Shadow / Candidate Diff
     |
Canary by Peer / Prefix / AFI
     |
Device Apply
     |
Config Read-back
     |
Adj-RIB-Out / BMP / External View
     |
SLO + Rollback Guard
~~~

静态分析只是发布链路中的一道门禁，不取代第 112 课中的 Replay、Shadow、Canary、执行回执和回滚验证，也不取代第 115 课中的端到端证据与一致性 SLO。

### 12.2 紧急变更与 Break-glass

紧急撤告、DDoS 清洗切换或重大故障处置可能需要缩短常规流程，但不能让“紧急”成为无记录绕过安全控制的通道。至少要求：

- 预先定义的紧急操作类型和允许范围。
- 最小权限、双人审批或受控自动授权。
- 变更范围、时间窗口、目标邻居和前缀显式化。
- 关键 Import/Export 安全约束仍需执行；无法分析时采用预先验证的安全模板。
- Break-glass 操作带 TTL，到期自动失效或要求续批。
- 事后补充分析、设备回读、传播观测与审计复盘。

### 12.3 监控静态分析自身质量

分析器也需要运维指标：

- Policy Parse Success Rate。
- Unsupported Command Rate。
- UNKNOWN Ratio（按厂商、版本和策略类型分组）。
- Findings by Invariant / Severity。
- Counterexample Generation Latency。
- SAT/SMT Timeout Ratio。
- Analyzer Version Drift。
- Intent IR 与 Device IR 的差异数量。
- 静态 PASS 后在设备回读/外部观察发现的策略偏差数量。

如果某个平台大量返回 UNKNOWN，正确做法是补齐适配器、能力测试和模型覆盖，而不是放宽门禁直到所有变更都能通过。

## 13. 典型设计追问

### Q1：有了 RFC 8212 的 Default Reject，为什么还需要策略静态分析？

Default Reject 处理的是缺少显式 Import/Export Policy 时的默认行为，减少无策略时的意外收发。它不证明显式配置正确，也无法替代前缀授权、来源约束、邻居关系传播验证、地址族覆盖和跨厂商语义分析。

### Q2：ROV 全部设为 Invalid Reject，是否就不会出现 Route Leak？

不是。ROV 校验的是前缀与 Origin ASN 对照 VRP 的起源授权，不验证本 AS 是否可以把从 Provider 学到的路由转发给另一个 Provider，也不证明传播关系符合商业邻居关系。需要同时校验 Origin Authorization 和 Import/Export Propagation Policy。

### Q3：如果每个 Export Policy 都只允许自有前缀，不就足够了吗？

这是一种有价值的严格策略，但必须定义“自有前缀”的权威来源、授权 ASN、最大长度、聚合与拆分规则、清洗供应商/代播场景和有效时间。若业务确实只发布自有起源前缀，策略应将来源与 Origin 校验绑定，不能只依赖 Prefix 文本白名单。

### Q4：能不能把厂商配置先转成统一 DSL，再做一次分析？

可以统一语义表示，但转换本身也可能丢失语义。正确流程应验证 Intent IR、生成配置、从生成配置解析 Device IR，再执行语义分析；对设备回读配置还应做独立分析。不能把编译器自己的预期产物当作实际设备行为的证明。

### Q5：SMT 求解器超时了，能否先按“没有发现冲突”放行？

不可以。超时表示当前预算下无法判断，不表示 UNSAT。应输出 UNKNOWN，按风险阻止自动发布或进入有审批和证据留存的人工流程。

### Q6：多厂商策略等价是不是要证明任意可能 BGP UPDATE 都得到相同结果？

完整协议和任意厂商扩展下的普遍等价通常超出实际工程分析范围。应先定义受支持的 AFI/SAFI、属性子集、策略语义和邻居关系，再对该 Profile 做精确分析或有界差分测试。结论必须附带范围，不能使用无范围的“完全等价”。

### Q7：BGP Role/OTC 能否替代本地传播矩阵？

不能。RFC 9234 为正常 eBGP 关系提供 Role 协商和 OTC 泄漏预防/检测，但本地策略仍然决定具体前缀、地址族、属性和业务范围。复杂关系、厂商支持情况、能力协商与配置正确性仍需独立验证。

### Q8：静态分析 PASS 后，是否可以直接下发？

不应直接跳过发布阶段。PASS 只表示在输入闭包、分析器版本和支持 Profile 下满足所选不变量。仍需要离线回放、Shadow/Canary、设备执行回执、配置回读、Adj-RIB-Out 或 BMP 证据，以及真实流量和外部路由观测。

## 14. 设计自测

以一个拥有两个 Transit Provider、一个 IXP Peer、多个 CDN PoP 的网络为背景，设计 BGP 路由策略静态分析系统，至少回答：

1. 如何定义 Prefix Asset Inventory、Origin ASN、授权长度、授权出口和有效期？
2. 如何为每个 eBGP 邻居和 AFI/SAFI 检查 Import/Export 双向显式策略？
3. 如何把厂商配置解析成保留顺序、控制流和默认动作的 Typed Policy IR？
4. 如何区分本地起源、Customer/Provider/Peer 学习和来源 Unknown 的路由？
5. 如何联合 Import、Export 和 Neighbor Role 发现 Provider-to-Provider/Peer 路由泄漏？
6. 如何检查 Prefix 更具体、Origin ASN、Community 和 OTC 属性约束？
7. 如何对 SAT/SMT Timeout、Unsupported Command 和输入快照缺失做安全处理？
8. 如何生成最小反例，并说明它命中了哪些策略项？
9. 如何证明 FRR、BIRD、GoBGP 和商业路由器在声明的能力 Profile 内语义一致？
10. 如何把静态 PASS、设备回读、Adj-RIB-Out、BMP 和外部路由观察组织成不同证据等级？

## 15. 参考标准与工程资料

以下标准用于定义协议和策略约束。厂商实现仍需结合具体软件版本的配置手册和能力测试，不应只凭 RFC 推断设备功能。

- [RFC 4271 — A Border Gateway Protocol 4 (BGP-4)](https://www.rfc-editor.org/rfc/rfc4271)：BGP-4 基础协议与路由处理模型。
- [RFC 7454 — BGP Operations and Security](https://www.rfc-editor.org/rfc/rfc7454)：BGP 运行与安全建议，包括前缀过滤等运维实践。
- [RFC 7908 — Problem Definition and Classification of BGP Route Leaks](https://www.rfc-editor.org/rfc/rfc7908)：路由泄漏问题分类。
- [RFC 8212 — Default External BGP (EBGP) Route Propagation Behavior without Policies](https://www.rfc-editor.org/rfc/rfc8212)：eBGP 显式 Import/Export Policy 与 Default Reject 行为。
- [RFC 9234 — Route Leak Prevention and Detection Using Roles in UPDATE and OPEN Messages](https://www.rfc-editor.org/rfc/rfc9234)：BGP Role 协商与 OTC 属性。
- [RFC 9067 — A YANG Data Model for Routing Policy](https://www.rfc-editor.org/rfc/rfc9067)：路由策略的 YANG 数据模型，可作为跨设备数据建模参考之一。

## 16. 本课结论

BGP 策略静态分析的核心并不是把配置语法检查做得更复杂，而是建立一条可审计的语义链：

**资产授权 → 邻居关系 → Import 过滤 → 路由来源与属性 → Export 传播 → 目标邻居授权 → 反例与发布门禁。**

工程上最重要的五点：

1. 每个 eBGP 邻居、每个地址族、每个方向都要显式建模。
2. Export 校验必须结合路由来源与传播关系，不能只看 Prefix。
3. RPKI Origin Validation、BGP Role/OTC 和本地 Import/Export Policy 是互补机制，不可互相替代。
4. 多厂商比较必须基于规范化策略行为，并明确支持范围；未建模语义必须返回 UNKNOWN。
5. 静态 PASS 只是一类证据，设备回读、Adj-RIB/BMP 和外部路由观测仍是独立验证层。
