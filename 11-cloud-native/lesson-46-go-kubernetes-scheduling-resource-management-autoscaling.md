# 第四十六课：Kubernetes 调度和容量治理——Requests、QoS、亲和性与弹性伸缩

> 本课目标：从 Kubernetes Scheduler 的视角理解 Pod 为什么能或不能落到节点，掌握资源 requests/limits、QoS、调度约束、拓扑分布、HPA/VPA 与集群容量规划，并能把这些机制映射到 Go 服务的容量和稳定性设计。

## 1. 调度问题的本质

Kubernetes 调度不是简单地寻找“空闲机器”。Scheduler 为尚未绑定节点的 Pod 过滤候选节点，再对可行节点打分，最终选择节点并完成绑定。

典型调度路径：

1. Pod 创建后进入 Pending，等待调度。
2. Filter 阶段排除不满足资源、亲和性、污点容忍、卷拓扑等条件的节点。
3. Score 阶段根据资源分布、亲和性等插件为候选节点打分。
4. Scheduler 选择节点并执行 Bind。
5. Kubelet 拉取镜像、创建容器、挂载卷并启动容器。

调度成功只说明 Pod 被分配到节点，不代表镜像拉取、卷挂载、容器启动和 Readiness 一定成功。排障要区分 FailedScheduling、镜像问题、挂载问题和应用启动问题。

## 2. Requests 与 Limits：调度和运行时的两种约束

- `requests.cpu` / `requests.memory`：调度器进行节点资源可分配量判断的主要依据；运行时也会据此参与资源保障和争用管理。
- `limits.cpu`：容器 CPU 使用上限，超出时通常通过 CFS quota 节流，而不是像内存一样立即终止进程。
- `limits.memory`：容器内存使用上限，超过后可能触发 cgroup OOM；具体被终止的进程由内核 OOM 机制根据进程和 cgroup 状态选择，不应简单理解为必然只杀掉触发分配的那个 goroutine 或业务进程。
- CPU 单位：`1` 表示一个逻辑 CPU 核；`100m` 表示 0.1 CPU。
- 内存单位：建议使用明确的 Mi/Gi，避免把 MB 与 Mi 混淆。

示例：

```yaml
resources:
  requests:
    cpu: "500m"
    memory: "512Mi"
  limits:
    cpu: "2"
    memory: "1Gi"
```

requests 不是应用实际使用量的预测值，而是调度与资源管理契约。requests 设置过低会造成节点过度承诺和资源争用；设置过高会降低集群装箱率，导致 Pod 无法调度。

## 3. CPU 与内存的故障表现不同

### CPU

CPU 是可压缩资源。容器达到 CPU limit 后通常被节流，进程仍然运行，但请求延迟可能升高、吞吐下降。

Go 服务常见表现：
- p95/p99 延迟上升，但进程没有退出。
- CPU throttling 指标增加。
- goroutine 数量和请求排队时间可能增加。
- 增加副本不一定立即改善：若节点 CPU 已饱和，可能只是把争用扩散。

### Memory

内存是不可压缩资源。容器超出内存 limit 时可能被 OOM Kill。

Go 服务需要同时关注：
- Go Heap 与非 Heap 内存。
- Goroutine 栈、GC 元数据、mmap、cgo 和本地库分配。
- 容器 cgroup 的实际内存，而不只是 Go runtime 的 Heap 指标。
- `GOMEMLIMIT` 是 Go runtime 的软内存管理目标，不是容器 OOM 的硬边界。

建议为 Go 服务留出非 Heap 内存余量，并通过压测观察峰值、GC 行为和容器 RSS，再确定 requests/limits。不要把 GOMEMLIMIT 直接设为容器 memory limit。

## 4. QoS Class 与驱逐行为

Kubernetes 根据容器 requests/limits 组合为 Pod 分配 QoS：

| QoS | 典型条件 | 特征 |
|---|---|---|
| Guaranteed | Pod 中每个容器的 CPU、内存 requests 与 limits 均设置且相等 | 资源保障级别最高 |
| Burstable | 至少设置了 requests 或 limits，但不满足 Guaranteed | 可突发，资源保障较弱 |
| BestEffort | 所有容器均未设置 CPU/内存 requests 和 limits | 资源压力下通常最先受影响 |

QoS 会影响节点压力下的驱逐行为，但不能把 QoS Class 直接当成固定的驱逐顺序。kubelet 执行节点压力驱逐时，还会综合考虑 Pod Priority、Pod 的实际资源使用是否超过 requests，以及超出 requests 的幅度等因素；因此 Burstable 并不意味着一定先于所有 Guaranteed Pod 被驱逐。Guaranteed 通常具有更强的资源保障，但仍可能因自身超出 memory limit、系统级 OOM 或节点故障而退出。

## 5. 节点可分配量与容量估算

节点的 Capacity 不等于 Pod 可使用的全部资源。需要关注：
- Capacity：节点总资源。
- Allocatable：扣除系统和 Kubernetes 组件预留后的可分配资源。
- 已调度 Pod 的 requests 总量。
- DaemonSet、系统组件和临时峰值开销。
- 磁盘、PID、网络和拓扑等非 CPU/内存约束。

粗略估算可调度副本数：

`N_cpu = floor(可分配 CPU / 单 Pod CPU request)`

`N_mem = floor(可分配内存 / 单 Pod 内存 request)`

实际副本上限不超过两者较小值，还要扣除系统开销、故障冗余和拓扑约束。容量规划不能只按平均使用量计算，应以峰值、增长率和 N-1 故障场景校验。

## 6. NodeSelector、Node Affinity 与 Taints/Tolerations

### NodeSelector

适合简单的硬约束：Pod 只能调度到带有指定 Label 的节点。

### Node Affinity

- requiredDuringSchedulingIgnoredDuringExecution：调度时必须满足。
- preferredDuringSchedulingIgnoredDuringExecution：满足时优先，但不是硬约束。
- IgnoredDuringExecution 表示节点标签后续变化不会自动驱逐已运行 Pod。

### Taints 与 Tolerations

Taint 由节点声明“哪些 Pod 不应调度到这里”；Toleration 表示 Pod 容忍对应污点，但不保证一定被调度到该节点。

常见效果：
- NoSchedule：阻止不容忍该污点的新 Pod 调度。
- PreferNoSchedule：尽量避免调度。
- NoExecute：可阻止新 Pod，并可驱逐不容忍污点的既有 Pod。

典型用途：隔离高性能节点、GPU 节点、基础设施节点和有特殊合规要求的工作负载。

## 7. Pod Affinity、Anti-Affinity 与拓扑分布

- Pod Affinity：让 Pod 靠近满足条件的其他 Pod。
- Pod Anti-Affinity：让 Pod 远离满足条件的 Pod。
- topologyKey 定义比较拓扑域，例如 kubernetes.io/hostname 或 topology.kubernetes.io/zone。

Topology Spread Constraints 用于将副本均匀分布到节点、机架或可用区。重点参数：
- maxSkew：不同拓扑域之间允许的最大副本数差。
- topologyKey：分布维度。
- whenUnsatisfiable：DoNotSchedule 或 ScheduleAnyway。
- labelSelector：统计哪些 Pod。

高可用不能只配置副本数。若所有副本落在同一节点或同一可用区，节点或可用区故障仍可能导致整体不可用。

### PodDisruptionBudget（PDB）的边界

- PDB 通过 `minAvailable` 或 `maxUnavailable` 描述自愿中断期间期望保留的可用副本，并主要由 Kubernetes Eviction API 在驱逐 Pod 时执行检查。
- 它主要约束节点维护、集群缩容等使用 Eviction API 的自愿驱逐；直接删除 Pod、节点突然宕机、容器崩溃等非自愿中断不能被 PDB 阻止。非自愿中断仍会影响预算状态，并可能使后续自愿驱逐被暂缓。
- Deployment/StatefulSet 控制器执行自身滚动更新时，不受 PDB 约束；发布可用性应另行配置 `maxUnavailable`、`maxSurge` 和 Readiness。
- PDB 不是高可用替代品：仍需多副本、跨节点/可用区分布、足够的故障冗余和正确的应用恢复能力。

## 8. HPA：基于指标的水平扩缩容

HPA 根据目标指标调整 Deployment 或 StatefulSet 的副本数。常见指标：
- CPU / Memory Resource Metrics。
- 自定义指标，例如每 Pod 请求数、队列积压。
- 外部指标，例如消息队列 lag、待处理任务量。

CPU 利用率通常以 Pod 对应容器的 CPU `requests` 为分母计算。因此 requests 设置不合理会直接影响 HPA 的扩缩容判断；若参与该 Resource Metric 计算的容器缺少 CPU request，Pod 的 CPU 利用率可能无法计算，HPA 对该指标的扩缩容判断会受阻，不能把缺失 request 当作利用率为 0。内存利用率型 Resource Metric 同样依赖相应的 memory request。

指标来源也要区分：CPU/内存 Resource Metrics 通常由 Metrics API 提供（常见部署为 metrics-server）；自定义指标通过 Custom Metrics API 提供，外部指标通过 External Metrics API 提供，后两者通常需要相应的 adapter/指标管道。Metrics API 不可用、指标缺失或采集延迟都会影响控制循环。HPA 是周期性控制器，不是即时扩容指令；从指标变化到新 Pod Ready 还包含采集、计算、调度、拉镜像和启动时间。

设计 HPA 时要考虑：
- minReplicas / maxReplicas。
- 指标采集延迟与缺失。
- scaleUp / scaleDown 行为策略和稳定窗口。
- 扩容启动时间、镜像拉取和 Readiness 时间。
- 下游数据库、Redis、消息队列的承载能力。

扩容只增加服务副本，不会自动增加所有下游容量。必须同时设置连接池上限、租户配额和下游并发预算。

## 9. VPA 与资源请求自动化

Vertical Pod Autoscaler 可根据历史使用情况建议或调整 Pod 资源 requests/limits（具体行为取决于 Update Mode 和组件配置）。

常见模式包括：
- Off：只提供建议。
- Initial：创建 Pod 时应用推荐值。
- Auto/Recreate 或其他版本支持的更新策略：可能通过重建 Pod 应用资源建议。

注意事项：
- VPA 与 HPA 同时基于 CPU/内存扩缩容时可能相互影响。
- 资源调整可能导致 Pod 重建和短时容量下降。
- 生产环境应先观察推荐值，再逐步自动化。
- 需要确认集群中 VPA 组件和版本支持情况。

## 10. Cluster Autoscaler 与节点池容量

HPA 扩 Pod，Cluster Autoscaler 根据不可调度 Pod 等信号调整节点数量；二者解决不同层级的问题。

扩容链路可能是：
1. 负载升高，HPA 增加副本。
2. 新 Pod 因资源不足进入 Pending。
3. Cluster Autoscaler 判断是否可通过增加节点解决。
4. 云平台创建节点，节点注册并 Ready。
5. Pod 被重新调度，镜像拉取和应用启动完成。

扩容存在时间延迟。对突发流量，应结合预留容量、节点池最小规模、预热副本和队列缓冲，而不是只依赖自动扩容。

缩容要考虑：
- 节点是否有不可驱逐 Pod。
- PDB 是否阻止驱逐。
- 本地临时数据是否可丢弃。
- 有状态卷是否支持迁移和重新挂载。
- 缩容是否造成连接中断或缓存冷启动。

## 11. Go 服务的容量治理实践

Go 服务在 Kubernetes 中需要建立跨层容量模型：

| 层次 | 关键预算 | 典型风险 |
|---|---|---|
| Pod | CPU、内存、FD、Goroutine | 节流、OOM、资源泄漏 |
| 进程 | Worker、队列、连接池 | 无界并发、排队膨胀 |
| 节点 | Allocatable、磁盘、网络 | 资源争用、驱逐 |
| 集群 | 节点池、拓扑、扩容延迟 | Pending、单 AZ 风险 |
| 下游 | DB/Redis/MQ 并发与连接 | 扩容放大下游压力 |

推荐做法：
1. 对 HTTP 请求、后台任务和长连接分别设定并发预算。
2. Worker Pool 与队列有界，队列长度按可接受排队时间和处理速率估算。
3. 对数据库连接池、Redis 连接池设置全局预算，避免副本扩容造成连接总量失控。
4. 结合 CPU throttling、容器 RSS、GC、请求延迟和队列积压分析瓶颈。
5. 通过压测验证单 Pod 吞吐、资源曲线和扩容后的下游承载能力。
6. 为节点故障、单可用区故障和扩容延迟预留容量。

## 12. CDN 控制面案例：配置发布服务的调度与弹性

假设 Go 配置发布控制面需要向数百台边缘节点编排配置下发任务：

- API 层处理用户请求，保持无状态，可由 Deployment 管理。
- 任务调度 Worker 使用有界队列和并发配额，避免副本扩容导致下游消息系统或数据库过载。
- 通过 HPA 观察任务积压、消费速率和 CPU 等指标，而不是只看 CPU。
- 使用 Pod Anti-Affinity 或 Topology Spread 将副本分散到不同节点和可用区。
- 通过 requests/limits 约束资源，结合 Go runtime 指标和 cgroup 指标识别内存压力。
- 对数据库连接数、消息消费者并发和边缘节点推送速率设置全局预算。

核心原则：控制面扩容不等于可以无限提高推送并发。系统吞吐必须受下游容量、租户公平性和边缘节点接收能力共同约束。

## 13. 常见故障与排查路径

| 现象 | 优先检查 | 可能原因 |
|---|---|---|
| Pod 长期 Pending | Events、describe、requests | 资源不足、亲和性或污点不匹配、卷拓扑冲突 |
| CPU 使用不高但延迟高 | throttling、线程/调度、下游延迟 | CPU limit 节流、锁竞争、下游阻塞 |
| Pod 频繁 OOMKilled | cgroup memory、RSS、Heap、GC | 内存峰值、非 Heap 占用、limit 过低 |
| HPA 不扩容 | Metrics API、目标指标、requests | 指标缺失、requests 不合理、扩缩容策略 |
| 扩容后 DB 故障 | 总连接数、连接池、查询并发 | 副本数增加放大下游压力 |
| 节点缩容失败 | PDB、不可驱逐 Pod、卷和本地数据 | 驱逐受阻或工作负载约束 |

建议排障顺序：先识别调度阶段还是运行阶段，再检查 Pod Events、节点 Allocatable、资源指标、调度约束和下游容量；不要仅凭 Pod Pending 或 OOM 状态直接修改资源参数。

## 14. 面试高频问题

### Q1：requests 和 limits 有什么区别？

requests 主要参与调度资源预留和资源争用管理；limits 限制容器运行时资源使用。CPU limit 通常导致节流，内存 limit 超出可能触发 OOM Kill。

### Q2：为什么 CPU limit 可能导致 Go 服务延迟抖动？

容器触发 CPU quota 后会被节流，即使节点整体仍有空闲 CPU，也可能在当前 quota 周期内无法继续运行。请求处理、GC 和调度都可能受影响。需要结合 throttling、延迟和实际 CPU 使用量判断是否设置了过紧的 limit。

### Q3：QoS Guaranteed 是否意味着不会 OOM？

不是。Guaranteed 影响资源压力下的驱逐优先级，但容器仍可能超出自身内存 limit，或遇到系统级 OOM。

### Q4：Pod Pending 如何排查？

查看 Events 中 FailedScheduling 的具体原因，再核对节点 Allocatable、Pod requests、Node/Pod Affinity、Taints/Tolerations、Topology Spread 和 PVC/卷拓扑。

### Q5：HPA 为什么不应该只看 CPU？

CPU 无法完整代表业务负载。异步任务可能主要受队列积压或下游等待影响；长连接服务也可能受连接数约束。应选择与瓶颈和业务目标相关的自定义或外部指标。

### Q6：HPA 和 Cluster Autoscaler 的职责区别？

HPA 调整工作负载副本数；Cluster Autoscaler 调整集群节点数以承载无法调度的 Pod。它们有不同的观察对象和响应延迟。

### Q7：为什么扩容后数据库可能先崩溃？

副本增加会放大每个 Pod 的连接池、并发请求和后台任务。如果没有全局连接与并发预算，扩容会把压力转移到数据库。应设置连接池上限、并发隔离和下游容量约束。

### Q8：如何保障跨可用区高可用？

使用拓扑分布约束或反亲和性分散副本，配合多可用区节点池、合理副本数、PDB 和容量冗余；还需验证单 AZ 故障时剩余容量是否足够。

### Q9：VPA 与 HPA 可以同时使用吗？

可以，但要谨慎。如果两者同时根据 CPU 或内存作出调整，可能出现相互影响。应明确指标职责，先观察 VPA 推荐，并测试资源更新造成的重建影响。

### Q10：Go 的 GOMEMLIMIT 应如何设置？

它是 Go runtime 的软内存目标，不是容器硬限制。应为 goroutine 栈、运行时元数据、非 Heap 分配和突发峰值留余量，并结合 cgroup RSS、Heap 和 GC 指标压测确定。

## 15. 两分钟面试表达

Kubernetes 调度与容量治理要分成两个阶段理解：调度阶段根据 requests、节点 Allocatable、亲和性、污点容忍和存储拓扑筛选节点；运行阶段由 cgroup 等机制约束 CPU 和内存。CPU 超限通常表现为 throttling 和延迟上升，内存超限则可能 OOM Kill。生产中还要结合 QoS、Topology Spread、HPA、VPA 和 Cluster Autoscaler 建立从 Pod 到节点再到集群的容量模型。对 Go 服务，不能只看 Go Heap 或 CPU 利用率，还要看容器 RSS、GC、goroutine、队列、连接池和下游容量。扩容必须受数据库、Redis、消息系统和租户配额约束，避免把服务端的局部瓶颈转移成下游雪崩。

## 16. 自测清单

- [ ] 能解释 Scheduler 的 Filter 与 Score 阶段。
- [ ] 能区分 requests、CPU limits 和 memory limits。
- [ ] 能说明 CPU throttling 与 OOMKilled 的不同表现。
- [ ] 能解释 Guaranteed、Burstable、BestEffort。
- [ ] 能基于 Allocatable 和 Pod requests 粗算节点容量。
- [ ] 能正确使用 Node Affinity、Taints/Tolerations。
- [ ] 能使用 Topology Spread 设计跨节点/可用区分布。
- [ ] 能解释 HPA、VPA 与 Cluster Autoscaler 的职责边界。
- [ ] 能为 Go 服务建立 Pod、节点、集群和下游的容量预算。
- [ ] 能按事件、指标和约束定位 Pending、OOM、扩容无效等问题。

## 17. 参考资料

- Kubernetes Scheduling: https://kubernetes.io/docs/concepts/scheduling-eviction/kube-scheduler/
- Resource Management for Pods and Containers: https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/
- Pod Quality of Service Classes: https://kubernetes.io/docs/concepts/workloads/pods/pod-qos/
- Assigning Pods to Nodes: https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/
- Pod Topology Spread Constraints: https://kubernetes.io/docs/concepts/scheduling-eviction/topology-spread-constraints/
- Horizontal Pod Autoscaling: https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/
- Vertical Pod Autoscaler: https://github.com/kubernetes/autoscaler/tree/master/vertical-pod-autoscaler
- Cluster Autoscaler: https://github.com/kubernetes/autoscaler/tree/master/cluster-autoscaler
- Go Runtime Environment Variables: https://pkg.go.dev/runtime
