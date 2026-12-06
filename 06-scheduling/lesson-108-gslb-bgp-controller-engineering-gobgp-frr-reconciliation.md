# 第一百零八课：GSLB BGP 路由控制器工程化：GoBGP/FRR 接入、状态对账与安全执行

> **课程定位：**从 GSLB 控制面视角，设计一个能够连接 BGP Speaker/Router、发布受控路由、持续观察实际路由状态并在失败时安全收敛的工程化控制器。本课重点是 Go 服务与路由系统之间的控制契约、状态模型、事务边界和对账机制，不实现完整 BGP 协议栈。

> **版本说明：**截至 2026-12-06，GoBGP 官方 Releases 页面标示 v4.12.0 为最新 Release，发布时间为 2026-12-01。GoBGP、FRR 的 API 与能力会继续演进，生产部署必须锁定版本、生成代码和设备能力清单，并进行兼容性验证。

## 1. 学习目标与设计边界

完成本课后，应能够：

- 区分路由控制器、BGP Speaker、路由设备和路由观测系统的职责。
- 为期望路由、实际路由、邻居传播结果和业务流量建立分层状态模型。
- 理解 GoBGP 的 gRPC 路由管理接口与 FRR Northbound/YANG 配置事务的差异。
- 设计 Go 侧 Route Adapter，隔离不同路由实现的版本、API 和执行语义。
- 实现基于期望状态的幂等 Reconcile，而不是按请求盲目重复执行 Add/Delete。
- 处理 Watch Stream、初始快照、断线重连、事件延迟、消息积压和周期性全量对账。
- 区分 BGP API 回执、本地 RIB、Adj-RIB-Out、远端邻居接收状态和真实用户流量。
- 通过阶段式变更、局部灰度、执行后验证和补偿动作，控制路由变更风险。
- 设计设备超时、结果未知、控制器选主、epoch、防重放和审计流程。
- 建立单元测试、模拟路由器、协议集成测试和真实上游验证的分层测试体系。

本课不把控制器实现为一个可以随意修改路由器配置的 RPC 服务。它只执行来自可信策略编译器、经过授权和版本检查的受限操作。

本课也不实现 BGP 最优路径算法。BGP Speaker/Router 负责协议会话、属性处理、RIB 计算和转发表编程；GSLB 控制器负责发布意图、约束执行范围、观察结果和维护跨设备的一致目标状态。

## 2. 先定义路由控制器到底管理什么

### 2.1 控制意图，不是直接管理全量路由表

GSLB 需要控制的路由意图通常是有限集合：

- 某个服务前缀是否允许在指定 PoP 宣告。
- 宣告时使用哪个 Next Hop、Community、MED 或其他被批准属性。
- 哪些邻居可以接收该路由。
- 何时降低路径吸引力、撤回路由或恢复宣告。
- 某次变更在哪些设备、PoP、上游和地址族生效。

控制器不应尝试管理路由器收到的全部互联网路由表。对于外部全表、运营商路径和路由选择，应该更多地通过设备状态、BMP 和外部观测系统读取，而不是把它们复制成控制器自己的可写事实。

### 2.2 建立四类核心对象

| 对象 | 含义 | 典型字段 |
|---|---|---|
| RouteIntent | 业务期望路由 | service、prefix、origin、next-hop、attributes、scope |
| RoutePolicy | 允许执行的策略 | peer allowlist、export policy、community、max-prefix、期限 |
| ChangePlan | 一次变更计划 | plan_id、version、epoch、target、diff、risk、approval |
| RouteObservation | 实际观察结果 | device、neighbor、RIB、Adj-RIB-Out、timestamp、source |

RouteIntent 是期望状态，RouteObservation 是观测事实，二者不能混为一张数据库记录。

### 2.3 状态需要有来源和时间

路由状态不能只有一个布尔值。至少需要保留：

- desired_state：控制面期望宣告、降偏好或撤回。
- device_state：设备当前配置或本地 BGP Speaker 的路由状态。
- local_rib_state：本地 BGP Decision Process 选中的路径。
- adj_out_state：本地设备准备向特定邻居发布的路径。
- remote_observation：远端路由收集点或上游设备观察到的路径。
- traffic_state：实际流量是否已命中目标 PoP，以及请求和体验是否正常。

每个状态都应包含采集来源、观察时间、接收时间、策略版本和数据质量。缺失、陈旧或来源不可验证的状态应为 Unknown，而不是默认为成功。

## 3. GoBGP 与 FRR：两种不同的接入模型

### 3.1 GoBGP：可编程 BGP Speaker

GoBGP 是以 Go 实现的 BGP 实现，提供 gRPC API 管理 BGP 实例、Peer、路由路径和事件订阅。

典型能力包括：
- StartBgp / StopBgp / GetBgp：管理或读取 BGP 实例状态。
- AddPeer / DeletePeer：管理邻居。
- AddPath / DeletePath：向本地 BGP 进程注入或删除路径。
- ListPath：按条件读取路由路径。
- WatchEvent：订阅 Peer、路由和 Best Path 等事件。
- 其他能力视版本、Address Family、配置和扩展模块而定。

GoBGP 的 AddPath 不是“把路由直接写进整个互联网”。路径仍需经过本地 BGP 进程的处理、策略和邻居导出流程；最终是否被某个邻居发送，还要检查 Adj-RIB-Out 和邻居会话状态。

适用方向：
- 需要将 BGP Speaker 作为服务的一部分进行程序化管理。
- 服务希望直接使用 Go gRPC API 注入、删除路径并订阅路由事件。
- 部署模型允许团队承担 BGP Speaker 的容量、冗余、升级和网络运维责任。

### 3.2 FRR：完整路由软件栈

FRRouting（FRR）是完整的路由软件套件，除了 BGP，还包含 OSPF、IS-IS、BFD、Zebra 等路由能力。

控制器常见的集成边界包括：
- 通过经过限制的本地管理接口调用配置流程。
- 使用 FRR Northbound/YANG 管理结构化配置。
- 从设备状态、BMP、日志或路由监控接口采集事实。
- 由本机 Route Agent 处理权限边界和设备版本差异。

FRR Northbound gRPC 在当前文档中包含 Get/Set、YANG RPC、锁、Candidate Configuration 和 Commit Transaction 等能力。但官方文档同时指出：该 gRPC 模块默认关闭，处于实验阶段；当前仅支持 localhost 连接且没有 TLS；目前不支持 YANG Notifications。

因此不能把 FRR Northbound gRPC 直接当作一个已具备公网远程安全能力、稳定事件推送和多设备原子事务的通用管理平台。必须根据实际 FRR 版本、构建选项和运行环境验证。

### 3.3 选型对照

| 维度 | GoBGP | FRR |
|---|---|---|
| 主要定位 | 可编程 BGP Speaker | 完整路由软件栈 |
| Go 业务集成 | 原生 gRPC API，适合封装 Go Adapter | 需要生成/维护 Northbound 绑定或使用受控本地 Agent |
| 路径操作 | API 提供 AddPath/DeletePath/ListPath 等能力 | 通过 BGP 配置与路由状态接口管理 |
| 事件订阅 | WatchEvent 流 | Northbound gRPC 当前文档未提供 YANG Notifications；可结合 BMP 等观测路径 |
| 配置事务 | 路由 API 和策略执行语义依版本验证 | Candidate、Validate、Prepare、Apply、Abort 等配置事务阶段 |
| 多设备原子性 | 不能假设跨实例自动原子 | FRR Commit 的 ALL 阶段不等于网络范围分布式事务 |
| 运维形态 | 需自行设计路由进程 HA、持久化与升级 | 适合与传统路由运维体系结合 |

没有脱离网络架构的绝对优胜者。若团队已有成熟 FRR 网络运维体系，不应只因 Go 业务服务方便就替换路由栈；若场景确实需要可编程 BGP Speaker，GoBGP 能降低 API 集成复杂度，但不能免除网络工程和运营商联调。

## 4. Go 侧 Route Adapter：隔离供应商实现

### 4.1 Adapter 的职责

建议定义统一的内部接口：

- GetRoute：读取指定前缀和作用域的当前状态。
- ListRoutes：读取一个受限范围的初始快照。
- WatchRoutes：订阅增量事件。
- Apply：执行经过验证的 ChangePlan。
- GetPeerState：读取邻居会话和能力状态。
- GetExportedRoute：读取指定邻居的 Adj-RIB-Out 视图。
- Capabilities：返回实现版本、支持的 AFI/SAFI、策略能力、事件能力和事务能力。

Adapter 只处理协议和设备差异，不应在内部自行做租户鉴权、费用计算或调度策略选择。

### 4.2 统一契约不能抹掉能力差异

例如：
- 某实现可以按路径 UUID 删除注入路由，另一实现可能需要按 NLRI/Path Attributes 或配置节点删除。
- 某实现提供直接的路由事件流，另一实现需要 BMP 或周期性轮询。
- 某实现提供候选配置与事务阶段，另一实现对路由注入和策略更新采用不同机制。
- 某实现能直接读本地 Adj-RIB-Out，另一实现可能无法在当前版本暴露相同信息。

因此 Adapter 应返回明确的 Capability，而不是用一个通用接口隐藏所有差异后声称能力完全一致。

### 4.3 不要把命令行文本当作内部协议

解析 CLI 展示文本存在：
- 版本和语言差异。
- 字段缺省与格式变化。
- 分页和截断。
- 转义和多行输出。
- CLI 输出与结构化状态之间的语义差异。

优先使用结构化 API、YANG 数据模型、BMP、设备支持的遥测协议；确实只能使用 CLI 时，也要限制命令范围、固定输出版本、严格解析并回读验证。

## 5. GoBGP API：路由注入、读取和事件订阅

### 5.1 API 操作边界

GoBGP gRPC API 里的路由操作应理解为对本地 BGP 进程的路径注入/删除及状态读取。

- AddPath 成功：表示本地 API 接受路径操作，不等于所有邻居都已收到。
- DeletePath 成功：表示本地路径删除操作被接受，不等于所有外部设备已完成收敛。
- ListPath：读取某个 RIB 视图中的路径，必须明确查询的 Resource、Family、Name 和过滤条件。
- WatchEvent：订阅路由或 Peer 事件，可请求初始化快照，并持续接收事件。

具体字段和接口应以锁定版本生成的 protobuf 为准。不要复制旧版本的 Python/C++ 示例，假设其消息字段在当前 GoBGP 版本中完全一致。

### 5.2 WatchEvent 的初始快照与增量

控制器重启或 Watch Stream 重连时，需要重新建立状态：

1. 发起带初始视图的 WatchEvent。
2. 接收当前满足过滤条件的初始路径集合。
3. 识别初始快照边界或完成标记。
4. 再消费增量更新和撤回。
5. 将事件按 Prefix、Peer、Family 和路径标识更新到本地只读缓存。
6. 周期性用 ListPath 或等价快照校验本地缓存。

不能假设事件一定按业务处理完成的顺序抵达；也不能因为流重连成功，就假设之前没有丢事件。初始化快照和增量事件的边界应由所用 API 版本的明确语义决定。

### 5.3 事件延迟要可测量

GoBGP 文档说明 WatchEvent 的 TableEvent 包含时间戳，表示事件进入该 watcher 队列的时间。客户端可以对比接收时钟估计处理延迟，但需要考虑时钟同步、排队和网络延迟。

建议记录：
- event_time / queued_at。
- received_at / processed_at。
- gRPC stream 重建次数。
- 每种事件的积压量和处理耗时。
- 初始快照持续时间和最后处理时间。
- 本地缓存与周期性 ListPath 对账的差异数。

事件积压不能只看连接是否存活。一个存活但延迟数十秒的 Watch Stream，在路由安全和故障收敛上可能已经不可用。

## 6. FRR Northbound：Candidate 与事务不能误读为网络事务

### 6.1 Candidate 配置流程

FRR Northbound 定义 Candidate Configuration 流程，可创建当前运行配置的候选副本，进行编辑和加载，再执行 Commit 的阶段化操作。

典型阶段包括：
- VALIDATE：验证配置变更。
- PREPARE：为变更准备所需资源。
- APPLY：应用配置。
- ABORT：放弃已准备的事务资源。
- ALL：按实现定义执行阶段组合。

FRR API 还可返回事务 ID、读取事务历史，并暴露是否支持配置回滚等能力。

### 6.2 ALL 不能实现多设备原子提交

FRR proto 对 Commit 的说明明确指出，ALL 不能用于实现网络范围事务，因为多设备协调方需要综合多个设备的 Prepare 结果。

因此，跨 PoP 发布不能简单地并行调用每台设备的 ALL，然后宣称“原子发布”。某些设备已应用、另一些失败时，必须由上层协调器维护状态并执行补偿。

### 6.3 FRR 管理接口的安全部署边界

当前 Northbound gRPC 文档提到的限制：
- 模块需在构建时启用。
- 运行时需要在具体 daemon 加载 gRPC 模块。
- 当前按 daemon 端口访问，不是一个自动统一路由到所有 daemon 的单一服务端点。
- 文档当前注明只支持 localhost 且无 TLS。
- 当前文档注明不支持 YANG Notifications。

生产上若采用这种能力，应将 gRPC 限定在本机或可信管理域，前面由经过认证、授权和审计的本地 Agent 暴露受限接口。不能把没有 TLS 的本地管理端口直接开放给远程控制面。

## 7. BMP：路由观测协议，不是路由配置接口

### 7.1 BMP 的定位

BGP Monitoring Protocol 用于从 BGP Speaker/Router 获取路由监控视图，适合将路由状态送往监控/采集系统。它不是路由控制协议，也不能通过 BMP 添加或删除路由。

BMP 可携带：
- Peer Up / Peer Down。
- Route Monitoring。
- Statistics Report。
- Initiation / Termination。
- Route Mirroring。

### 7.2 RIB 视图必须分清

BMP 相关扩展已经增加不同 RIB 观察能力：
- RFC 7854：基础 BMP 与 Adj-RIB-In 监控。
- RFC 8671：增加 Adj-RIB-Out 监控。
- RFC 9069：增加 Loc-RIB 监控。
- RFC 9736：更新 Peer Up Message 的命名空间。

因此观测平台必须记录自己采集的是 Adj-RIB-In、Post-Policy Adj-RIB-In、Adj-RIB-Out 还是 Loc-RIB。看到一条路由出现在某个 RIB 中，不能推导它一定出现在其他 RIB 或公网路径中。

### 7.3 BMP 数据流的处理

BMP Collector 应考虑：
- 持久连接与 Peer 身份。
- 初始状态同步和 End-of-RIB。
- 路由更新与撤回。
- 消息丢失或连接重建。
- 事件重复、乱序和状态覆盖。
- 原始报文留存与解析版本。
- 每个 Peer、Family 和 RIB 视图的状态一致性。

BMP 的路由观测和控制器的写操作要分开部署、分开授权、分开容量预算。不要让大量路由监控流量阻塞控制命令通道。

## 8. 统一路由状态：五个阶段，不是一个 Success

推荐把状态划分为：

| 层次 | 含义 | 证据来源 |
|---|---|---|
| Desired | 控制面希望发布的目标 | RouteIntent / ChangePlan |
| Local Installed | 本地 BGP 进程已接纳并安装路径 | 本地 API、Loc-RIB |
| Exported | 本地进程已向指定邻居形成 Adj-RIB-Out | Adj-RIB-Out / BMP / 设备状态 |
| Remote Visible | 对端或外部观测点已看到相关路径 | 远端 BMP、Route Collector、Looking Glass |
| Traffic Effective | 用户真实流量已命中预期 PoP，且业务可用 | PoP ID、日志、RUM、业务探测 |

这些阶段不是严格的单一线性状态机。例如某些路由可以被多个邻居接收，也可能只有部分邻居传播；一些外部观测点还可能因为策略不同而看不到该公告。

每一层应保存自己的证据、范围、时间戳和置信状态。Remote Visible 不能被写成“全球均可见”，Traffic Effective 也不能仅依据 BGP 路由表推断。

## 9. Reconcile：从“执行一次命令”变成“持续逼近期望状态”

### 9.1 为什么要使用 Reconcile

简单命令模型：
- 收到 Advertise 请求就调用 AddPath。
- 收到 Withdraw 请求就调用 DeletePath。
- API 返回成功就记录完成。

这种模式容易出现：
- 请求重复导致重复操作。
- 调用超时但设备已经执行。
- 事件丢失导致数据库状态与路由实际状态不一致。
- 控制器重启后不知道上次执行到哪一步。
- 多控制器同时修改同一前缀。
- 外部策略变化导致本地曾成功的路由不再对外发布。

Reconcile 模型维护期望状态和实际观测状态，持续计算差异，并采取受限、幂等的动作。

### 9.2 对账循环

建议流程：

1. 读取可信 RouteIntent 与 Policy Version。
2. 读取最新的设备/本地 RIB/邻居观察快照。
3. 校验 epoch、前缀授权、Peer allowlist 和容量准入。
4. 计算目标状态与实际状态的 diff。
5. 生成 ChangePlan，并执行静态检查与影响分析。
6. 经过授权的设备 Adapter 执行变更。
7. 重新读取状态，验证本地安装和预期导出。
8. 等待外部路由/流量证据达到目标，或将状态保留为 Pending/Partial/Unknown。
9. 将异常交给重试、补偿或人工处理策略。

### 9.3 幂等键与版本

幂等身份不要只使用 Prefix。建议由以下字段组合：
- service_id。
- prefix / AFI / SAFI。
- pop_id / router_id。
- neighbor_scope。
- policy_version。
- desired_action。
- epoch / generation。

一次变更的多个重试使用同一个 ChangePlan ID；新的策略意图必须使用新版本。不要将不同策略版本的请求折叠成同一个幂等命令。

## 10. 命令超时：执行结果未知，不等于执行失败

### 10.1 三类结果

| 结果 | 含义 | 下一步 |
|---|---|---|
| Rejected | 设备明确拒绝，如字段非法、策略校验失败 | 修正请求，不能盲目重试 |
| Confirmed | 执行回执明确，且读取状态确认符合目标 | 进入下一验证阶段 |
| Unknown | RPC 超时、连接断开或回执丢失，无法确认是否执行 | 先读状态、对账，再决定重试/补偿 |

### 10.2 典型超时场景

1. Controller 发送 AddPath。
2. GoBGP 接受请求并生成本地路径。
3. 响应在网络中丢失。
4. Controller 看到 DeadlineExceeded。
5. 若直接再次注入，可能创建重复路径或留下多个不同 Path UUID。
6. 正确做法是查询对应路由和路径标识，确认当前状态后再决定动作。

对删除也一样：DeletePath 超时不意味着路径还在；路径查询为空也不代表所有远端邻居已完成撤回。

### 10.3 设备级幂等性与业务级幂等性

设备 API 的幂等语义可能不同：
- 某接口支持根据 Path UUID 删除。
- 某接口按 NLRI/Attributes 删除。
- 某接口更新已存在对象或新增另一条 Path。
- 某接口命令超时后需要查询事务历史。

Controller 应建立业务幂等层，不把底层 API 的返回码直接映射成业务成功/失败。

## 11. 多设备变更：使用 Saga 与补偿，不假设全局原子提交

### 11.1 变更计划

一个跨 PoP 的变更应包含：
- 目标设备与邻居范围。
- 期望配置和路由状态差异。
- 设备能力与版本快照。
- 静态验证结果。
- 每个设备的 Prepare/Apply/Verify 阶段。
- 中止条件、停止阈值和补偿动作。
- 业务影响范围和 N-1 容量预算。

### 11.2 分批执行

推荐按以下阶段执行：
1. Lab/仿真环境验证。
2. 单台非关键节点影子执行或候选配置检查。
3. 单 PoP 灰度。
4. 小比例上游/Peer 范围扩展。
5. 多 PoP 按批次推进。
6. 完成后全量对账。

每批次都应等待本地路由和邻居导出状态稳定，不能只按固定 sleep 时间假设已经收敛。

### 11.3 补偿动作不是数据库回滚

跨设备发布过程中，部分路由可能已经对外传播。若后续节点失败：
- 撤回已完成节点的新增路由，或恢复上一已验证策略。
- 不能简单重放旧配置而不检查当前设备状态。
- 补偿动作也可能影响真实流量，必须计算容量和回切风险。
- 记录每台设备的实际结果，支持人工继续、回退和复核。

网络变更是一种分布式 Saga。补偿本身是新的路由操作，不会让之前已经发生的外部流量和连接中断“从未发生”。

## 12. 控制器高可用：单写者、租约和 Fencing

### 12.1 多实例不能同时抢写同一个路由对象

建议按 Prefix + PoP + Router 或 Service Scope 做单写者分片。控制器可以多副本部署，但同一对象在同一时刻只有一个有效写入者。

### 12.2 需要 epoch 屏障

租约过期不意味着旧控制器立刻失去执行能力。若旧实例仍能访问路由设备，它可能在租约过期后继续写入。

必须在设备代理或执行边界验证单调递增的 epoch：
- 每次获得写入权生成新 epoch。
- Route Agent 记录已接受的最高 epoch。
- 低于当前 epoch 的命令拒绝。
- epoch 校验与实际设备动作应尽可能处于同一个串行执行边界。
- Agent 重启或数据恢复需要防止 epoch 回退。

不能仅使用一个 Redis TTL 作为设备端强 fencing。

### 12.3 设备不支持 fencing 时

需要在 Route Agent 层实现：
- 设备级单写锁和本地持久化最高 epoch。
- 命令序列化和请求去重。
- 设备当前状态读取与变更后回读。
- 管理网络隔离和凭证最小权限。
- 旧 Agent 连接撤销与节点隔离流程。

这仍需要明确 Agent 状态丢失、磁盘回滚、网络分区和双活恢复的安全假设，不能把进程内 mutex 当作分布式 fencing。

## 13. 变更验证：离线、设备内、邻居侧和业务侧

### 13.1 四层验证

- **离线验证：**Prefix/AS/Community/Next Hop/Policy 结构校验、冲突分析和影响范围分析。
- **设备内验证：**候选配置检查、RIB 安装、路径属性和出接口。
- **邻居侧验证：**Adj-RIB-Out、远端 Adj-RIB-In、Peer 状态和导出策略。
- **业务侧验证：**多个网络视角的路由可见性、探测点可达性、真实用户 PoP 命中和体验。

### 13.2 Shadow 不一定代表真实传播

控制器在本地构建一份“假设路由结果”，只能验证策略编译或候选配置，不代表上游会接收该路由。

若要验证实际传播，可以使用：
- 不进入生产转发路径的隔离 Peer 或实验 ASN。
- 不对真实业务生效的配置验证环境。
- 设备候选配置和策略计算结果。
- 受控的试验前缀与明确授权的观测网络。

不能使用真实生产前缀进行未经批准的“试验性更具体路由宣告”。

## 14. Go 侧 Reconcile 示例：超时后先读状态

下面示例刻意使用内部 Adapter 抽象，而不是伪造 GoBGP/FRR 的具体 protobuf 字段。它演示业务控制器的关键语义：执行失败但结果未知时，先查询设备状态，不盲目重试。

~~~go
package routecontroller

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"
)

type Action uint8

const (
	ActionAdvertise Action = iota + 1
	ActionWithdraw
)

type DesiredRoute struct {
	Prefix        netip.Prefix
	NextHop       netip.Addr
	OriginAS      uint32
	PolicyVersion uint64
	Epoch         uint64
	Action        Action
}

type ObservedRoute struct {
	Prefix        netip.Prefix
	NextHop       netip.Addr
	OriginAS      uint32
	PolicyVersion uint64
	Installed     bool
}

type ApplyDisposition uint8

const (
	ApplyConfirmed ApplyDisposition = iota + 1
	ApplyRejected
	ApplyUnknown
)

type RouteAdapter interface {
	GetRoute(ctx context.Context, prefix netip.Prefix) (ObservedRoute, bool, error)
	Apply(ctx context.Context, desired DesiredRoute) (ApplyDisposition, error)
}

type ResultStatus uint8

const (
	ResultNoop ResultStatus = iota + 1
	ResultApplied
	ResultRejected
	ResultUnknown
	ResultDiverged
)

type Result struct {
	Status ResultStatus
	Reason string
}

func matches(desired DesiredRoute, observed ObservedRoute, exists bool) bool {
	if desired.Action == ActionWithdraw {
		return !exists || !observed.Installed
	}
	return exists &&
		observed.Installed &&
		observed.Prefix == desired.Prefix &&
		observed.NextHop == desired.NextHop &&
		observed.OriginAS == desired.OriginAS &&
		observed.PolicyVersion == desired.PolicyVersion
}

func Reconcile(
	ctx context.Context,
	adapter RouteAdapter,
	desired DesiredRoute,
) (Result, error) {
	if adapter == nil {
		return Result{}, errors.New("route adapter is nil")
	}
	if !desired.Prefix.IsValid() || desired.Prefix != desired.Prefix.Masked() {
		return Result{}, errors.New("invalid or non-canonical prefix")
	}
	if desired.PolicyVersion == 0 || desired.Epoch == 0 {
		return Result{}, errors.New("policy version and epoch must be non-zero")
	}
	if desired.Action != ActionAdvertise && desired.Action != ActionWithdraw {
		return Result{}, errors.New("unsupported route action")
	}
	if desired.Action == ActionAdvertise &&
		(!desired.NextHop.IsValid() || desired.OriginAS == 0) {
		return Result{}, errors.New("advertise requires next hop and origin AS")
	}

	current, exists, err := adapter.GetRoute(ctx, desired.Prefix)
	if err != nil {
		return Result{}, fmt.Errorf("read current route: %w", err)
	}
	if matches(desired, current, exists) {
		return Result{Status: ResultNoop, Reason: "already_at_desired_state"}, nil
	}

	disposition, applyErr := adapter.Apply(ctx, desired)

	if disposition == ApplyRejected {
		return Result{Status: ResultRejected, Reason: "device_rejected_change"}, applyErr
	}

	// Even if Apply returns an error or a timeout, the device may have
	// accepted the change. Read the state before any retry.
	after, afterExists, readErr := adapter.GetRoute(ctx, desired.Prefix)
	if readErr != nil {
		return Result{
			Status: ResultUnknown,
			Reason: "apply_result_and_postcondition_are_unknown",
		}, errors.Join(applyErr, readErr)
	}
	if matches(desired, after, afterExists) {
		return Result{Status: ResultApplied, Reason: "postcondition_verified"}, nil
	}
	if disposition == ApplyUnknown || applyErr != nil {
		return Result{
			Status: ResultUnknown,
			Reason: "device_state_does_not_yet_confirm_desired_state",
		}, applyErr
	}
	return Result{
		Status: ResultDiverged,
		Reason: "apply_returned_but_postcondition_did_not_match",
	}, nil
}

func WithDeviceTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return context.WithTimeout(parent, timeout)
}
~~~

### 14.1 代码边界

- 代码只对比本地观察到的路由状态，不代表邻居已接收或公网已收敛。
- 示例中的 PolicyVersion 是控制器侧关联元数据，不是 BGP UPDATE 的标准路径属性。
- PolicyVersion 和 Epoch 需要在真实 Adapter/Route Agent 中被持久化和执行边界校验，不能只放在业务 struct 中。
- ApplyUnknown 后的读状态若与目标一致，只能说明读取时的本地状态满足目标；仍需继续验证 Adj-RIB-Out 和远端传播。
- 生产环境还要实现并发互斥、请求 ID、事件订阅、全量对账、指标、审计、容量守护和补偿逻辑。
- 对 Withdraw 的真实业务完成标准，不能只看本地 RIB 已删除。

## 15. 可观测性与 SLO

建议按控制链路定义指标：

**控制器：**
- reconcile_total、reconcile_duration。
- apply_rejected_total、apply_unknown_total、postcondition_mismatch_total。
- watch_stream_reconnect_total、watch_event_lag_seconds、watch_backlog。
- snapshot_sync_duration、snapshot_diff_count。
- stale_policy_rejected_total、epoch_rejected_total。

**设备和邻居：**
- BGP session state、uptime、reset reason。
- Local RIB、Adj-RIB-Out 路由数量与关键前缀状态。
- BMP 连接状态、Peer Up/Down、消息丢失或重同步。
- 控制命令成功/失败、事务耗时、配置回滚能力。

**业务层：**
- 实际命中 PoP 分布。
- 新连接成功率、TLS 握手成功率、HTTP 错误率和 TTFB。
- PoP 带宽、PPS、连接和 Origin 负载。
- 迁移目标比例与实际流量比例的偏差。

控制面 API 99.99% 成功率不能替代路由服务 SLO。真正重要的是关键前缀能否在规定时间内被正确发布/撤回，并且用户流量是否到达健康、容量充足的节点。

## 16. 测试矩阵与验证层级

| 层级 | 场景 | 预期结果 |
|---|---|---|
| 单元测试 | 期望/观察路由相同 | 不重复下发，返回 Noop |
| 单元测试 | 前缀非法、Next Hop 缺失、AS 为零 | 输入校验拒绝 |
| 单元测试 | AddPath 超时但设备已安装 | 回读后识别已达到目标，不重复注入 |
| 单元测试 | Withdraw 超时但本地路径已删除 | 本地状态视为达到目标，继续等外部撤回 |
| 单元测试 | API 失败且回读也失败 | 标记 Unknown，不盲目重试 |
| 单元测试 | 回执成功但本地状态不匹配 | 标记 Diverged 并告警 |
| 单元测试 | 过期 epoch 的命令 | 在 Agent/执行边界拒绝 |
| 事件流测试 | Watch Stream 断线重连 | 重新同步快照，恢复增量消费 |
| 事件流测试 | 初始快照和增量交界处发生更新 | 不漏事件，周期性全量对账可修复偏差 |
| 事件流测试 | 消费者积压、处理超时 | 发现 event lag，进入降级/重同步 |
| Adapter 集成 | GoBGP AddPath/DeletePath/ListPath | 路径操作及读取状态一致 |
| Adapter 集成 | GoBGP WatchEvent | 初始视图、增量事件和 Peer 事件处理正确 |
| Adapter 集成 | FRR Candidate VALIDATE/PREPARE/APPLY/ABORT | 单设备事务阶段与实际版本能力一致 |
| 多设备测试 | 一台设备 Prepare 失败 | 其他设备不继续扩大变更，已应用设备执行补偿 |
| 多设备测试 | 部分设备 Apply 超时 | 读取事务和路由状态后决定恢复，不假设失败 |
| BMP 测试 | Adj-RIB-In/Out/Loc-RIB 视图混淆 | 采集模型保留 RIB 类型，不相互推断 |
| BMP 测试 | BMP 断连、消息积压或重启 | 重新同步并校验初始快照 |
| 业务测试 | Local RIB 已有路由但 Adj-RIB-Out 无路由 | 不标记为对外发布成功 |
| 业务测试 | 邻居已接收但用户仍命中旧 PoP | 状态保留 Pending，继续观测真实流量 |
| 安全测试 | 错误 Prefix/Peer/Community | Adapter 与策略编译器双重阻断 |
| 混沌测试 | Controller 主备切换时旧节点仍连通 | Epoch/Fencing 阻断旧写入者 |
| 混沌测试 | Route Agent 重启、设备重启和时钟漂移 | 恢复后从设备事实重新对账 |

验证报告需要明确：文档检查、单元测试、模拟路由器测试、GoBGP/FRR 集成测试、真实上游传播测试和生产流量验证是不同层级，不可互相替代。

## 17. 面试设计题：设计一个多 PoP BGP 路由控制平台

某 CDN 在多个 PoP 运行 BGP Speaker，部分节点使用 GoBGP，部分节点通过 FRR 与上游互联。控制面需要发布 Anycast 服务前缀、维护路由策略、订阅路由变化，并在故障时撤回不可用 PoP 的公告。

请回答：

1. 如何定义 RouteIntent、RoutePolicy、ChangePlan 和 RouteObservation？
2. GoBGP 与 FRR 的接入差异如何通过 Adapter 隔离？
3. 为什么 AddPath 成功不等于上游已经接收路由？
4. WatchEvent 断线重连时如何恢复完整状态？
5. 为什么 BMP 应作为观测接口，而不是写路由接口？
6. 如何区分 Local RIB、Adj-RIB-Out、Remote Visible 和 Traffic Effective？
7. 设备 API 超时但操作可能已执行时，如何做到不重复下发？
8. 如何进行跨设备灰度，为什么不能假设一次 Commit 是全网原子提交？
9. 控制器多副本如何防止旧 Leader 继续写路由？
10. 如何证明一次撤告已从用户视角真正完成？

优秀答案应体现：**控制面负责期望状态与执行边界，路由设备负责 BGP 协议和 RIB，BMP/Collector 负责观测，Reconcile 负责持续对账，真实业务遥测负责最终验收。**

## 18. 设计验收清单

- [ ] 能区分 RouteIntent、ChangePlan、设备配置与实际路由观测。
- [ ] 能解释 GoBGP 与 FRR 的接入模型和版本能力差异。
- [ ] 能说明 AddPath/DeletePath API 成功的语义边界。
- [ ] 能设计 WatchEvent 初始快照、增量、断线重连和全量对账。
- [ ] 能解释 BMP 不是路由控制协议，并区分 Adj-RIB-In、Adj-RIB-Out 和 Loc-RIB。
- [ ] 能设计 Desired、Local Installed、Exported、Remote Visible、Traffic Effective 多层状态。
- [ ] 能处理命令超时和执行结果未知。
- [ ] 能使用单写者、epoch 和设备侧 fencing 防止旧控制器写入。
- [ ] 能设计 FRR 单设备事务与跨设备 Saga 的边界。
- [ ] 能解释控制器 API 成功与公网可见、真实用户流量之间的差异。
- [ ] 能区分单元、模拟、协议集成、上游传播和生产验证层级。

## 19. 本课结论

生产级 BGP 路由控制器不是一个把 HTTP 请求翻译成 AddPath/DeletePath 的薄封装。它必须把业务期望、设备真实状态、邻居传播结果和用户流量效果拆开管理。

GoBGP 提供可编程路由操作和事件流，FRR 提供更完整的路由软件与结构化配置事务；BMP 为路由观测提供独立通道。三者的能力边界不同，不能用一个通用 Success 布尔值掩盖。

**使用 Adapter 统一调用边界，但保留能力差异；使用 Reconcile 替代盲目命令重试；使用分阶段变更替代虚假的全网原子提交；使用 RIB、远端路由和真实业务证据完成闭环。**

## 20. 标准与官方资料

- [GoBGP Releases](https://github.com/osrg/gobgp/releases)：确认版本、变更记录和升级时的兼容性核对。
- [GoBGP gRPC Client 文档](https://github.com/osrg/gobgp/blob/master/docs/sources/grpc-client.md)：AddPath 与 WatchEvent 的官方示例及事件时间戳语义。
- [GoBGP API protobuf](https://github.com/osrg/gobgp/blob/master/proto/api/gobgp.proto)：GoBgpService 方法和消息定义，应以部署版本的生成代码为准。
- [FRR Northbound gRPC](https://docs.frrouting.org/en/latest/grpc.html)：FRR 结构化管理接口的当前能力和限制。
- [FRR Northbound gRPC Developer Guide](https://docs.frrouting.org/projects/dev-guide/en/latest/grpc.html)：接口绑定生成、配置读取和 Candidate 操作示例。
- [RFC 7854：BGP Monitoring Protocol (BMP)](https://www.rfc-editor.org/rfc/rfc7854.html)：BMP 基础监控协议。
- [RFC 8671：Support for Adj-RIB-Out in BMP](https://www.rfc-editor.org/rfc/rfc8671.html)：BMP 对 Adj-RIB-Out 观测能力的扩展。
- [RFC 9069：Support for Local RIB in BMP](https://www.rfc-editor.org/rfc/rfc9069.html)：BMP 对 Loc-RIB 观测能力的扩展。
- [RFC 9736：The BMP Peer Up Message Namespace](https://www.rfc-editor.org/rfc/rfc9736.html)：BMP Peer Up Message 命名空间更新。
