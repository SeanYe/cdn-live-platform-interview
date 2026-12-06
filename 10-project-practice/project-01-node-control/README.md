# 项目一：Go CDN 节点管理与监控模拟

> 状态：P0–P3 工程实现已交付：节点注册/查询、心跳与生命周期状态机、配置快照/灰度、Prometheus 指标、仪表盘配置、故障注入脚本和实验报告模板。三类多进程故障实验仍需在实际运行环境执行并填写结果；未将脚本或自动化测试冒充为已完成演练。

## 1. 项目目标

构建一个本地可运行的控制服务和多个模拟 Agent，完成以下闭环：

1. Agent 注册并获得节点身份。
2. Agent 定期发送心跳和运行摘要。
3. 控制服务根据心跳超时推进节点状态机。
4. 控制服务发布带版本的配置快照。
5. Agent 拉取、校验、应用配置并回报实际应用版本。
6. 运维 API 和指标能够查询节点状态、配置版本及失败原因。

项目验证控制面与数据面职责分离、节点生命周期、配置版本治理和可观测性。它不是生产 CDN 控制平台，不承诺真实边缘节点规模或跨地域高可用。

## 2. 技术约束与最小技术栈

建议第一版采用可替换、易运行的最小依赖：

| 层次 | 选择 | 用途 |
|---|---|---|
| 语言 | Go | Control Service 与 Agent |
| HTTP | 标准库 net/http | REST API 与 Agent 通信 |
| 持久化 | SQLite（开发阶段） | 节点、状态事件、配置和应用记录 |
| 配置格式 | JSON | 配置快照与 API 契约 |
| 指标 | Prometheus exposition format | 服务和 Agent 指标 |
| 日志 | slog | 结构化日志 |
| 测试 | testing + httptest | 状态机、API、并发和故障路径 |
| 本地编排 | Docker Compose（可选） | 控制服务与多个 Agent |

第一阶段不引入 Kubernetes、Kafka、Redis、服务网格或复杂微服务。后续只有在实验目标确实需要时才增加依赖。

## 3. 系统边界与组件职责

```mermaid
flowchart LR
  subgraph Control["Control Service"]
    API["HTTP API"]
    Registry["Node Registry"]
    State["Lifecycle State Machine"]
    Config["Config Publisher"]
    Store["Repository"]
    Metrics["Metrics / Logs"]
    API --> Registry
    API --> Config
    Registry --> State
    Registry --> Store
    State --> Store
    Config --> Store
  end
  subgraph Agents["模拟 Edge Agents"]
    A1["Agent A"]
    A2["Agent B"]
    A3["Agent C"]
  end
  A1 -->|"register / heartbeat / report"| API
  A2 -->|"register / heartbeat / report"| API
  A3 -->|"register / heartbeat / report"| API
  API -->|"config pull"| A1
  API -->|"config pull"| A2
  API -->|"config pull"| A3
```

### Control Service

- 校验节点身份和请求参数。
- 保存节点元数据、最后心跳时间和状态。
- 运行状态转换规则。
- 管理配置版本、灰度范围和回滚目标。
- 提供只读查询 API、健康检查和 Prometheus 指标。
- 不进入真实用户请求的数据面路径。

### Agent

- 使用稳定的 node_id 标识自身。
- 启动后注册，周期性发送心跳。
- 心跳携带 agent_version、能力摘要、配置应用版本和运行状态。
- 按控制服务返回的期望版本拉取配置。
- 校验配置后原子替换本地配置快照。
- 仅在实际应用后回报 applied_version。
- 支持停止、重启、网络延迟和请求重复等实验控制。

### Repository

封装数据库访问和事务，不允许 Handler 直接拼接 SQL。状态变更、事件记录和版本推进应在同一事务内完成。

SQLite 工程约束：启用外键约束；开发环境可启用 WAL，并设置有界的 busy timeout。所有数据库操作使用请求/任务 Context 和明确的超时；事务保持短小，不在事务中执行网络调用或配置下载。SQLite 同一时刻仍只有一个写事务，不把 WAL 误解为多写者并行；本地实验限定单机本地磁盘，不把 SQLite 文件放到多实例共享网络文件系统上。集成测试应覆盖写冲突、超时和事务回滚。

## 4. 核心数据模型

### Node

| 字段 | 类型/语义 | 约束 |
|---|---|---|
| node_id | string | 主键，稳定且不可复用 |
| region | string | 必填 |
| isp | string | 可未知 |
| agent_version | string | 版本信息 |
| agent_session_id | string | 服务端签发的当前 Agent 会话标识；每次新的进程注册会话轮换 |
| last_heartbeat_sequence | int64 | 当前会话最后接受的心跳序号；会话切换时重置 |
| lifecycle_state | enum | Online/Suspect/Offline/Recovering |
| last_heartbeat_at | timestamp | 服务端接收时间 |
| recovery_healthy_since | timestamp, nullable | Recovering 阶段连续健康窗口的起点；离开 Recovering 或健康窗口中断时清空 |
| registered_at | timestamp | 注册时间 |
| desired_config_version | int64 | 控制面期望版本 |
| applied_config_version | int64 | Agent 实际应用版本 |
| updated_at | timestamp | 服务端更新时间 |

### NodeEvent

记录状态转换和关键管理动作：
- event_id：唯一事件 ID。
- node_id：节点 ID。
- event_type：Registered、HeartbeatAccepted、StateChanged、ConfigApplied 等。
- from_state / to_state：状态转换前后值。
- observed_at：服务端记录时间。
- reason：有限枚举。需要补充排障细节时放入受控 metadata，不使用自由文本作为指标标签。
- metadata：经过约束的 JSON 扩展信息。

事件日志用于审计与排查，不作为唯一实时状态读取来源。事件 reason 应采用有限枚举；metadata 必须限制字段、长度和敏感信息。

### ConfigRollout

- rollout_id：唯一灰度批次 ID。
- config_version：本批次发布的不可变配置版本。
- target_nodes：启动批次时冻结的目标节点集合，便于复现实验和准确统计进度。
- status：Draft、Running、Paused、Completed、Failed、Cancelled。
- created_at、started_at、finished_at：服务端时间。

配置快照与发布批次分离：同一快照可被不同批次引用；节点应用结果按 node_id + config_version 聚合，单次重试可另记 attempt，不覆盖审计历史。

### ConfigSnapshot

- version：单调递增的配置版本。
- schema_version：配置结构版本。
- content：不可变 JSON 快照。
- checksum：内容摘要。
- created_at、created_by、description。
- status：Draft、Validated、Published。已发布快照不可变；回滚不修改历史快照状态，而是创建一个新的版本。

### ConfigApplication

- node_id、config_version。
- status：Pending、Applied、Rejected，表示该节点对该版本的当前汇总结果。
- applied_at、error_code、error_message。
- 唯一约束：同一 node_id + config_version 只有一条汇总记录。

### ConfigApplicationAttempt

- attempt_id：由 Agent 为一次应用尝试生成的唯一 ID，用于请求幂等。
- node_id、config_version、status、started_at、finished_at。
- error_code、受长度限制且脱敏的 error_message。
- 每次重试追加独立 attempt，不覆盖历史；重复提交相同 attempt_id 返回原结果。汇总记录与 attempt 记录在同一事务中更新。

## 5. 节点状态机

状态语义：

- **Online**：心跳在正常窗口内，节点可参与管理操作。
- **Suspect**：超过心跳宽限阈值，暂时认为可能失联；不立即认定永久离线。
- **Offline**：超过离线阈值，节点被控制面视为不可用。
- **Recovering**：离线节点重新注册/心跳后，正在通过连续健康窗口确认恢复。

建议转换：

```mermaid
stateDiagram-v2
  [*] --> Online: 注册成功
  Online --> Suspect: heartbeat age > T_suspect
  Suspect --> Online: 心跳恢复且 heartbeat age < T_offline
  Suspect --> Recovering: 心跳到达但 heartbeat age >= T_offline，health 非 unhealthy
  Suspect --> Offline: 扫描超时或迟到心跳 health=unhealthy
  Offline --> Recovering: 收到有效心跳
  Recovering --> Online: 连续健康窗口满足
  Recovering --> Offline: 再次超时或健康检查失败
```

实现约束：
- T_offline 必须大于 T_suspect；另定义 T_recover（连续健康窗口）和 T_recover_heartbeat_gap（恢复期间允许的最大心跳间隔），所有参数可配置并在启动时校验。
- 所有判定使用控制服务的接收时间，不信任 Agent 本地时钟作为超时依据。
- 只有当前 agent_session_id 且序号严格大于 last_heartbeat_sequence 的心跳才是有效心跳；重复/乱序/旧会话请求不得刷新心跳时间。Suspect 节点收到心跳时也要重新检查服务端接收时间：若已达到 T_offline，不能因为扫描器尚未执行就直接恢复 Online，而应按 health 状态进入 Recovering 或 Offline。
- 节点从 Offline 收到有效心跳时进入 Recovering；health.status 只允许 healthy、unhealthy、unknown。只有 healthy 的有效心跳才启动或延续 recovery_healthy_since；unknown 会中断连续健康窗口，unhealthy 使节点回到 Offline。若本次心跳与上次心跳的服务端接收间隔超过 T_recover_heartbeat_gap，则从本次 healthy 心跳重新开始窗口，不能沿用旧起点。满足 `now - recovery_healthy_since >= T_recover`，且最近心跳未超过 T_recover_heartbeat_gap，才转为 Online。
- 状态转换需要在数据库事务内进行，并记录 from/to/reason。
- 后台扫描器应分页处理，避免一次扫描锁住全部节点。
- 扫描器更新状态时，SQL 条件必须同时校验 node_id、观察到的 lifecycle_state 和活动时间 cutoff；活动时间优先取 `last_heartbeat_at`，当前 Session 尚无心跳时回退到该 Session 的 `registration_requests.created_at`，最后才回退到 `registered_at`。只有受影响行数为 1 才写入对应状态事件。这样既不会让重启后的新 Session 沿用节点历史首次注册时间，也不会让并发心跳被旧扫描结果覆盖。
- 心跳事务应原子更新序号、接收时间、恢复窗口字段和必要状态转换。与扫描器使用同一数据库事务/条件更新约束。
- 进程重启后从持久化状态、当前会话和 last_heartbeat_at 重新计算，不依赖内存定时器状态。

## 6. API 契约草案

所有接口使用 JSON；时间统一 RFC 3339 UTC；错误响应使用稳定 error_code，不将内部堆栈返回客户端。

### 身份认证与会话

- Agent API（注册、心跳、配置拉取、应用上报）使用预先配置的节点级 Bearer 凭证；`node_id` 只是资源标识，不是身份凭证。管理 API 使用独立的管理员凭证，不能复用 Agent 凭证。
- 凭证通过环境变量或本地 secret 文件注入，不提交到仓库、不写入日志；服务默认仅监听 loopback。需要跨主机访问时必须通过 TLS 传输，不把本地实验认证方案描述为生产级 PKI。
- 注册请求携带 `registration_id`（一次进程启动生成的 UUID）。相同 `registration_id` 的重试必须返回原注册结果，不得再次轮换会话；新的注册 ID 才创建新 `agent_session_id` 并使旧会话失效。服务端应保留注册幂等记录，确保迟到的旧注册重试不会重新激活旧会话。
- 成功注册后，服务端返回 `agent_session_id`。后续心跳必须携带该会话 ID；只有当前会话的心跳可推进序号和刷新 `last_heartbeat_at`。
- `sequence` 在单个会话内从 1 开始严格递增。服务端仅接受 `sequence > last_heartbeat_sequence`；重复或乱序请求返回稳定的 stale-heartbeat 错误，且不得刷新心跳时间。网络重试复用原序号；序号允许跳号，不要求连续。会话 ID 不匹配的请求不得改变节点状态。

当前规格为本地实验的最小身份边界，不代表生产环境的证书轮换、设备证明或完整密钥生命周期方案。

| 方法 | 路径 | 用途 |
|---|---|---|
| POST | /api/v1/nodes/register | 节点注册/重新注册 |
| POST | /api/v1/nodes/{node_id}/heartbeat | 心跳与运行摘要 |
| GET | /api/v1/nodes/{node_id} | 查询节点详情 |
| GET | /api/v1/nodes | 按状态/地域分页查询 |
| GET | /api/v1/nodes/{node_id}/config | 获取节点期望配置 |
| POST | /api/v1/nodes/{node_id}/config-applications | 上报配置应用结果 |
| POST | /api/v1/configs | 创建配置快照 |
| POST | /api/v1/configs/{version}/validate | 校验配置 |
| POST | /api/v1/configs/{version}/publish | 发布配置 |
| POST | /api/v1/configs/{version}/rollback | 回滚到已知有效快照（创建新版本及新 rollout） |
| GET | /api/v1/configs/{version}/applications | 查询应用进度 |
| GET | /api/v1/rollouts/{rollout_id} | 查询灰度批次状态与目标节点进度 |
| POST | /api/v1/rollouts/{rollout_id}/pause | 暂停尚未完成的灰度批次 |
| GET | /healthz | 进程存活 |
| GET | /readyz | 依赖就绪 |
| GET | /metrics | Prometheus 指标 |

### 注册响应示例

```json
{
  "node_id": "edge-001",
  "agent_session_id": "server-issued-session-id",
  "heartbeat_interval_seconds": 5
}
```

`registration_id` 由 Agent 在一次进程启动时生成；同一次注册的网络重试复用该 ID。新进程使用新的 ID，获得新的会话标识。

### 心跳请求示例

```json
{
  "agent_session_id": "server-issued-session-id",
  "agent_version": "0.1.0",
  "sequence": 42,
  "applied_config_version": 7,
  "health": {
    "status": "healthy",
    "cpu_utilization": 0.32,
    "active_connections": 120
  }
}
```

sequence 仅用于识别同一 Agent 会话内的重复/乱序心跳，不作为跨 Agent 的全局 fencing token。服务端仍以自身接收时间维护心跳新鲜度。

### 心跳响应示例

```json
{
  "server_time": "2026-12-04T08:00:00Z",
  "lifecycle_state": "Online",
  "health_status": "healthy",
  "desired_config_version": 8,
  "applied_config_version": 7,
  "heartbeat_interval_seconds": 5
}
```

重复/乱序 sequence 返回 HTTP 409、错误码 stale_heartbeat；会话已轮换返回 HTTP 409、错误码 stale_session。两者均不会更新 last_heartbeat_at。

## 7. 配置发布与应用确认

配置发布流程：

1. 创建 Draft 快照，服务端分配版本。
2. 校验 JSON Schema、字段范围、引用关系和兼容性。
3. 发布为不可变版本，不允许原地修改已发布内容。
4. 创建 rollout，确定目标节点集合或分组。
5. 节点拉取期望版本及 checksum。
6. Agent 下载完整快照并验证 schema/checksum。
7. Agent 在本地构造新配置，成功后进入单写者/互斥的应用临界区，再次比较待应用版本与当前生效版本：低版本直接丢弃；相同版本且 checksum 相同按幂等成功处理；相同版本但 checksum 不同视为完整性冲突；只有更高版本才允许原子切换。
8. Agent 仅在原子切换成功后回报 Applied；Rejected 或被判定为过期的下载不得更新本地生效版本。控制面记录结果。
9. 观察应用率和错误指标，达到阈值后扩大灰度；异常则暂停并回滚期望版本。

关键语义：
- “发布成功”不等于“节点已应用”。
- “节点下载成功”不等于“配置校验成功”。
- “配置校验成功”不等于“已生效”。
- 节点回报旧版本不得使 applied_config_version 倒退。
- 回滚是发布一个新的期望版本，指向之前的配置内容；不删除历史版本，也不把版本号倒退。
- 第一阶段采用 Agent 拉取模型，避免把消息推送可靠性作为额外变量。

## 8. 并发与事务边界

必须明确下列原子边界：

- 注册：node_id 必须预先绑定到节点级凭证；凭证不匹配时拒绝，不允许仅凭 node_id 接管节点。凭证匹配时，新 registration_id 才可轮换会话；region/isp 等元数据按字段白名单更新。
- 心跳：验证凭证、当前 agent_session_id 和 sequence 后，更新 last_heartbeat_at、会话 sequence、恢复窗口和必要状态转换；所有更新应在同一事务完成。
- 状态扫描：按旧状态、超时条件和 last_heartbeat_at cutoff CAS 更新，避免覆盖并发心跳带来的恢复状态。
- 配置发布：版本分配、快照写入、rollout 创建应处于同一事务或有可恢复的状态机。
- 应用上报：只允许 applied version 单调推进；应用记录和节点当前版本更新需保持一致。

若数据库提交返回超时或连接断开，调用方不能直接假设事务失败。管理 API 应支持通过资源 ID/版本查询最终状态，必要时使用幂等请求标识。

## 9. 指标与日志

建议的低基数指标：

| 指标 | 类型 | 标签 |
|---|---|---|
| node_heartbeat_requests_total | Counter | result |
| node_state_transitions_total | Counter | from_state, to_state, reason（有限枚举） |
| node_last_heartbeat_age_seconds | Gauge | region, lifecycle_state |
| node_config_apply_total | Counter | result |
| node_config_apply_duration_seconds | Histogram | result |
| config_rollout_nodes | Gauge | rollout_status |
| control_api_requests_total | Counter | method, route（固定路由模板，不含 node_id 等路径参数）, status_class |

禁止将 node_id、请求 ID、原始错误文本或自由文本 reason 作为 Prometheus 标签。所有标签值必须来自有限枚举或受控维度；节点级细节通过查询 API、结构化日志或事件记录获取。

结构化日志应包含 trace_id/request_id、node_id（日志字段而非指标标签）、operation、result、config_version 和受控 error_code；不得记录认证凭据或完整敏感配置。

## 10. 测试矩阵

| 层次 | 必测场景 |
|---|---|
| 状态机单测 | 每条合法转换、非法转换、阈值边界 |
| Repository 测试 | 唯一约束、事务回滚、CAS 更新 |
| API 测试 | 参数校验、认证失败、重复请求、错误映射 |
| 并发测试 | 心跳与离线扫描竞争、重复心跳、乱序 sequence |
| 配置测试 | schema 失败、checksum 不匹配、旧版本拒绝、回滚 |
| Agent 测试 | 重启、控制面不可达、本地配置原子切换 |
| 故障测试 | 网络延迟/丢包、Agent 暂停、控制服务重启、数据库不可用 |

测试报告应区分单元测试、真实 SQLite 集成测试和多进程端到端实验。使用 httptest 不等于验证了多进程故障恢复。

## 11. 实施里程碑

### P0：工程骨架与节点注册
- 初始化 Go module、目录结构、配置加载、日志、HTTP Server。
- 建立数据库迁移和 Repository 接口。
- 实现注册、查询和 API 错误模型。
- 验收：干净环境按 README 命令启动；注册数据可持久化；单测和集成测试通过。

### P1：心跳与状态机（已交付）
- 已实现 POST /api/v1/nodes/{node_id}/heartbeat，验证节点级凭证、当前 agent_session_id 和严格递增的 sequence。
- 重复/乱序序号返回稳定 stale_heartbeat；旧会话返回 stale_session，均不刷新心跳时间。
- 已实现 Online → Suspect → Offline 超时转换，以及 Offline → Recovering → Online 连续健康窗口。
- healthy 启动/延续恢复窗口；unknown 中断窗口；unhealthy 使恢复节点回到 Offline。
- 后台扫描器按批次处理，SQL 同时校验节点旧状态及活动时间 cutoff；活动时间按 last_heartbeat_at → 当前 Session 的 registration_requests.created_at → registered_at 回退，仅成功 CAS 后写入事件。
- 新增 SQLite v2/v3 migration，保留 P0 v1 数据并增加健康摘要及可选 CPU/连接数指标；会话轮换清空旧进程指标。超时判定使用服务端接收时间；当前 Session 的首条心跳到达前，以该 Session 对应 registration_requests.created_at 作为活动起点，避免沿用首次注册时间误判重启节点。
- 新增 cmd/agent 周期心跳进程，可在本机启动多个模拟节点。
- 验证：HTTP/API、SQLite v1→v3 升级、幂等/旧会话、状态转换、恢复窗口、unhealthy、心跳与扫描竞争；CI 执行 go test、go test -race 和 go build。

### P2：配置版本与灰度（已交付）
- 已实现不可变快照、严格 Schema 校验、单调版本、冻结目标集合、分批 rollout、Agent 拉取/校验/原子应用和应用回执。
- 已实现 rollout 查询、暂停、失败停止扩批和创建更高版本的回滚。
- 自动化验证覆盖 SQLite、HTTP 与 Agent 配置应用路径。

### P3：可观测与故障演练（工程材料已交付，现场实验待执行）
- 已实现 Prometheus exposition /metrics，覆盖节点状态/心跳年龄/健康摘要、状态转换、配置应用、rollout、API 请求量和请求耗时。
- 已提供 Prometheus scrape 配置、Grafana dashboard JSON、三类故障注入脚本和实验报告模板。
- **尚待现场执行：**Agent 失联与恢复、Control Service 重启、配置原子应用失败。执行结果需保存日志并填写报告；自动化测试通过不代表多进程实验已完成。

## 12. 最终交付清单

- [ ] 可独立启动的 Control Service。
- [ ] 可配置数量的模拟 Agent。
- [ ] 数据库迁移和样例配置。
- [ ] API 契约（OpenAPI 或等价文档）。
- [ ] 架构图、状态机图和配置发布时序图。
- [ ] 单元、集成、并发和端到端测试。
- [ ] 故障注入脚本与实验记录。
- [ ] 指标定义、日志样例和运行截图/数据。
- [ ] 已知限制、未实现项和后续演进说明。
- [ ] 面试说明中准确区分本人实现、参考实现和未实现内容。

## 13. 非目标与风险控制

- 不实现真实 CDN DNS/GSLB 和用户流量调度。
- 不实现边缘缓存一致性、PURGE、版本栅栏、Redis Lua 或多实例 singleflight 代码；这些实现按项目约定暂缓。
- 不把模拟 Agent 数量当作生产容量证明。
- 不把配置版本号误称为分布式租约 fencing token。
- 不承诺 exactly-once；对重复请求、超时结果未知和外部副作用明确处理边界。


## 14. P0 已交付实现与本地运行

P0 当前实现覆盖节点注册和查询，不代表整个项目已经完成。

已交付能力：
- Go HTTP 服务、配置加载、结构化日志、HTTP 超时和优雅关闭。
- SQLite 版本化初始化迁移、Repository 接口及节点/注册幂等/审计表。
- 节点级 Agent Bearer 凭证与独立管理员凭证。
- 节点注册、服务端 Agent session ID、registration_id 幂等和会话轮换。
- 节点详情、地域/状态过滤及分页查询；/healthz 和 /readyz。
- 请求大小、Content-Type、未知 JSON 字段、Node ID 和 UUID 参数校验。
- SQLite 重启持久化测试、注册冲突测试、API 认证测试和配置测试。
- 独立 CI：go test、go test -race、go build。

P0 的边界是注册与查询；心跳、状态机和 Agent 已在 P1 单独交付。P2 配置快照与 rollout 已在同一工程增量交付；P3 Prometheus metrics、结构化日志增强和故障演练仍未实现。

### 环境

- Go 1.26.x
- modernc.org/sqlite v1.64.0（纯 Go 驱动，无需 CGO）

### 启动

~~~bash
cd 10-project-practice/project-01-node-control

export ADMIN_TOKEN='replace-with-a-random-secret-at-least-32-characters'
export AGENT_TOKENS_JSON='{"edge-001":"replace-with-another-random-secret-at-least-32-characters"}'
export DATABASE_PATH='./data/control.db'
export HTTP_ADDR='127.0.0.1:8080'

go mod tidy
go test ./...
go run ./cmd/control
~~~

服务只允许绑定 localhost 或 loopback IP。Agent 与管理员凭证不要写入仓库或日志。远程访问必须配置 TLS 终止和适当的凭证管理；本项目本地凭证方案不等同于生产 PKI。

### API 快速验证

~~~bash
curl -sS http://127.0.0.1:8080/api/v1/nodes/register \
  -H 'Authorization: Bearer <node-agent-token>' \
  -H 'Content-Type: application/json' \
  -d '{"node_id":"edge-001","region":"tw-central","isp":"example-isp","agent_version":"0.1.0","registration_id":"123e4567-e89b-42d3-a456-426614174000"}'

curl -sS 'http://127.0.0.1:8080/api/v1/nodes?region=tw-central&limit=50' \
  -H 'Authorization: Bearer <admin-token>'
~~~

第一次注册返回 201；相同 registration_id 的重试返回原 session，状态码 200；新的 registration_id 会轮换 session。查询 API 仅接受管理员凭证。

### P0 验证命令

~~~bash
go test -count=1 ./...
go test -race -count=1 ./...
go build ./...
~~~

CI 执行上述命令。只有 CI 实际成功后，才将对应检查标为通过；提交代码本身不代表测试已经通过。


## 15. P1 已交付实现与本地运行

P1 在 P0 的同一工程上增量交付；现有 SQLite v1/v2/v3 数据启动时会自动迁移到最新 schema v4，不需要清空数据库。

### 服务端阈值与默认值

| 环境变量 | 默认值 | 语义 |
|---|---:|---|
| HEARTBEAT_INTERVAL | 5s | Agent 心跳间隔 |
| NODE_SUSPECT_AFTER | 15s | Online 超过该心跳年龄后转 Suspect |
| NODE_OFFLINE_AFTER | 30s | Suspect 超过该年龄后转 Offline |
| NODE_RECOVERY_WINDOW | 20s | 连续 healthy 窗口 |
| NODE_RECOVERY_HEARTBEAT_GAP | 15s | 恢复阶段允许的最大心跳间隔 |
| NODE_SCAN_INTERVAL | 1s | 后台扫描周期 |
| NODE_SCAN_BATCH_SIZE | 100 | 单次扫描最多推进的节点数（1–1000） |

启动校验要求：NODE_OFFLINE_AFTER > NODE_SUSPECT_AFTER；NODE_SUSPECT_AFTER >= HEARTBEAT_INTERVAL；恢复心跳间隔不得小于心跳周期。所有时间判断以服务端 UTC 接收时间为准。

### 启动控制服务

~~~bash
cd 10-project-practice/project-01-node-control

export ADMIN_TOKEN='replace-with-a-random-secret-at-least-32-characters'
export AGENT_TOKENS_JSON='{"edge-001":"edge-001-token-at-least-32-characters","edge-002":"edge-002-token-at-least-32-characters"}'
export DATABASE_PATH='./data/control.db'
export HTTP_ADDR='127.0.0.1:8080'

go run ./cmd/control
~~~

### 启动多个模拟 Agent

在另外的终端窗口分别运行；每个进程使用自己的 node_id 和节点级 token。

~~~bash
export CONTROL_URL='http://127.0.0.1:8080'
export NODE_ID='edge-001'
export NODE_REGION='tw-central'
export NODE_ISP='example-isp'
export AGENT_VERSION='0.2.0'
export AGENT_TOKEN='edge-001-token-at-least-32-characters'
export AGENT_HEALTH_STATUS='healthy'
# Optional health summary fields; CPU is a ratio in the range 0..1.
export AGENT_CPU_UTILIZATION='0.32'
export AGENT_ACTIVE_CONNECTIONS='120'

go run ./cmd/agent
~~~

第二个终端将 NODE_ID 和 AGENT_TOKEN 分别改为 edge-002 对应值即可。Agent 启动时生成 registration_id 并注册，立即发送第一条心跳，随后按服务端返回的周期发送心跳。网络错误会使用同一 sequence 重试；若服务端确认该 sequence 已被接受，则 Agent 前进到下一个序号。收到 stale_session 时旧 Agent 退出，避免旧进程继续发送无效会话。

通过 SIGSTOP 暂停一个 Agent 可观察 Online → Suspect → Offline；SIGCONT 恢复后，若心跳恢复且 health 为 healthy，则进入 Recovering，并在连续健康窗口满足后回到 Online。AGENT_HEALTH_STATUS=unknown 可用于验证恢复窗口被中断，unhealthy 可用于验证恢复失败返回 Offline。这里是本地模拟实验，不等同于生产节点容量或多机故障演练。

### P1 API

~~~bash
curl -sS -X POST 'http://127.0.0.1:8080/api/v1/nodes/edge-001/heartbeat' \
  -H 'Authorization: Bearer <edge-001-token>' \
  -H 'Content-Type: application/json' \
  -d '{"agent_session_id":"<server-issued-session-id>","sequence":1,"agent_version":"0.2.0","applied_config_version":0,"health":{"status":"healthy","cpu_utilization":0.32,"active_connections":120}}'
~~~

成功返回当前生命周期状态、服务端时间、健康状态、配置版本和心跳周期。管理员查询仍使用独立 ADMIN_TOKEN。

### P1 验证命令

~~~bash
go test -count=1 ./...
go test -race -count=1 ./...
go build ./...
~~~

SQLite 集成测试覆盖从 v1 升级到 v3、重复/旧会话拒绝、序号单调性、Online/Suspect/Offline/Recovering 转换、unknown/unhealthy 恢复行为，以及心跳与扫描器竞争。并发测试运行在单机 SQLite 实现范围内，不声称验证了多控制服务实例的高可用。


## 16. P2 已交付实现与本地运行

P2 在 P0/P1 基础上增量交付。SQLite 启动时自动执行 v4 migration；不需要删除数据库。配置模型使用如下固定 Schema v1：

```json
{
  "cache_ttl_seconds": 600,
  "max_connections": 50000,
  "origin_base_url": "https://origin.example.com",
  "purge_on_update": true
}
```

约束：`cache_ttl_seconds` 为 1–86400；`max_connections` 为 1–1000000；`origin_base_url` 必须为无 userinfo/fragment 的绝对 HTTPS URL；未知字段拒绝。Schema 版本独立于配置快照版本。服务端和 Agent 各自执行严格校验，Agent 不依赖控制面已经校验这一事实。

### 管理端发布示例

先创建 Draft 快照，再进行校验。只有 Validated 快照可以发布：

```bash
curl -sS -X POST http://127.0.0.1:8080/api/v1/configs \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"schema_version":"1","description":"edge cache profile","content":{"cache_ttl_seconds":600,"max_connections":50000,"origin_base_url":"https://origin.example.com","purge_on_update":true}}'

# 将 <version> 替换为创建响应中的版本号
curl -sS -X POST http://127.0.0.1:8080/api/v1/configs/<version>/validate \
  -H 'Authorization: Bearer <admin-token>'

curl -sS -X POST http://127.0.0.1:8080/api/v1/configs/<version>/publish \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"target_node_ids":["edge-001","edge-002"],"batch_size":1}'
```

发布请求需要显式提供目标节点列表和 batch_size。目标节点在发布时冻结；首批分配后，Agent 逐个拉取并应用。当前批全部 Applied 后服务端才分配下一批。Rejected 会将 rollout 标记为 Failed 并停止后续批次。

### Agent 本地配置

Agent 会在 heartbeat 响应包含非零 desired_config_version 时拉取配置，不需要独立常驻轮询请求。默认文件为 `data/agent-config-<node_id>.json`，也可通过 `AGENT_CONFIG_PATH` 指定：

```bash
export AGENT_CONFIG_PATH='./data/edge-001-config.json'
go run ./cmd/agent
```

本地文件包括 version、checksum 和 content。只有新版本完成 Schema 与 checksum 校验，并成功原子替换文件后，Agent 才发送 Applied 回执。相同版本、相同 checksum 按幂等成功处理；低版本拒绝覆盖；相同版本不同 checksum 作为冲突拒绝。

### 查询、暂停和回滚

```bash
# rollout 进度及冻结目标明细
curl -sS http://127.0.0.1:8080/api/v1/rollouts/<rollout-id> \
  -H 'Authorization: Bearer <admin-token>'

# 指定版本的节点应用汇总
curl -sS http://127.0.0.1:8080/api/v1/configs/<version>/applications \
  -H 'Authorization: Bearer <admin-token>'

# 暂停：已分配目标仍可完成，但不会再分配下一批
curl -sS -X POST http://127.0.0.1:8080/api/v1/rollouts/<rollout-id>/pause \
  -H 'Authorization: Bearer <admin-token>'

# 回滚来源必须是 Published 快照；操作会创建更高版本及一个新 rollout
curl -sS -X POST http://127.0.0.1:8080/api/v1/configs/<source-version>/rollback \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"target_node_ids":["edge-001","edge-002"],"batch_size":1,"description":"rollback after validation failure"}'
```

回滚不是把节点的 applied/desired 版本减小，而是复制历史配置内容创建新快照，再按新版本发布。回滚接口按创建快照、校验、发布顺序执行；若发布阶段遇到目标节点冲突，新建的 Validated 快照会保留，可检查后再次发布，不会覆盖旧快照。

### P2 验证命令

```bash
go test -count=1 ./...
go test -race -count=1 ./...
go build ./...
```

以上是代码与 SQLite/HTTP/Agent 自动化测试的覆盖范围；未声称已完成多机故障演练或生产容量验证。


## 17. P3 可观测与故障演练

P3 的观测能力不引入额外 Prometheus 客户端依赖，Control Service 直接输出 Prometheus text exposition format。启动服务后访问 GET /metrics。默认 HTTP_ADDR 仅绑定 loopback，因此该端点也仅供本机 Prometheus 抓取；跨主机采集必须增加 TLS、网络访问控制和认证代理，不应直接暴露。

### 指标与统计口径

| 指标 | 类型 | 统计口径 / 标签 |
|---|---|---|
| node_lifecycle_nodes | Gauge | 当前节点数，按 lifecycle_state |
| node_heartbeat_age_seconds | Gauge | 同状态节点最后心跳年龄的均值；不按 node_id 暴露 |
| node_cpu_utilization_ratio | Gauge | Agent 最近一次上报 CPU 利用率的均值，按 lifecycle_state |
| node_active_connections_sum | Gauge | 最近一次 Agent 上报的 active connections 汇总，按 lifecycle_state；Offline 节点可能是最后一次上报值 |
| node_state_transitions_total | Counter | SQLite node_events 累计转换数，按 from_state/to_state/有限 reason |
| node_config_apply_total | Counter | SQLite 应用 attempt 累计数，按 applied/rejected/other |
| config_rollout_nodes | Gauge | rollout target 数量，按 rollout_status |
| node_heartbeat_requests_total | Counter | 当前进程心跳请求结果 accepted/conflict/rejected/error |
| control_api_requests_total | Counter | 当前进程 HTTP 请求量，按固定 method/route/status_class |
| control_api_request_duration_seconds | Histogram | Control API Handler 处理耗时，按固定 method/route |

生命周期转换、配置 attempt 和 rollout 目标统计来自 SQLite，因此 Control Service 重启后仍能从审计记录重建；HTTP 请求计数和请求耗时在进程内累计，服务重启后归零。心跳年龄和 CPU 是分状态聚合均值，不是单节点明细。当前 Agent 回执只记录控制面接收终态回执的时间，尚不能可靠度量 Agent 本地配置操作的完整耗时，因此不将回执接收时间冒充为端到端配置应用耗时。

所有标签均为有限枚举或固定路由模板；不导出 node_id、region 自由文本、request ID、原始错误文本或用户输入的 reason。

### Prometheus 与 Grafana

- Prometheus scrape 配置：observability/prometheus.yml。若 Prometheus 运行在容器中，应把 127.0.0.1:8080 替换为宿主机可达地址。
- Grafana 仪表盘：observability/grafana-dashboard.json。导入后选择对应 Prometheus datasource。
- 仪表盘覆盖节点状态分布、平均心跳年龄、状态转换速率、配置应用结果、rollout 目标数及 Control API p95。

### 构建与运行故障注入脚本

先在项目目录构建可直接管理进程的二进制：

~~~bash
mkdir -p bin
go build -o bin/control ./cmd/control
go build -o bin/agent ./cmd/agent
~~~

Control Service 与 Agent 使用 P0/P1/P2 文档中相同的 ADMIN_TOKEN、AGENT_TOKENS_JSON、DATABASE_PATH、HTTP_ADDR 和节点级凭证。脚本依赖 Bash、curl、jq。

Agent 失联实验：将已运行 Agent 的 PID 传给脚本，脚本 SIGSTOP 暂停心跳、轮询至 Offline，再 SIGCONT 恢复，并等待恢复窗口结束。

~~~bash
ADMIN_TOKEN="$ADMIN_TOKEN" NODE_ID=edge-001 AGENT_PID="$AGENT_PID" scripts/fault-injection.sh agent-loss
~~~

Control Service 重启实验：服务应由直接二进制启动，以便传入 CONTROL_PID；CONTROL_BIN 指向同一个二进制，当前 shell 需保留原服务所需的环境变量和数据库路径。

~~~bash
ADMIN_TOKEN="$ADMIN_TOKEN" NODE_ID=edge-001 CONTROL_PID="$CONTROL_PID" CONTROL_BIN="$PWD/bin/control" scripts/fault-injection.sh control-restart
~~~

配置应用失败实验：在 AGENT_TOKENS_JSON 中预先增加专用的 failure node token。脚本会启动一个失败测试 Agent，并设置默认关闭的 AGENT_FAULT_CONFIG_WRITE=1。Agent 正常启动、注册并拉取有效快照，在本地原子写入边界注入可控失败；预期 Agent 上报 Rejected、rollout 进入 Failed。

~~~bash
ADMIN_TOKEN="$ADMIN_TOKEN" AGENT_BIN="$PWD/bin/agent" FAILURE_AGENT_NODE_ID=edge-failure FAILURE_AGENT_TOKEN="$FAILURE_AGENT_TOKEN" scripts/fault-injection.sh config-apply-failure
~~~

脚本默认在 experiments/results/ 生成带 UTC 时间戳的日志，该目录已加入 .gitignore。失败注入进程会在脚本结束时尝试清理。

### 实验报告与 CI 多进程演练

- 手工实验脚本：scripts/fault-injection.sh，便于在开发机或指定测试机按需注入单类故障。
- CI 自动实验：scripts/run-p3-ci-experiments.sh，在 Linux GitHub Actions Runner 中启动真实 Control/Agent 二进制子进程，依次执行 Agent SIGSTOP/SIGCONT、Control Service SIGTERM/重启（复用同一 SQLite 文件）、Agent 配置写入失败/Rejected/rollout Failed。
- CI 成功时生成 experiments/results/p3-ci/p3-multiprocess-report.md，并保留 Control/Agent 日志和 SQLite 文件为 GitHub Actions Artifact：project-01-p3-multiprocess-experiments。
- 该 CI 实验验证真实单机多进程与本地 SQLite 行为，但不代表多实例 HA、跨机房容灾或生产容量。仍建议在目标开发环境执行手工脚本并记录环境差异。
- 手工实验记录模板位于 experiments/P3-fault-injection-report.md。
