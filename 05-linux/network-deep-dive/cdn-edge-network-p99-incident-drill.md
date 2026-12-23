# CDN Edge 综合演练：网络 P99 从 30ms 飙升到 210ms

> 综合演练材料，承接网络深度专项第 54–58 课。以下全部为模拟数据，不代表真实生产采样。

## 1. 目标

训练从业务告警到 Linux 内核的完整证据链：
- 确认影响和时间范围。
- 区分带宽、PPS、队列和应用问题。
- 采集多层证据。
- 建立可证伪假设。
- 设计最小风险修复。
- 在同负载下验证与回滚。

## 2. 场景背景

某 CDN Edge 集群提供 HTTP/HTTPS 静态内容分发。

| 项目 | 配置 |
|---|---|
| CPU | 32 核，双 NUMA |
| NIC | 25GbE |
| RX Queue | 8 |
| Linux | 6.x |
| 服务 | Go HTTP |
| 流量 | 长连接与短请求混合 |

事故时间线：

| 时间 | 事件 |
|---|---|
| 13:00 | 节点运行正常 |
| 13:05 | 网络配置 Agent 发布新配置 |
| 13:12 | 流量结构变化，小包比例提高 |
| 13:15 | 请求 P99 持续升高 |
| 13:17 | 告警触发 |
| 13:20 | 确认不是区域性链路故障 |
| 13:25 | 开始主机侧诊断 |

## 3. 第一轮证据：业务与流量

| 指标 | 正常 | 故障 |
|---|---:|---:|
| RX 带宽 | 7.0Gbps | 8.4Gbps |
| RX PPS | 720K | 1.25M |
| TCP RTT | 20ms | 21ms |
| HTTP P99 | 30ms | 210ms |
| HTTP 错误率 | 0.01% | 1.2% |
| CPU 总利用率 | 55% | 67% |

判断：
1. 带宽只占 25GbE 的一部分，不能认定链路带宽饱和。
2. PPS 增长明显高于带宽增长，可能是平均包长下降。
3. TCP RTT 基本稳定，暂时没有证据说明外部传播时延是主要问题。
4. 应进一步检查 NIC 队列、softirq 和应用读取路径。

按当前统计口径粗算平均数据长度：

[
rac{8.4Gbps}{1.25Mpps}approx840B
]

该值只在计数器使用一致的包/字节口径时有意义。

## 4. 第二轮证据：NIC 与 RSS

采集：

```bash
ip -s -s link show dev eth0
ethtool -S eth0
ethtool -x eth0
ethtool -l eth0
```

模拟观测：
- CRC Error 无明显增长。
- RX Missed 无明显增长。
- RX Ring 溢出无明显增长。
- RX Queue 数量为 8。
- RSS 队列流量相对均匀。

这降低了“物理链路错误”“RX Ring 耗尽”“RSS 流量明显倾斜”作为首要根因的可能性，但不能仅凭单一统计完全排除驱动问题。

## 5. 第三轮证据：Softirq 与 Softnet

采集：

```bash
mpstat -P ALL 1
cat /proc/interrupts
cat /proc/softirqs
cat /proc/net/softnet_stat
```

模拟数据：

| CPU | 正常 Softirq | 故障 Softirq |
|---|---:|---:|
| CPU 0 | 40% | 43% |
| CPU 1 | 38% | 45% |
| CPU 2 | 42% | 51% |
| CPU 3 | 48% | 96% |
| CPU 4 | 39% | 42% |
| CPU 5 | 41% | 46% |
| CPU 6 | 35% | 38% |
| CPU 7 | 40% | 44% |

模拟计数：
- CPU 3 softnet dropped：18,000/秒。
- CPU 3 time_squeeze：90,000/秒。
- 其他 CPU dropped 接近 0。

判断：
- 单核接收处理热点。
- softnet dropped 表明软件接收路径确实有丢弃。
- time_squeeze 反映处理轮次受到预算/时间限制，不等于丢包数。
- 还需解释为何 RX 处理集中到 CPU 3。

## 6. 第四轮证据：IRQ Affinity

检查：

```bash
grep -i eth0 /proc/interrupts
cat /proc/irq/<IRQ_ID>/smp_affinity_list
```

发现模拟映射：

| RX Queue | IRQ CPU |
|---|---:|
| RX0 | CPU 3 |
| RX1 | CPU 3 |
| RX2 | CPU 3 |
| RX3 | CPU 3 |
| RX4 | CPU 3 |
| RX5 | CPU 3 |
| RX6 | CPU 3 |
| RX7 | CPU 3 |

根因候选：8 个 RX Queue 的 IRQ 被错误地绑定到同一个 CPU。

RSS 决定流量进入哪个硬件队列，IRQ Affinity 决定对应中断由哪个 CPU 接收。RSS 均匀不保证 IRQ 处理均匀。

## 7. 根因与因果链

结合事故时间线，配置发布覆盖了原先的 IRQ Affinity 模板；流量结构随后变化，触发 CPU 3 接收处理能力不足。

```text
网络配置变更
      |
8 个 RX IRQ 绑定 CPU 3
      |
CPU 3 NET_RX / Softirq 饱和
      |
Softnet backlog 积压与丢弃
      |
TCP 数据恢复等待/请求接收延迟
      |
HTTP P99 上升、部分超时
```

配置变更是直接原因，PPS/小包比例上升是触发条件。不要将二者混为一个根因。

## 8. 修复方案

优先恢复合理 IRQ 分布，先验证 CPU/NUMA 拓扑：

```bash
# 当前映射
cat /proc/irq/<IRQ_ID>/smp_affinity_list

# 示例：按测量和拓扑选择 CPU
echo <CPU_ID> > /proc/irq/<IRQ_ID>/smp_affinity_list
```

示意的分散方式：

| RX Queue | IRQ CPU |
|---|---:|
| RX0 | CPU 2 |
| RX1 | CPU 3 |
| RX2 | CPU 4 |
| RX3 | CPU 5 |
| RX4 | CPU 6 |
| RX5 | CPU 7 |
| RX6 | CPU 8 |
| RX7 | CPU 9 |

这只是示例，不是固定模板。必须确认：
- CPU 编号和 NUMA 拓扑。
- NIC 所在 NUMA Node。
- 业务线程与 IRQ CPU 的隔离。
- RPS/RFS 是否已转发网络处理。
- irqbalance 是否会覆盖手动设置。
- 是否存在虚拟化或托管环境对 IRQ Affinity 的限制。

不能一开始同时改变 RSS、IRQ、RPS、GRO 和 Ring 深度。先做单变量验证。

## 9. A/B 验收

模拟结果：

| 指标 | 优化前 | 优化后 |
|---|---:|---:|
| RX 带宽 | 8.4Gbps | 8.4Gbps |
| RX PPS | 1.25M | 1.25M |
| CPU 3 Softirq | 96% | 54% |
| 最大单核 Softirq | 96% | 61% |
| Softnet dropped/秒 | 18,000 | 接近 0 |
| HTTP P99 | 210ms | 39ms |
| HTTP 错误率 | 1.2% | 0.02% |

验收要求：
1. 优化前后 offered load、包长、连接分布和测试时间一致。
2. RX PPS、带宽和 Goodput 没有通过降低负载来改善。
3. CPU 热点缓解。
4. Softnet dropped 降至可接受范围。
5. HTTP P99、错误率改善。
6. 进行长稳测试和重启/配置重载验证。

## 10. 回滚与变更安全

Canary 流程：
1. 保存原 IRQ、RSS、RPS 配置快照。
2. 选择一台节点。
3. 只调整 IRQ Affinity。
4. 固定流量模型做 A/B。
5. 观察 P99、Drop、CPU、NUMA 和吞吐。
6. 通过后小批量扩展。

回滚触发：
- P99 明显恶化。
- 新的持续队列丢包。
- NUMA 远端流量明显增加。
- 热点转移到关键业务 CPU。
- Goodput 或吞吐退化。

回滚时恢复原配置快照，不要同时进行多项反向调参。

## 11. 事故复盘模板

| 项目 | 记录 |
|---|---|
| 用户影响 | 范围、时长、错误率、P99 |
| 触发条件 | 配置、流量变化或硬件事件 |
| 直接原因 | 哪个处理层失效 |
| 系统性原因 | 配置治理、验证或告警缺口 |
| 证据 | 原始指标、计数器增量、时间线、抓包 |
| 止损 | 摘流、限流、配置回滚 |
| 修复 | 单变量变更 |
| 验收 | 同负载 A/B、长稳、故障注入 |
| 预防 | 配置校验、Canary、自动回滚和监控 |

## 12. 面试回答结构

按以下顺序组织表达：
1. 先说用户症状和影响范围。
2. 明确关键时间线与变更。
3. 区分带宽、PPS、RTT、P99。
4. 按 NIC → Softnet → 协议栈 → Socket → 应用逐层收集证据。
5. 找到直接原因，区分触发条件与系统性原因。
6. 解释止损和修复决策。
7. 用同负载 A/B 验证。
8. 说明回滚、长稳和预防机制。

## 13. 复盘问题

1. 如果 RX Missed 增长，但 Softnet dropped 不变，下一步检查什么？
2. 如果 RSS 均匀但 Softirq 单核饱和，为什么要看 IRQ Affinity？
3. 如果 CPU 3 下降了，但 CPU 4/5 的业务 P99 上升，可能发生了什么？
4. 如果优化后 P99 降低，但吞吐也降低，能否判定优化成功？
5. 如何保证 irqbalance、配置 Agent 和人工调优不会互相覆盖？
6. 为什么必须执行长稳和配置重载验证？

