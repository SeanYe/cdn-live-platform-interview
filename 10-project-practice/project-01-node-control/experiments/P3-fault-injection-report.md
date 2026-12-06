# P3 故障注入实验报告

> 状态：实验模板。脚本已纳入仓库，但本报告中的实际现象与耗时必须由执行者现场填写；未执行的实验不得标记为通过。

## 1. 实验目的

验证节点管理控制面在 Agent 失联、控制服务重启、配置应用失败三种故障下的状态转换、数据持久化和灰度停止行为。

## 2. 环境记录

| 项目 | 实际值 |
|---|---|
| 执行日期（UTC） | 待填写 |
| OS / Kernel | 待填写 |
| Go 版本 | 待填写 |
| Git commit | 待填写 |
| CONTROL_URL | 待填写 |
| SQLite 版本 / 数据库路径 | 待填写 |
| Agent 数量及节点 ID | 待填写 |
| HEARTBEAT_INTERVAL | 待填写 |
| NODE_SUSPECT_AFTER / NODE_OFFLINE_AFTER | 待填写 |
| NODE_RECOVERY_WINDOW | 待填写 |
| NODE_SCAN_INTERVAL | 待填写 |

不要在报告中粘贴真实 Bearer token、完整配置密钥或个人/客户信息。

## 3. 实验一：Agent 失联与恢复

**注入方式：**使用 SIGSTOP 暂停一个已注册 Agent；状态进入 Offline 后使用 SIGCONT 恢复。

| 阶段 | 预期结果 | 实际结果 / 时间戳 |
|---|---|---|
| 注入前 | 节点 Online，心跳正常 | 待执行 |
| 暂停 Agent | 超过 suspect 阈值进入 Suspect | 待执行 |
| 持续失联 | 超过 offline 阈值进入 Offline | 待执行 |
| 恢复 Agent | 健康心跳使节点进入 Recovering | 待执行 |
| 恢复窗口结束 | 连续健康满足阈值后回到 Online | 待执行 |

观测证据：node_lifecycle_nodes、node_heartbeat_age_seconds、node_state_transitions_total、节点详情 API 与 Agent 日志。

## 4. 实验二：控制服务重启

**注入方式：**对 Control Service 发送 SIGTERM，确认 readiness 失败，再使用相同环境变量、二进制和数据库路径启动服务。

| 验证项 | 预期结果 | 实际结果 |
|---|---|---|
| /readyz 在停止期间 | 不可用 | 待执行 |
| 服务重启后 /readyz | ready | 待执行 |
| 节点注册记录 | 保留，registered_at 不变 | 待执行 |
| applied_config_version | 保留且不倒退 | 待执行 |
| Agent 心跳 | 重新连接并继续 | 待执行 |
| SQLite 数据库 | 可重新打开，无需清库 | 待执行 |

观测证据：重启前后节点详情 JSON、服务日志、SQLite 文件及 /metrics。

## 5. 实验三：配置应用失败

**注入方式：**使用专用测试 Agent，并设置 AGENT_FAULT_CONFIG_WRITE=1。该开关默认关闭，只在完成配置校验、进入本地配置写入步骤时返回可控错误；Agent 应正常启动、注册、拉取快照，再上报 Rejected，控制面应将 rollout 标记为 Failed。

| 验证项 | 预期结果 | 实际结果 |
|---|---|---|
| Agent 本地原子替换 | 失败，旧生效配置不被覆盖 | 待执行 |
| 应用回执 | Rejected，错误码 local_apply_failed | 待执行 |
| rollout 状态 | Failed | 待执行 |
| 后续批次 | 不再分配 | 待执行 |
| 指标 | node_config_apply_total{result="rejected"} 增加 | 待执行 |

观测证据：rollout 查询 API、应用 attempt 记录、Agent 日志和 /metrics。

## 6. 执行记录

保存 scripts/fault-injection.sh 输出的 log 文件，并记录每次实验使用的 commit、环境阈值和节点状态时间线。

| 实验 | 脚本结果 | 日志文件 | 执行人 / 日期 |
|---|---|---|---|
| Agent 失联与恢复 | 待执行 | 待填写 | 待填写 |
| 控制服务重启 | 待执行 | 待填写 | 待填写 |
| 配置应用失败 | 待执行 | 待填写 | 待填写 |

## 7. 结论与限制

待实际执行后填写。自动化 Go 测试、SQLite 集成测试和真实多进程故障演练是不同证据，不能相互替代。本实验不证明多实例 HA、跨机房容灾或生产容量。
