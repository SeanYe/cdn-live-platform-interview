# 第一百一十四课：GSLB BGP 策略控制面的跨地域一致性与故障恢复

> **课程定位：**面向多地域、多 PoP、多路由设备的 CDN 网络，设计 BGP 策略控制状态在地域间的提交、复制、执行授权和恢复流程。本课重点是跨地域策略提交如何形成唯一权威序列；控制面网络分区时如何防止双主写入；新主如何接管尚未完成的设备命令；失联地域如何安全追平并重新加入；以及如何区分控制面状态一致、路由设备状态收敛和真实流量恢复。
>
> **与既有课程的边界：**第 93 课讲 GSLB 通用多活与跨地域一致性；第 108 课讲 GoBGP/FRR Adapter、Reconcile 和设备侧执行；第 109 课讲 BGP 协议、GR/LLGR/BFD 与路由收敛；第 112 课讲 BGP TE Intent 编译和灰度闭环；第 113 课讲多控制器策略仲裁。本课只深入 **BGP 策略控制面的跨地域权威提交、命令交付、Fencing、故障接管和恢复地域再同步**。
>
> **关键边界：**Raft/共识复制的是控制面日志与策略状态，不是互联网 BGP 全局 RIB。共识提交成功不代表设备已执行；设备 API 成功不代表邻居已接收；邻居接收也不代表所有网络和用户流量已经收敛。

## 1. 学习目标与故障边界

完成本课后，应能够：

- 区分跨地域控制状态、设备管理状态、BGP RIB 状态、外部路由可见性和业务流量状态。
- 定义 BGP Policy Control Plane 的一致性边界，选择哪些对象必须经过权威提交序列。
- 设计多地域共识成员的故障域布局，理解多数派、网络分区、选主和跨地域 RTT 的代价。
- 将策略写入、审批结果、执行命令与 Outbox 事件纳入同一可恢复的提交模型。
- 设计设备管理入口上的 epoch/Fencing，阻断失去领导权的旧控制器继续写入。
- 处理命令已提交但尚未执行、执行超时、设备已执行但回执丢失等不确定状态。
- 区分控制面主权转移、设备 BGP Session 故障和转发面故障。
- 在新主接管时基于权威日志、提交索引和设备读回恢复状态，而不是重放所有旧命令。
- 设计失联地域重新加入时的快照校验、日志追平、设备对账和观察者/学习者升级流程。
- 建立跨地域一致性 SLI、故障注入矩阵和恢复验收门槛。

本课处理的是 BGP 路由控制系统的 **控制面一致性**。BGP 协议的路由传播、路径选择和故障收敛仍由 BGP Speaker/Router 执行；本课不能把控制数据库的共识提交当作 BGP 网络已经完成收敛。

## 2. 先区分五类状态：什么需要强一致，什么允许滞后

### 2.1 控制面、设备面和网络面不是同一份状态

| 状态层 | 典型内容 | 一致性/处理方式 | 不能推导的结论 |
|---|---|---|---|
| Control Authority | Leader、Epoch、Policy Revision、审批、写入权 | 权威提交序列，强一致条件写入 | 不代表路由已下发 |
| Desired State | Intent、已批准策略、目标路由与动作 | 共识日志提交、版本化快照 | 不代表设备已接受 |
| Command State | Outbox、设备命令、幂等键、执行结果 | 提交后可靠交付、至少一次投递、读回对账 | 不代表对端已接收 |
| Router State | 配置、Loc-RIB、Adj-RIB-Out、Peer 状态 | 设备本地协议状态，异步观测与周期对账 | 不代表全网一致 |
| Network / Traffic State | 外部 Collector 视图、用户流量、PoP 命中和体验 | 多源观测、时间窗口和置信度 | 不代表控制面提交顺序 |

需要强一致的通常是：

- 当前策略的权威 Revision 和提交顺序。
- Leader Epoch、资源写入权和执行权转移。
- 已批准的变更、授权撤销和策略冻结。
- 关键命令是否已进入权威 Outbox。
- 设备写入的幂等键、目标 Revision 和执行租约/屏障记录。
- 对账基线、补偿动作的来源版本和审计事件。

可以有界最终一致的通常是：

- 外部 Route Collector 观测结果。
- BMP 路由快照和 Peer 事件。
- 接口流量、PPS、RTT、丢包和 RUM。
- 各地域的只读策略缓存和运营看板投影。
- 设备执行进度的异步展示视图。

**一致性设计应按对象定义，而不是给整个系统贴一个“强一致”标签。**

### 2.2 不要把 BGP 全表复制进共识 KV

BGP 全网路由表规模大、变化频繁、来源多，并且路由进程具有自己的协议与路径选择语义。通常不应把全量 Adj-RIB-In/Loc-RIB 当作需要共识复制的业务数据库。

更合适的做法：

- 共识层保存受控服务前缀的期望策略、版本、授权、命令状态和执行权。
- 路由设备继续维护自己的 BGP RIB/FIB。
- BMP/设备 API/Route Collector 将路由观察送入观测系统。
- 控制器只把经过归因和验证的观察摘要作为下一次策略决策的输入快照。
- RIB 快照可被重建或重新采集，不把某一份旧观测缓存视为权威期望状态。

### 2.3 控制数据库已提交，不等于网络动作已完成

一条策略变更已在共识日志提交，只能确定：

1. 系统的权威控制状态已经接受该变更。
2. 该变更具有正式 Revision / Commit Index。
3. 对应的执行任务可以从权威 Outbox 派发。

它尚不能说明哪个设备已执行、设备是否将路径安装进 Loc-RIB、路由是否进入该 Peer 的 Post-policy Adj-RIB-Out、上游是否接收和传播，或用户流量是否发生预期迁移。

需要把控制面提交与数据面效果分别建模、分别计时。

## 3. BGP 控制面跨地域架构

### 3.1 推荐逻辑架构

~~~text
Region A API / Arbiter       Region B API / Arbiter       Region C API / Arbiter
          |                           |                           |
          +-----------+---------------+---------------------------+
                      |
              Consensus / Replicated Log
                 voters across regions
                      |
              Committed Policy State
              + Command Outbox
                      |
             Authorized Command Workers
                      |
              Regional Device Gateways
                 /             \
             GoBGP / FRR / Router
                 |
            BGP RIB / FIB / Peer
                 |
         BMP / Route Collector / Telemetry
                 |
         Regional Observation Stores
                 |
         Reconcile / Global Control View
~~~

这里要区分：

- **API 多地域接入：**用户和上游控制器可以访问任意地域。
- **仲裁多地域运行：**多个仲裁服务实例读取同一权威状态，但不各自形成独立写入历史。
- **共识复制：**为关键控制状态确定提交顺序。
- **执行多地域分布：**各地域命令 Worker 可以就近访问设备，但必须验证当前 Epoch 和目标 Revision。
- **数据面地域自治：**BGP Speaker/Router 可以继续按已安装配置工作，不依赖每次控制命令都跨地域同步。

多地域接入不代表多主写入；多地域执行也不代表所有地域都有权对相同资源发起设备写入。

### 3.2 逻辑分区建议

按资源域定义清晰的所有权和执行范围：

- Policy Namespace：服务/租户的策略对象。
- Prefix Scope：需要控制的服务前缀和 AFI/SAFI。
- Provider/Peer Scope：对哪个上游或邻居生效。
- PoP/Device Scope：由哪些地域设备执行。
- Control Partition：哪些资源共享同一个提交序列和全局预算。
- Execution Partition：哪些 Device Gateway 负责接入和写入。

不要仅按 API Region 将策略数据分区。策略影响范围可能跨多个地域；一个 Provider 的多 PoP 容量约束也可能是全局耦合的。

## 4. 共识拓扑与多数派：先算清楚故障域

### 4.1 多数派决定能否提交，不是节点健康灯

基于 Raft 等复制状态机的共识集群，写入只有在满足当前成员配置的提交规则（通常需要多数派）后，才可被确认提交。少数派分区不能继续形成新的权威提交。

部署设计至少要回答：

- voter 总数和 quorum 数量是多少。
- 每个 voter 分布在哪个 Region、AZ、机房和独立故障域。
- 任一单地域故障后是否仍有多数派。
- 两地域之间网络分区时，哪一侧具备多数派。
- 共识复制的 WAN RTT 和磁盘同步延迟是否满足写入 SLO。
- 成员升级、替换、扩容和缩容如何保持 quorum。
- 是否存在独立 witness；witness 是否真正参与投票、是否有持久化和网络隔离风险。

三节点不等于自动获得跨地域高可用。若三节点分布为 2+1，承载两个节点的地域整体故障时，只剩一个节点，无法达到两票多数派。若三个 voter 分布在三个独立地域，失去任一单地域后通常仍有两个 voter，但网络时延、第三地域可达性和成员所在故障域仍需验证。

五节点（例如 2+2+1）可以在任一单地域丢失两个 voter 后保留三个节点达到三票多数派；但这不是不考虑分区拓扑的万能方案，仍要按实际地域、网络和机房故障模型验算。

### 4.2 WAN quorum 的代价

关键写入必须经过共识提交，通常会受到跨地域网络 RTT、磁盘持久化和复制拥塞影响。要区分：

- API 接入延迟。
- Leader 转发延迟。
- 日志持久化与多数派复制延迟。
- FSM Apply 延迟。
- Outbox 派发延迟。
- 设备执行与路由收敛延迟。

不能只报 API 的 P99，而不报告 Commit Index 到达多数派和 Apply 的时延。

### 4.3 少数派区域应该怎样工作

少数派区域可以提供只读缓存，并显式返回数据版本、最后同步时间和陈旧标识；接收写请求后转发到当前可达的权威服务；在网络分区时拒绝关键控制写入或进入受限排队状态；继续维持设备当前已安装的路由和转发状态；继续收集本地 BGP/接口/业务观测，并标注本地采集时间。

少数派区域不应该以本地缓存为依据自行提交新的全局策略 Revision，自行分配与共识任期冲突的全局 Epoch，将本地积压的旧命令当成当前有效指令执行，或将“本地 API 可用”解释为“具有全局策略写入权”。

## 5. 控制状态的数据模型与提交边界

### 5.1 关键对象

| 对象 | 必要字段 | 说明 |
|---|---|---|
| ControlTerm | cluster_id、term/epoch、leader_id、membership_revision | 当前控制权任期 |
| PolicyRevision | policy_key、revision、payload_digest、commit_index | 策略权威版本 |
| ApprovalRecord | approval_id、policy_revision、scope、approvers、expires_at | 审批绑定具体版本和范围 |
| ChangeRecord | change_id、intent_id、plan_digest、status、commit_index | 一次控制变更 |
| OutboxCommand | command_id、idempotency_key、policy_revision、epoch、target、desired_hash | 待执行命令 |
| DeviceAck | command_id、device_id、epoch、observed_hash、result、observed_at | 设备执行与读回结果 |
| Observation | source、device/peer、RIB view、route version、observed_at、quality | 异步观测事实 |
| RecoveryCheckpoint | snapshot_index、log_index、policy_digest、membership_revision | 恢复基线 |

### 5.2 一次策略变更应如何原子提交

推荐在同一个共识提交事务中完成：

1. 校验 Expected Revision。
2. 校验当前有效 Epoch 和资源写入权。
3. 校验审批、Catalog、授权和有效期引用。
4. 写入新的不可变 PolicyRevision。
5. 写入 ChangeRecord。
6. 写入对应 OutboxCommand（或可恢复的确定性任务记录）。
7. 记录 Audit Event。
8. 提交成功后才向调用方返回正式 Commit Index。

关键点：不能先提交策略，再在独立数据库里“尽力写一条命令”。否则服务在两步之间崩溃会造成策略已生效、执行任务却丢失。

如果使用 Outbox Pattern，状态变更与 Outbox 事件应位于同一事务边界；发布器可以重复投递，消费者必须通过 Idempotency Key、Revision 和设备读回实现幂等效果。

### 5.3 为什么不承诺端到端 exactly-once

消息投递、设备 RPC 和路由状态之间没有一个共同的分布式事务。典型情况：

- Outbox 已提交，但 Dispatcher 未发送。
- Dispatcher 已发送，设备已执行，但 Ack 丢失。
- Ack 已返回，控制器在落库前崩溃。
- 路由事件已发生，但 BMP/Watch Stream 延迟或断线。
- 设备重启后配置和 RIB 状态可能以不同节奏恢复。

正确设计是至少一次 Outbox 投递、稳定 Idempotency Key、执行端 Epoch/Revision 条件校验、设备状态读回后确认 Desired Hash、重复命令不产生不受控副作用。无法判断的状态标记 Unknown 并进入 Reconcile，而不是盲目重试。

## 6. 命令 Outbox：从已提交策略到设备执行

### 6.1 Outbox 的状态机

~~~text
COMMITTED
   |
READY
   |
DISPATCHED
   |------------------\
   v                   v
ACKNOWLEDGED         UNKNOWN
   |                   |
READ_BACK             RECONCILING
   |               /     |      \
VERIFIED          APPLIED  NOT_APPLIED PARTIAL
   |                 |       |        |
COMPLETE          COMPLETE RETRY/NEW  COMPENSATE
                           COMMAND
~~~

Outbox 状态与路由观察状态不能合成一个 Success 标志。尤其需要将 Unknown 作为明确状态。

### 6.2 命令应该携带什么

~~~text
DeviceCommand
  command_id
  idempotency_key
  policy_key
  desired_revision
  expected_previous_revision
  control_epoch
  commit_index
  device_id
  target_scope
  action_digest
  desired_state_hash
  not_before
  expires_at
  approval_ref
  source_change_id
~~~

设备命令必须有明确的有效期。过期命令不能因为 Dispatcher 恢复就被无限期执行。

### 6.3 执行顺序与设备并发

对同一策略资源，建议只允许一个未决的变更命令处于 Applying/Unknown 状态。新命令需要等待旧命令确认完成，或先读设备状态并明确旧命令结果，或生成基于当前真实状态的新补偿计划。

不同 Policy Key 可以并行，但如果它们映射到同一个设备物理配置对象，必须在 Adapter/Device Gateway 层合并配置变更或串行执行。

## 7. Fencing：旧地域失去领导权后如何真正被阻止

### 7.1 选主不是隔离旧主

共识层选出新 Leader，只能说明共识组的权威任期变化。旧地域里的进程可能仍在运行，甚至可能仍可访问部分路由设备。

要防止旧主继续写设备，需要执行端参与验证：

- Epoch 由权威共识状态单调分配。
- 命令携带 Epoch、Commit Index、Policy Revision 和 Idempotency Key。
- Device Gateway 持久化每个资源域或设备已接受的最大 Epoch。
- 新 Epoch 建立写入屏障后，低 Epoch 命令被拒绝。
- 命令还要验证 Revision 不倒退、Plan Digest 与批准版本一致。
- 旧 Gateway 或旧 Worker 不能通过另一个未受控管理接口绕过屏障。

### 7.2 Fencing 必须落在资源写入边界

**不能只在旧控制器进程内判断自己是不是 Leader。**旧进程可能暂停后恢复，旧请求可能排队后迟到，网络分区也可能让它无法及时感知失去领导权。

推荐将写入屏障落在唯一受控 Device Gateway、具备持久化 Epoch 检查的设备侧 Agent，或能以原子条件写入实现 fencing 的受控管理代理。

如果底层路由设备的 CLI/gRPC/YANG API 本身不认识 Epoch，就不能声称设备原生强制执行了 Fencing。此时应限制设备管理通道只允许 Gateway/Agent 访问，并由 Gateway/Agent 在调用设备前做持久化、串行化和 Epoch 检查。

### 7.3 一个重要的物理边界

若旧命令已经在 Fencing 屏障建立前到达设备并完成配置，新的 Epoch 不能让那次历史写入“从未发生”。接管流程必须：

1. 阻止旧执行者后续写入。
2. 读取设备当前配置和路由状态。
3. 与新主的权威 Desired State 比较。
4. 通过新 Epoch 下的 Reconcile 修正差异。
5. 等待并验证路由传播与流量结果。

Fencing 阻止的是屏障生效后的旧写入；读回与 Reconcile 负责修复屏障前已经发生的状态偏差。

## 8. 网络分区场景矩阵

| 场景 | 共识/控制状态 | 地域 API 行为 | 设备与 BGP 数据面 | 恢复动作 |
|---|---|---|---|---|
| 单个 Worker 故障 | 多数派正常 | 继续接入 | 现有路由保持，Outbox 可重派 | 重新调度 Worker，按幂等键对账 |
| Leader Region 与其他成员分区 | 多数派一侧可重新选主 | 少数派只读/拒绝写 | 设备继续维持已安装状态；禁止旧主继续写 | 新 Epoch 屏障、读回设备、Reconcile |
| 少数派 Region 与集群分区 | 多数派可提交 | 少数派显示 Stale/ReadOnly | 本地 BGP 仍按当前设备状态运行 | 恢复后先追平日志，不能立即写设备 |
| 共识多数派整体丢失 | 不能提交新的权威写入 | 只读或受限服务 | 不应因控制面分区自动撤告现有路由 | 人工灾备恢复，证明旧主隔离后恢复 quorum/新集群 |
| Device Gateway 与共识集群分区 | 控制状态可能正常提交 | API 可写但目标设备不可控 | 路由器继续现有配置 | 命令保留在 Outbox，恢复连接后检查 Epoch 和有效期 |
| 设备与所有控制器失联 | 控制状态可继续提交需谨慎 | 可进入受限模式 | BGP Peer 可能仍正常或已独立故障 | 设备恢复后先读回，不直接重放全量旧命令 |
| BMP/Collector 中断 | 控制状态正常 | 允许只读诊断或限制自动优化 | BGP 可能正常，路由观测不完整 | 重建快照，补齐数据质量状态，恢复可信闭环 |
| 地域恢复但日志落后 | 多数派有权威状态 | 恢复地域只读 | 本地设备状态可能比控制缓存新或旧 | Snapshot + Log Catch-up + Device Reconcile |
| 两地域都声称 Leader | 正确共识实现不应让两侧确认同一多数派提交 | 旧执行路径仍需被资源端 Fencing | 可能出现已发送的旧动作 | 校验 Epoch/Commit Index，关闭旁路写入并审计 |

网络分区时，不要把所有问题都处理成“健康检查失败”。控制面失去多数派、设备管理链路中断、BGP Session Down 和 BMP 观测缺失，对业务的含义完全不同。

## 9. 新主接管：从共识任期切换到路由状态收敛

### 9.1 推荐接管步骤

1. **Detect：**确认故障对象是 Leader、Region、Consensus Member 还是设备控制链路。
2. **Establish Authority：**确认共识组可提交，并取得当前权威 Term/Epoch。
3. **Fence Old Writer：**通过受控 Gateway/Agent 建立新的 Epoch 屏障，拒绝旧命令。
4. **Read Committed State：**从权威日志读取已提交策略、Outbox、审批和资源 revision。
5. **Recover Pending Commands：**识别 READY、DISPATCHED、UNKNOWN 和 PARTIAL 命令。
6. **Inspect Devices：**按设备、Peer、Prefix 和策略键读取实际配置、RIB 与邻居状态。
7. **Compute Difference：**对比 Desired State 与 Observed State，生成新 Epoch 下的 Reconcile Plan。
8. **Apply Safely：**按风险、设备依赖和变更窗口分批执行，不重放已过期或已被 supersede 的命令。
9. **Verify Routing：**确认 Loc-RIB、Post-policy Adj-RIB-Out、外部视图和 Peer 状态。
10. **Verify Traffic：**确认目标 PoP 的流量、容量、质量和用户体验。
11. **Resume Automation：**仅在审计、观测和容量条件满足后恢复自动调优与普通写入口。

### 9.2 恢复顺序要由依赖关系决定

例如一个业务前缀在多个 PoP 有公告：

- 先恢复授权、Provider Catalog 和策略版本。
- 再恢复执行权和设备状态对账。
- 再处理 Peer Session、路由传播和外部可见性。
- 最后恢复自动调优与流量优化。

不能因为共识数据库已经恢复，就立刻启动所有历史 Outbox 命令。部分命令可能已失效、被后续策略覆盖，或依赖已经变化的 Provider 和 Peer 状态。

## 10. 命令状态恢复：尤其处理结果未知

### 10.1 Unknown 的含义

命令超时并不能说明设备一定未执行。可能的情况：

- RPC 请求未到达。
- 请求已到达，设备尚未处理。
- 设备已完成，回执丢失。
- 配置已提交，路由计算尚未完成。
- 部分设备成功，部分设备失败。
- 设备重启后配置存在，但 BGP RIB/邻居传播尚未恢复。

因此 UNKNOWN 必须进入显式状态，不能被自动当成失败或成功。

### 10.2 新主处理 Unknown 的流程

1. 校验命令原始 Epoch、Policy Revision、有效期和目标资源。
2. 查询 Outbox 与 Device Gateway 的幂等记录。
3. 读取设备配置、策略对象和目标前缀状态。
4. 比较设备状态 Hash 与命令 Desired Hash。
5. 若已符合目标，补记为 Applied/Verified，不重复写设备。
6. 若未执行且命令仍有效，生成新 Epoch 的执行授权，保持原 Idempotency Key 或明确创建派生命令。
7. 若部分执行，生成补偿动作并检查设备间依赖。
8. 若旧命令已经过期或被新策略覆盖，标记 Superseded，不再执行。
9. 证据不足时继续 Hold，不能靠重试次数猜测设备状态。

### 10.3 新命令应有 Revision，不应只按时间排序

~~~text
Policy Revision 71
  -> Command C71

Policy Revision 72
  -> Command C72

Revision 72 committed before C71 dispatch completes:
  C71 must not overwrite revision 72.
  Executor reads current desired revision.
  C71 becomes superseded or reconciled.
  C72 is the only valid target.
~~~

设备当前版本落后不一定是异常；只要 Desired Revision 单调递增并最终完成对账，就可以明确地继续恢复。

## 11. 失联地域重新加入：先同步控制状态，再恢复写权限

### 11.1 不要让旧地域自动成为可写副本

地域重新上线后，可能携带旧 Leader 缓存、过期的 Policy Snapshot、旧 Outbox 消费偏移、未确认的设备命令、旧 Epoch 的本地锁、不完整的 BMP/Peer 观察，以及与新主策略不同的设备配置。

因此该地域重新加入必须先处于 **ReadOnly / Learner / CatchingUp** 状态，不允许直接恢复设备写权限。

### 11.2 推荐加入步骤

1. 使用当前集群身份和成员配置完成认证。
2. 加入为非投票 Learner（若所用共识实现支持），或以只读副本方式同步。
3. 获取最新权威 Snapshot 和 Snapshot Index。
4. 从 Snapshot Index 之后按顺序追赶已提交日志。
5. 校验日志连续性、Term/Index、State Digest 和 Membership Revision。
6. 重建本地 Policy Projection、Outbox Projection 和观察消费偏移。
7. 与当前主节点比较策略版本和关键状态 Hash。
8. 对该地域 Device Gateway 重新建立当前 Epoch 屏障。
9. 对本地域所有受控设备执行只读 Reconcile，比较实际与期望。
10. 设备状态满足约束后才允许恢复该地域的普通执行能力。
11. 日志追平、健康达标后再考虑将 Learner 提升为 Voting Member。

### 11.3 为什么要先 Learner 再 Voter

新的 voter 会改变 quorum 计算和成员配置。未追平日志的成员不应立即参与领导权和提交投票。etcd 的 Learner 机制允许新成员先以非投票成员接收数据，追平后再提升；该行为是具体实现的能力，需按选定共识系统版本和配置核对。

成员变更必须遵循所用共识协议的安全成员变更流程，不能手工在各地域修改成员列表后同时重启。新旧集群成员过渡和 Snapshot 恢复也要避免旧成员误连新集群。

## 12. Snapshot、WAL 与日志压缩

### 12.1 为什么需要 Snapshot

复制日志会持续增长。周期性 Snapshot 可保存状态机在某个已应用索引上的完整状态，随后压缩更早的日志。

Snapshot 至少应包括：

- Cluster ID、Membership Revision。
- Snapshot Index 与 Term。
- Applied Commit Index。
- Policy State Digest。
- 每个 Policy Namespace 的 Revision。
- Outbox 已提交记录及消费/执行状态。
- 审批、Override、Freeze 与授权版本。
- Idempotency Registry 或其可恢复的等价状态。
- 当前执行 Epoch 与资源级最高 Fencing Epoch。
- 数据模式版本、编译器版本和兼容信息。

### 12.2 Snapshot 不等于完整灾备备份

Snapshot 通常服务于集群日志压缩和成员追平。灾备备份还应考虑独立故障域和访问控制、备份加密与密钥恢复、定期恢复演练、备份时间点与可接受 RPO、集群丢失 quorum 时的重建流程，以及避免误将旧 Snapshot 与仍存活的旧成员连接到同一集群。

丢失 quorum 后强制恢复新集群是一项灾难恢复操作，不是日常的自动 Leader 切换。必须先确认旧集群不会再次对外提交写入。

### 12.3 快照与日志的校验

恢复不能只比较文件大小或启动成功。至少要验证 Snapshot Index 不超过已提交历史、Snapshot 的 Term/Cluster ID/Membership Revision 匹配恢复上下文、校验摘要和关键策略对象数量、Outbox 命令引用的 Policy Revision 存在、已处理幂等键与设备侧执行记录能对上、不存在比当前 Epoch 更旧的执行者仍可写入，以及日志追平后状态机重放结果与 Snapshot Digest 一致。

## 13. 控制面故障与 BGP 协议故障：GR/LLGR 不能替代控制面恢复

### 13.1 控制器主权故障

控制器或共识集群失联时，路由器可能仍然保持 BGP Peer Established、使用本地已安装的 Loc-RIB/FIB 转发、按最后配置继续向邻居发送和接收 UPDATE，或在设备侧独立发生链路或邻居故障。

这时核心任务是保护已提交策略和设备写入权，不能默认触发 BGP Session reset。

### 13.2 BGP Speaker 重启故障

BGP Speaker 进程重启、路由设备切换或协议会话中断属于不同故障域。RFC 4724 定义 Graceful Restart，借助 GR Capability、转发保持前提和 End-of-RIB 等机制减少 BGP 重启造成的路由震荡；RFC 8538 扩展了 Notification/Hold Timer 场景下的 GR 处理。

但 GR 的作用不是复制 GSLB 控制数据库，也不是阻止旧控制器写入，更不能代替 Policy Revision、Outbox、Fencing 和设备 Reconcile。

### 13.3 避免重复触发两套恢复动作

控制面切换不应无条件重置 BGP Session；BGP Session Down 也不应自动重建控制面领导权。建议故障矩阵明确：

- Controller API / Consensus 故障：保护现有路由，恢复控制权和命令队列。
- Device Gateway 故障：恢复管理通道，读回设备后对账。
- BGP Process/Session 故障：按 GR、BFD、Hold Timer 和设备恢复策略处理。
- FIB/链路故障：按转发面和网络冗余方案处理。
- BMP/Collector 故障：修复观察链路，并将路由证据标记不完整。

路由观察不可用时，不要把未知路由状态当成未宣告并自动重复发布。

## 14. BMP、RIB 和设备观察如何参与恢复

### 14.1 读取哪个 RIB 决定了你能证明什么

观察结果应区分：

- Adj-RIB-In：设备从邻居接收的路由视图。
- Loc-RIB：本地 BGP Decision Process 选中的路由视图。
- Pre-policy Adj-RIB-Out：出站策略处理前的候选视图。
- Post-policy Adj-RIB-Out：应用出站策略后的对邻居宣告视图。

RFC 8671 增加 BMP Adj-RIB-Out 监控能力；RFC 9069 增加 Loc-RIB 监控能力。设备是否支持、是否启用和采集完整性需单独验证。看到本地 Post-policy Adj-RIB-Out，仍不能据此证明远端 Provider 已接收，更不能证明互联网用户路径已经收敛。

### 14.2 恢复流程中的观测证据

对每台受控设备至少采集：

- 当前设备实例 ID、软件版本和启动时间。
- 当前配置 Revision/Hash（若设备或 Agent 支持）。
- BGP Peer 状态、AFI/SAFI。
- 目标 Prefix 的 Loc-RIB 和下一跳。
- 目标 Peer 的 Post-policy Adj-RIB-Out。
- 路由事件最后更新时间、BMP 连接和采集缺口。
- 设备 Gateway 最近接受的 Epoch 和 Revision。
- 最近一次执行命令与设备读回结果。

设备状态要区分 Unavailable、Unknown、Stale 和 Confirmed Absent。无法查询不等于路由不存在。

## 15. Go 示例：基于 Epoch 与 Revision 的执行授权门禁

本示例演示一个设备侧管理 Gateway 的最小校验模型。新主接管时先显式 AdvanceEpoch，持久化写入屏障；之后每个命令再用 CommitReceipt 证明该命令确实进入权威提交日志：

- 命令必须带有有效的 Epoch、Commit Index 和 Revision；AuthorityProof 还必须绑定具体的命令 ID、资源键、目标 Revision、Desired Hash 和该命令对应的提交索引，不能只提供一个宽泛的“当前 Leader 可写”标志。
- 旧 Epoch 命令被拒绝。
- 同一个 Epoch 内，旧 Revision 不能覆盖新 Revision。
- 同一 Revision 的重复命令只有在 Idempotency Key 和 Desired Hash 一致时才被视为重复。
- 相同幂等键不能被用于不同目标 Hash。
- 过期命令、无权威提交证明的命令不能进入设备适配器。

**实现边界：**这是本地状态机门禁的教学示例，不包含 Raft、签名验证、磁盘持久化、分布式事务或真实路由设备调用。生产实现必须把状态比较与命令记录放入持久化事务，并确保任何设备管理旁路都不能绕过 Gateway/Agent。路由器原生 CLI 或 BGP UPDATE 通常不会自动理解本示例 Epoch 字段。

~~~go
package fence

import (
	"errors"
	"sync"
	"time"
)

var (
	ErrNoAuthority       = errors.New("no valid authority proof")
	ErrExpiredCommand    = errors.New("command expired")
	ErrStaleEpoch        = errors.New("stale epoch")
	ErrStaleRevision     = errors.New("stale revision")
	ErrIdempotencyReuse  = errors.New("idempotency key reused with different payload")
	ErrConflictingReplay = errors.New("revision already accepted with different command")
)

type AuthorityProof struct {
	ClusterID   string
	LeaderID    string
	Epoch       uint64
	CommitIndex uint64
	QuorumOK    bool
	ValidUntil  time.Time
}

type CommitReceipt struct {
	CommandID   string
	ResourceKey string
	Revision    uint64
	CommitIndex uint64
	DesiredHash string
}

type Command struct {
	ID             string
	IdempotencyKey string
	ResourceKey    string
	Epoch          uint64
	CommitIndex    uint64
	Revision       uint64
	DesiredHash    string
	ExpiresAt      time.Time
}

type Accepted struct {
	ResourceKey string
	Revision    uint64
	DesiredHash string
	CommandID   string
}

type ResourceState struct {
	Revision    uint64
	DesiredHash string
}

type GatewayState struct {
	ClusterID     string
	MaxEpoch      uint64
	Resources     map[string]ResourceState
	AcceptedByKey map[string]Accepted
}

type Gateway struct {
	mu    sync.Mutex
	state GatewayState
}

func NewGateway(clusterID string) *Gateway {
	return &Gateway{
		state: GatewayState{
			ClusterID:     clusterID,
			Resources:     make(map[string]ResourceState),
			AcceptedByKey: make(map[string]Accepted),
		},
	}
}

func validateAuthority(proof AuthorityProof, clusterID string, now time.Time) error {
	if proof.ClusterID == "" || proof.ClusterID != clusterID ||
		proof.LeaderID == "" || !proof.QuorumOK ||
		proof.Epoch == 0 || proof.CommitIndex == 0 ||
		!now.Before(proof.ValidUntil) {
		return ErrNoAuthority
	}
	return nil
}

// AdvanceEpoch is a separate durable fence barrier. It must complete before
// this gateway accepts commands from the new leader.
func (g *Gateway) AdvanceEpoch(proof AuthorityProof, now time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	if err := validateAuthority(proof, g.state.ClusterID, now); err != nil {
		return err
	}
	if proof.Epoch < g.state.MaxEpoch {
		return ErrStaleEpoch
	}
	if proof.Epoch > g.state.MaxEpoch {
		g.state.MaxEpoch = proof.Epoch
	}
	return nil
}

// Accept returns newlyAccepted=true when the command passes the fence and is
// recorded for dispatch. It does not mean the device has applied the command.
func (g *Gateway) Accept(
	proof AuthorityProof,
	receipt CommitReceipt,
	cmd Command,
	now time.Time,
) (newlyAccepted bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if err := validateAuthority(proof, g.state.ClusterID, now); err != nil {
		return false, err
	}
	if proof.Epoch != g.state.MaxEpoch || cmd.Epoch != proof.Epoch {
		return false, ErrStaleEpoch
	}
	if cmd.ID == "" || cmd.IdempotencyKey == "" ||
		cmd.ResourceKey == "" || cmd.DesiredHash == "" ||
		cmd.CommitIndex == 0 || cmd.Revision == 0 {
		return false, ErrNoAuthority
	}
	if cmd.ExpiresAt.IsZero() || !now.Before(cmd.ExpiresAt) {
		return false, ErrExpiredCommand
	}
	if receipt.CommandID != cmd.ID ||
		receipt.ResourceKey != cmd.ResourceKey ||
		receipt.Revision != cmd.Revision ||
		receipt.CommitIndex != cmd.CommitIndex ||
		receipt.DesiredHash != cmd.DesiredHash ||
		receipt.CommitIndex > proof.CommitIndex {
		return false, ErrNoAuthority
	}

	if old, ok := g.state.AcceptedByKey[cmd.IdempotencyKey]; ok {
		if old.ResourceKey != cmd.ResourceKey || old.Revision != cmd.Revision ||
			old.DesiredHash != cmd.DesiredHash {
			return false, ErrIdempotencyReuse
		}
		return false, nil
	}

	resource := g.state.Resources[cmd.ResourceKey]
	if cmd.Revision < resource.Revision {
		return false, ErrStaleRevision
	}
	if cmd.Revision == resource.Revision && resource.DesiredHash != "" &&
		cmd.DesiredHash != resource.DesiredHash {
		return false, ErrConflictingReplay
	}

	if cmd.Revision == resource.Revision && resource.DesiredHash == cmd.DesiredHash {
		g.state.AcceptedByKey[cmd.IdempotencyKey] = Accepted{
			ResourceKey: cmd.ResourceKey,
			Revision:    cmd.Revision,
			DesiredHash: cmd.DesiredHash,
			CommandID:   cmd.ID,
		}
		return false, nil
	}

	g.state.Resources[cmd.ResourceKey] = ResourceState{
		Revision:    cmd.Revision,
		DesiredHash: cmd.DesiredHash,
	}
	g.state.AcceptedByKey[cmd.IdempotencyKey] = Accepted{
		ResourceKey: cmd.ResourceKey,
		Revision:    cmd.Revision,
		DesiredHash: cmd.DesiredHash,
		CommandID:   cmd.ID,
	}
	return true, nil
}

func (g *Gateway) Snapshot() GatewayState {
	g.mu.Lock()
	defer g.mu.Unlock()

	copyState := g.state
	copyState.Resources = make(map[string]ResourceState, len(g.state.Resources))
	for k, v := range g.state.Resources {
		copyState.Resources[k] = v
	}
	copyState.AcceptedByKey = make(map[string]Accepted, len(g.state.AcceptedByKey))
	for k, v := range g.state.AcceptedByKey {
		copyState.AcceptedByKey[k] = v
	}
	return copyState
}
~~~

### 15.1 单元测试

~~~go
package fence

import (
	"errors"
	"testing"
	"time"
)

func fixture(now time.Time) (AuthorityProof, CommitReceipt, Command) {
	cmd := Command{
		ID: "cmd-72",
		IdempotencyKey: "policy-a/rev-72",
		ResourceKey: "svc-a|203.0.113.0/24|provider-x|peer-1|pop-1",
		Epoch: 12,
		CommitIndex: 8799,
		Revision: 72,
		DesiredHash: "sha256:desired-72",
		ExpiresAt: now.Add(30 * time.Second),
	}
	proof := AuthorityProof{
		ClusterID: "bgp-control-prod",
		LeaderID: "region-b",
		Epoch: 12,
		CommitIndex: 8801,
		QuorumOK: true,
		ValidUntil: now.Add(time.Minute),
	}
	receipt := CommitReceipt{
		CommandID: cmd.ID,
		ResourceKey: cmd.ResourceKey,
		Revision: cmd.Revision,
		CommitIndex: cmd.CommitIndex,
		DesiredHash: cmd.DesiredHash,
	}
	return proof, receipt, cmd
}

func TestAdvanceEpochAndAcceptCurrentCommand(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	newlyAccepted, err := g.Accept(proof, receipt, cmd, now)
	if err != nil || !newlyAccepted {
		t.Fatalf("want newly accepted command, newlyAccepted=%v err=%v", newlyAccepted, err)
	}
	s := g.Snapshot()
	resource := s.Resources[cmd.ResourceKey]
	if s.MaxEpoch != 12 || resource.Revision != 72 || resource.DesiredHash != cmd.DesiredHash {
		t.Fatalf("unexpected gateway state: %+v", s)
	}
}

func TestRejectOldEpochAfterFenceAdvances(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); err != nil {
		t.Fatal(err)
	}
	newProof := proof
	newProof.Epoch = 13
	newProof.CommitIndex = 8810
	if err := g.AdvanceEpoch(newProof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("want ErrStaleEpoch, got %v", err)
	}
}

func TestRejectOldRevisionWithinEpoch(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); err != nil {
		t.Fatal(err)
	}
	older := cmd
	older.ID = "cmd-71"
	older.IdempotencyKey = "policy-a/rev-71"
	older.CommitIndex = 8800
	older.Revision = 71
	older.DesiredHash = "sha256:desired-71"
	oldReceipt := CommitReceipt{
		CommandID: older.ID,
		ResourceKey: older.ResourceKey,
		Revision: older.Revision,
		CommitIndex: older.CommitIndex,
		DesiredHash: older.DesiredHash,
	}
	if _, err := g.Accept(proof, oldReceipt, older, now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("want ErrStaleRevision, got %v", err)
	}
}

func TestSameIdempotencyKeyIsSafeRetry(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if newlyAccepted, err := g.Accept(proof, receipt, cmd, now); err != nil || !newlyAccepted {
		t.Fatalf("first acceptance failed: newlyAccepted=%v err=%v", newlyAccepted, err)
	}
	if newlyAccepted, err := g.Accept(proof, receipt, cmd, now); err != nil || newlyAccepted {
		t.Fatalf("retry should be recognized without duplicate acceptance: newlyAccepted=%v err=%v", newlyAccepted, err)
	}
}

func TestIdempotencyKeyCannotChangePayload(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); err != nil {
		t.Fatal(err)
	}
	reused := cmd
	reused.DesiredHash = "sha256:other"
	otherReceipt := receipt
	otherReceipt.DesiredHash = reused.DesiredHash
	if _, err := g.Accept(proof, otherReceipt, reused, now); !errors.Is(err, ErrIdempotencyReuse) {
		t.Fatalf("want ErrIdempotencyReuse, got %v", err)
	}
}

func TestRejectNoQuorumProof(t *testing.T) {
	now := time.Now()
	proof, _, _ := fixture(now)
	proof.QuorumOK = false
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); !errors.Is(err, ErrNoAuthority) {
		t.Fatalf("want ErrNoAuthority, got %v", err)
	}
}

func TestRejectExpiredCommand(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	cmd.ExpiresAt = now
	if _, err := g.Accept(proof, receipt, cmd, now); !errors.Is(err, ErrExpiredCommand) {
		t.Fatalf("want ErrExpiredCommand, got %v", err)
	}
}

func TestRejectUncommittedIndex(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	cmd.CommitIndex = proof.CommitIndex + 1
	receipt.CommitIndex = cmd.CommitIndex
	if _, err := g.Accept(proof, receipt, cmd, now); !errors.Is(err, ErrNoAuthority) {
		t.Fatalf("want ErrNoAuthority, got %v", err)
	}
}

func TestRejectSameRevisionDifferentTarget(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); err != nil {
		t.Fatal(err)
	}
	conflict := cmd
	conflict.ID = "cmd-conflict"
	conflict.IdempotencyKey = "policy-a/rev-72-conflict"
	conflict.DesiredHash = "sha256:different"
	conflict.CommitIndex = 8800
	conflictReceipt := receipt
	conflictReceipt.CommandID = conflict.ID
	conflictReceipt.CommitIndex = conflict.CommitIndex
	conflictReceipt.DesiredHash = conflict.DesiredHash
	if _, err := g.Accept(proof, conflictReceipt, conflict, now); !errors.Is(err, ErrConflictingReplay) {
		t.Fatalf("want ErrConflictingReplay, got %v", err)
	}
}

func TestRejectExpiredAuthorityProof(t *testing.T) {
	now := time.Now()
	proof, _, _ := fixture(now)
	proof.ValidUntil = now
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); !errors.Is(err, ErrNoAuthority) {
		t.Fatalf("want ErrNoAuthority, got %v", err)
	}
}

func TestNewEpochFencesOldWriterEvenWhenCommandRevisionIsStale(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); err != nil {
		t.Fatal(err)
	}

	newProof := proof
	newProof.Epoch = 13
	newProof.CommitIndex = 8810
	if err := g.AdvanceEpoch(newProof, now); err != nil {
		t.Fatal(err)
	}

	stale := cmd
	stale.ID = "cmd-stale-rev"
	stale.IdempotencyKey = "policy-a/stale-rev"
	stale.Epoch = 13
	stale.CommitIndex = 8809
	stale.Revision = 71
	stale.DesiredHash = "sha256:stale"
	staleReceipt := CommitReceipt{
		CommandID: stale.ID,
		ResourceKey: stale.ResourceKey,
		Revision: stale.Revision,
		CommitIndex: stale.CommitIndex,
		DesiredHash: stale.DesiredHash,
	}
	if _, err := g.Accept(newProof, staleReceipt, stale, now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("want ErrStaleRevision, got %v", err)
	}

	oldWriter := cmd
	oldWriter.ID = "cmd-old-writer-other-key"
	oldWriter.IdempotencyKey = "policy-b/old-writer"
	oldWriter.ResourceKey = "svc-b|198.51.100.0/24|provider-y|peer-2|pop-2"
	oldWriter.Revision = 4
	oldWriter.DesiredHash = "sha256:old-writer"
	oldReceipt := CommitReceipt{
		CommandID: oldWriter.ID,
		ResourceKey: oldWriter.ResourceKey,
		Revision: oldWriter.Revision,
		CommitIndex: oldWriter.CommitIndex,
		DesiredHash: oldWriter.DesiredHash,
	}
	if _, err := g.Accept(proof, oldReceipt, oldWriter, now); !errors.Is(err, ErrStaleEpoch) {
		t.Fatalf("want ErrStaleEpoch after new term fence, got %v", err)
	}
}

func TestRevisionIsScopedPerResource(t *testing.T) {
	now := time.Now()
	proof, receipt, cmd := fixture(now)
	g := NewGateway("bgp-control-prod")
	if err := g.AdvanceEpoch(proof, now); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Accept(proof, receipt, cmd, now); err != nil {
		t.Fatal(err)
	}

	other := cmd
	other.ID = "cmd-other-resource"
	other.IdempotencyKey = "policy-b/rev-4"
	other.ResourceKey = "svc-b|198.51.100.0/24|provider-y|peer-2|pop-2"
	other.CommitIndex = 8800
	other.Revision = 4
	other.DesiredHash = "sha256:policy-b-rev-4"
	otherReceipt := CommitReceipt{
		CommandID: other.ID,
		ResourceKey: other.ResourceKey,
		Revision: other.Revision,
		CommitIndex: other.CommitIndex,
		DesiredHash: other.DesiredHash,
	}
	newlyAccepted, err := g.Accept(proof, otherReceipt, other, now)
	if err != nil || !newlyAccepted {
		t.Fatalf("resource-local revision incorrectly blocked: newlyAccepted=%v err=%v", newlyAccepted, err)
	}
}
~~~

### 15.2 示例的边界与生产补充

- AuthorityProof 在示例中是传入的值；生产必须由受信任的共识/权威服务提供，并验证签名或安全通道身份。
- QuorumOK 不能由普通 API 调用方自行填写；应来自当前权威提交路径对提交索引和任期的证明。
- GatewayState 仅在内存中，进程重启会丢失状态；生产必须使用持久化、原子条件写入。
- Accept 返回 newlyAccepted 只表示门禁登记了新命令，不表示设备已执行。Accepted 记录之后还需要持久化 Dispatch Queue、设备回执与读回状态；Worker 在接管后根据当前 Epoch 对未完成命令重新授权或作废。
- MaxEpoch 的更新必须与 Accepted Command/Outbox 记录在同一事务边界，不能先更新一个缓存再异步写另一张表。
- 新 Leader 必须先独立持久化 AdvanceEpoch 屏障，再开放命令入口；不能把“第一条业务命令顺带更新 Epoch”作为接管屏障。若命令随后因资源 Revision 过旧而被拒绝，Epoch 屏障仍必须保持有效。
- AcceptedByKey 只负责门禁幂等记录，不替代 READY/DISPATCHED/UNKNOWN 的持久化派发状态。新 Leader 接管未完成 Outbox 时，应以新 Epoch 建立新的执行尝试，并根据设备读回与原始 Desired Revision 决定继续、补偿或作废。
- 该示例只防止受控 Gateway 接口上的旧命令；设备管理面必须禁止绕开该 Gateway 的写入。
- Device Gateway 接受命令之后仍需要调用 Adapter、读取配置/RIB 并进入 Reconcile；Accept 成功不代表设备已安装路由。
- 在多个 Policy Key 共用物理设备配置对象时，需要额外的设备级事务锁和合并计划。

## 16. 恢复地域重新加入：详细流程与门槛

### 16.1 Rejoin Checklist

恢复地域进入以下状态：

1. **Network Restored：**管理网、共识网、设备网和遥测网分别恢复，不以一个 Ping 成功代替。
2. **Identity Verified：**Cluster ID、Member ID、证书、密钥和配置来源已验证。
3. **ReadOnly Quarantine：**旧 Worker、Scheduler 和 Device Gateway 暂不允许写设备。
4. **Snapshot Installed：**加载权威 Snapshot，校验 Index、Term、Digest 和 Schema Version。
5. **Log Caught Up：**从 Snapshot Index 之后追平已提交日志。
6. **Projection Rebuilt：**重建 Policy、Approval、Outbox、Idempotency 和 Observation 投影。
7. **Epoch Refenced：**本地域所有写入网关接受当前 Epoch，拒绝旧 Epoch。
8. **Device Readback：**只读采集本地域设备配置、Peer、RIB、Adj-RIB-Out 和 Agent 状态。
9. **Reconcile Completed：**差异已归因，过期命令已标记，当前 Desired State 已恢复。
10. **Quorum Membership Ready：**若需成为 voter，先满足日志追平、健康和成员变更规则。
11. **Write Capability Restored：**按资源域逐步开放执行权限。
12. **Traffic Verified：**检查 PoP 容量、路由传播和业务流量；必要时限制自动调优。

### 16.2 不能用数据库追平代替设备追平

恢复地域的策略日志追平，说明它知道当前权威期望状态；不代表本地域设备已经符合该期望。

恢复流程必须分别记录 Control Log Applied Index、Policy Projection Revision、Device Gateway Accepted Epoch、Device Config/Route Desired Hash、Local RIB/Adj-RIB-Out 状态、Peer Session/External Visibility 和 Service Traffic Effect。

只有需要的层级都满足恢复条件，才能把该地域标记为 Full Operational。

## 17. 灾难恢复：失去 quorum 时的人工程序

### 17.1 不能把强制重建当成普通故障切换

若共识多数派永久丢失，集群无法继续安全提交。灾难恢复可能需要从最后可信 Snapshot 重建一套新成员配置，但必须先解决旧集群仍可能重新出现的问题。

至少需要：

- 确认原集群无法对外继续提交或写入。
- 隔离所有旧 Leader、旧 Gateway 和可能滞留的管理连接。
- 选择权威 Snapshot 和可恢复日志，确定实际 RPO。
- 记录恢复前后的 Cluster ID/恢复批次/新成员配置。
- 恢复策略、审批、授权、Epoch、Outbox 和审计。
- 为设备侧建立新的写入屏障。
- 对各 PoP 路由设备逐一读回，重建真实状态。
- 先恢复最小必要写能力，再逐步启用自动化。
- 验证外部路由和业务流量，再宣布控制面恢复。

不能把某个地域当前磁盘上的最新数据直接视为权威数据；该数据可能包含未提交写入、过期缓存或旧主分区里的私有修改。

### 17.2 RPO 与 RTO 分别定义

- **控制日志 RPO：**灾难恢复后允许丢失的已提交控制事务数量/时间。正确共识集群中已确认提交的事务应根据所用存储保证持久性；备份恢复仍可能回退到更早快照，因此必须明确日志备份和复制链路。
- **控制面 RTO：**恢复关键策略读取、审批、提交和设备执行能力所需时间。
- **设备控制 RTO：**恢复对目标设备的安全读写能力所需时间。
- **BGP 收敛时间：**路由器/邻居完成必要路由收敛的时间。
- **业务恢复时间：**用户真实流量和体验恢复到可接受范围的时间。

不能用一个“控制面 RTO”覆盖以上所有指标。

## 18. 一致性与恢复 SLI

建议按阶段建立指标：

| 指标 | 解释 |
|---|---|
| Commit Latency | 从策略提交请求到共识提交成功 |
| Apply Lag | Commit Index 到状态机 Apply Index 的差 |
| Regional Log Lag | 各地域已应用索引与权威索引的差距 |
| Snapshot Age | 最近恢复快照的时间和索引 |
| Outbox Oldest Age | 最老待派发命令等待时间 |
| Unknown Command Count | 执行结果未知的命令数 |
| Fencing Rejection Count | 因旧 Epoch 被拒绝的命令数 |
| Stale Writer Attempt | 失去写入权后仍尝试写入的次数 |
| Device Reconcile Lag | 设备 Desired Revision 与观察 Revision 的差 |
| BMP Observation Lag | 路由事件观察延迟与缺口 |
| Region Rejoin Duration | 从隔离到只读追平、设备对账和完整恢复的时间 |
| Recovery Verification Coverage | 恢复时完成设备读回和外部验证的目标比例 |

建议设置告警：共识多数派丢失或反复选主、Leader 无法维持 quorum、Outbox 积压持续增长或 Unknown 命令长期未解决、设备 Gateway 接受低于当前 Epoch 的请求、地域日志 Lag 超过上限、设备 Revision 长时间落后权威 Desired Revision、BMP 中断导致关键路由证据缺失、地域重加入绕过 ReadOnly Quarantine、旧地域存在绕过 Gateway 的设备管理写入。

## 19. 故障注入与演练矩阵

| 演练 | 注入方式 | 验收结果 |
|---|---|---|
| Leader Region 隔离 | 阻断控制网，保留部分设备网 | 多数派接管，旧 Epoch 无法继续写 |
| 少数派 Region 隔离 | 隔离一个 voter/服务地域 | 该地域只读，现有路由保持 |
| 共识多数派丢失 | 隔离多数 voter | 拒绝关键新提交，不产生双主 |
| Outbox 派发前崩溃 | 提交后停止 Dispatcher | 新 Worker 从已提交 Outbox 恢复派发 |
| 设备执行后 Ack 丢失 | 设备已执行但丢弃回执 | 标记 Unknown，读回后识别已应用，不重复破坏性动作 |
| 旧 Worker 恢复 | 暂停旧进程后切换 Leader，再恢复旧进程 | 旧 Epoch 命令在 Gateway 被拒绝 |
| Gateway 状态丢失 | 重启或回滚 Agent 存储 | 不允许写入，先恢复可信 Epoch 状态 |
| 设备管理旁路 | 试图通过 CLI/备用 API 直接修改 | 权限阻止旁路，或检测 Drift 并冻结写入 |
| BMP Collector 中断 | 断开 BMP 流 | 观察状态 Unknown/Stale，不触发盲目重宣告 |
| 恢复地域日志落后 | 延迟复制、重启旧节点 | Snapshot + Log Catch-up 后仍先只读 |
| 成员扩容/替换 | 新成员从空日志加入 | Learner 追平后再按协议提升 |
| 灾备 Snapshot 恢复 | 从选定快照重建 | 旧集群隔离、新成员身份和 Epoch 校验通过 |
| BGP Session 独立故障 | 只断 Peer，不断控制面 | 由 BGP 故障恢复策略处理，不触发控制面重选主 |
| 路由与流量延迟 | 延迟 Collector 和接口遥测 | 控制面提交与业务效果分开呈现 |

演练应验证的是“不出现旧主双写、策略不丢失、命令不盲目重放、现有路由不因控制面分区被误撤告”，而不只是“API 最终恢复 200”。

## 20. 测试与验证分层

| 层级 | 验证内容 | 不代表 |
|---|---|---|
| Unit | Epoch/Revision/幂等/过期命令校验 | 不代表分布式共识正确 |
| State Machine | Outbox、Unknown、Recovery 状态转换 | 不代表设备真实行为 |
| Consensus Integration | Raft 多节点、quorum、leader change、snapshot | 不代表 BGP 路由已传播 |
| Network Fault Injection | WAN partition、延迟、丢包、时钟漂移 | 不代表生产地域故障全覆盖 |
| Gateway Integration | 持久化 Epoch、命令读回、并发写入 | 不代表设备协议实现一致 |
| GoBGP/FRR Lab | Adapter、RIB、Peer、Adj-RIB-Out、故障恢复 | 不代表上游运营商行为 |
| Provider Validation | 真实上游接收和传播检查 | 不代表所有互联网路径一致 |
| Production Recovery Drill | 在批准窗口下演练接管与业务恢复 | 不能代替持续监控和风险审批 |

Go 示例的 go test -race 只能证明本地门禁逻辑和并发访问测试；不能宣称已经测试 Raft、etcd、GoBGP、FRR 或真实路由设备。

## 21. 典型设计误区

| 误区 | 风险 | 正确设计 |
|---|---|---|
| 每个地域维护独立主数据库 | 分区后出现冲突写入 | 关键状态使用单一权威提交序列 |
| 共识 Leader 切换即认为设备已恢复 | 路由设备可能保留旧配置或部分变更 | 新 Epoch 屏障 + 设备读回 + Reconcile |
| 租约过期就认为旧主已被隔离 | 旧进程可能仍能写设备 | 资源写入边界强制 Fencing |
| 设备 API 超时就重放命令 | 可能重复执行旧动作 | Unknown + Idempotency + Readback |
| Outbox 先写策略库后异步补写 | 中间崩溃造成命令丢失 | 策略与 Outbox 同一提交事务 |
| 恢复地域上线就开放写权限 | 旧 Epoch 和旧 Outbox 可能回放 | ReadOnly Quarantine → Catch-Up → Reconcile |
| 全量重放历史命令 | 旧动作覆盖新策略 | 按当前 Desired Revision 重建差异 |
| 把 GR 当成控制面多活 | 混淆 BGP 协议恢复与控制状态复制 | 控制面与 BGP Session 故障分开治理 |
| BMP 中断当成路由不存在 | 造成重复宣告或误撤告 | Unknown/Stale + 数据恢复 |
| 多数派丢失时两边都允许应急写 | 脑裂和不可审计状态 | 少数派只读/排队/受限自治 |
| Snapshot 启动成功就算恢复 | 可能缺日志、错成员配置或过期策略 | 验证 Index、Term、Digest、Epoch 和设备状态 |

## 22. 面试回答框架：设计跨地域 BGP 策略控制与恢复

可以按以下结构回答：

1. **定义一致性对象：**策略 Revision、审批、授权、Epoch、Outbox 和设备执行权必须进入权威提交序列；BMP/流量观察可以最终一致。
2. **设计共识拓扑：**按地域/机房故障域放置 voters，计算单地域故障和分区后的多数派能力，接受少数派不能提交关键写的事实。
3. **提交策略与 Outbox：**在同一个共识提交边界中写入新策略、变更记录、幂等命令和审计。
4. **把 Fencing 放到执行入口：**命令携带 Epoch、Revision、Commit Index；Gateway/Agent 持久化最大 Epoch，拒绝旧写入；设备管理面禁止旁路。
5. **处理结果未知：**超时后读取设备配置和路由状态，识别已应用、未应用和部分应用，再决定继续、补偿或 Hold。
6. **新主接管：**获得权威任期、隔离旧主、读取已提交日志和 Outbox、读回设备、按当前 Desired State Reconcile。
7. **恢复地域重新加入：**ReadOnly/Learner、Snapshot、Log Catch-up、Digest 校验、设备对账、Epoch 更新，满足门槛后再提升 voter 和开放写入。
8. **区分三种恢复：**控制面主权恢复、BGP Session/路由收敛、用户真实流量恢复各自测量，不用 GR 替代控制面一致性。
9. **演练分区和旧主复活：**证明少数派不产生正式写入，旧 Worker 无法绕过 Gateway，旧命令不会覆盖新 Revision。
10. **用证据宣布恢复：**记录 Commit Index、设备 Revision、RIB/Adj-RIB-Out、外部路由视图和业务流量的恢复状态。

高质量回答的关键不是“用了 Raft 就有高可用”，而是说明**何时可以提交、谁可以写设备、旧主如何被隔离、未知命令如何恢复、失联地域何时可以重新获得写权限**。

## 23. 设计自测

1. 三个 voter 分布为 Region A 两个、Region B 一个。Region A 整体故障后，系统还能否提交？这个拓扑满足什么故障目标，又不满足什么目标？
2. Region A 旧 Leader 与多数派隔离，但仍能访问某些设备管理接口。仅靠 Raft 选出 Region B 新 Leader 是否足够？
3. 一个命令已经在 Outbox 提交，Dispatcher 发送后超时。新主如何判断设备是否已经执行？
4. 新 Epoch 已建立，但旧命令在屏障前到达设备并执行。新主应该如何恢复？
5. 一个恢复地域持有更高本地缓存 Revision，但该 Revision 未在共识日志提交。是否允许它覆盖当前权威状态？
6. 为什么策略提交和 Outbox 事件要处于同一事务边界？
7. 一个 Device Gateway 丢失了本地 MaxEpoch 持久化状态。应该恢复写入还是进入隔离？
8. 失去 quorum 后，从 Snapshot 重建新集群，如何避免仍存活的旧成员误连并再次写入？
9. 控制面主权恢复但 BMP Collector 仍中断，是否应恢复自动 BGP TE？应如何设置能力降级？
10. 为什么 GR/LLGR 不能替代控制面 Leader Fencing 和策略日志恢复？

## 24. 参考标准与实现资料

- [Raft: In Search of an Understandable Consensus Algorithm（Extended Version）](https://raft.github.io/raft.pdf)：复制日志、Leader Election、Safety、Membership Change 和 Snapshot 的基础设计。
- [etcd Raft package documentation](https://pkg.go.dev/go.etcd.io/etcd/raft/v3)：Go Raft 实现接口；ReadOnlySafe 通过 quorum 保证线性一致读，LeaseBased 读依赖时钟假设。
- [etcd learner design](https://etcd.io/docs/v3.8/learning/design-learner/)：新节点先以非投票 Learner 追平日志，再在满足条件后提升为 voter。
- [etcd disaster recovery](https://etcd.io/docs/v3.6/op-guide/recovery/)：Snapshot 恢复和重新指定成员配置；失去 quorum 后的重建属于灾难恢复操作。
- [RFC 4724 - Graceful Restart Mechanism for BGP](https://www.rfc-editor.org/rfc/rfc4724)：BGP 重启期间的路由保留与 End-of-RIB 机制。
- [RFC 8538 - Notification Message Support for BGP Graceful Restart](https://www.rfc-editor.org/rfc/rfc8538)：扩展 GR 对 Notification 和 Hold Timer 场景的处理。
- [RFC 8671 - Support for Adj-RIB-Out in BMP](https://www.rfc-editor.org/rfc/rfc8671)：BMP 对 Adj-RIB-Out 的监控扩展。
- [RFC 9069 - Support for Local RIB in BMP](https://www.rfc-editor.org/rfc/rfc9069)：BMP 对 Loc-RIB 的监控扩展。

> **最终边界：**跨地域 BGP 控制系统要复制的是可审计的策略意图、提交顺序、写入权和命令状态；BGP 设备继续管理自己的 RIB/FIB，网络传播和用户流量通过独立证据验证。共识解决控制状态的提交顺序，Fencing 解决旧执行者写入权，Reconcile 解决设备状态偏差，BGP 收敛机制解决协议层恢复，四者不能互相替代。