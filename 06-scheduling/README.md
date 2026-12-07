# 06 CDN 调度系统

> **内容状态：**本目录提供 CDN 用户到 Edge 流量调度的知识框架、专题课程与设计自测。Kubernetes Pod 调度不属于本模块。

## 模块边界

本模块的“调度”专指 CDN 流量调度（DNS/GSLB、用户与节点匹配、健康状态和负载评分），不包含 Kubernetes Scheduler 的 Pod 资源放置与调度策略；后者归入 [11 云原生](../11-cloud-native/README.md)。

## 课程归属与关联入口

本目录是 **CDN 用户到 Edge 调度的专题模块**，同时维护知识框架和独立课程。部分基础与通用架构课程仍保留在 CDN 核心模块，通过以下入口关联：

- [第二课：DNS、GSLB 与 CDN 智能调度机制](../01-cdn/lesson-02-dns-gslb-intelligent-scheduling.md)：本模块的核心课程，覆盖用户识别、Edge 候选集、节点健康与容量过滤、DNS 返回及故障切流。
- [第十五课：CDN 调度系统的控制面与数据面](../01-cdn/lesson-15-control-plane-data-plane-scheduling.md)：学习共享控制面、版本化策略发布、本地自治及故障保护。它是 Edge 接入与 Origin 回源两类决策可复用的架构模式；两者仍是候选对象、触发时机和执行路径不同的独立数据面，不将第十五课视为用户到 Edge 调度算法的核心课程。

**明确排除：**[第十三课：CDN 回源调度与源站负载均衡](../01-cdn/lesson-13-origin-routing-and-load-balancing.md)和[第十四课：CDN 回源动态调度算法设计](../01-cdn/lesson-14-dynamic-origin-scheduling-algorithm.md)处理的是 Edge 到 Origin 的回源选路，归属 `01-cdn`，不属于本目录的用户到 Edge 调度专题。

本目录聚焦用户到 CDN 边缘节点的流量选路。源站负载均衡在 CDN 回源场景中由 CDN 课程覆盖；直播转码任务调度归入 [02 直播流媒体](../02-live-streaming/README.md)；Kubernetes Pod 调度归入 [11 云原生](../11-cloud-native/README.md)。后续新增调度课程时，先判断调度对象与决策边界，再决定归档位置，避免仅因名称相同而混放。
## 专题课程

- [第七十九课：CDN 用户到 Edge 调度决策模型与算法设计](lesson-79-cdn-edge-selection-decision-model.md)：深入候选集构建、硬约束过滤、容量预算、网络质量评分、权重选择、热点保护、防抖、故障切流与决策可观测性。与第二课形成“全貌认知 → 决策模型”的递进关系。
- [第八十课：CDN Edge 健康判定、容量感知与调度防抖](lesson-80-cdn-edge-health-capacity-governance.md)：深入主动/被动探测、健康状态机、Unknown 语义、多资源容量预算、摘除/降权/排空、滞回和渐进恢复。
- [第八十一课：DNS 调度缓存、Serve-Stale 与故障收敛实战](lesson-81-dns-cache-serve-stale-failure-convergence.md)：深入权威与递归缓存、TTL、RFC 8767 Serve-Stale、负缓存、连接复用，以及 DNS/新连接/业务流量三类收敛测量。
- [第八十二课：GSLB 调度系统高可用与故障降级设计](lesson-82-gslb-high-availability-degradation.md)：深入控制面/数据面解耦、不可变策略快照、版本治理、陈旧数据降级、多地域故障隔离、权威 DNS 容量保护、多活冲突处理及故障演练。
- [第八十三课：GSLB 调度策略灰度发布、回滚与变更安全治理](lesson-83-gslb-policy-rollout-rollback-change-safety.md)：深入变更风险分级、静态校验、离线回放、影子评估、多维灰度、在线守护、自动停止、回滚验证与变更审计。
- [第八十四课：GSLB 调度可观测性、效果评估与容量反馈闭环](lesson-84-gslb-observability-effectiveness-capacity-feedback.md)：深入端到端观测、决策可解释性、DNS 答案与真实流量偏差、调度 SLI/SLO、多资源容量预测、反馈延迟、防振荡和自动调权护栏。
- [第八十五课：GSLB 调度系统容量规划、压测模型与性能瓶颈治理](lesson-85-gslb-capacity-planning-load-testing-performance.md)：深入 DNS QPS 建模、单机与集群稳定容量、N+1/地域故障承接、开环压测、软中断与网络瓶颈、过载保护和扩缩容验证。
- [第八十六课：GSLB 多租户隔离、配额治理与调度公平性](lesson-86-gslb-multi-tenant-isolation-quota-fairness.md)：深入租户资源边界、多层限流、配额与容量预留、加权公平/Max-Min/DRF、Edge 资源保障、噪声邻居隔离和公平性评估。
- [第八十七课：GSLB 调度策略引擎：规则 DSL、策略编译与高性能执行](lesson-87-gslb-policy-dsl-compiler-execution-engine.md)：深入声明式策略模型、规则优先级与三值语义、DSL 类型/权限/复杂度校验、AST 到 IR 编译、执行计划优化、Go 不可变快照、原子激活、影子评估、灰度回滚及在线预算治理。
- [第八十八课：GSLB 调度规则冲突检测、策略可解释性与决策审计](lesson-88-gslb-rule-conflict-explainability-decision-audit.md)：深入规则冲突分类、作用域相交与可满足性分析、硬约束/软偏好治理、决策证据模型、版本追踪、异步审计成本控制、隐私保护与故障复盘。
- [第八十九课：GSLB 调度决策回放系统：历史快照、确定性复现与差异分析](lesson-89-gslb-decision-replay-deterministic-reproduction-diff-analysis.md)：深入回放输入闭包、历史快照与版本恢复、确定性执行、执行器兼容、策略/状态差异归因、大规模回放任务治理和 Go 实现。
- [第九十课：GSLB 调度策略实验平台：场景建模、实验编排与效果验证](lesson-90-gslb-policy-experiment-platform-scenario-orchestration-effectiveness.md)：深入实验定义、场景矩阵、数据集版本、任务编排、离线/影子/真实流量实验、统计评估、安全护栏和 Go 平台架构。
- [第九十一课：GSLB 调度系统故障注入与混沌工程：故障模型、演练编排与恢复验证](lesson-91-gslb-chaos-engineering-fault-injection-recovery-validation.md)：深入故障域建模、分级注入、生产演练护栏、健康状态机、DNS 与真实流量收敛、级联过载保护、Chaos Run 状态机、Go 执行器和恢复证据闭环。
- [第九十二课：GSLB 调度系统安全架构：权限隔离、供应链安全与攻防治理](lesson-92-gslb-security-architecture-threat-model-zero-trust-supply-chain.md)：深入威胁建模、人类/服务/工作负载身份、RBAC/ABAC 对象级授权、策略执行安全、密钥保护、DNS 数据面安全、SBOM 与制品签名、审计检测和 Go 安全边界。
- [第九十三课：GSLB 调度系统多活架构与跨地域一致性：控制面协同、冲突解决与故障切换](lesson-93-gslb-multi-active-cross-region-consistency-failover.md)：深入多活模型、一致性分级、单写者与共识复制、策略版本冲突、fencing、跨地域状态复制、故障切换、DNS 本地快照和 Go 条件提交。
- [第九十四课：GSLB 调度系统容量自治与过载控制：全局预算、局部保护与级联故障治理](lesson-94-gslb-capacity-autonomy-overload-control-cascade-failure-governance.md)：深入多资源容量模型、全局/地域/节点/租户分层预算、故障承接余量、预算租约与 epoch、容量快照陈旧治理、准入控制、限流与负载削减、渐进切流和级联故障防护。
- [第九十五课：GSLB 调度决策的在线自适应与反馈控制：权重动态调整、稳定性分析与防振荡设计](lesson-95-gslb-online-adaptive-feedback-control-stability.md)：深入多目标控制、真实流量反馈归因、DNS 缓存与连接复用延迟、EWMA、死区与滞回、PI 控制和积分抗饱和、多控制器仲裁、探索治理、灰度与回滚。
- [第九十六课：GSLB 全局流量工程：流量整形、渐进迁移、热点分散与全局流量治理](lesson-96-gslb-global-traffic-engineering-shaping-migration-hotspot-governance.md)：深入 DNS/连接/请求/带宽流量模型、Token Bucket 与有界队列、迁移状态机和速率约束、热点分散与缓存局部性、多控制器仲裁、全局预算和真实流量观测。
- [第九十七课：Multi-CDN 流量调度：供应商抽象、跨平台选路与故障治理](lesson-97-multi-cdn-traffic-steering-provider-abstraction-failover-cost-governance.md)：深入 Provider/Product/ServicePool 领域模型、供应商适配器与能力抽象、指标归一化、质量/容量/成本联合选路、DNS/CNAME 收敛、跨供应商故障隔离、合同成本约束、渐进迁移、安全审计与 Go 服务边界。
- [第九十八课：GSLB 调度系统的 DNS 协议工程与权威解析服务设计](lesson-98-authoritative-dns-protocol-engineering-service-design.md)：深入 DNS 报文与 RCODE 语义、名称压缩解析、UDP/TCP、EDNS/TC、DNSSEC、Zone/SOA/负缓存、不可变快照原子发布、Go 并发模型、热点保护、安全治理与协议测试。
- [第九十九课：DNS 缓存体系与解析链路性能治理](lesson-99-dns-cache-hierarchy-performance-governance.md)：深入客户端/递归/权威缓存层次、正负缓存、TTL 递减、RFC 8767 Serve-Stale、ECS 与 DNSSEC 缓存隔离、热点与缓存击穿、随机子域名防护、权威查询容量和真实流量收敛观测。
- [第一百课：DNS 调度的多运营商、多地域实测与解析质量评估](lesson-100-dns-multi-isp-multi-region-measurement-quality-evaluation.md)：深入多地域/运营商探测点、递归解析器识别、缓存行为差异、DNS 答案质量、实际连接与 PoP 归因、真实用户遥测、策略效果评估和故障诊断。
- [第一百零一课：GSLB 调度策略与真实用户体验的闭环优化](lesson-101-gslb-real-user-experience-feedback-optimization.md)：深入 RUM 数据质量、体验指标体系、策略版本归因、样本偏差与抗噪聚合、硬约束下的体验评分、反馈控制稳定性、多控制器仲裁、灰度与安全回滚。
- [第一百零二课：GSLB 调度系统的智能诊断与根因分析（RCA）](lesson-102-gslb-intelligent-diagnostics-root-cause-analysis.md)：深入跨层故障域、诊断拓扑、事件时间与数据质量、症状/证据/假设模型、多源信号关联、根因置信度与因果边界、LLM 辅助诊断、RCA 报告及自动处置护栏。
- [第一百零三课：GSLB 调度系统的容量预测与智能资源规划](lesson-103-gslb-capacity-forecasting-intelligent-resource-planning.md)：深入分层需求预测、数据治理、时序模型、预测区间与滚动回测、多资源容量画像、N-1/N-k 故障承接、扩缩容提前量、版本化容量预算及预测进入调度的安全边界。

- [第一百零四课：GSLB 调度系统的成本感知与多目标优化](lesson-104-gslb-cost-aware-multi-objective-optimization.md)：深入固定/边际/阶梯/峰值成本模型、流量方向与计量口径、缓存和回源成本、成本归因与账单对账、硬约束过滤、Pareto/ε-constraint/分层优化、在线成本信号治理及安全迁移。

- [第一百零五课：GSLB 双栈调度与 IPv6 可达性治理](lesson-105-gslb-dual-stack-ipv6-reachability-governance.md)：深入 A/AAAA 独立健康视图、IPv6 多地域/运营商实测、前缀与 PMTU 故障、双栈容量约束、RFC 6724/8305 客户端地址选择、DNS64/NAT64/464XLAT、地址族局部降级及真实连接归因。
- [第一百零六课：GSLB Anycast 与 BGP 路由层流量调度](lesson-106-gslb-anycast-bgp-routing-traffic-steering.md)：深入 Anycast catchment、DNS GSLB 与路由层协同、服务健康联动宣告、前缀覆盖与 RPKI/ROA、BGP 属性和上游社区、维护排空、故障收敛、N-1 容量承接及路由可观测性。
- [第一百零七课：GSLB BGP 路由泄漏、前缀劫持与路由安全治理](lesson-107-gslb-bgp-route-leak-hijack-security-governance.md)：深入 Origin Hijack、Route Leak、more-specific 异常、Prefix/Origin/Max Length 授权、ROA/ROV/IRR、BGP Role/OTC、ASPA/BGPsec 能力边界、Import/Export 过滤、多视角路由监控、事件处置和 Go 发布授权校验。
- [第一百零八课：GSLB BGP 路由控制器工程化：GoBGP/FRR 接入、状态对账与安全执行](lesson-108-gslb-bgp-controller-engineering-gobgp-frr-reconciliation.md)：深入 GoBGP gRPC 与 FRR Northbound/YANG 接入差异、Route Adapter、WatchEvent、BMP、RIB 多层状态、Reconcile、超时未知语义、多设备 Saga、Fencing、分层验证和 Go 对账实现。
- [第一百零九课：GSLB BGP 路由系统可靠性与收敛治理：GR、LLGR、BFD 与恢复编排](lesson-109-gslb-bgp-reliability-convergence-gr-bfd-recovery.md)：深入 BGP 控制面/转发面故障域、Hold Timer/BFD/业务探测、GR/LLGR/Graceful Shutdown、EOR、Update/Advertisement Delay、路由恢复风暴、双设备与多上游冗余、端到端 RTO 和 Go 恢复门槛。
- [第一百一十课：GSLB BGP 路由规模化运维：RIB 容量、更新扇出与性能治理](lesson-110-gslb-bgp-scale-route-processing-performance-governance.md)：深入 Prefix/Path/Peer/Policy/Churn 规模模型、UPDATE 处理链路、Update Group、策略计算、Soft Reconfiguration、Route Refresh、Enhanced Refresh、ORF、ADD-PATH、Route Reflector、FIB Pending、BMP 采集成本、Go 变更合并与 BGP 专项压测。
- [第一百一十一课：GSLB BGP 多上游流量工程：入向/出向路径控制与运营商策略调优](lesson-111-gslb-bgp-multihoming-traffic-engineering-policy-tuning.md)：深入入向/出向路径边界、LOCAL_PREF、AS_PATH Prepend、MED、Provider Community Catalog、Standard/Large Community、Selective Advertisement、前缀粒度、真实流量归因、防振荡和 Go 策略编译。
- [第一百一十二课：GSLB BGP 流量工程自动化：策略编译、灰度执行与观测反馈闭环](lesson-112-gslb-bgp-traffic-engineering-automation-closed-loop.md)：深入 BGP TE Intent、Provider Capability Catalog、策略编译与硬性护栏、证据快照、Replay/Shadow/Canary、路由与真实流量分层验证、离散控制量的防振荡调优、单写者与版本栅栏、回滚和紧急撤告。
- [第一百一十三课：GSLB BGP 路由策略冲突治理与全局策略仲裁](lesson-113-gslb-bgp-policy-conflict-arbitration-governance.md)：深入 BGP Policy Resource Key、重叠作用域原子化、冲突图、硬约束与语义优先级、确定性仲裁、全局容量约束、人工覆盖、单写者和决策审计。
- [第一百一十四课：GSLB BGP 策略控制面的跨地域一致性与故障恢复](lesson-114-gslb-bgp-cross-region-consistency-failover-recovery.md)：深入控制状态强一致边界、跨地域共识拓扑、策略与 Outbox 原子提交、Epoch/Fencing、网络分区与新主接管、Unknown 命令恢复、Learner 追平、Snapshot/日志恢复及设备 Reconcile。
- [第一百一十五课：GSLB BGP 控制面端到端可观测性与一致性 SLO](lesson-115-gslb-bgp-end-to-end-observability-consistency-slo.md)：深入 Change ID/Branch ID 关联、事件时间与时钟误差、BMP/gNMI 视图语义、Evidence Graph、Trace/Event/Metric 分工、低基数 Histogram、分层 SLI/SLO、Evidence Coverage 和故障归因。
- [第一百一十六课：GSLB BGP RPKI 验证数据链路：Validator、RTR Cache 与 ROV 运行治理](lesson-116-gslb-bgp-rpki-validator-rtr-cache-operations.md)：深入 RPKI Repository/Validator、VRP 快照与摘要、RTR v1 Session/Serial/EOD、Refresh/Retry/Expire、多 Cache 冗余、数据新鲜度、ROV 重评估和 Route Refresh 规模治理。
- [第一百一十七课：GSLB BGP ROV 多厂商互操作：能力矩阵、策略一致性与灰度启用](lesson-117-gslb-bgp-rov-multivendor-interoperability-rollout.md)：深入 FRR/BIRD/GoBGP/Junos/IOS XR 的 ROV 行为差异、版本化能力 Manifest、统一策略契约、RFC 8097/10102 状态传播边界、跨厂商测试向量、Observe/Shadow/Canary 灰度及回滚。
- [第一百一十八课：GSLB BGP 路由策略静态分析与形式化验证](lesson-118-gslb-bgp-routing-policy-static-analysis-formal-verification.md)：深入厂商配置到 Typed Policy IR 的语义规范化、eBGP Import/Export 覆盖、前缀授权与长度检查、来源感知的路由传播验证、SAT/SMT 不确定性、反例生成、多厂商语义差分和安全发布门禁。
- [第一百一十九课：DNSSEC 生产运维、密钥生命周期与信任链治理](lesson-119-dnssec-production-operations-key-lifecycle-trust-chain-governance.md)：深入 KSK/ZSK/CSK 与 KASP、HSM 密钥托管、KSK/ZSK 轮换时序、DS/CDS/CDNSKEY 与 RFC 9615 初始信任引导、RFC 5011/9718 Trust Anchor、RFC 8901 多签名、多供应商验证、Go 幂等状态机和故障演练。
- [第一百二十课：权威 DNS 抗 DDoS 与协议级安全治理](lesson-120-authoritative-dns-ddos-protocol-security-governance.md)：深入 DNS 反射放大、DNS Cookies/RFC 9018、权威 RRL、ANY 最小响应、EDNS UDP 尺寸与 RFC 9715/10001 分片规避、Random QNAME/NXDOMAIN Flood、NSEC3 DoS 成本、TCP/Anycast 容量、Go 有界准入和应急演练。
- [第一百二十一课：GSLB BGP DDoS 防护：RTBH、FlowSpec 与清洗调度协同](lesson-121-gslb-bgp-ddos-rtbh-flowspec-scrubbing-coordination.md)：深入 Destination/Source RTBH、BLACKHOLE Community 与前缀授权、RFC 8955/8956 FlowSpec 验证及动作冲突、Provider 清洗 VRF/回注、GSLB/Anycast 容量协同、Go 缓解状态机、Lease 撤销和误伤恢复。
- [第一百二十二课：加密 DNS 与智能调度：DoH、DoT、DoQ、ECS 和 Resolver 感知](lesson-122-encrypted-dns-doh-dot-doq-ecs-resolver-aware-scheduling.md)：深入 DoH/DoT/DoQ 与 DoH over HTTP/3 的传输差异、DNSSEC/传输加密边界、ECS Source/Scope 与隐私、Resolver Egress/Anycast 识别、DDR/DNR/SVCB 发现、ODoH、HTTP/DNS 缓存一致性和置信度驱动的 Resolver-aware GSLB。

## 学习目标

能够设计从用户识别、候选节点筛选、健康状态判断、负载评分到故障切换的调度流程，并理解 DNS 调度的缓存与收敛限制。

## 知识清单
- DNS、CNAME、递归解析与权威解析。
- DNS 调度、HTTP 302、Anycast、GSLB 的适用边界。
- 用户 IP、地域、运营商识别。
- 节点候选集与拓扑关系。
- 节点健康状态、主动/被动探测、Unknown 语义、带宽、连接数、CPU、错误率、RTT。
- 多资源容量预算、区域故障承接预算、摘除/降权/排空、状态滞回与渐进恢复。
- 轮询、加权轮询、随机、最少连接、一致性哈希。
- 动态评分、权重调整和反馈闭环。
- DNS TTL、CNAME 链、正/负缓存、RFC 8767 Serve-Stale、客户端缓存与故障收敛测量。
- 调度系统自身的高可用、缓存和降级。

## 设计时必须回答
1. 如何构建候选节点集合？
2. 节点健康状态来自哪些探测和业务指标？
3. 指标延迟或不完整时如何决策？
4. 如何避免所有用户被调度到同一个“最优”节点？
5. 如何处理运营商、地域和跨网质量差异？
6. 节点故障后 DNS 缓存导致的流量残留如何处理？
7. 如何评估调度效果，而不只看调度服务自身成功率？

## 自测题

设计一个多地域、多运营商的直播 CDN 调度系统，说明数据来源、候选集、评分策略、DNS TTL、故障摘除、回切和效果评估。
