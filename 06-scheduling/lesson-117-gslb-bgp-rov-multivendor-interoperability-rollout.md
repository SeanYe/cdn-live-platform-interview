# 第一百一十七课：GSLB BGP ROV 多厂商互操作：能力矩阵、策略一致性与灰度启用

> **课程定位：**面向同时使用 FRRouting、BIRD、GoBGP、Junos 和 Cisco IOS XR 等不同路由实现的 CDN 网络，建立可审计的 RPKI Route Origin Validation（ROV）能力模型、跨设备策略契约和分阶段部署流程。本课关注“同一组 VRP 和同一份策略，在不同软件/硬件/版本上是否得到相同的路由处理结果”。
>
> **与既有课程的边界：**第 107 课负责 RPKI、ROA、ROV 三态、路由安全和事件响应；第 116 课负责 Repository、Validator、RTR Cache、Session/Serial/EOD 和数据新鲜度。本课不重讲这些基础，而是聚焦设备实现差异、能力探测、策略语义、内部状态传播、跨厂商一致性测试和灰度回滚。
>
> **时效与标准状态：**截至 2026-12-07，RFC 10102（BCP 250）已于 2026 年 11 月发布，明确要求不得通过跨行政边界的 eBGP Path Attribute 信号传播 RPKI 派生验证状态。本课将它作为部署约束，而不是可选优化。
>
> **实现边界：**Go 示例仅对设备能力声明和 ROV 灰度计划做控制面校验，不生成厂商 CLI/YANG，不连接路由器，不运行 RTR/BGP 协议栈。

## 1. 学习目标：从“支持 ROV”转向“行为可证明”

完成本课后，应能够：

- 将 ROV 能力分解为数据接入、验证范围、策略匹配、默认动作、路径重评估、缓存故障行为和状态传播等维度。
- 建立按厂商、产品、硬件、软件版本、补丁、VRF、AFI/SAFI 和邻居角色分层的能力矩阵。
- 解释 FRR、BIRD、GoBGP、Junos 和 Cisco IOS XR 文档中可核实的 ROV 行为差异。
- 区分验证结果可见、策略能够匹配、策略真正拒绝路由、Best Path 改变和实际流量受影响。
- 设计统一 ROV Policy Contract，将 Valid、Invalid、NotFound、数据不可用和数据陈旧明确分开。
- 在 iBGP 内传播验证状态时遵守 RFC 8097；在跨行政边界 eBGP 上遵守 RFC 10102。
- 通过测试向量验证不同实现对相同 Prefix、Origin AS、MaxLength 和 VRP 集合得出一致结果。
- 设计 Observe、Shadow、Canary、Regional Rollout、Full Enforcement 和 Rollback 阶段。
- 将设备能力缺失或验证证据不足转为 HOLD，而不是静默放宽安全策略。
- 用 Go 实现一个可测试的能力门槛与灰度计划编译器。

本课讨论的是 **BGP 路由起源验证的多实现部署与策略一致性**。它不试图把不同厂商的 CLI、配置树或路由策略语言强行包装成完全相同的接口。

## 2. 为什么“厂商支持 RPKI”不是有效的能力结论

### 2.1 标准相同不代表工程行为相同

RFC 6811 定义 ROV 的核心验证状态，但设备实现仍要回答：

- 从哪里取得 VRP，使用 RTR、静态文件还是其他集成方式？
- 是否支持多个 Cache？多个 Cache 是主备、并行合并，还是按优先级选择？
- 在 Cache 未连接、同步尚未完成或数据过期时，是否仍处理路由？
- Invalid 是仅被标记、降低偏好，还是自动拒绝？
- NotFound 是否与验证服务不可用被错误混淆？
- ROV Policy 更新后，现有路由是否重新评估？
- 是否要求 Soft Reconfiguration、Adj-RIB-In 保留或 Route Refresh？
- 状态能否通过 iBGP 传播？是否可能被带到 eBGP？
- 该能力适用于所有 AFI/SAFI、VRF、线卡和邻居类型，还是只适用某个产品/版本？

只核对“支持 RFC 6811”无法回答以上问题。

### 2.2 能力必须绑定部署实体

建议把能力键定义为：

~~~text
CapabilityKey =
  Vendor
  + ProductFamily
  + Hardware / LineCard
  + NetworkOS
  + SoftwareVersion
  + Patch / Build
  + FeaturePackage
  + RoutingInstance / VRF
  + AFI / SAFI
  + NeighborRole
~~~

同一厂商不同设备系列、不同 Network OS、不同补丁或不同线路卡可能存在功能差异。能力表不能只记录 Vendor=FRR 或 Vendor=Cisco。

### 2.3 三类证据不能混用

| 证据等级 | 例子 | 能说明什么 |
|---|---|---|
| 标准规范 | RFC 6811、RFC 8210、RFC 8097、RFC 10102 | 协议和部署要求 |
| 厂商/项目文档 | 指定软件版本的 RPKI 配置、状态命令和限制 | 文档声明的实现行为 |
| 实际互操作测试 | 指定镜像/硬件与 Validator/RTR Cache 的实验结果 | 被测版本和拓扑中的真实行为 |

文档说支持不等于部署环境已经具备模块、License、正确配置和足够的 RIB 能力。实验室通过也不自动代表生产硬件行为完全一致。

## 3. ROV 的统一功能分解

能力矩阵应按以下维度独立记录，不要只有一个布尔值：

| 能力维度 | 问题 |
|---|---|
| Data Ingestion | 从 RTR Cache、静态 VRP 文件或其他来源获取验证数据？ |
| RTR Version | 支持哪些 RTR 版本和传输方式？ |
| Cache Redundancy | 能配置几个 Cache？切换和偏好选择语义是什么？ |
| Validation Scope | 对 eBGP inbound、iBGP inbound、不同 VRF 和 AFI/SAFI 是否生效？ |
| State Visibility | 是否能查询单条路由的 Valid / Invalid / NotFound 与详细原因？ |
| Policy Match | 路由策略能否匹配三态及验证数据不可用状态？ |
| Default Disposition | 启用验证后，Invalid 是否默认参与 Best Path？ |
| Revalidation | VRP 变更后，已有路由是否能被本地重评估？ |
| Path Retention | 是否保存被 ROV 或 Import Policy 拒绝的路径？ |
| Session Observability | 是否能区分连接、同步、Reset、Expire 和数据就绪？ |
| Internal Signaling | 是否支持通过 iBGP 传递 Origin Validation State？ |
| External Attribute Hygiene | 是否能在所有 eBGP 出口移除 RPKI 状态标记？ |
| Scope Isolation | 是否支持 VRF、邻居、地址族和策略级别的局部启用？ |
| Rollback | 能否独立撤销拒绝策略，而保留数据采集与状态观测？ |

这些维度相互独立。支持 RTR 并不代表支持 iBGP 验证状态传播；支持状态匹配也不代表默认拒绝 Invalid；支持多个 Cache 也不代表 Cache 之间有内容一致性仲裁。

## 4. 当前实现差异矩阵：只陈述已核实的范围

以下矩阵依据截至 2026-12-07 能查到的上游/厂商文档。它是能力评审起点，不是对所有硬件型号和补丁的兼容性保证。

| 实现/文档范围 | 数据接入与缓存 | 状态/策略 | 需要特别验证的行为 |
|---|---|---|---|
| FRRouting upstream 当前 RPKI 文档 | 可配置一个或多个 Cache，并可用 Preference 处理服务器选择；依赖 RPKI 模块与 RTRlib 集成 | 默认启用 RPKI 不会自动改变 Best Path；Invalid 仍可参与，需 Route Map 显式处理 | 无 Cache 超时后的无验证处理；Soft Reconfiguration 对 Cache 更新重新选路的要求；Strict Mode 对邻居可用性的影响 |
| BIRD 2.20.1 | 一个 RPKI protocol instance 配置一个 Cache；可建立多个 protocol instance；支持 TCP/SSH 传输和 RTR 版本上下限配置 | 用 roa_check() 在 Import Filter 中判断；支持 RPKI Reload 自动/手动重新评估 | 多实例并存时数据表隔离与路由策略；reload 的触发范围与 settle 时间；不能将多个 Cache 的 Serial 当成共同序列 |
| GoBGP upstream RPKI 文档与当前源码 | 使用 RpkiServers 配置 RTR Server；CLI 可查看 Server 状态、ROA 表和路由验证详情 | RPKI Validation Result 可作为 Policy Condition；Reject Invalid 由策略显式定义 | 多 Server 同时配置时的优先级/故障切换、路由重评估和版本差异必须对具体构建测试，不从单个配置示例推断自动主备 |
| Junos OS RPKI 文档 | 使用 Validation Database 与一个或多个 RPKI Cache Session；可观察 Up/Down/Connect/Ex-Full 等状态 | 验证状态需由 Routing Policy 使用；文档说明 Validation State 可借助非传递扩展社区在 iBGP 内传递 | 某些 Origin Validation State 扩展社区相关路由选择行为存在文档限制；不同 Junos 版本、平台和 BGP 更新路径需核验 |
| Cisco 8000 / IOS XR inbound iBGP ROV | 2026-09-11 更新的 8000 系列文档描述 inbound iBGP Prefix ROV | IOS XR 26.2.1 起，在指定平台可按全局/VRF/邻居启用；默认赋验证状态，需用 RPL 显式定义接受/拒绝 | 仅对 inbound iBGP；该功能不应用于 outbound eBGP Policy |
| Cisco 8000 / IOS XR outbound eBGP ROV | 2026-06-09 更新的独立文档描述 outbound eBGP Prefix ROV | IOS XR 26.2.1 起，指定平台可在 eBGP 出口执行 Origin 检查；Route Policy 使用 `drop-post-policy-if-RPKI-invalid` | 仅用于 outbound eBGP，不支持 iBGP；Invalid 仅支持 Drop，不能基于该判定改写属性/Community；与 `as-override` 不兼容 |

**版本治理要求：**每一条能力声明都必须附文档 URL、文档检查日期、设备版本/硬件范围、实验结果和限制。没有证据的能力应标为 Unknown，而不是根据厂商名称补齐。

## 5. FRR：模块、默认选路与缓存故障语义

### 5.1 RPKI 模块不一定默认加载

FRR 上游文档指出，RPKI 支持依赖额外的 RTRlib 集成包；在其记录的部署模型中，需正确加载 RPKI 模块，否则相关命令可能不可用。即使 CLI 能发现命令文本，也不能证明运行中的 bgpd 已加载功能模块。

检查项：

- 安装包是否包含对应 RTRlib/RPKI 模块。
- bgpd 启动参数是否加载模块。
- 目标 VRF 是否创建了 RPKI Cache Context。
- Cache 地址、端口、源地址和防火墙是否正确。
- 目标 BGP Address Family 是否绑定 Import Policy。

### 5.2 启用 RPKI 不等于 Invalid 自动拒绝

FRR 当前上游文档明确说明：

- 默认启用 RPKI 并不改变 Best Path 选择。
- Invalid 路由仍可能参与 Best Path。
- 可使用 Route Map 的 RPKI 状态匹配条件编写本地策略。
- 若没有明确的 Reject/Preference 动作，就不能假设设备会自动丢弃 Invalid。

示意策略：

~~~text
route-map IMPORT-ROV deny 10
 match rpki invalid
!
route-map IMPORT-ROV permit 100
!
router bgp 65001
 address-family ipv4 unicast
  neighbor 192.0.2.10 route-map IMPORT-ROV in
 exit-address-family
~~~

此配置仅表达“拒绝匹配 Invalid 的入向路由，其余继续进入后续策略”的意图。生产配置还要考虑 NotFound、未初始化、邻居角色、IPv6、VRF 和已有 Import Policy 的组合顺序。

### 5.3 Cache 无法连接时的行为

FRR 文档描述：如果在预设超时内无法建立 RPKI Cache 连接，设备会在没有 Prefix Origin Validation 的情况下处理路由，并在后台继续尝试重新连接。

这不是“验证失败后把所有前缀标记 Invalid”。它是验证服务不可用时的一种实现行为。必须针对目标版本验证：

- 超时值与实际状态转换。
- 是否能在 CLI/Telemetry 中看见无验证处理状态。
- 重连后是否重新评估已有路由。
- Cache 更新时是否按文档要求保留/恢复路径信息。
- 多 Cache Preference 是否符合预期。

### 5.4 Soft Reconfiguration 与 Strict Mode

FRR 文档指出，Cache 更新直接应用并触发路径选择更新的行为要求 Soft Reconfiguration。若未保存需要重新处理的路径，不应仅凭 RTR 数据已经更新就认为已有 BGP 路由完成重算。

FRR 的 Neighbor RPKI Strict Mode 会在 Cache 未连接时阻止对应 BGP 邻居建立会话。这会把 RPKI 服务可用性和邻居可用性耦合在一起。应单独评估，不应作为全网默认开关。

## 6. BIRD：RPKI Protocol Instance 与 Route Reload

### 6.1 一实例一 Cache，不等于进程只能有一个 Cache

BIRD 2.20.1 文档说明，一个 RPKI protocol instance 只配置一个 Cache Server，但可以配置多个 RPKI protocol instance。

因此部署设计要区分：

- 一个 protocol instance 对应一个远端 Cache。
- 多个 instance 是否共用 ROA 表，如何组合路由验证输入。
- 一台 Router 失去一个 Cache 后，其他 instance 是否仍提供可用数据。
- 某个 RPKI Table 被覆盖/删除时是否影响其他 instance。

不能将“支持多个 protocol instance”简化成“单个 RPKI session 支持多个 Cache 自动主备”。

### 6.2 使用 roa_check() 明确策略

BIRD 通过 ROA Table 和 Filter 函数 roa_check() 实现路由起源验证。常见做法是在 BGP Channel 的 Import Filter 中，把 Valid / Invalid / NotFound 转成策略动作。

示意：

~~~text
filter FROM_TRANSIT_ROV {
  case roa_check(roa_v4, net, bgp_path.last) {
    ROA_VALID: accept;
    ROA_INVALID: reject;
    ROA_UNKNOWN: accept;
  }
}
~~~

该片段用于表达决策语义，实际类型名、ROA 表名和过滤器位置要根据使用的 BIRD 版本及 IPv4/IPv6 Channel 配置检查。

### 6.3 RPKI Reload 的重新评估特征

BIRD 2.20.1 文档说明，ROA Table 变化可触发自动 RPKI Reload，并可配置 Minimum/Maximum Settle Time；也可以通过 BIRD Client 命令手动对 BGP Protocol 执行 inbound reload。**但对 BGP Channel，自动 RPKI Reload 需要配置 import table 或 export table。**如果目标 Channel 未满足该条件，不能仅凭 ROA Table 更新就推断已有路径会自动完成重评估。

另外，BIRD Filter 的 `ROA_UNKNOWN` 是路由验证函数返回的状态；只有在完整、当前的 ROA Table 上完成检查后，控制面才能将它映射为语义上的 NotFound。Cache 未连接、验证未执行或表尚未就绪时，必须由独立的数据健康状态表达，不能把“没有算出结果”折叠成 NotFound。

需要测量：

- ROA 增量应用到 Filter 重评估的延迟。
- 连续 VRP 更新如何被 settle 合并。
- 自动 reload 是否覆盖已存在的受影响路由。
- 手动 reload 的路由扫描范围和 CPU 峰值。
- IPv4 与 IPv6 表是否分别绑定。
- RPKI Reload 是否造成临时路由缺失或出站更新突增。

BIRD 2.20.1 文档列出 RTR protocol 的版本上下限选项；其默认最大版本设置不能直接解释为对某份最新 RTR v2 Internet-Draft 的完整互操作保证。具体能力以该版本发布说明、实现和实测为准。

## 7. GoBGP：Policy Condition 与验证详情

### 7.1 RPKI Validation Result 是策略输入

GoBGP 官方文档展示：

- 通过 RpkiServers 配置 RPKI Server。
- 使用 gobgp rpki server 查询连接和记录状态。
- 使用 gobgp rpki table 查看 ROA/VRP 内容。
- 对 Adj-RIB-In 路由查看 Valid、Invalid、NotFound 标记和详细验证原因。
- 在 Policy Condition 中匹配 rpki-validation-result，并以 route-disposition reject-route 拒绝 Invalid。

这说明 GoBGP 将验证结果暴露给策略系统，不代表所有场景默认拒绝 Invalid。

### 7.2 多 Server 配置不能推导自动主备语义

GoBGP 的配置结构支持 RpkiServers 列表；上游实现为不同 Server 维护相应客户端状态。仅凭存在多个配置项，不能推断它们采用 FRR 或 Junos 相同的 Preference/Primary-Backup 语义。

针对具体 GoBGP 版本，应验证：

- 多 Server 是并行提供数据、分别维护数据，还是存在优先级选择。
- 同一 VRP 来自多个 Server 时的去重与撤回逻辑。
- 一个 Server 断开或 Expire 时，其他 Server 的数据是否仍被保留。
- 当前路由的验证结果是否会因某个 Server 删除其数据而瞬时变化。
- RTR 重连后，原有路由是否重新评估。
- Policy 更新是否需要软重置或其他触发动作。

不确定的行为应由测试补齐，不能在控制器里假设一个通用的 Failover API。

### 7.3 重点检查 Adj-RIB-In 与本地 RIB

GoBGP 文档示例可以分别查看邻居 Adj-RIB-In 和相应的本地路由结果。验证时要逐层核对：

1. 邻居原始路径是否仍然存在。
2. 路径的 RPKI Validation Result 是否符合 VRP 输入。
3. Import Policy 是否拒绝 Invalid。
4. 本地 RIB 是否保留或移除了该路径。
5. 向其他邻居的 Adj-RIB-Out 是否按预期变化。

只看到 Invalid 标记不代表它已被拒绝；还要确认具体策略是否执行以及最终 RIB 结果。

## 8. Junos OS：Validation Database、Routing Policy 与 iBGP 状态传播

### 8.1 Validation Database 独立于 RIB/FIB

Junos 文档说明，验证数据库保存经过验证的 Prefix、MaxLength 和 Origin AS 记录。数据库存在并不意味着这些状态已经自动加入路由表或转发表。

必须通过 Routing Policy 读取验证结果，再明确进行接受、拒绝、偏好调整或验证状态标记。

所以测试要分成：

- Validation Database 是否有正确记录。
- BGP 路由是否被标记出期望的状态。
- Import Policy 是否实际匹配到正确状态。
- 路由是否进入 RIB。
- 最终 FIB 是否安装预期下一跳。

### 8.2 会话状态不应只看 TCP Up

Junos 的 show validation session 文档区分 Up、Down、Connect 和 Ex-Full：

- Up 表示会话已建立且 VRP 数据库完成同步。
- Down 表示会话不可有效通信，例如 TCP 中断或 Cache 长时间无响应。
- Connect 表示尚未连接并继续重试。
- Ex-Full 表示正在通过 Reset Query 获取完整数据。

在自动化健康模型中，至少要映射成 TransportConnected、InitialSyncInProgress、Synced、Disconnected 等内部状态，不能把所有非 Down 都归为健康。

### 8.2.1 Junos 的 Unknown 与 Unverified 不是同义词

Junos 的 Origin Validation State 还可能出现实现侧的 `Unverified`：

- `Unknown` 可表示验证数据库中没有覆盖该路由前缀的 VRP，语义上接近 RFC 6811 的 NotFound。
- `Unverified` 表示该路由没有实际完成 Origin Validation，例如对应 BGP Import Policy 未调用验证检查，或该邻居未启用验证。

因此，控制面不能把 `Unverified` 当作 NotFound。应映射为 `NotEvaluated` 或 `PolicyNotApplied`，并检查该 Peer 的验证策略绑定和数据面就绪状态。否则一个没有执行 ROV 的邻居可能被错误统计为“当前没有 ROA 覆盖”。

### 8.3 iBGP 内状态传播的边界

Junos 文档描述 Origin Validation State 扩展社区用于在 iBGP 邻居间传递状态。相关功能涉及 RFC 8097 的非传递扩展社区。

但必须检查目标 Junos 版本文档中有关扩展社区支持范围的说明。文档指出某些扩展社区相关的特定 Route Selection Procedure 行为并不支持；不能只看到 Community Match 可用，就认为路由选择过程会自动按 RFC 8097 改变。

## 9. Cisco IOS XR：Inbound iBGP 与 outbound eBGP 是两项不同特性

不能把 Cisco 文档中的“BGP RPKI Validation”视为单一能力。Cisco 8000 的 IOS XR 26.2.1 文档分别描述了 inbound iBGP 和 outbound eBGP 两条处理路径，配置入口、适用方向和策略动作并不相同。

### 9.1 Inbound iBGP Prefix ROV

Cisco 8000 系列 inbound iBGP 文档于 2026-09-11 更新，说明：

- 引入版本为 IOS XR 26.2.1。
- 仅适用于文档列出的 Cisco 8000 平台/ASIC 范围。
- 可按全局、VRF 或特定邻居配置。
- 只对接收的 iBGP 路由应用此功能。
- 默认只是赋予 Valid / Invalid / NotFound 状态，不自动丢弃 Invalid。
- 必须使用 RPL 或其他 BGP 策略显式定义接受/拒绝行为。
- 可对指定 iBGP 邻居关闭验证。
- 该 inbound iBGP 特性明确不应用于 outbound eBGP Policy。

### 9.2 Outbound eBGP Prefix ROV

Cisco 8000 另有独立的 outbound eBGP ROV 文档，更新于 2026-06-09，同样记录 IOS XR 26.2.1 特性。它针对向外部 eBGP 邻居发布路由前的本地 Origin AS 检查：

- 仅适用于 outbound eBGP 宣告，不支持 iBGP Session。
- 支持文档列出的 Cisco 8000 平台/ASIC 范围；Address Family 包括 IPv4/IPv6 Unicast，适用于 GRT 和 VRF。
- 使用 Route Policy 的 `drop-post-policy-if-RPKI-invalid` 动作，撤销/阻止 Invalid 前缀的出口公告。
- 对 Invalid 判定只支持 Drop，不支持根据该验证结果修改路由属性或 Community。
- 与 `as-override` 配置不兼容。
- 文档说明特定 AS_PATH 修改（如 `replace-as`、`remove-private-as`）在 RPKI 检查前处理，因此测试向量必须覆盖最终用于检查的 Origin AS 语义。

因此，这两项能力不能互相替代：inbound iBGP 功能是为内部接收路径赋状态并由 RPL 处理；outbound eBGP 功能是在出口对本地公告执行受限的 Invalid Drop 检查。它们都不能外推成所有 IOS XR 产品、硬件和版本均支持相同 ROV 行为。

生产能力矩阵至少应记录：

- Product ID、ASIC/线卡型号。
- IOS XR 完整版本和补丁。
- inbound iBGP 与 outbound eBGP 两个功能分别是否支持。
- 目标 Address Family 和 VRF。
- 验证数据源与 ROV State 获取方式。
- RPL 匹配条件、动作限制和策略处理顺序。
- `as-override` 等不兼容配置。
- 配置提交、回读和回滚方式。

## 10. 统一 ROV Policy Contract：只统一业务语义，不强行统一厂商配置

建议在控制面定义如下策略结果：

| 输入状态 | 语义 | 推荐策略动作字段 |
|---|---|---|
| Valid | 当前有效 VRP 匹配 Prefix、MaxLength 和 Origin AS | Accept / NormalPreference |
| Invalid | 存在覆盖 VRP，但没有任何授权记录完全匹配 | Reject / Quarantine / ExplicitLowPreference |
| NotFound | 当前 VRP 集合没有覆盖该路由的记录 | ExplicitAccept / Hold / LegacyPolicy |
| Unavailable | 无法获得可信的当前验证视图 | HoldNewEnforcement / UseApprovedFallback |
| Stale | 数据仍在实现允许的保留窗口内，但已超过本地新鲜度目标 | ContinueExistingPolicy / FreezeRollout |
| Uninitialized | 从未完成首次同步 | DoNotClaimROVReady |
| Divergent | 多个数据视角有无法解释的差异 | StopEnforcementExpansion |

Unavailable、Stale、Uninitialized 和 Divergent 是控制面数据健康状态，不是 RFC 6811 新增的第四、第五种 ROV 结果。设备实现侧的 `Unverified` 也应单独映射为 `NotEvaluated/PolicyNotApplied`，不能与 NotFound 合并。

### 10.1 Invalid 的拒绝动作必须显式配置

不能把 Invalid 是否拒绝留给厂商默认行为。统一策略契约应显式声明：

- Invalid 的动作。
- NotFound 的动作。
- 数据不可用时的动作。
- 对哪些 Neighbor Role 生效。
- 对哪些 AFI/SAFI、VRF 和 Prefix Scope 生效。
- 是否允许临时例外以及例外期限。
- 策略版本、审批人和回滚版本。

### 10.2 不要让 NotFound 承担故障语义

NotFound 表示当前验证数据中没有覆盖该路由的 VRP，不代表 RTR Cache 断线，也不代表 Validator 不工作。

若某设备把验证器未就绪视为 NotFound，控制面就必须区分设备侧实现产生的 NotFound 和通过新鲜、完整 VRP 数据真正计算得到的 NotFound。无法分辨时，不能将该设备纳入自动拒绝策略的强制执行组。

### 10.3 策略先后次序与过滤副作用

ROV 验证需要对原始或正确来源的 Origin AS 进行判定。设备既有 Import Policy 可能先行拒绝路径、修改 AS_PATH、做路径合并或改变后续策略输入。

每个厂商 Adapter 必须记录实际策略链次序，确保：

- ROV 在使用正确 Origin AS 和 Prefix 的上下文中执行。
- 其他策略不会无意覆盖 ROV 状态。
- 被 ROV 拒绝的路径是否仍能为后续 VRP 变化重新评估而保留。
- 路由属性变更与状态标签不会造成跨厂商结果不一致。

## 11. RFC 8097 与 RFC 10102：内部状态传播必须有清晰边界

### 11.1 RFC 8097 的 OVS 扩展社区

RFC 8097 定义 BGP Origin Validation State Extended Community（OVS），用于在同一 AS 内的 iBGP Speaker 间传递路由起源验证状态。

其非传递扩展社区编码中的状态值为：

| 值 | 状态 |
|---:|---|
| 0 | Valid |
| 1 | NotFound |
| 2 | Invalid |

不能把数值大小误认为策略优先级，也不能因为 2 比 0 大就直接用整数排序实现路由决策。

### 11.2 OVS 不是公网路由标记

RFC 8097 指出，该扩展社区默认应在 eBGP 边界丢弃，默认不应向 eBGP 邻居发送。它主要服务于同一 AS 内部的状态传播。

### 11.3 RFC 10102（BCP 250）已成为硬性部署约束

RFC 10102 于 2026 年 11 月发布，题为 Guidance to Avoid Carrying Resource Public Key Infrastructure (RPKI) Validation States in BGP Path Attributes。

其要求是：运营者 **MUST NOT** 使用跨行政边界 eBGP 会话携带的 BGP Path Attribute 信号传递 RPKI 派生验证状态。

原因包括：

- ROA 创建可能让大量既有路由从 NotFound 变为 Valid。
- ROA 撤销可能产生大规模状态变化。
- RTR Cache 失联或缓存到期可能令大量路由状态从 Valid 变为 NotFound。
- 若验证状态映射成跨 eBGP 传播的 Community，状态变化会触发大量 BGP UPDATE。
- 更新还可能在多个 AS 和邻接之间级联扩散，造成控制面不必要的全网压力。

### 11.4 必须建立出口剥离验证

如果同一管理域内确实需要通过 OVS 在 iBGP 内传播状态，应在所有跨行政边界的 eBGP Export Policy 中显式删除相关状态属性。

安全验收至少应包含：

- iBGP Adj-RIB-Out 可观察到被允许的 OVS（如设计采用）。
- eBGP Adj-RIB-Out 不包含 OVS。
- 多级 Route Reflector、Confederation 或策略代理链路不会把该属性重新添加。
- 收到外部 eBGP 路由携带的伪造 OVS 时，不以该值替代本地验证数据。
- ROA 大规模新增/撤销时，OVS 变化不会通过 eBGP 扩散。

这项验收应成为跨厂商统一测试，不应只依赖单台设备的默认非传递行为。

## 12. 多厂商能力注册表：把文档和实测变成可审计资产

建议为每种设备构建一份版本化 Capability Manifest：

~~~yaml
device:
  vendor: FRR
  product: FRRouting
  hardware: x86_64
  network_os_version: exact-build-required
  feature_package:
    rpki_module: true
    rtrlib: true

rov:
  validation_scope:
    ebgp_inbound: true
    ibgp_inbound: false
    afi_safi: [ipv4-unicast, ipv6-unicast]
  policy:
    match_valid: true
    match_invalid: true
    match_not_found: true
    default_invalid_action: explicit-required
  cache:
    protocol: RTR
    max_servers: documented-by-version
    selection_semantics: preference
  revalidation:
    on_vrp_change: true
    requires_soft_reconfiguration: true
  state_signaling:
    ibgp_ovs: verify-exact-build
    strip_before_external_ebgp: enforced-by-export-policy

evidence:
  vendor_doc_url: "https://github.com/FRRouting/frr/blob/master/doc/user/rpki.rst"
  checked_at: "2026-12-07"
  lab_test_id: "required-before-enforcement"
  limitations:
    - "master documentation is not a release compatibility guarantee"
~~~

此清单是示意结构，不是可直接应用于任何 FRR 设备的完整配置。关键字段必须来自实际设备回读和实验，不能把示例中的 true 直接复制进生产资产。

### 12.1 Manifest 必须有证据状态

建议每个功能字段采用：

- Documented：有精确版本范围的官方文档。
- LabVerified：在指定软件镜像/硬件通过实验。
- ProductionVerified：在指定生产范围完成受控验证。
- Unsupported：明确不支持。
- Unknown：缺少证据或文档不明确。

Unknown 不等于 Unsupported；同样，Documented 也不等于 ProductionVerified。

### 12.2 能力变更必须走版本评审

操作系统升级、补丁升级、线路卡更换、路由策略重构或 RTR Client 库升级后，应重新执行受影响的能力用例。旧版本的 LabVerified 不应自动继承给新版本。

## 13. 统一测试向量：跨厂商必须给出相同的三态结果

准备一个独立于厂商配置的 ROA/VRP 测试数据集。测试前先确定其规范化语义，再分别适配每个路由实现。

建议至少覆盖：

| 用例 | BGP 路由 | VRP | 期望状态 |
|---|---|---|---|
| V1 | 203.0.113.0/24，Origin AS 64500 | 203.0.113.0/24，MaxLength 24，AS64500 | Valid |
| V2 | 203.0.113.0/24，Origin AS 64501 | 203.0.113.0/24，MaxLength 24，AS64500 | Invalid |
| V3 | 203.0.113.128/25，Origin AS64500 | 203.0.113.0/24，MaxLength 25，AS64500 | Valid |
| V4 | 203.0.113.128/25，Origin AS64500 | 203.0.113.0/24，MaxLength 24，AS64500 | Invalid |
| V5 | 198.51.100.0/24，Origin AS64510 | 无覆盖 VRP | NotFound |
| V6 | 2001:db8:100::/48，Origin AS64520 | 对应 IPv6 VRP 匹配 | Valid |
| V7 | 2001:db8:200::/48，Origin AS64521 | 只有不同 Origin AS 的覆盖 VRP | Invalid |
| V8 | 同一 Prefix 有多条覆盖 VRP，其中至少一条完全匹配 | 多条 VRP | Valid |

以上均使用文档保留地址和实验 ASN，只用于实验室，不得向公网宣告。

### 13.1 必须测试新增与撤回

静态测试三态还不够。至少执行以下动态序列：

1. 初始无覆盖 VRP，路由为 NotFound。
2. 新增匹配 VRP，路由重新评估为 Valid。
3. 修改 Origin AS，使路由重新评估为 Invalid。
4. 修改 MaxLength，使更具体路由在 Valid/Invalid 间变化。
5. 撤回覆盖 VRP，路由重新评估为 NotFound。
6. RTR Session 断开、重连、Cache Reset 和完整同步。
7. 两个 Cache 数据不一致时，系统停止扩大 Enforcement。
8. 同一批路由在不同厂商设备上的最终策略结果相同。

### 13.2 验证状态与策略结果分开断言

每个向量必须分别断言：

- Validation State 是否正确。
- Import Policy 是否匹配到正确分支。
- 路由是否保留在 Adj-RIB-In 或其他可重新评估存储中。
- 路由是否进入本地 RIB。
- Best Path 是否改变。
- 是否产生预期 Adj-RIB-Out。
- 是否触发不必要 Route Refresh。
- 是否有验证状态扩展社区被错误导出。

否则“ROV 测试通过”可能只证明了一个状态标记，而没有证明真实策略效果。

## 14. Capability Probe：自动化不能只靠设备型号分支

### 14.1 发现流程

推荐分为四步：

1. **Inventory Lookup：**读取设备 Vendor、Product、Hardware、Network OS 完整版本和补丁。
2. **Document Match：**匹配经过审查的 Capability Manifest。
3. **Runtime Probe：**读取模块是否加载、Cache 会话、VRP 数量、策略绑定和 ROV 状态。
4. **Conformance Test：**使用受控前缀测试向量验证状态与策略动作。

运行时探测要只读优先。探测命令失败、返回权限错误、字段缺失或版本无法识别时，应输出 Unknown，不应自动修改配置来“试试看”。

### 14.2 检查目标不是单台 CLI

应同时检查设备侧：

- RPKI/RTR Cache 连接状态。
- 完整同步状态与 VRP 数量。
- 当前活动 ROV Policy 版本。
- 目标邻居和地址族是否绑定该 Policy。
- Soft Reconfiguration / Path Retention 是否启用。
- 最后一次 VRP 更新后的本地路由重评估时间。
- eBGP 出口 OVS 移除策略是否安装。
- 配置是否已提交且读回与期望一致。

## 15. 分阶段部署：先证明状态正确，再拒绝路由

### 15.1 阶段模型

~~~text
Inventory
   |
   v
Capability Verified
   |
   v
Data Plane Ready
   |
   v
Observe Only
   |
   v
Shadow Policy Evaluation
   |
   v
Lab Canary
   |
   v
Single Peer / Single VRF Canary
   |
   v
Single PoP / Region Rollout
   |
   v
Full Enforcement
   |
   v
Continuous Reconciliation
~~~

任何阶段都可以进入 Hold 或 Rollback。设备配置成功不自动推进下一阶段。

### 15.2 P0：清点和准备

- 建立受影响设备、邻居、VRF、AFI/SAFI 和服务前缀范围。
- 记录现有 Import/Export Policy 链和顺序。
- 记录当前 RPKI Cache/VRP 状态、数据年龄和重评估能力。
- 确认所有自有前缀 ROA、Origin AS 和 MaxLength 资产。
- 为每种设备准备旧策略版本和可验证的恢复方案。

### 15.3 P1：Observe Only

只启用状态计算和可观测性，不改变路由接受/拒绝结果。

检查：

- Valid / Invalid / NotFound 分布是否与基准数据一致。
- 设备状态是否能和统一测试向量对齐。
- 是否出现 Validator 不可用却仍上报 NotFound 的情况。
- 是否有大量前缀状态无原因变为 Unknown 或未评估。
- 各设备的 IPv4/IPv6、VRF 和 Peer 范围是否齐全。

### 15.4 P2：Shadow Policy

并行计算候选策略结果，但不修改真实 Import Policy 的最终动作。

输出差异：

| 结果 | 说明 |
|---|---|
| WouldAccept | 如果执行该 Policy，将接受路由 |
| WouldReject | 如果执行该 Policy，将拒绝路由 |
| DataInsufficient | 证据不足，无法判断 |
| CapabilityMissing | 设备不支持所需策略能力 |
| OutOfScope | 路由不在本次批准范围 |

Shadow 不代表真实策略已经生效，也不能把模拟结果描述为真实流量变化。

### 15.5 P3：实验室 Canary

在隔离实验环境中使用已知的 VRP 和路由测试向量验证：

- Invalid 是否被明确拒绝。
- NotFound 是否按显式规则处理。
- VRP 更新后已有路由是否重评估。
- Cache 断开是否触发预期降级。
- 设备重启后策略与状态是否恢复。
- eBGP Adj-RIB-Out 是否不含 OVS。
- 不同厂商的输出是否符合统一 Policy Contract。

### 15.6 P4：单 Peer / 单 VRF 生产 Canary

只扩大到一个经审批的 Peer、VRF、PoP 或服务前缀集合。必须：

- 具有明确的变更责任人和变更窗口。
- 预留可承接流量的备用路径和容量。
- 监测被拒绝前缀数量与来源。
- 监测 BGP Session、Route Refresh、UPDATE 增长和 Best Path 变化。
- 对照业务流量、RTT、丢包和可达性。
- 达到停止条件时立即 Hold。

### 15.7 P5：逐地域扩大

按独立故障域逐步扩大，而不是同时启用所有设备。

每个阶段都要求：

- 新一轮能力证据通过。
- Validator/RTR 数据新鲜度达标。
- 目标 Prefix 的策略结果符合预期。
- 不出现未解释的 Invalid 激增或 NotFound 异常变化。
- 所有 eBGP 出口通过 OVS 清理验证。
- 已完成阶段拥有可审计的验收记录。

## 16. 不同部署拓扑的状态传播选择

### 16.1 方案 A：边界路由器本地验证

每个需要执行 ROV 的边界 Router 独立连接 RTR Cache，并在本地执行 Origin Validation。

优点：
- 路由决策使用本地当前 VRP 视图。
- 不依赖 iBGP 传播一个中间状态。
- 设备本身具备完整的 ROV Policy 决策能力。

成本：
- 需要管理更多 RTR Client 和连接。
- 要验证多设备数据同步差异和 Expire。
- 大量 Router 可能增加 Validator/Cache 连接、内存和运维成本。

### 16.2 方案 B：边界验证，iBGP 内传播 OVS

边界 Router 执行 ROV，并按 RFC 8097 通过非传递扩展社区向受控 iBGP Speaker 传播路由起源验证状态。

优点：
- 内部 Router 不必全部连接 RPKI Cache。
- 可在同一管理域内保留一致的 Origin Validation 信息。

风险：
- 状态可能陈旧，尤其是 ROA 更新后未重新评估。
- 未全部支持 OVS 的设备可能无法正确消费状态。
- 需要审查 Route Reflector、Confederation 和策略重写行为。
- 必须确保所有跨行政边界 eBGP 出口移除 OVS。

### 16.3 方案 C：混合模型

对关键外部边界执行本地 ROV，对内部需要使用该状态的设备通过经验证的 iBGP 状态传播机制补充；无法保证状态新鲜度的内部节点则保留本地重验证。

不要因为部署了 OVS 就停止监控数据新鲜度；也不要因为个别设备支持本地 ROV 就假设整个网络每个路由器都有同样的验证状态。

## 17. OVS 的可信度、重算和外部边界清理

### 17.1 OVS 不是密码学签名

RFC 8097 的 Origin Validation State Extended Community 是一种路由属性携带机制，不是对验证结果的数字签名。收到它的内部 Router 仍需确认它来自可信的内部传播路径。

必须防范：

- 外部邻居注入伪造 OVS。
- 内部节点错误生成状态。
- 路由反射器或策略链路丢失属性。
- ROA 更新后仍保留旧 OVS。
- 路由重分发时属性被错误继承。
- eBGP Export Policy 忘记删除 OVS。

### 17.2 RFC 10102 验收规则

对跨行政边界 eBGP：

- 不发送由本地 RPKI 状态生成的 Path Attribute。
- 不依赖外部 OVS 影响本地 ROV。
- 导出策略明确删除 OVS。
- 自动配置生成器应把 OVS 出口清理作为强制规则，而非可选模板。
- 从设备 Adj-RIB-Out 和外部观察视角验证实际没有传播。

不得将 RFC 8097 的历史部署示例理解成可以在公网 eBGP 上普遍传播 ROV 状态。RFC 10102 已给出明确的最新 BCP 要求。

## 18. 指标与 SLO：证明策略行为一致，而不是只数 Invalid

### 18.1 运行指标

| 类别 | 指标 |
|---|---|
| Capability | manifest_verified、unknown_capability_count、runtime_probe_failure_total |
| Data Plane | rtr_session_up、vrp_sync_complete、vrp_age_seconds、data_expired_routes |
| Validation | route_state_total{valid/invalid/notfound}、route_state_unknown_total |
| Policy | would_reject_total、actual_reject_total、policy_mismatch_total |
| Revalidation | vrp_update_recheck_duration、affected_routes_pending、revalidation_complete |
| BGP | bestpath_change_total、adj_rib_out_change_total、route_refresh_total、update_rate |
| OVS | ibgp_ovs_present、ebgp_ovs_leak_total |
| Business | reachability、traffic_shift、RTT、loss、service_error_rate |

具体 Prefix、Peer、Route ID、Trace ID、命令 ID 等放入日志或事件明细，不要无约束地加入时序指标标签。

### 18.2 核心 SLI

- 能力证据覆盖率：已记录并验证的设备/邻居组合占批准范围的比例。
- ROV 数据就绪率：有效验证数据已完成同步且未超过 Expire 的设备比例。
- 验证结果一致率：相同输入向量在不同实现得到相同三态的比例。
- 策略一致率：相同状态与策略契约在不同实现得到相同动作的比例。
- 重评估完成率：VRP 变化后目标路径在预算窗口内完成重评估的比例。
- OVS 出口合规率：跨行政边界 eBGP Adj-RIB-Out 不含 OVS 的比例。
- Rollback Success Rate：策略回退后路由状态与业务恢复证据均达标的比例。

SLO 目标必须依据实际设备、规模、业务和基线确定，不从课程中编造统一百分比。

## 19. 停止条件与自动回滚

### 19.1 必须 Hold 的情况

- 设备版本或硬件不在能力证据范围内。
- RPKI Cache 未完成同步或数据已经过期。
- Validator 之间的数据差异尚无解释。
- NotFound 暴增且无法区分真实无授权和验证数据缺失。
- 现有路由无法重新评估，且没有可靠恢复办法。
- Invalid 拒绝数量超出已审批的影响范围。
- BGP Update/Route Refresh 出现明显异常增长。
- eBGP Adj-RIB-Out 仍携带 OVS。
- 关键业务可达性、容量或用户体验触发停止阈值。

### 19.2 回滚优先恢复策略，不要关闭整个验证数据链路

如果 Canary 发现策略误拒绝，优先撤销本次 Import Policy Enforcement 或恢复上一版策略，同时保留 RPKI 数据采集与验证状态观测。

否则会同时丢失问题诊断依据，使系统更难区分真实 Invalid 与数据不可用。

回滚步骤：

1. 停止扩大 Rollout。
2. 恢复目标 Peer/VRF 的上一个已批准 Import Policy。
3. 读回设备配置，确认策略实际恢复。
4. 查看受影响 Prefix 是否重新进入 Adj-RIB-In/RIB。
5. 检查 Best Path、Adj-RIB-Out 和上游传播。
6. 验证流量、可达性与容量恢复。
7. 保留失败向量、设备版本、策略版本和观察证据。
8. 修复后从 Observe 或 Shadow 阶段重新开始。

### 19.3 回滚成功不只是配置提交成功

回滚完成至少需要四类证据：

- Configuration：目标策略版本读回匹配。
- Routing：预期路径重新进入正确的 RIB/Adj-RIB-Out。
- Propagation：没有意外的外部路由变化或 OVS 泄漏。
- Business：关键可达性、容量和用户体验回到允许范围。

## 20. Go 示例：多厂商能力门槛与 ROV 灰度计划编译器

这个示例不控制路由设备。它把已人工确认的 Capability Manifest、目标邻居范围、ROV 数据健康和审批/回滚条件编译成一个有限的部署计划。未知能力一律拒绝进入 Enforcement。

### 20.1 实现

~~~go
package rovrollout

import (
	"errors"
	"fmt"
)

type Stage uint8

const (
	StageObserve Stage = iota + 1
	StageShadow
	StageCanary
	StageRegional
	StageFull
)

type Scope uint8

const (
	ScopeEBGPInbound Scope = iota + 1
	ScopeIBGPInbound
)

type DataHealth uint8

const (
	DataUnknown DataHealth = iota
	DataFresh
	DataRefreshDue
	DataExpired
	DataUninitialized
	DataDivergent
)

type Vendor string

const (
	VendorFRR   Vendor = "frr"
	VendorBIRD  Vendor = "bird"
	VendorGoBGP Vendor = "gobgp"
	VendorJunos Vendor = "junos"
	VendorIOSXR Vendor = "iosxr"
)

var (
	ErrProfileIncomplete  = errors.New("capability profile is incomplete")
	ErrScopeUnsupported   = errors.New("requested ROV scope is unsupported")
	ErrPolicyUnsupported  = errors.New("ROV state policy matching is unsupported")
	ErrRecheckUnsupported = errors.New("VRP change revalidation is not verified")
	ErrDataNotFresh       = errors.New("ROV data is not fresh")
	ErrApprovalMissing    = errors.New("approval or rollback plan is missing")
	ErrInvalidStage       = errors.New("invalid rollout stage")
	ErrExternalOVS        = errors.New("OVS must not be exported across external eBGP")
)

type CapabilityProfile struct {
	Vendor             Vendor
	Product            string
	Hardware           string
	SoftwareVersion    string
	Build              string
	ManifestRevision   string
	EBGPInboundROV     bool
	IBGPInboundROV     bool
	PolicyMatchROV     bool
	VRPRevalidation    bool
	OVSForIBGP         bool
	StripOVSOnEBGP     bool
	CapabilityVerified bool
}

type Request struct {
	Stage          Stage
	Scope          Scope
	DataHealth     DataHealth
	PolicyRevision string
	ApprovalID     string
	RollbackPlanID string
	RejectInvalid  bool
	CarryOVS       bool
	ExternalEBGP   bool
	TargetID       string
}

type Plan struct {
	Vendor               Vendor
	TargetID             string
	CapabilityRevision   string
	PolicyRevision       string
	Stage                Stage
	Scope                Scope
	RejectInvalid        bool
	KeepNotFoundExplicit bool
	RequireFreshData     bool
	RequireRevalidation  bool
	StripOVSAtEBGP       bool
	ApprovalID           string
	RollbackPlanID       string
}

func Compile(profile CapabilityProfile, req Request) (Plan, error) {
	if !profile.CapabilityVerified ||
		profile.Vendor == "" ||
		profile.Product == "" ||
		profile.SoftwareVersion == "" ||
		profile.Build == "" ||
		profile.ManifestRevision == "" {
		return Plan{}, ErrProfileIncomplete
	}

	if req.Stage < StageObserve || req.Stage > StageFull {
		return Plan{}, ErrInvalidStage
	}
	if req.TargetID == "" || req.PolicyRevision == "" {
		return Plan{}, ErrProfileIncomplete
	}
	if req.ExternalEBGP && req.CarryOVS {
		return Plan{}, ErrExternalOVS
	}

	switch req.Scope {
	case ScopeEBGPInbound:
		if !profile.EBGPInboundROV {
			return Plan{}, ErrScopeUnsupported
		}
	case ScopeIBGPInbound:
		if !profile.IBGPInboundROV && !(req.CarryOVS && profile.OVSForIBGP) {
			return Plan{}, ErrScopeUnsupported
		}
	default:
		return Plan{}, ErrScopeUnsupported
	}

	enforcement := req.Stage >= StageCanary
	if enforcement {
		if req.DataHealth != DataFresh {
			return Plan{}, ErrDataNotFresh
		}
		if !profile.PolicyMatchROV {
			return Plan{}, ErrPolicyUnsupported
		}
		if !profile.VRPRevalidation {
			return Plan{}, ErrRecheckUnsupported
		}
		if !req.RejectInvalid {
			return Plan{}, fmt.Errorf("%w: invalid handling must be explicit", ErrPolicyUnsupported)
		}
		if req.ApprovalID == "" || req.RollbackPlanID == "" {
			return Plan{}, ErrApprovalMissing
		}
	}

	if req.ExternalEBGP && !profile.StripOVSOnEBGP {
		return Plan{}, ErrExternalOVS
	}

	return Plan{
		Vendor:               profile.Vendor,
		TargetID:             req.TargetID,
		CapabilityRevision:   profile.ManifestRevision,
		PolicyRevision:       req.PolicyRevision,
		Stage:                req.Stage,
		Scope:                req.Scope,
		RejectInvalid:        enforcement && req.RejectInvalid,
		KeepNotFoundExplicit: true,
		RequireFreshData:     enforcement,
		RequireRevalidation:  enforcement,
		StripOVSAtEBGP:       req.ExternalEBGP,
		ApprovalID:           req.ApprovalID,
		RollbackPlanID:       req.RollbackPlanID,
	}, nil
}
~~~

### 20.2 测试

~~~go
package rovrollout

import (
	"errors"
	"testing"
)

func baseProfile() CapabilityProfile {
	return CapabilityProfile{
		Vendor:             VendorFRR,
		Product:            "FRRouting",
		Hardware:           "x86_64",
		SoftwareVersion:    "exact-version",
		Build:              "exact-build",
		ManifestRevision:   "manifest-17",
		EBGPInboundROV:     true,
		PolicyMatchROV:     true,
		VRPRevalidation:    true,
		StripOVSOnEBGP:     true,
		CapabilityVerified: true,
	}
}

func baseRequest() Request {
	return Request{
		Stage:          StageCanary,
		Scope:          ScopeEBGPInbound,
		DataHealth:     DataFresh,
		PolicyRevision: "policy-42",
		ApprovalID:     "change-approval-1",
		RollbackPlanID: "rollback-42",
		RejectInvalid:  true,
		TargetID:       "pop-a-peer-1",
	}
}

func TestCompileCanary(t *testing.T) {
	plan, err := Compile(baseProfile(), baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !plan.RejectInvalid || !plan.RequireFreshData || !plan.RequireRevalidation {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if !plan.KeepNotFoundExplicit {
		t.Fatal("NotFound disposition must be explicit")
	}
}

func TestUnknownCapabilityBlocksDeployment(t *testing.T) {
	profile := baseProfile()
	profile.CapabilityVerified = false

	_, err := Compile(profile, baseRequest())
	if !errors.Is(err, ErrProfileIncomplete) {
		t.Fatalf("expected ErrProfileIncomplete, got %v", err)
	}
}

func TestUnsupportedIBGPScope(t *testing.T) {
	req := baseRequest()
	req.Scope = ScopeIBGPInbound

	_, err := Compile(baseProfile(), req)
	if !errors.Is(err, ErrScopeUnsupported) {
		t.Fatalf("expected ErrScopeUnsupported, got %v", err)
	}
}

func TestIBGPWithVerifiedOVS(t *testing.T) {
	profile := baseProfile()
	profile.IBGPInboundROV = false
	profile.OVSForIBGP = true

	req := baseRequest()
	req.Scope = ScopeIBGPInbound
	req.CarryOVS = true

	plan, err := Compile(profile, req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Scope != ScopeIBGPInbound {
		t.Fatalf("unexpected scope: %v", plan.Scope)
	}
}

func TestExternalOVSIsRejected(t *testing.T) {
	req := baseRequest()
	req.ExternalEBGP = true
	req.CarryOVS = true

	_, err := Compile(baseProfile(), req)
	if !errors.Is(err, ErrExternalOVS) {
		t.Fatalf("expected ErrExternalOVS, got %v", err)
	}
}

func TestExpiredDataBlocksCanary(t *testing.T) {
	req := baseRequest()
	req.DataHealth = DataExpired

	_, err := Compile(baseProfile(), req)
	if !errors.Is(err, ErrDataNotFresh) {
		t.Fatalf("expected ErrDataNotFresh, got %v", err)
	}
}

func TestObserveAllowsIncompleteDataButDoesNotEnforce(t *testing.T) {
	req := baseRequest()
	req.Stage = StageObserve
	req.DataHealth = DataUninitialized
	req.ApprovalID = ""
	req.RollbackPlanID = ""

	plan, err := Compile(baseProfile(), req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.RejectInvalid || plan.RequireFreshData {
		t.Fatalf("observe stage must not enforce: %+v", plan)
	}
}

func TestPolicyMatchIsRequired(t *testing.T) {
	profile := baseProfile()
	profile.PolicyMatchROV = false

	_, err := Compile(profile, baseRequest())
	if !errors.Is(err, ErrPolicyUnsupported) {
		t.Fatalf("expected ErrPolicyUnsupported, got %v", err)
	}
}

func TestRevalidationIsRequired(t *testing.T) {
	profile := baseProfile()
	profile.VRPRevalidation = false

	_, err := Compile(profile, baseRequest())
	if !errors.Is(err, ErrRecheckUnsupported) {
		t.Fatalf("expected ErrRecheckUnsupported, got %v", err)
	}
}

func TestApprovalAndRollbackAreRequired(t *testing.T) {
	req := baseRequest()
	req.RollbackPlanID = ""

	_, err := Compile(baseProfile(), req)
	if !errors.Is(err, ErrApprovalMissing) {
		t.Fatalf("expected ErrApprovalMissing, got %v", err)
	}
}

func TestInvalidActionMustBeExplicit(t *testing.T) {
	req := baseRequest()
	req.RejectInvalid = false

	_, err := Compile(baseProfile(), req)
	if !errors.Is(err, ErrPolicyUnsupported) {
		t.Fatalf("expected ErrPolicyUnsupported, got %v", err)
	}
}

func TestNonEnforcementStageDoesNotRequireApproval(t *testing.T) {
	req := baseRequest()
	req.Stage = StageShadow
	req.ApprovalID = ""
	req.RollbackPlanID = ""
	req.DataHealth = DataDivergent

	plan, err := Compile(baseProfile(), req)
	if err != nil {
		t.Fatal(err)
	}
	if plan.RejectInvalid {
		t.Fatal("shadow stage must not reject routes")
	}
}

func TestUnknownStageRejected(t *testing.T) {
	req := baseRequest()
	req.Stage = Stage(99)

	_, err := Compile(baseProfile(), req)
	if !errors.Is(err, ErrInvalidStage) {
		t.Fatalf("expected ErrInvalidStage, got %v", err)
	}
}

func TestExternalEBGPRequiresOVSStripCapability(t *testing.T) {
	profile := baseProfile()
	profile.OVSForIBGP = true
	profile.StripOVSOnEBGP = false

	req := baseRequest()
	req.ExternalEBGP = true

	_, err := Compile(profile, req)
	if !errors.Is(err, ErrExternalOVS) {
		t.Fatalf("expected ErrExternalOVS, got %v", err)
	}
}

func TestExternalEBGPRequiresStripEvenWithoutInternalOVS(t *testing.T) {
	profile := baseProfile()
	profile.OVSForIBGP = false
	profile.StripOVSOnEBGP = false

	req := baseRequest()
	req.ExternalEBGP = true

	_, err := Compile(profile, req)
	if !errors.Is(err, ErrExternalOVS) {
		t.Fatalf("expected ErrExternalOVS, got %v", err)
	}
}
~~~

### 20.3 代码限制

- CapabilityProfile 是经过人工审查的部署事实，不应由 Vendor 名称自动填充。
- 示例将 Reject Invalid 作为 Canary Enforcement 的显式策略，未定义 NotFound 的业务动作；生产实现需要从完整 Policy Contract 读取 NotFound、Unavailable 和例外行为。
- 本地编译通过只能证明控制面门槛逻辑，不代表设备能力、CLI/YANG 配置或路由行为真实正确。
- 示例未实现设备写入、签名、审批服务、Fencing、设备读回、Adj-RIB-Out 检查或业务流量验收。

## 21. 验证和验收清单

### 21.1 设备能力

- [ ] Vendor、Product、Hardware、OS、Patch 和 Build 精确匹配能力 Manifest。
- [ ] RPKI 模块、RTR Client 或数据输入方式已运行。
- [ ] 目标 AFI/SAFI、VRF 和 Neighbor Scope 已核对。
- [ ] 三种验证状态可查询，且单条路由可检查详细原因。
- [ ] Invalid 的默认动作已确认，不依赖厂商默认假设。
- [ ] 现有路由重新评估能力已通过动态测试。
- [ ] Cache 故障与 Expire 行为已通过演练。
- [ ] 设备能按要求保留或重新获取被拒绝的路由。

### 21.2 策略一致性

- [ ] 同一组 VRP 测试向量在所有设备上得到相同三态。
- [ ] 相同状态映射到相同的 Policy Contract 动作。
- [ ] NotFound 与验证数据不可用被明确区分。
- [ ] 新增/撤回 VRP 后已有路由会重新评估。
- [ ] IPv4、IPv6、VRF 和不同邻居角色均已覆盖。
- [ ] Import Policy 顺序不会绕过 ROV 检查。
- [ ] ROV 拒绝不会误删与其无关的其他策略路径。

### 21.3 状态传播和外部边界

- [ ] 如采用 OVS，仅在受控 iBGP 域中传播。
- [ ] 跨行政边界 eBGP 出口不存在 OVS。
- [ ] 从外部邻居收到的 OVS 不覆盖本地可信验证结果。
- [ ] 多层 Route Reflector、重分发和出口策略链均已验证。
- [ ] ROA 大规模更新或 RTR 故障不会引起不必要的外部 UPDATE Flood。

### 21.4 灰度和回滚

- [ ] Observe 和 Shadow 阶段已积累足够证据。
- [ ] Canary 范围、审批人、停止条件和回滚计划明确。
- [ ] 备用链路和剩余 PoP 容量可承接影响。
- [ ] 配置提交后执行设备读回。
- [ ] RIB、Adj-RIB-Out、外部观察和真实流量均已分层验收。
- [ ] 回滚只撤销有问题的策略 Enforcement，不关闭整个验证数据链路。
- [ ] 所有设备与业务结果已经形成可追溯证据。

## 22. 资深面试题与设计自测

### 22.1 FRR 默认启用 RPKI 后，是否会自动拒绝 Invalid？

应答要点：
- FRR 当前文档说明默认不会改变 Best Path。
- Invalid 仍可能参与选路。
- 必须显式配置 Route Map/Policy。
- 还要验证模块是否加载、Cache 是否可用和目标邻居是否绑定策略。

### 22.2 BIRD 只允许一个 Cache，如何实现多源冗余？

应答要点：
- 一个 RPKI protocol instance 只配置一个 Cache。
- 可以建立多个 protocol instance，但不应假设天然具有同一会话内的 Preference/主备语义。
- 需要设计 ROA Table 组织、更新和路由重评估。
- 应针对具体版本验证多实例数据一致性和故障隔离。

### 22.3 为什么“ROV state match supported”仍然不足以证明策略能上线？

应答要点：
- 必须确认状态产生的范围正确。
- 需要证明策略链顺序、默认动作和拒绝行为正确。
- 必须确认 VRP 变化后现存路由重新评估。
- 需要检查被拒绝路径是否可恢复。
- 必须完成路由和业务效果验收。

### 22.4 OVS 已经是非传递扩展社区，为什么还需要出口清理？

应答要点：
- RFC 10102 对跨行政边界 eBGP 携带 RPKI 状态给出 MUST NOT 要求。
- 部署不能只依赖属性传递位和厂商默认行为。
- 特殊配置、策略重写或错误转换可能让状态被传播。
- eBGP Adj-RIB-Out 必须有可验证的清理结果。

### 22.5 多厂商如何实现一致的 ROV Enforcement？

应答要点：
- 统一业务策略契约，不统一所有厂商配置语法。
- 使用相同的 VRP 和 Prefix/Origin 测试向量。
- 明确三态、Unavailable、Stale 和 NotFound。
- 将能力 Manifest 绑定精确的软硬件版本。
- 每次升级重新执行关键测试。
- 通过 Observe、Shadow、Canary 和分阶段 Rollout 控制风险。

## 23. 本课结论

多厂商 ROV 的核心难点并不是哪一个命令可以打开 RPKI，而是如何证明不同实现对同一验证数据和同一业务策略做出一致的处理。

工程上必须做到：

1. 以产品、硬件、版本、构建和作用域维护能力矩阵。
2. 将 ROV 数据接入、状态可见、策略动作、路径重评估和状态传播分别验证。
3. 对 Invalid、NotFound、Unavailable、Stale 和 Uninitialized 使用明确且不同的处理语义。
4. 在 iBGP 内传播 OVS 时验证来源、更新和范围；跨行政边界 eBGP 不携带 RPKI 派生验证状态。
5. 使用一致测试向量验证多个实现的状态和策略结果。
6. 先 Observe/Shadow，再 Canary 和分地域 Enforcement。
7. 将配置、RIB、Adj-RIB-Out、外部传播及真实业务影响作为独立验收证据。
8. 保留快速撤销策略 Enforcement 的能力，但不因单次策略问题破坏整个 RPKI 数据链路。

**最终原则：把“功能可用”升级为“版本化能力有证据、策略结果可复现、状态传播有边界、灰度与回滚可验收”。**

## 参考规范与实现文档

### IETF 标准

- [RFC 6811 — BGP Prefix Origin Validation](https://www.rfc-editor.org/rfc/rfc6811.html)
- [RFC 8210 — The Resource Public Key Infrastructure (RPKI) to Router Protocol, Version 1](https://www.rfc-editor.org/rfc/rfc8210.html)
- [RFC 8097 — BGP Prefix Origin Validation State Extended Community](https://www.rfc-editor.org/rfc/rfc8097.html)
- [RFC 9324 — Policy Based on RPKI without Route Refresh](https://www.rfc-editor.org/rfc/rfc9324.html)
- [RFC 10102 — Guidance to Avoid Carrying RPKI Validation States in BGP Path Attributes（BCP 250，2026-11）](https://www.rfc-editor.org/rfc/rfc10102.html)

### 路由实现 / 厂商文档

- [FRRouting RPKI Documentation](https://github.com/FRRouting/frr/blob/master/doc/user/rpki.rst)
- [BIRD 2.20.1 User's Guide — RPKI](https://bird.nic.cz/doc/bird-2.20.1.html)
- [GoBGP RPKI documentation](https://github.com/osrg/gobgp/blob/master/docs/sources/rpki.md)
- [GoBGP RPKI client implementation](https://github.com/osrg/gobgp/blob/master/pkg/server/rpki.go)
- [Junos OS BGP Origin Validation](https://www.juniper.net/documentation/us/en/software/junos/bgp/topics/topic-map/bgp_origin_validation.html)
- [Junos OS show validation session](https://www.juniper.net/documentation/us/en/software/junos/cli-reference/topics/ref/command/show-validation-session.html)
- [Cisco 8000 IOS XR — BGP RPKI-based origin validation on inbound iBGP prefixes](https://www.cisco.com/c/en/us/td/docs/iosxr/cisco8000/bgp/bgp-config-cisco8000/r-wrapper-bgp-session-security-mechanisms/c-bgp-rpki-based-origin-validation-for-ibgp-updates-.html)
- [Cisco 8000 IOS XR — BGP RPKI-based origin validation for outbound eBGP prefixes](https://www.cisco.com/c/en/us/td/docs/iosxr/cisco8000/bgp/bgp-config-cisco8000/r-wrapper-bgp-session-security-mechanisms/c-bgp-rpki-based-origin-validation-on-outbound-overv.html)
- [RPKI Router Support Overview](https://rpki.readthedocs.io/en/latest/ops/router-support.html)
