# P3 故障注入实验报告

## 1. 执行结论

**PASS**：2026-12-06 在 GitHub Actions Linux Runner 上完成三类真实多进程故障实验。Control Service 与 Agent 使用独立 OS 进程运行，Control 使用本地 SQLite 文件持久化。Agent 生命周期转换、Control 重启后的数据恢复，以及配置拒绝后的 rollout 停止断言均通过。

本报告记录的是 **CI 单机多进程实验**，不是多实例 HA 或生产容量测试。开发/目标机器的手工演练仍可通过 `scripts/fault-injection.sh` 补充。

## 2. 环境与实验参数

| 项目 | 实际值 |
|---|---|
| 执行日期（UTC） | 2026-12-06 |
| Project 01 CI Run | [47661197453](https://github.com/SeanYe/cdn-live-platform-interview/actions/runs/47661197453) |
| PR 分支 HEAD | `c3f03f8447555c3374e0cee8d427dd53853ff828` |
| CI 实际 checkout 的 PR merge ref | `cee3f4919c44af536014264bb24d200b338e2ceb` |
| CI merge ref 的 main 父提交 | `f8d87e6da30071fe847dde7434af6369651b7cd2` |
| OS | Ubuntu 26.04.1 LTS |
| Runner image | ubuntu-26.04, version 20261129.15.1 |
| Architecture | linux/amd64 |
| Go 版本 | go1.26.11 |
| Heartbeat interval | 1s |
| Suspect threshold | 2s |
| Offline threshold | 4s |
| Recovery window | 2s |
| Recovery heartbeat gap | 3s |
| Lifecycle scan interval | 100ms |
| Database | CI Artifact 中的本地 SQLite `control.db` |
| Agent 数量 | 2 个独立 Agent 子进程 |

CI 使用临时 loopback 端口和临时 Artifact 目录。测试凭证为运行时专用测试值，不使用生产凭证。GitHub Actions 的 PR workflow checkout 是合并测试 ref，而不是仅 checkout PR head；因此同时记录 PR head 和实际 merge ref，避免混淆被验证的代码组合。

## 3. 实验一：Agent 失联与恢复

**注入方式：**启动真实 Agent 子进程完成注册和心跳，然后对 Agent 进程发送 SIGSTOP；状态进入 Offline 后发送 SIGCONT。

| 阶段 | 预期结果 | 实际结果 | 耗时 |
|---|---|---|---:|
| Agent 注册 | 节点 Online 且收到心跳 | PASS | <1s |
| 心跳超时 | Online → Suspect | PASS，检测到 Suspect | 2s |
| 持续失联 | Suspect → Offline | PASS，检测到 Offline | 2s |
| 恢复心跳 | Offline → Recovering | PASS，检测到 Recovering | <1s |
| 恢复窗口结束 | Recovering → Online | PASS，重新 Online | 2s |

**结论：**真实 Agent 进程暂停后不再发送心跳，Control 的扫描器按配置阈值推进状态；恢复进程后，健康心跳触发恢复窗口并最终返回 Online。

## 4. 实验二：Control Service 重启

**注入方式：**对 Control 子进程发送 SIGTERM，等待其退出；使用相同数据库路径和环境变量启动新 Control 进程。

| 验证项 | 预期结果 | 实际结果 |
|---|---|---|
| 进程停止 | 原 Control 进程正常退出 | PASS |
| Readiness | 新 Control `/readyz` 返回 200 | PASS |
| SQLite 持久化 | `registered_at` 保持不变 | PASS |
| 配置版本 | `applied_config_version` 不倒退 | PASS |
| Agent 会话恢复 | 同一 Agent Session 发送更大的心跳序号并被接受 | PASS |
| 总耗时 | 完成重启及心跳恢复 | 1s |

**结论：**重启前后复用同一个 SQLite 文件，节点注册数据保持；已运行的 Agent 无需重新注册即可继续发送新序号心跳。

## 5. 实验三：配置应用失败

**注入方式：**启动第二个真实 Agent 子进程，显式设置默认关闭的 `AGENT_FAULT_CONFIG_WRITE=1`。该开关只在配置校验后、本地配置写入边界注入可控错误，不影响 Agent 启动、注册和心跳。随后创建并校验有效配置快照，再发布给该节点。

| 验证项 | 预期结果 | 实际结果 |
|---|---|---|
| Agent 注册和心跳 | 正常 Online | PASS |
| 本地配置写入 | 注入可控失败 | PASS |
| 应用回执 | Rejected | PASS |
| Rollout | Failed，停止后续批次 | PASS |
| desired/applied version | 不得推进 | PASS，均保持 0 |
| Rejected 计数 | 1 | PASS |
| Prometheus 指标 | `node_config_apply_total{result="rejected"}` 增加 | PASS |
| 实验耗时 | 从创建发布到检测 rollout Failed | 1s |

**结论：**Agent 的失败回执被控制面持久化，rollout 进入 Failed；节点的期望版本回退到已应用版本，Agent 未将失败版本视为已生效。Agent 单元测试另验证该注入的回执错误码为 `local_apply_failed`，并确认本地 applied version 不前进。

## 6. CI 执行摘要

以下耗时取自 GitHub Actions job log 中脚本按 Bash `SECONDS` 记录的整数秒，属于粗粒度墙钟耗时；记录为 `0s` 的步骤表示不足 1 秒，不代表精确耗时为零。

| 阶段 | 结果 | 耗时 |
|---|---|---:|
| 构建 Control / Agent 二进制 | PASS | <1s |
| Control 启动 | PASS | 1s |
| Agent 注册和首个心跳 | PASS | <1s |
| Agent → Suspect | PASS | 2s |
| Agent → Offline | PASS | 2s |
| Agent → Recovering | PASS | <1s |
| Agent → Online | PASS | 2s |
| Control 重启和 Agent 心跳恢复 | PASS | 1s |
| 配置应用失败与 Rollout Failed | PASS | 1s |

同一 Project 01 workflow 通过：
- `go test -count=1 ./...`
- `go test -race -count=1 ./...`
- `go build ./...`
- 两个故障脚本的 `bash -n` 语法检查
- Grafana Dashboard JSON 校验
- 真实 Linux 多进程故障实验

Mermaid 文档校验由独立 workflow 完成：[Run 47661197414](https://github.com/SeanYe/cdn-live-platform-interview/actions/runs/47661197414)，结果为 Success。

## 7. 可复核证据

- PR：[feat: implement project 01 node control P0-P3](https://github.com/SeanYe/cdn-live-platform-interview/pull/1)
- Project 01 workflow：[Run 47661197453](https://github.com/SeanYe/cdn-live-platform-interview/actions/runs/47661197453)
- Mermaid validation：[Run 47661197414](https://github.com/SeanYe/cdn-live-platform-interview/actions/runs/47661197414)
- 实验 Artifact：[project-01-p3-multiprocess-experiments](https://github.com/SeanYe/cdn-live-platform-interview/actions/runs/47661197453/artifacts/15992354007)

Artifact ID：`15992354007`；大小约 14.58 MB；GitHub 显示保留至 **2027-01-05 14:30:33 UTC**。Artifact 包含 CI 生成的 `p3-multiprocess-report.md`、Control/Agent 日志、构建出的 Control / Agent 二进制，以及实验使用的 SQLite 数据库。

## 8. 已知限制

1. 实验运行在单台 Linux Runner、一个 Control 进程和本地 SQLite 上，不证明多 Control 实例并发写入、故障切换或跨机房容灾。
2. `AGENT_FAULT_CONFIG_WRITE=1` 是应用层显式故障注入，用来确定性验证失败回执及 rollout 停止；不等价于真实磁盘损坏、权限异常或 I/O 故障。
3. Agent 失联实验通过 SIGSTOP 停止进程，不模拟网络分区、丢包或 TCP 半开连接。
4. 本实验验证的是功能状态与恢复行为，没有进行容量、吞吐、延迟分位数或长时间稳定性测试。
5. 生产部署仍需独立评估 `/metrics` 暴露策略、认证、TLS、监控存储和告警阈值。
