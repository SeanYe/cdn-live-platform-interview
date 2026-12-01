# 第四十九课：Kubernetes 生产故障诊断——分层排查、证据链与应急处置

## 一、学习目标

本课聚焦 Kubernetes 上 Go 服务的生产故障诊断。目标不是记忆 kubectl 命令，而是建立从用户症状到基础设施根因的分层排查方法，并在处置过程中控制影响范围、保留证据、验证恢复。

完成本课后，应能够：

- 根据错误率、延迟、吞吐量和饱和度判断故障影响面。
- 沿请求链路定位 Go 进程、Pod、节点、网络、存储和集群控制面的异常。
- 使用 Events、状态字段、日志、Metrics、Tracing 和节点证据构建时间线。
- 区分症状、直接原因、根因和放大因素。
- 执行安全的止血、恢复、回滚和事后复盘。

## 二、故障诊断的基本原则

### 2.1 先确认影响，再定位组件

首先回答四个问题：

1. 哪些 API、租户、地域或边缘节点受到影响？
2. 故障从什么时间开始，是否与发布、配置变更或流量变化相关？
3. 是所有实例异常，还是单个 Pod、节点或可用区异常？
4. 当前主要表现是不可用、延迟升高、数据错误，还是容量不足？

不要一开始就重启 Pod。重启可能暂时恢复服务，也可能清除现场、触发级联重试，甚至让问题扩大。

### 2.2 建立证据链

推荐按以下顺序收集证据：

- 用户侧：请求失败率、超时率、业务错误码、受影响范围。
- 服务侧：Go 应用日志、pprof、Metrics、Tracing、依赖调用结果。
- 工作负载侧：Pod 状态、重启次数、容器退出码、探针事件。
- 节点侧：CPU、内存、磁盘、网络、内核与 kubelet 日志。
- 集群侧：调度事件、控制器状态、API Server、DNS、CNI、CSI 状态。
- 变更侧：镜像、配置、资源规格、策略、依赖版本和发布记录。

所有证据尽可能统一时间基准，并记录采集时间、对象名称、Namespace、Node 和变更版本。

## 三、第一层：从 Kubernetes 对象状态入手

### 3.1 常用命令

```bash
kubectl get pods -n <namespace> -o wide
kubectl describe pod <pod> -n <namespace>
kubectl get events -n <namespace> --sort-by=.lastTimestamp
kubectl logs <pod> -n <namespace> --all-containers --since=30m
kubectl logs <pod> -n <namespace> --previous
kubectl get deploy,rs,sts,ds -n <namespace>
kubectl get nodes -o wide
```

命令中的占位符需要替换为实际 Namespace 和对象名称。生产环境执行前应确认当前 kube-context，避免误操作集群。

### 3.2 Pod 状态不能只看 Running

| 状态或现象 | 重点检查 |
|---|---|
| Pending | 调度失败事件、资源请求、污点容忍、PVC 绑定 |
| ImagePullBackOff | 镜像地址、Tag/Digest、仓库凭证、网络和限流 |
| CrashLoopBackOff | 当前与上一次容器日志、退出码、启动参数、依赖和探针 |
| OOMKilled | 容器内存限制、实际工作集、堆外内存、峰值和并发 |
| Running 但 NotReady | Readiness 探针、依赖初始化、连接池和业务就绪条件 |
| Terminating 卡住 | Finalizer、卷卸载、优雅退出、节点或 kubelet 状态 |

Pod 显示 Running 只代表容器处于运行状态，不等于服务已就绪，也不代表业务请求正常。

### 3.3 区分容器重启与 Pod 重建

- 容器重启：Pod UID 可能不变，检查 restartCount、lastState 和 previous logs。
- Pod 重建：Pod UID 改变，检查 Deployment/ReplicaSet/StatefulSet 控制器行为和事件。
- 节点驱逐：检查 Evicted、节点压力和 kubelet eviction 事件。
- 节点失联：检查 Node Ready 状态、Lease、网络和节点系统日志。

## 四、第二层：Go 进程与容器资源诊断

### 4.1 CPU 异常

观察：

- 容器 CPU 使用量与 requests/limits 的关系。
- CPU throttling 时间和次数。
- Go CPU profile 中热点函数、锁竞争和 GC 开销。
- 请求量、并发数、批处理规模是否同步增长。

常见误区：CPU 使用率没有达到节点总核数，并不意味着容器没有被限流。CPU limit 是容器级约束，应结合 throttling 指标判断。

### 4.2 内存异常

重点区分：

- Go Heap：Go 堆对象及其分配、存活情况。
- Go 栈：Goroutine 栈及其增长。
- Off-heap：Cgo、映射文件、部分网络缓冲区及其他非 Go 堆内存。
- Runtime 元数据、共享库和进程其他内存。
- 容器 cgroup 统计口径与进程 RSS 的差异。

常用诊断：

```bash
kubectl top pod <pod> -n <namespace>
kubectl describe pod <pod> -n <namespace>
go tool pprof http://<pod-address>:<port>/debug/pprof/heap
go tool pprof http://<pod-address>:<port>/debug/pprof/profile
```

pprof 端点不应直接暴露到公网。生产环境应通过受控网络、鉴权或临时诊断通道访问，并遵循数据安全要求。

### 4.3 Goroutine 与连接泄漏

检查：

- Goroutine 数量是否持续增长。
- 是否存在阻塞在 channel、Mutex、网络读写或 WaitGroup 的调用栈。
- 下游请求是否缺少 Context Deadline。
- HTTP Response Body 是否关闭。
- 后台任务是否能响应取消信号。
- 连接池是否有上限，空闲连接是否正确回收。

```bash
curl -s http://<pod-address>:<port>/debug/pprof/goroutine?debug=2
curl -s http://<pod-address>:<port>/debug/pprof/block
curl -s http://<pod-address>:<port>/debug/pprof/mutex
```

Goroutine 数量高本身不是根因。应结合增长趋势、调用栈聚类、请求量和资源消耗判断。

## 五、第三层：探针与服务可用性

### 5.1 三类探针的职责

- Startup Probe：保护启动较慢的应用，成功前不执行存活与就绪探针。
- Liveness Probe：判断进程是否处于无法自行恢复的状态，失败达到阈值后触发重启。
- Readiness Probe：判断实例能否接收业务流量，失败时从 Service 可用端点中摘除。

不要把所有下游依赖都放进 Liveness Probe。数据库短暂不可用若导致所有 Pod 被重启，可能形成重启风暴。

### 5.2 Go 服务的探针设计

建议：

- Startup 检查进程启动和必要初始化是否完成。
- Liveness 检查进程内部是否仍能推进关键工作，不依赖每个外部下游都健康。
- Readiness 检查实例是否具备处理当前业务流量的条件。
- 探针接口应轻量、快速、有明确超时。
- 为启动时间、探针周期、超时和失败阈值设置合理预算。

## 六、第四层：Service、DNS 与网络诊断

### 6.1 Service 无法访问

按路径逐段验证：

1. 客户端是否解析到预期 Service DNS。
2. Service selector 是否匹配 Pod Labels。
3. EndpointSlice 是否包含 Ready 后端。
4. Service port 与 targetPort 是否匹配。
5. Pod 是否监听正确地址和端口。
6. NetworkPolicy、CNI、路由、iptables 或 eBPF 数据面是否阻断。
7. 节点 conntrack、SNAT 端口和 MTU 是否异常。

```bash
kubectl get svc,endpointslice -n <namespace>
kubectl describe svc <service> -n <namespace>
kubectl get networkpolicy -n <namespace>
kubectl exec -n <namespace> <pod> -- nslookup <service>
kubectl exec -n <namespace> <pod> -- sh -c 'wget -S -O- http://<service>:<port>/healthz'
```

容器镜像可能没有 nslookup、wget 或 shell。必要时使用经过审批的临时诊断容器，不要假设生产镜像包含调试工具。

### 6.2 DNS 异常

区分：

- DNS 查询超时。
- NXDOMAIN（名称不存在）。
- SERVFAIL（解析服务处理失败）。
- 解析结果错误或缓存过期。
- 客户端连接复用、搜索域和 ndots 配置导致的额外查询。

检查 CoreDNS Pod、Service、上游 DNS、查询延迟和错误率。不要把所有连接失败都归因于 DNS。

### 6.3 网络间歇性故障

重点观察：

- TCP 重传、连接超时和 Reset。
- conntrack 表使用率与丢弃计数。
- SNAT 端口耗尽。
- MTU 不一致造成的大包丢失。
- 跨节点、跨可用区链路差异。
- NetworkPolicy 更新与 CNI 规则同步延迟。

网络诊断应从同节点与跨节点对照、同可用区与跨可用区对照入手，逐步缩小故障边界。

## 七、第五层：存储与节点故障

### 7.1 PVC 与挂载异常

检查：

```bash
kubectl get pvc,pv -n <namespace>
kubectl describe pvc <pvc> -n <namespace>
kubectl describe pod <pod> -n <namespace>
kubectl get storageclass
```

关注 Pending、FailedAttachVolume、FailedMount、CSI Controller/Node Plugin 状态、卷拓扑约束、访问模式和云盘配额。

### 7.2 节点压力与驱逐

检查：

- MemoryPressure、DiskPressure、PIDPressure。
- Node Ready 与 kubelet 心跳。
- 磁盘 inode、容器日志和临时存储。
- Pod 的 ephemeral-storage requests/limits。
- 系统 OOM 与 kubelet eviction 记录。

不要仅凭 Pod 被驱逐就认定应用内存泄漏。驱逐可能来自节点磁盘、inode 或内存压力。

## 八、第六层：控制面与调度异常

### 8.1 Pod 长期 Pending

依次排查：

- Scheduler Events 中的具体失败原因。
- 节点可分配资源与 Pod requests。
- Node Selector、Affinity、Topology Spread。
- Taints/Tolerations。
- PVC 与拓扑绑定约束。
- ResourceQuota、LimitRange 和准入策略。
- 镜像拉取及节点可用性。

### 8.2 控制器状态不一致

对比期望状态与实际状态：

- Deployment desired/updated/available replicas。
- StatefulSet 当前、更新和就绪副本。
- DaemonSet desired/current/ready。
- HPA 当前指标、目标值和副本数。
- Operator 的 CR Spec、Status、Conditions 和 Reconcile Events。

控制器的重试是自愈机制的一部分。应查明为什么期望状态无法收敛，而不是简单重复删除资源。

## 九、故障处置：止血、恢复与验证

### 9.1 标准应急流程

1. 确认告警真实性和影响范围。
2. 建立事件时间线，冻结非必要变更。
3. 选择最小风险的止血动作。
4. 观察错误率、延迟、容量和依赖指标。
5. 执行恢复或回滚。
6. 验证业务正确性、数据完整性和后台任务状态。
7. 保留证据并记录每一步操作。
8. 故障解除后完成复盘和改进项跟踪。

### 9.2 常见处置动作及风险

| 动作 | 适用条件 | 主要风险 |
|---|---|---|
| 摘除异常实例 | 已确认单实例异常且剩余容量充足 | 其余实例过载 |
| 回滚应用版本 | 故障与版本变更有明确关联 | 数据库或消息契约不兼容 |
| 扩容副本 | 容量不足且集群有可用资源 | 下游压力增加、调度失败 |
| 重启 Pod | 进程失去恢复能力且证据已采集 | 现场丢失、重启风暴 |
| 限流或降级 | 下游过载或系统接近饱和 | 业务功能受限 |
| 切换流量 | 有健康备用地域或集群 | 状态同步、缓存和数据一致性风险 |

任何变更都应先确认权限、目标环境、影响范围和回退路径。不要在没有容量验证时盲目扩容。

## 十、CDN 控制面故障演练案例

### 场景：配置发布后部分边缘节点无法获取新配置

症状：

- 控制面显示发布任务已创建。
- 部分边缘节点仍使用旧版本。
- 个别节点拉取配置超时。
- 管理 API 延迟上升。

排查顺序：

1. 按地域、运营商、节点版本统计失败比例，确认是否集中在特定区域。
2. 检查发布任务状态、目标节点集合和版本号。
3. 检查控制面 API、消息队列和配置存储的延迟、错误率。
4. 检查边缘节点 DNS、路由、TLS、连接池和超时。
5. 对比异常节点与正常节点的镜像、配置、网络和时间同步。
6. 检查节点是否离线、是否存在积压任务，以及重试是否有退避和抖动。
7. 采取限速重试、暂停继续发布或回退到已验证版本等措施。
8. 验证节点报告版本、配置校验结果和实际业务行为。

关键设计要求：

- 发布任务需要可追踪的唯一 ID 和单调递增版本。
- 节点上报应包含期望版本、实际版本、状态和错误原因。
- 重试必须有上限、退避、抖动和死信/人工处理路径。
- 控制面不能仅凭任务已投递就认定边缘节点已生效。
- 回滚配置前应确认新旧版本兼容，以及回滚是否影响正在执行的任务。

## 十一、面试高频问题

### 1. Pod 显示 Running，但接口访问失败，如何排查？

先确认 Readiness 与 EndpointSlice，再检查 Service selector、端口映射、应用监听地址、DNS、NetworkPolicy 和 CNI。同步查看应用日志、请求指标和节点网络证据，按链路逐段验证。

### 2. Go 服务频繁 OOMKilled，如何定位？

先确认容器退出原因与内存限制，再结合 cgroup 指标、容器工作集、Go Heap Profile、分配速率、GC 和 Goroutine 趋势判断。若进程 RSS 明显高于 Go Heap，应进一步检查堆外内存、Cgo、映射文件和运行时开销。

### 3. 为什么不建议用 Liveness 检查所有下游？

下游故障可能使所有实例同时判定自身不健康并重启，造成重启风暴。Liveness 应判断进程是否可自愈；Readiness 才决定实例是否接收流量，并且依赖检查需要有超时和隔离。

### 4. 如何判断是应用问题还是节点问题？

对比同一节点不同 Pod、不同节点相同版本 Pod，以及同地域不同节点的指标。若多个无关工作负载同时异常，优先检查节点和基础设施；若仅特定版本或服务异常，优先检查应用和配置。最终以证据验证，不凭单一现象下结论。

### 5. 生产事故中为什么不能先重启再分析？

重启可能清除进程现场和关键指标，也可能触发缓存冷启动、连接重建和流量迁移。应先采集必要证据，再选择影响面最小的恢复动作；若业务止血优先，也要记录操作时间与对象。

### 6. 如何避免扩容导致故障进一步恶化？

扩容前评估节点余量、调度约束、下游容量、连接池和外部配额。扩容后观察队列长度、下游延迟、错误率和资源饱和度，必要时通过限流和并发上限控制放大效应。

## 十二、两分钟面试表达

我会采用分层、证据驱动的方式排查 Kubernetes 上的 Go 服务故障。首先从用户影响和 RED 指标确认故障范围，再看 Pod 状态、Events、容器退出原因和探针结果；随后进入 Go 进程层，分析 CPU、内存、Goroutine、连接池和 pprof。若应用侧证据不足，再沿 Service、EndpointSlice、DNS、NetworkPolicy、CNI、存储和节点资源逐层排查。整个过程中把发布和配置变更纳入时间线，区分症状、直接原因、根因与放大因素。处置上优先选择影响面最小的止血动作，重启、扩容或回滚前评估级联风险，恢复后验证业务指标和数据正确性，并将根因、证据和改进项沉淀到复盘中。

## 十三、自测清单

- [ ] 能区分 Pending、CrashLoopBackOff、OOMKilled、NotReady 和 Evicted。
- [ ] 能使用 describe、events、logs --previous 建立 Pod 故障时间线。
- [ ] 能解释 Go Heap、RSS、容器工作集和 cgroup 统计的差异。
- [ ] 能用 pprof 分析 CPU、Heap、Goroutine、Block 和 Mutex。
- [ ] 能解释 Startup、Liveness、Readiness 的职责边界。
- [ ] 能沿 Service、EndpointSlice、DNS、NetworkPolicy 和 CNI 排查网络故障。
- [ ] 能定位 PVC、CSI、节点压力和驱逐问题。
- [ ] 能评估重启、扩容、限流、切流和回滚的风险。
- [ ] 能用 CDN 配置发布案例讲清楚证据链和恢复验证。

## 十四、参考资料

- Kubernetes：Debugging Applications — https://kubernetes.io/docs/tasks/debug/
- Kubernetes：Troubleshooting Applications — https://kubernetes.io/docs/tasks/debug/debug-application/
- Kubernetes：Debugging Nodes — https://kubernetes.io/docs/tasks/debug/debug-cluster/
- Kubernetes：Configure Liveness, Readiness and Startup Probes — https://kubernetes.io/docs/tasks/configure-pod-container/configure-liveness-readiness-startup-probes/
- Kubernetes：Resource Management for Pods and Containers — https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/
- Go pprof — https://go.dev/blog/pprof
- Go Diagnostics — https://go.dev/doc/diagnostics
