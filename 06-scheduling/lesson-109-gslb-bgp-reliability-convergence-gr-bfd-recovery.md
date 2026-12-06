# 第一百零九课：GSLB BGP 路由系统可靠性与收敛治理：GR、LLGR、BFD 与恢复编排

> **课程定位：**面向多 PoP、多上游 CDN 网络，设计 BGP 控制面和转发面在故障、重启、维护及大规模路由恢复时的可靠性机制。本课聚焦 BGP 路由系统自身的故障检测、陈旧路由处理、重启恢复、路由收敛和运维验证；不重复第 108 课的控制器 Reconcile、Adapter 和多设备 Saga 实现。

> **标准边界：**本课涉及 RFC 4724、RFC 8538、RFC 9494、RFC 5880 等标准。设备对 GR、LLGR、BFD、更新延迟和转发保持的具体支持取决于软件版本、硬件和配置。任何配置示例都必须在目标设备版本上重新验证。

## 1. 学习目标与设计边界

完成本课后，应能够：

- 区分 BGP 进程故障、BGP Session 故障、链路故障、下一跳不可达、FIB 故障和应用服务故障。
- 设计 BGP Hold Timer、BFD、主动探测和真实业务探测的分层故障检测。
- 解释 Graceful Restart（GR）如何在 BGP 控制面重启时保留陈旧路由，以及它对转发面连续性的前提。
- 解释 Long-Lived Graceful Restart（LLGR）如何延长陈旧路由保留，以及长期保留错误路径的风险。
- 区分 GR、LLGR、Graceful Shutdown、BFD 和重启后的 Advertisement Delay。
- 设计设备升级、进程重启、链路维护、PoP 下线和灾难恢复的不同流程。
- 处理 EOR、全量路由重同步、路由更新风暴和 FIB 编程瓶颈。
- 建立冗余路由设备、独立上游、故障域隔离和容量承接方案。
- 定义从故障检测到真实用户流量恢复的端到端 RTO 与 SLO。
- 使用 Go 侧恢复策略模型校验陈旧路由保留和重新宣告的安全条件。

本课讨论 BGP 路由系统的可用性，不等于 GSLB 控制器自身的可用性。控制器是否可写、设备是否建立 BGP Session、设备是否有可用 FIB、用户是否命中健康 PoP，是不同层次的问题。

## 2. 故障域与数据路径：先确定坏在哪一层

### 2.1 需要区分的故障类型

| 故障类型 | 典型表现 | 可能的用户影响 | 首要证据 |
|---|---|---|---|
| BGP 进程故障 | BGP daemon 崩溃、卡死或重启 | 邻居 Session 中断，路由状态可能重建 | 进程、Peer 状态、日志 |
| BGP Session 故障 | TCP 连接中断、Hold Timer 过期、Notification | 远端撤路由或保留 stale route | BGP FSM、Notification |
| 物理/逻辑链路故障 | 端口 down、光模块或 VLAN 异常 | 下一跳不可达、数据包丢失 | Interface、光功率、LACP |
| 转发路径故障 | 链路仍 up，但数据包无法转发 | 路由仍在但流量黑洞 | BFD、主动探测、丢包 |
| FIB/Zebra/ASIC 故障 | RIB 有路由但 FIB 编程失败 | 控制面看起来正常，业务无法转发 | RIB/FIB 对账、硬件计数器 |
| 下一跳解析故障 | 邻居/ARP/ND/IGP 解析失败 | 路由存在但不可用 | Next-hop 状态、IGP |
| 服务进程故障 | BGP 和链路正常，Edge/应用异常 | 请求失败或体验恶化 | TCP/TLS/HTTP、业务指标 |
| 上游或对等网络故障 | 本地 Session 正常但外部路径异常 | 部分运营商绕路、黑洞或高延迟 | 多视角路由和用户探测 |

不能仅依据 BGP Session 状态判断数据面健康。反过来，链路或应用服务失败，也不一定会让 BGP Session 自动断开。

### 2.2 控制面与转发面分离

BGP 控制面负责接收、计算和发布路由；转发面负责根据已经安装的 FIB 转发报文。

典型情况：

- BGP 进程重启，但内核/ASIC 中原 FIB 保持可用。
- BGP 进程正常，Zebra 与内核/ASIC 的路由同步出现问题。
- BGP Session 还在 Established，但中间链路已经丢包。
- BGP Session 断开，远端仍保留上一条路径，流量继续指向故障节点。
- 转发面正常，但服务监听端口或应用线程已经故障。

GR 主要针对某些控制面重启场景；它不是转发面健康探针，也不是应用级高可用机制。

## 3. 故障检测：BGP Hold Timer、BFD 与业务探测各司其职

### 3.1 BGP Keepalive / Hold Timer

BGP 邻居使用 Keepalive 和 Hold Timer 检测会话存活。若在约定 Hold Time 内未收到有效 BGP 消息，Session 会被判定失效。

特点：
- 检测目标是 BGP 邻居会话。
- 检测速度受协商参数和调度延迟影响。
- 只能反映 BGP 对端和会话路径是否持续交换协议消息。
- 不保证数据面每条流都正常，也不保证应用服务可用。

若 BGP 进程卡死、控制链路异常或 Keepalive 丢失，可能触发会话超时。不能把 Hold Timer 的到期时间等同于业务故障发生时间。

### 3.2 BFD

BFD 是用于检测两个转发引擎之间双向路径故障的机制，可以提供比常规路由协议定时器更快的检测。

异步模式下，本地检测时间取决于对端通告的检测倍数与协商后的发送间隔；不是任意一端单方面配置一个数字就能保证双方得到同一检测时间。

BFD 适合：
- 直连上游邻居的链路故障检测。
- 路由器之间的单跳路径检测。
- 在实现与拓扑支持时，对多跳路径进行 BFD 检测。
- 将检测结果反馈给 BGP/IGP，触发更快的路径失效处理。

BFD 不适合被误用为：
- HTTP/TLS 服务健康检测。
- 整个运营商网络端到端质量证明。
- Origin 服务健康的替代探针。
- 某个 Anycast PoP 所有用户可达性的完整代表。

### 3.3 BFD 误判与定时器治理

BFD 越快，不代表系统越可靠。过于激进的间隔和检测倍数可能让 CPU 调度抖动、控制包丢失、微突发拥塞或设备繁忙触发误判。

需要评估：
- 设备 CPU 与控制平面队列负载。
- BFD Session 数量、发送速率与硬件卸载能力。
- 单跳/多跳、IPv4/IPv6 与接口类型。
- 定时器协商值、检测倍数和抖动。
- 真实故障检测时间与误触发频率。
- BFD Down 触发后，BGP 是否按预期关闭邻接并撤销相关路由。

FRR 的 BGP-BFD 联动会在 BFD Peer Down 时通知 BGP 关闭邻接，并在 BFD 恢复后通知 BGP 尝试重新连接；Strict 模式还会影响 BGP Session 的建立条件。部署前需要核对具体版本与配置行为。

### 3.4 主动探测与真实业务探测

建议分层：
1. BFD：设备之间的转发路径。
2. BGP Session：协议邻接。
3. Next-hop/IGP：下一跳解析和内部路由。
4. PoP 主动探测：从多个网络视角测试 TCP/TLS/HTTP。
5. RUM/真实用户：按 ISP、地域、PoP 和业务类型观察实际体验。

当 BFD Up 但 HTTP 失败时，不能撤销整个 BGP 邻接作为默认修复动作；应先定位服务层故障，并根据故障范围决定是否降低或撤回服务前缀。

## 4. 故障检测与动作矩阵

同一种信号在不同故障场景下应产生不同动作：

| BGP Session | BFD/链路 | 服务探测 | 初步判断 | 典型动作 |
|---|---|---|---|---|
| Down | Up 或无证据 | 正常 | 可能是控制面重启 | 检查 GR 前提，谨慎保留路径 |
| Down | Down | 未知 | 转发路径很可能不可用 | 不应无条件保留 stale route |
| Up | Down | 失败或未知 | Session 健康但转发路径故障 | 触发本地链路/下一跳故障处理 |
| Up | Up | 失败 | 服务层故障或局部应用问题 | 服务摘除、负载保护，不必然关闭 Peer |
| Up | Up | 正常 | 正常承载 | 持续观测 |
| Unknown | Unknown | Unknown | 观测链路或采集器故障 | 进入 Unknown，禁止激进自动切流 |

此表是排查与策略设计的起点，不是通用自动化动作表。对某些拓扑，BFD 检测的是邻接路径而不是承载业务的完整端到端路径；业务探测也可能受 DNS、代理或采样偏差影响。

## 5. Graceful Restart（GR）：控制面重启时尽量保留可用转发

### 5.1 GR 要解决的问题

当 BGP Speaker 重启时，邻居可能因为 TCP Session 中断而撤回所有从该 Speaker 学到的路由，造成全网路由震荡和不必要的转发变化。

RFC 4724 的 GR 机制允许在符合条件时，接收方暂时保留重启邻居原有路由，并将其标记为 stale。重启方重新建立 Session 后，通过新的路由更新和 End-of-RIB（EOR）标记完成状态同步。

关键前提：重启方应尽可能保留原有转发状态。若 BGP 进程重启而转发硬件仍持有可工作的 FIB，GR 可能减少控制面重建期间的流量中断。

### 5.2 Restarting Speaker 与 Helper Speaker

GR 有两个不同角色：
- Restarting Speaker：发生重启并尝试恢复 Session 的路由设备。
- Helper Speaker：在对端重启期间保留其 stale route 的邻居。

Helper 侧保留的 stale route 不能被当作普通新鲜路由。路由会被标记为 stale，恢复时需要由重启方重新发送路由，并通过 EOR 表示对应 AFI/SAFI 的初始同步完成。

### 5.3 GR 不应保护转发已经失效的节点

RFC 9494 的 LLGR Capability 依赖同一邻接上的 GR Capability；如果未同时通告 GR Capability，接收方必须忽略 LLGR Capability。LLGR 可按 AFI/SAFI 独立给出 Long-Lived Stale Time，不应把它建模成脱离 GR 协商的第二个独立开关。

如果重启方的数据面也停止转发，Helper 仍保留 stale route 就可能把用户流量继续送往故障节点。

因此：
- 只有确认转发状态仍然可用，才适合依赖 GR 保留路径。
- 若 BFD、接口或独立探测证明转发路径失效，应及时移除不可用的 stale route。
- 转发状态无法确认时，不能把 GR 当成默认安全选项；需要按业务风险和故障域策略决定保守处理。
- GR 的能力和 Forwarding State 按邻居及 AFI/SAFI 协商，不应假设一个开关自动覆盖所有地址族和业务。

### 5.4 EOR 是同步边界，不只是一个消息计数

EOR 表明某个 AFI/SAFI 的初始路由更新完成。Helper 据此清理仍然 stale、没有被新更新替换的路由。

如果只关注 Session 已经 Established，而不观察 EOR：
- 可能误以为路由表已经同步。
- 可能过早恢复业务流量。
- 可能保留本应删除的陈旧路径。
- 可能在大规模路由恢复时提前触发后续批次。

应按 AFI/SAFI 跟踪 EOR、同步时长、剩余 stale 数量和路由更新积压。

## 6. RFC 8538：GR 与 Notification / Hold Timer 相关的扩展

RFC 8538 更新 RFC 4724，允许在收到某些 BGP NOTIFICATION 或 Hold Time 到期时，按协商的 Graceful Restart 程序处理，而不是在所有这类情况下都必然立即丢弃保留路径。

它还定义了一个 CEASE Notification 子码，用于请求完整 Session Restart，而不是使用 GR 路径保留程序。

工程上需要注意：
- GR 是否触发取决于双方协商能力和具体 Notification 类型。
- Hard Reset 与 GR Restart 语义不同。
- 某些错误必须完整重置会话，不能一概尝试保留 stale route。
- 设备实现、配置和邻居能力必须核验。
- 对安全、路由属性解析或策略异常的故障，保留可能不可信的路由可能扩大影响。

不要把 RFC 8538 理解为“所有 BGP Session Down 都应该保留路由”。

## 7. Long-Lived Graceful Restart（LLGR）：更长时间保留 stale route 的代价

### 7.1 LLGR 的作用

RFC 9494 定义 LLGR Capability，使接收方能够在 BGP Session 故障后，比普通 GR 更长时间地保留 stale route。

相关社区：
- LLGR_STALE：标记被长期保留的陈旧路径。
- NO_LLGR：标记不应使用 LLGR 程序保留的路径。

LLGR 的 stale route 应被视为最低优先级，并且传播范围受到支持相关能力的 BGP Speaker 限制。

### 7.2 LLGR 不是默认启用的高可用开关

RFC 9494 要求实现不能默认启用 LLGR，必须按 AFI/SAFI 显式配置。

原因是：长期 stale route 如果仍成为 Best Path，仍可能按常规 IP 转发规则承载流量。即使存在一个较不具体的可用路由，stale 的更具体路由仍可能继续吸收流量，形成黑洞。

### 7.3 CDN 场景的适用性判断

较可能考虑 LLGR 的场景：
- 对端控制面可能长时间恢复，但转发面已确认继续工作。
- stale route 对应的下一跳仍可解析和实际转发。
- 业务可以容忍一定程度的数据陈旧，并且具备独立的路径可用性证据。

不宜轻率使用的场景：
- Anycast PoP 的机器、上联或转发路径已经故障。
- 对端服务实例已退出，但路由仍被邻居长期保留。
- 只有 BGP Session 信息，无法验证 stale route 的 Next Hop 和数据面。
- CDN 服务内容、证书、安全策略或数据版本已经不一致。
- stale route 的优先级和传播范围无法被准确控制。

### 7.4 LLGR 时间不是业务 RTO

Restart Time 和 Long-Lived Stale Time 只是 stale route 保留时间的一部分，不代表业务一定在该时间内恢复。应将其与故障检测、重建 Session、路由同步、EOR、FIB 编程和用户连接恢复分别测量。

## 8. GR、LLGR、Graceful Shutdown 与 Advertisement Delay 的区别

| 机制 | 主要目标 | 发生时机 | 路由处理重点 | 核心风险 |
|---|---|---|---|---|
| GR（RFC 4724） | 控制面重启时减少路由震荡 | 设备/BGP 进程重启 | Helper 暂时保留 stale route | 转发已经失效却仍保留路径 |
| LLGR（RFC 9494） | 更长时间保留 stale route | 对端恢复时间较长 | stale route 最低优先级并受能力约束传播 | 长时间使用不可用路径造成黑洞 |
| Graceful Shutdown（RFC 8326） | 计划维护前排空流量 | 主动关闭 Session 前 | 降低路由吸引力，让流量逐步迁走 | 上游不支持或收敛/流量迁移不完整 |
| BFD | 快速检测转发路径故障 | 运行期间 | 将路径状态反馈给路由协议 | 参数过激导致误判 |
| Advertisement Delay | 重启后先完成本地收敛，再重新吸引远端流量 | 非 GR 的设备重启恢复阶段 | 延迟对外重新发布 | 延迟过短仍未就绪，延迟过长降低可用容量 |
| Update Delay | 等待更多邻居路由同步后再恢复路由决策/更新 | BGP 进程启动或全量重建阶段 | 等待 EOR 或最大延迟 | 延迟过长，或本地转发恢复被一并推迟 |

这些机制可以在特定实现和配置中组合，但不能认为它们互相替代。GR 处理控制面状态保留，Graceful Shutdown 处理计划排空，BFD 处理路径故障检测，Advertisement Delay 处理重新吸引流量的时机。

## 9. 重启恢复：不要让设备在 FIB 未就绪时重新吸引流量

### 9.1 恢复阶段

建议把重启恢复拆分为：

1. Process Start：路由进程启动。
2. Peer Establish：关键邻居重新建立。
3. Route Receive：接收路由更新。
4. Best-path Ready：本地完成必要的路由选择。
5. FIB Ready：关键路由成功编程到转发面。
6. Export Ready：达到对外发布的策略和状态门槛。
7. Traffic Verified：通过主动探测和真实流量证明业务可承载。

只有到达对应阶段，才可执行下一步动作。不能把 BGP Session Established 直接等同于 FIB Ready 或服务 Ready。

### 9.2 FRR 的 Update Delay 与 Advertisement Delay

FRR 当前文档区分两种重启后延迟机制：

- Update Delay：在等待配置的邻居达到同步条件或最大延迟到期前，延迟 BGP Best Path 和路由更新处理；相关行为也会影响 FIB 编程。
- Advertisement Delay：允许本地 Best Path 与 FIB 编程正常进行，但暂缓向邻居发送路由公告，避免本机尚未完成路由状态恢复就重新吸引远端流量。

两者都不是固定 sleep 的替代品。要根据目标是“等待路由输入同步”还是“本地已能转发但暂缓对外吸引流量”来选择。

具体实现还需要注意 VRF、AFI/SAFI、触发条件、定时器是否重新启动以及 GR 期间的交互。FRR 文档指出，在 GR 正在进行的实例中，Advertisement Delay 不会按普通非 GR 重启路径启动；不能把两套机制简单叠加计算。

### 9.3 恢复完成条件

一台 PoP 重新加入承载至少应检查：
- 关键 Peer 状态稳定。
- 必要 AFI/SAFI 的 EOR 已完成。
- 关键前缀在 Loc-RIB 中符合预期。
- FIB 安装与下一跳解析成功。
- 预期邻居的 Adj-RIB-Out 正确。
- 真实网络视角能够观察到预期路径。
- PoP 主动探测和真实业务请求成功。
- 容量、缓存、Origin 和租户预算足以承接新迁入流量。

## 10. BGP 路由设备冗余与故障域隔离

### 10.1 单 PoP 双设备

建议考虑：
- 两台独立路由设备或路由实例。
- 尽可能独立的电源、机架、上联链路与交换路径。
- 不把所有上游 Session、管理和控制通道集中到同一故障点。
- 分别验证两台设备可独立承接必要流量，而不是只验证两台同时在线的总容量。
- 设备之间的 Anycast/内部网关冗余不能形成二层或三层脑裂。

双设备不等于双活安全。若两台设备共享同一上游、供电、配置发布系统或错误策略，它们仍可能同时失效。

### 10.2 多上游与路径多样性

多上游的价值在于路径和故障域多样化，不只是增加 Session 数量。需要检查：
- 两个上游是否共享同一物理管道或区域故障域。
- 上游出口是否在相同 PoP/IXP 汇聚。
- 两条路由是否被对端策略归并为同一个路径出口。
- 上游故障时另一条路径是否具有容量余量。
- 回程路径和入方向路径是否存在不对称问题。
- RPKI、前缀过滤和社区策略在所有上游是否一致。

### 10.3 Route Reflector 与控制面故障

若内部 iBGP 使用 Route Reflector，应考虑：
- RR 是否部署在独立故障域。
- 客户端是否存在冗余 RR 邻居。
- RR 故障对路由传播范围和收敛时间的影响。
- RR 重启期间是否保留 stale route，以及转发状态是否有效。
- RR 的路由数量、更新速率和 CPU 是否有足够余量。

不要只按 RR 进程数量衡量可靠性，还要关注不同 RR 是否具有真实拓扑和管理面独立性。

## 11. 路由收敛与规模恢复：避免一次重启引发更新风暴

### 11.1 路由恢复不仅是 Session 重连

大规模路由设备重启时，可能同时出现：
- 多个 Peer 重新建立 Session。
- 多 AFI/SAFI 全量路由更新。
- Best Path 大量重算。
- RIB 到 FIB 批量编程。
- 邻居 Export Policy 大量执行。
- BMP/Telemetry 收集流量激增。
- 控制器 Watch Stream 和数据库写入突发。
- 上游设备同时处理大量 UPDATE。

恢复期间的瓶颈可能不是 BGP Session 建立，而是路由计算、内存、CPU、FIB 写入、队列和远端邻居处理能力。

### 11.2 EOR、全量同步和最大延迟

重启后等待 EOR 可以帮助判断某个 AFI/SAFI 的初始路由更新是否完成，但若某个 Peer 一直不发 EOR，必须有最大等待时间和降级规则。

需要监控：
- 每个 Peer / AFI / SAFI 的 EOR 接收状态。
- 初始路由数量和处理速率。
- stale route 总数和清理速率。
- RIB 选择耗时与 FIB 编程滞后。
- 邻居发送队列和更新积压。
- 进程内存、GC、CPU 和调度延迟。

### 11.3 恢复限速与批次治理

可采用：
- 分批恢复 Peer 或 VRF。
- 延迟对外公告，待本地 FIB 就绪。
- 控制并发的 FIB 编程和策略重新计算。
- 先恢复关键服务前缀，再恢复非关键业务。
- 对低优先级路由延后处理。
- 限制控制器同时执行的路由变更数。
- 避免多台设备在同一时间窗口进行全量重启。

不能只靠加大 Update Delay。若真实故障路径不可用，延迟处理可能让错误路由保留更久；若 FIB 编程不足，单纯延迟对外通告也不意味着本地已经具备转发能力。

## 12. 故障处置 Runbook：不同场景使用不同流程

### 12.1 BGP 进程重启，转发面仍健康

1. 由设备状态与独立探测确认 FIB 和 Next Hop 仍可转发。
2. 确认双方 GR 能力与相关 AFI/SAFI。
3. 按 GR 程序保留允许的 stale routes。
4. 等待 Peer 重建、接收更新与 EOR。
5. 核对仍 stale 的路径已按规范清理。
6. 观察用户流量和 PoP 体验恢复。

### 12.2 物理链路或转发路径故障

1. 使用 Interface、BFD 和主动探测识别故障范围。
2. 不因 BGP 进程仍在线而假设数据面正常。
3. 对不可用路径执行撤告或路径切换。
4. 验证其他 PoP 和上游具有足够承接余量。
5. 防止 GR/LLGR 继续保留不可转发的 stale route。
6. 观察真实流量完成迁移。

### 12.3 设备升级与计划维护

1. 评估设备冗余和剩余容量。
2. 使用 Graceful Shutdown 或经验证的降低路由吸引力流程排空。
3. 从多个上游/外部视角和真实流量确认迁移。
4. 执行升级或重启。
5. 检查版本、配置、邻居、RIB、FIB 和下一跳。
6. 等待 EOR 与 FIB Ready。
7. 分批恢复宣告并验证实际 PoP 流量。

### 12.4 观测系统故障

1. 区分路由器故障与 BMP/Collector/Prometheus 采集链路故障。
2. 保留最后可信快照及其时间戳。
3. 将当前路由观测标记为 Stale/Unknown。
4. 不因“没有收到故障事件”自动判断路由健康。
5. 恢复采集后重新同步初始快照并全量对账。
6. 验证数据完整性后再恢复自动化动作。

## 13. 端到端 RTO 与可靠性指标

### 13.1 分段计时

一次 PoP 故障的恢复时间可以拆为：

- T_detect：检测到链路、设备或服务故障。
- T_decide：完成故障范围、容量和策略判断。
- T_act：设备执行撤告、降偏好或切换。
- T_propagate：上游和外部网络观察到路由变化。
- T_traffic：真实用户流量转移到健康节点。
- T_service：错误率、延迟和其他业务指标回到 SLO 范围。

端到端恢复时间为这些阶段实际关键路径的组合，不应简单相加所有可能并行的步骤，也不能只用 BGP Session Recovery Time 代替用户侧 RTO。

### 13.2 关键指标

**故障检测：**
- BFD Down 检测时间与误触发率。
- BGP Hold Timer 到期次数。
- Peer Down 与 Interface Down 的关联率。
- 应用探测发现服务异常的时间。

**路由恢复：**
- GR/LLGR stale route 数量与保留时长。
- EOR 完成时间。
- RIB/FIB 恢复时间。
- 关键前缀本地撤回和邻居撤回时间。
- BGP UPDATE 峰值、队列积压和 route churn。

**业务效果：**
- 故障 PoP 流量残留时间。
- 新连接成功率、TLS/HTTP 成功率。
- 实际用户 PoP 分布恢复时间。
- 迁入 PoP 的 CPU、带宽、PPS、连接和 Origin 余量。
- 错误率、延迟和可用性 SLO 恢复时间。

### 13.3 不要把 BGP 可用率当作业务可用率

可能出现：
- Peer 全部 Established，但部分用户访问失败。
- 路由已经撤回，但 DNS 缓存和长连接导致旧节点仍有流量。
- GR 成功、Session 很快恢复，但 FIB 仍未正确编程。
- RIB/FIB 正常，PoP 应用和证书版本却异常。

所以必须同时报告路由系统 SLI 与用户可感知服务 SLI。

## 14. Go 侧恢复策略模型示例

下面示例只判断在故障/重启时是否允许保留 stale route、是否允许恢复宣告。它不是 BGP GR/LLGR 协议实现，也不直接下发路由器配置。

~~~go
package bgprecovery

type RestartKind uint8

const (
    RestartUnknown RestartKind = iota
    RestartControlPlaneOnly
    RestartForwardingPlane
    RestartPlannedMaintenance
)

type Evidence uint8

const (
    EvidenceUnknown Evidence = iota
    EvidenceHealthy
    EvidenceFailed
)

type PeerCapability struct {
    GRNegotiated   bool
    LLGRNegotiated bool
}

type RecoveryInput struct {
    RestartKind     RestartKind
    Forwarding      Evidence
    NextHop         Evidence
    Peer             PeerCapability
    EORReceived      bool
    FIBReady         bool
    ServiceReady     bool
    CapacityReady    bool
    PolicyAuthorized bool
}

type RecoveryDecision struct {
    KeepStaleRoute   bool
    AllowAdvertisement bool
    Reason           string
}

func Decide(in RecoveryInput) RecoveryDecision {
    if in.RestartKind == RestartUnknown {
        return RecoveryDecision{Reason: "restart_kind_unknown"}
    }

    if in.Forwarding == EvidenceFailed || in.NextHop == EvidenceFailed {
        return RecoveryDecision{Reason: "forwarding_or_next_hop_failed"}
    }

    if in.RestartKind == RestartForwardingPlane {
        return RecoveryDecision{Reason: "forwarding_plane_restart_requires_revalidation"}
    }

    if in.Forwarding != EvidenceHealthy || in.NextHop != EvidenceHealthy {
        return RecoveryDecision{Reason: "forwarding_evidence_unknown"}
    }

    if in.RestartKind == RestartControlPlaneOnly && in.Peer.GRNegotiated {
        reason := "control_plane_restart_and_forwarding_remains_healthy"
        if in.Peer.LLGRNegotiated {
            reason = "control_plane_restart_gr_and_llgr_capabilities_negotiated"
        }
        return RecoveryDecision{
            KeepStaleRoute: true,
            Reason:         reason,
        }
    }

    if in.RestartKind == RestartPlannedMaintenance {
        return RecoveryDecision{Reason: "planned_maintenance_should_drain_before_restart"}
    }

    return RecoveryDecision{Reason: "no_safe_stale_route_condition"}
}

func CanResumeAdvertisement(in RecoveryInput) RecoveryDecision {
    if !in.PolicyAuthorized {
        return RecoveryDecision{Reason: "policy_not_authorized"}
    }
    if !in.FIBReady {
        return RecoveryDecision{Reason: "fib_not_ready"}
    }
    if !in.ServiceReady {
        return RecoveryDecision{Reason: "service_not_ready"}
    }
    if !in.CapacityReady {
        return RecoveryDecision{Reason: "capacity_not_ready"}
    }
    if !in.EORReceived {
        return RecoveryDecision{Reason: "initial_route_sync_incomplete"}
    }
    if in.Forwarding != EvidenceHealthy || in.NextHop != EvidenceHealthy {
        return RecoveryDecision{Reason: "forwarding_evidence_not_healthy"}
    }
    return RecoveryDecision{
        AllowAdvertisement: true,
        Reason:             "recovery_gates_satisfied",
    }
}
~~~

### 14.1 代码边界与修正重点

- 这是策略教学示例，不等价于 RFC 4724/9494 状态机。
- 仅有 GR/LLGR 能力协商，不足以证明保留 stale route 一定安全；仍需要实际 Forwarding State、Next Hop 和设备能力证据。
- 生产实现需按 AFI/SAFI 分别判断 GR/LLGR 能力、Forwarding State、Restart Time、Long-Lived Stale Time、EOR 和 stale route 清理。
- 示例中的 RestartForwardingPlane 一律不允许自动保留 stale route，是保守的教学策略；真实系统应根据转发状态是否保持、拓扑和故障范围建立更细的决策。
- Advertisement 恢复前还必须验证策略版本、邻居传播范围、路由属性、外部可见性和真实业务流量。
- 不应由这个本地函数绕过设备配置、路由发布审批或全局容量控制。

## 15. 故障矩阵与演练

| 故障场景 | 检测组合 | 预期策略 | 验证重点 |
|---|---|---|---|
| BGP daemon crash，FIB 保持 | Peer Down，BFD/数据面正常 | 评估 GR | stale route、重建、EOR、用户流量 |
| BGP daemon crash，FIB 同时失效 | Peer Down，BFD/Next Hop 失败 | 不保留不可转发路径 | 撤回时延和故障 PoP 残留流量 |
| 物理接口 down | Interface/BFD Down | 快速路径失效处理 | BGP 撤路由与备份路径 |
| 中间转发黑洞 | BGP Up，BFD 或主动探测失败 | 检查转发路径，不依赖 Session | 故障范围和误触发 |
| Edge 应用故障 | BGP/BFD Up，HTTP 失败 | 服务级摘除/降级 | 不误关整个上游邻接 |
| LLGR stale path 长时间保留 | Peer 未恢复，stale timer 运行 | 按 AFI/SAFI 和业务策略决定清理 | 黑洞风险、NO_LLGR 和优先级 |
| EOR 丢失 | Peer Established，某 AFI/SAFI 无 EOR | 最大等待时间和状态降级 | stale route 清理与同步完成判定 |
| FIB 编程延迟 | Loc-RIB 有路由，FIB 不完整 | 延迟重新吸引流量 | advertisement gate 和真实流量 |
| 设备重启后更新风暴 | 多 Peer 同时重建、CPU/队列升高 | 分批同步、延迟发布 | RIB/FIB 耗时和邻居更新队列 |
| BFD 参数过激 | 短时连续 BFD Down/Up | 评估定时器和控制面负载 | 检测时间与误判率 |
| BFD 控制进程故障 | BFD Session 集体异常，链路探测正常 | 不把监控进程故障直接等同链路故障 | 传感器故障与真实故障区分 |
| RR 故障 | iBGP 邻居变化 | 通过冗余 RR 维持路由传播 | 路由缺失、路径选择和收敛 |
| 上游单路故障 | 单 Peer Down，其他路径正常 | 按容量预算切换 | 备份路径和运营商 catchment |
| 观测 Collector 故障 | BMP/Telemetry 断连 | 标记观测 Unknown，重新同步 | 不触发盲目路由变更 |
| 升级回切 | Session 已恢复，FIB/服务未就绪 | 延迟公告 | FIB Ready、业务 Ready、容量 |
| 多设备同时重启 | 多 PoP/Peer 同时恢复 | 分批和全局容量控制 | 路由计算与流量迁移峰值 |

## 16. 运行手册与变更管理

每次路由设备升级或重大维护应有：
- 设备、PoP、ASN、邻居和 AFI/SAFI 影响清单。
- 当前 GR/LLGR/BFD 能力协商与配置快照。
- 设备升级前的 FIB、RIB、Peer、流量和容量基线。
- 对端上游是否支持相同机制及相关行为确认。
- 维护排空和停止条件。
- 恢复后 EOR、FIB、Adj-RIB-Out 和真实业务验证步骤。
- 回滚版本、配置备份和设备外部管理通道。
- 失败时的人工升级联系人和上游 NOC 协同方式。

避免同一个故障域内的两台冗余设备同时升级；避免所有 PoP 在同一窗口执行大规模路由重建。

自动化可以负责收集证据、生成变更计划和执行经过审批的动作，但遇到路由状态未知、FIB 异常或容量不足时应停止扩大变更范围。

## 17. 面试设计题：设计多 PoP BGP 路由系统的无损升级与故障恢复

某 CDN 在多个 PoP 部署双路由设备，并通过多个 Transit Provider 发布 Anycast 前缀。一次路由软件升级导致多个 Peer 同时重建，部分 PoP 的 FIB 编程较慢，远端网络已经开始将流量重新引向这些节点。

请回答：

1. 如何区分 BGP 控制面重启与转发面故障？
2. GR 的适用前提是什么，何时必须移除 stale route？
3. LLGR 解决什么问题，为什么不能默认启用？
4. BFD 如何和 BGP、接口状态、业务探测组合？
5. 如何区分计划排空、GR 重启和非 GR 重启后的 Advertisement Delay？
6. 如何利用 EOR、RIB/FIB 和邻居导出状态判断是否可以恢复发布？
7. 如何避免多 Peer 同时全量同步造成 CPU/FIB/队列过载？
8. 两台设备和多个 PoP 如何分批升级并保持 N-1 容量？
9. 观测系统不可用时，控制器应如何降级？
10. 如何以真实用户流量和业务 SLO 证明维护完成？

优秀答案应体现：**GR 只保护转发仍然可用的控制面重启；BFD 不替代应用探测；LLGR 的 stale route 有真实黑洞风险；重新宣告必须等待 FIB、服务和容量就绪；恢复成功以用户流量为最终证据。**

## 18. 设计验收清单

- [ ] 能区分 BGP Session、转发路径、FIB、Next Hop 和应用服务故障。
- [ ] 能解释 BGP Hold Timer 与 BFD 的检测对象和时间边界。
- [ ] 能设计 BFD 参数与误判治理。
- [ ] 能解释 GR 的 Restarting/Helper 角色、stale route 和 EOR。
- [ ] 能说明转发面失效时为什么不能盲目保留 stale route。
- [ ] 能解释 RFC 8538 对 Notification/Hold Timer 场景的扩展边界。
- [ ] 能解释 LLGR 的 stale route、LLGR_STALE、NO_LLGR 和按 AFI/SAFI 显式启用要求。
- [ ] 能区分 GR、LLGR、Graceful Shutdown、BFD、Update Delay 和 Advertisement Delay。
- [ ] 能设计设备恢复阶段和 FIB Ready 发布门槛。
- [ ] 能处理路由更新风暴、EOR 缺失和多设备分批恢复。
- [ ] 能设计多 PoP/多上游故障域隔离与 N-1 容量验证。
- [ ] 能用真实用户流量与 SLO 评估端到端 RTO。

## 19. 本课结论

BGP 路由系统的可靠性不是靠把所有定时器调得更短，也不是靠同时打开 GR、LLGR 和 BFD。

- BFD 检测转发路径，BGP Hold Timer 检测协议会话，应用探测检测服务质量。
- GR 适合转发面仍然有效的控制面重启；否则保留 stale route 可能制造黑洞。
- LLGR 可以延长恢复窗口，但也延长了陈旧路径的风险，必须按 AFI/SAFI 有目的地使用。
- Graceful Shutdown 用于计划排空；Advertisement Delay 用于防止设备恢复早期过早吸引流量。
- 设备恢复后必须验证 EOR、RIB、FIB、邻居导出和真实用户流量。
- 大规模恢复必须治理路由计算、FIB 编程、更新队列、PoP 承载余量和多设备变更节奏。

**可靠的路由恢复，是在正确的时机保留正确的路径，并只在设备和业务真正就绪后重新吸引流量。**

## 20. 标准与官方资料

- [RFC 4724：Graceful Restart Mechanism for BGP](https://www.rfc-editor.org/rfc/rfc4724.html)：BGP GR、stale route、Restarting/Helper Speaker 和 EOR。
- [RFC 8538：Notification Message Support for BGP Graceful Restart](https://www.rfc-editor.org/rfc/rfc8538.html)：GR 在特定 Notification 和 Hold Timer 场景下的扩展。
- [RFC 9494：Long-Lived Graceful Restart for BGP](https://www.rfc-editor.org/rfc/rfc9494.html)：LLGR Capability、LLGR_STALE、NO_LLGR 及适用性风险。
- [RFC 5880：Bidirectional Forwarding Detection](https://www.rfc-editor.org/rfc/rfc5880.html)：BFD 基础协议与检测时间计算。
- [RFC 5881：BFD for IPv4 and IPv6 (Single Hop)](https://www.rfc-editor.org/rfc/rfc5881.html)：IPv4/IPv6 单跳 BFD。
- [RFC 5882：Generic Application of BFD](https://www.rfc-editor.org/rfc/rfc5882.html)：BFD 与上层协议的应用边界。
- [RFC 5883：BFD for Multihop Paths](https://www.rfc-editor.org/rfc/rfc5883.html)：多跳路径 BFD。
- [RFC 8326：Graceful BGP Session Shutdown](https://www.rfc-editor.org/rfc/rfc8326.html)：计划维护时的 BGP 流量排空。
- [FRR BFD Documentation](https://docs.frrouting.org/en/latest/bfd.html)：FRR BFD daemon、BGP-BFD 联动与配置边界。
- [FRR BGP Documentation](https://docs.frrouting.org/en/latest/bgp.html)：GR、LLGR、Update Delay 与 Advertisement Delay 的实现和配置语义。
- [GoBGP Graceful Restart Documentation](https://github.com/osrg/gobgp/blob/master/docs/sources/graceful-restart.md)：GoBGP GR / Helper / LLGR 配置说明。
