# 第四十二课：云原生部署与 Kubernetes 运行治理——容器、探针、资源与弹性伸缩

> 目标：把 Go 服务从“本地可运行”推进到“容器中可稳定运行、可观测、可扩缩、可滚动升级”。重点理解 Go 进程生命周期与 Kubernetes Pod 生命周期之间的关系，并能为 CDN 控制面服务设计可靠的部署和运行策略。

## 1. 本课知识地图

本课聚焦运行平台，不重复前面课程的 API、服务安全、可观测性和服务可靠性基础。

- 容器构建：静态/动态链接、最小镜像、非 root、信号处理。
- Kubernetes 工作负载：Deployment、Pod、ReplicaSet、Service。
- 资源治理：requests、limits、CPU throttling、内存 OOM。
- 探针语义：startup、readiness、liveness。
- 生命周期：SIGTERM、preStop、terminationGracePeriodSeconds、连接排空。
- 发布策略：RollingUpdate、maxSurge、maxUnavailable、回滚。
- 弹性伸缩：HPA、指标选择、扩容延迟与冷启动。
- 配置和 Secret：ConfigMap、Secret、配置变更与进程内热加载。
- 调度与隔离：节点选择、亲和性、拓扑分布、PDB。
- 故障诊断：CrashLoopBackOff、OOMKilled、Pending、探针失败。
- CDN 场景：控制面 API、配置分发 Worker 与边缘节点管理服务。

## 2. 容器镜像设计

容器镜像应只包含运行服务所需的内容，减少攻击面、镜像体积和部署传输时间。

### 多阶段构建

典型流程：

1. Builder 阶段使用 Go 工具链编译。
2. 通过测试和静态检查后生成二进制。
3. Runtime 阶段只复制二进制、证书和必要配置。
4. 以非 root 用户运行。

示例 Dockerfile：

```dockerfile
FROM golang:1.24 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/server /server
USER nonroot:nonroot
ENTRYPOINT ["/server"]
```

说明：
- Go 版本应与项目的 go.mod、依赖和 CI 工具链保持一致；示例版本需按项目实际版本调整。
- `CGO_ENABLED=0` 适用于不依赖 CGO 的程序，不是所有项目都能无条件关闭 CGO。
- 使用 distroless 或 scratch 前，要确认时区、CA 证书、DNS、动态库和调试需求。
- `-trimpath` 可减少构建路径信息；`-ldflags="-s -w"` 可减小二进制，但会减少部分调试信息。
- 不要在镜像层写入生产密钥。

## 3. Kubernetes 核心对象与职责

| 对象 | 主要职责 | 设计关注点 |
|---|---|---|
| Pod | 运行一个或多个容器 | 生命周期、资源、探针 |
| Deployment | 声明式管理无状态副本 | 滚动升级、回滚 |
| ReplicaSet | 保持 Pod 副本数量 | 通常由 Deployment 管理 |
| Service | 为一组 Pod 提供稳定访问入口 | selector、端口、流量转发 |
| ConfigMap | 非敏感配置 | 变更传播和加载方式 |
| Secret | 敏感配置载体 | 加密存储、RBAC、外部密钥系统 |
| HPA | 按指标调整副本数 | 指标质量、扩缩容稳定性 |
| PDB | 约束自愿中断 | 维护窗口与可用副本 |

Deployment 适合无状态服务。需要持久化状态或稳定网络身份时，再评估 StatefulSet；不要为了“看起来更高级”而使用不匹配的工作负载类型。

## 4. requests、limits 与 Go 资源行为

### CPU

- `requests.cpu` 是调度器进行资源放置时的重要依据，也是部分平台计算相对 CPU 权重的基础。
- `limits.cpu` 限制容器可使用的 CPU 时间，超出时可能发生 throttling。
- CPU limit 过低会让 Go 服务在突发流量或 GC 阶段被节流，表现为延迟上升、吞吐下降。
- 是否设置 CPU limit 应结合平台策略、隔离要求和压测结果决定，不应照抄统一模板。

### Memory

- `requests.memory` 影响调度容量预留。
- `limits.memory` 是容器内存上限，超过后可能触发 OOM Kill。
- Go 堆内存并不等于容器总内存；还要考虑 goroutine 栈、运行时元数据、CGO/native 分配、映射文件和其他进程。
- Go 运行时的内存限制配置应与容器限制协调，例如评估 `GOMEMLIMIT`，并保留非堆内存余量。
- 不要把 GOMEMLIMIT 设为容器 memory limit 的 100%，否则 native memory 和运行时额外开销可能导致 OOM。

示例资源片段：

```yaml
resources:
  requests:
    cpu: "500m"
    memory: "512Mi"
  limits:
    cpu: "2"
    memory: "1Gi"
```

以上只是演示结构，不是生产容量建议。最终值应通过代表性负载压测、峰值观测和故障场景验证。

## 5. 探针：startup、readiness、liveness

三种探针解决不同问题，不应使用同一个“健康检查”概念混为一谈。

- **Startup Probe**：应用启动是否完成。在启动探针成功前，liveness 和 readiness 不会执行。适合启动耗时不稳定的服务。
- **Readiness Probe**：当前实例是否应该接收新流量。失败时 Pod 通常会从 Service 可用端点中移除。
- **Liveness Probe**：进程是否陷入无法自行恢复的状态。失败可能导致容器重启。

设计原则：
- Readiness 可以检查关键依赖是否满足接流量条件，但要避免瞬时依赖抖动导致全体实例同时摘流。
- Liveness 应尽量只判断进程自身是否还能工作，不要把数据库短暂不可用直接判定为进程死亡。
- 探针接口应轻量、快速、有超时，不应触发昂贵的全链路检查。
- 启动时间长的服务优先配置 startupProbe，而不是无限放大 liveness 初始延迟。

## 6. Go 服务的优雅终止

Pod 进入终止流程后，`terminationGracePeriodSeconds` 的倒计时开始。对配置了 `preStop` Hook 的普通容器，kubelet 会先执行 Hook；Hook 完成后，容器运行时再向容器主进程（通常是 PID 1）发送 SIGTERM。宽限期耗尽后，仍未退出的进程会被强制终止（通常是 SIGKILL）。因此，`preStop` 执行时间包含在宽限期内，不是额外赠送的时间；强制删除、节点失联等场景也不能保证应用一定有完整的优雅退出窗口。

Go 服务应主动处理终止信号：

```go
ctx, stop := signal.NotifyContext(
    context.Background(),
    syscall.SIGINT,
    syscall.SIGTERM,
)
defer stop()

srv := &http.Server{
    Addr:    ":8080",
    Handler: handler,
}

go func() {
    if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
        log.Printf("http server failed: %v", err)
    }
}()

<-ctx.Done()

shutdownCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
defer cancel()

if err := srv.Shutdown(shutdownCtx); err != nil {
    log.Printf("graceful shutdown failed: %v", err)
    _ = srv.Close()
}
```

生产实现还应覆盖：
- 停止接收新任务和新连接。
- 将 Readiness 置为 false，给流量摘除留出传播时间。
- 等待正在处理的 HTTP 请求完成。
- 停止 Worker 拉取新消息，处理已领取任务。
- 关闭数据库、Redis、消息客户端等依赖。
- 对无法在宽限期内完成的任务定义可恢复语义，不能无限等待。

时序边界：Pod 终止时，控制面会启动 EndpointSlice/Service 端点更新；这与 kubelet 执行 `preStop`、随后发送 SIGTERM 的过程并非一个可供应用依赖的全局串行流程。端点摘除存在传播延迟，不能假设收到 SIGTERM 时所有代理和客户端都已停止向该 Pod 发流量。应用应主动将 Readiness 置为 false、停止接收新工作，并为端点传播和在途请求预留时间。`preStop` 与信号处理必须共享同一宽限期预算；必要时在 Hook 中完成 drain 协调，但避免长时间 sleep 代替真实状态判断。

## 7. Deployment 滚动升级

滚动升级要同时考虑可用性、容量和版本兼容性。

关键参数：
- `maxSurge`：升级期间允许额外创建的 Pod 数量或比例。
- `maxUnavailable`：升级期间允许不可用的 Pod 数量或比例。
- `minReadySeconds`：Pod Ready 后需稳定多久才视为可用。
- `progressDeadlineSeconds`：Deployment 进度超时阈值。

常见策略：
- 对关键在线 API，通常希望 `maxUnavailable` 较低，避免升级时容量骤降。
- 资源紧张的集群需要控制 `maxSurge`，否则新旧 Pod 并存可能造成节点资源不足。
- Readiness 必须真实反映实例是否能接收流量。
- 数据库 Schema、消息 Schema 和 API 契约应支持新旧版本短期共存。
- 回滚不等于自动撤销数据库变更，数据迁移应采用 Expand-and-Contract。

示例：

```yaml
strategy:
  type: RollingUpdate
  rollingUpdate:
    maxSurge: 1
    maxUnavailable: 0
```

该配置可能提高升级期间的可用性，但需要集群有额外容量，并非所有规模和工作负载都适用。

## 8. HPA 与弹性伸缩

HPA 根据观测指标调整工作负载副本数。常见指标包括 CPU、内存和自定义业务指标。

CPU 利用率型 HPA 的关键是理解：
- CPU 利用率通常以 Pod 对应容器的 CPU `requests` 为分母；参与计算的容器缺少 CPU request 时，该 Pod 的 CPU 利用率可能无法计算，而不是按 0 处理。
- request 配置不合理会导致扩缩容判断失真。
- CPU 不能反映所有瓶颈，例如外部 API 等待、队列积压和连接数压力。
- 扩容需要经历指标采集、决策、调度、镜像拉取和应用启动，存在延迟。

对异步 Worker，可考虑队列积压、最老消息年龄、消费吞吐等自定义指标；对网络服务，可综合请求速率、并发请求数、延迟和资源指标。

扩缩容设计还要考虑：
- minReplicas / maxReplicas。
- scaleUp / scaleDown 行为与稳定窗口。
- 冷启动、缓存预热和连接池建立成本。
- 下游数据库、Redis、消息系统的承载上限。
- 扩容不能无限放大下游压力，应配合全局并发预算和依赖限流。

## 9. 配置和 Secret 的运行时治理

ConfigMap / Secret 的更新不意味着 Go 进程中的配置对象自动更新。

常见方式：
1. 环境变量：通常在容器启动时注入；更新 ConfigMap 不会自动改变已运行进程的环境变量。
2. Volume 挂载：文件内容可能随投影更新，但应用仍需主动检测并重新加载。
3. 滚动重启：配置变化触发新 Pod，简单可靠，但会带来发布过程。
4. 动态配置服务：应用订阅或拉取配置，并通过原子快照切换。

Go 动态配置应遵循：
- 解析和校验在新配置生效前完成。
- 配置对象发布后不可变，避免并发读写数据竞争。
- 使用 atomic.Pointer 或受保护的指针切换配置快照。
- 失败时保留旧配置，不允许半更新状态。
- Secret 变更应考虑连接重建、凭证轮换和旧凭证撤销窗口。

## 10. 调度、拓扑与可用性

多副本并不自动等于高可用。如果所有 Pod 被调度到同一节点或同一故障域，节点故障仍可能导致整体不可用。

常见机制：
- NodeSelector / NodeAffinity：约束或偏好节点。
- Pod Anti-Affinity：避免副本集中在同一节点或拓扑域。
- Topology Spread Constraints：按节点、可用区等维度分散副本。
- PodDisruptionBudget：限制自愿驱逐时的不可用副本数。
- Taints / Tolerations：隔离专用节点池。

PDB 主要约束自愿中断，不保证节点突然宕机时仍满足可用副本数，也不替代 Deployment 的滚动升级策略。

## 11. 常见故障诊断

| 现象 | 可能原因 | 优先检查 |
|---|---|---|
| Pending | 资源不足、亲和性冲突、PVC 未绑定 | Pod Events、调度器事件、节点资源 |
| CrashLoopBackOff | 启动失败、配置错误、探针失败、进程崩溃 | previous logs、退出码、探针事件 |
| OOMKilled | 内存峰值超过限制、内存泄漏、并发突增 | 容器内存曲线、Heap Profile、GOMEMLIMIT |
| CPU throttling | CPU limit 过低或突发负载 | cgroup throttling 指标、CPU request/limit |
| Readiness 失败 | 依赖未就绪、探针过严、启动未完成 | Probe 配置、应用健康状态 |
| 发布卡住 | 新 Pod 不 Ready、容量不足、镜像拉取失败 | Deployment conditions、ReplicaSet、Events |
| 终止超时 | 请求或任务未排空、宽限期不足 | SIGTERM 日志、活动请求、Worker 状态 |

排障顺序建议：先看工作负载状态和 Events，再看容器日志与退出原因，随后检查资源、探针、依赖和应用内部指标。不要一开始就通过增加副本掩盖根因。

## 12. CDN 控制面部署案例

假设系统包含 API 服务、配置发布 Worker 和节点状态接收服务：

- API 服务：无状态 Deployment，通过 Service 暴露；Readiness 反映是否能接收新请求。
- 发布 Worker：按队列积压和消费能力伸缩；终止时停止领取新任务，已领取任务按租约和幂等机制恢复。
- 节点状态服务：按连接数、请求速率和内存压力评估容量；长连接需要明确排空与重连策略。
- 配置：普通运行参数与敏感凭证分离；配置快照校验通过后原子切换。
- 发布：先小比例灰度，观察错误率、延迟、重启、CPU throttling 和队列积压，再扩大范围。
- 高可用：副本跨节点/可用区分布；PDB 约束通过 Eviction API 发起的自愿驱逐，Deployment 滚动升级则由 `maxSurge`、`maxUnavailable` 和 Readiness 等发布策略控制。两者分别覆盖维护驱逐与版本替换，不能互相替代。
- 依赖保护：HPA 扩容必须受数据库连接预算、Redis 连接预算和消息消费配额约束。

这是一套设计练习。具体副本数、资源值、伸缩阈值和发布比例必须由真实容量数据决定。

## 13. 故障演练与验收

至少验证以下场景：

1. 删除一个 Pod：Service 流量是否转移，剩余容量是否足够。
2. 滚动升级期间持续压测：错误率和 P99 延迟是否在目标范围。
3. 向进程发送 SIGTERM：请求和任务是否按预期排空。
4. 人为降低 memory limit：是否能及时发现 OOM 风险并定位。
5. 制造 CPU throttling：是否能从容器指标识别节流。
6. 暂停关键依赖：Readiness、降级和恢复行为是否合理。
7. Worker 扩容和缩容：是否出现重复处理、任务丢失或下游过载。
8. 配置更新失败：旧配置是否继续服务，是否产生明确告警。
9. 节点维护驱逐：PDB 是否符合维护目标。
10. 回滚应用版本：新旧版本对数据库和消息 Schema 是否兼容。

## 14. 高频面试题

**Q1：Docker 多阶段构建解决什么问题？**

将编译工具链与运行环境分离，最终镜像只保留运行所需文件，降低镜像体积和攻击面，也避免把源码和构建工具带入生产镜像。

**Q2：Go 服务为什么要关注 CGO_ENABLED？**

CGO 会影响二进制是否依赖 C 工具链和动态库。关闭 CGO 可以简化部分静态部署，但若依赖使用 CGO 或系统动态库，就必须验证兼容性，不能机械设置为 0。

**Q3：readiness 和 liveness 有什么区别？**

Readiness 决定实例是否接收流量；Liveness 判断进程是否需要重启。依赖短暂不可用通常不应直接触发 Liveness 失败，否则可能造成重启风暴。

**Q4：startupProbe 解决什么问题？**

它为启动较慢的应用提供独立启动检测窗口。在启动探针成功前，liveness 和 readiness 不执行，避免启动过程被过早判定失败。

**Q5：Kubernetes 终止 Pod 时，Go 服务需要做什么？**

处理 SIGTERM，停止接收新流量和新任务，关闭 Listener，排空正在处理的请求，完成或释放已领取任务，并在宽限期内关闭依赖。

**Q6：为什么 CPU limit 可能导致 Go 服务延迟升高？**

容器用尽 CPU quota 后会被 throttling。即使节点还有空闲 CPU，容器也可能暂时无法继续运行，导致请求排队、GC 和调度延迟增加。

**Q7：GOMEMLIMIT 应该设置成容器 memory limit 吗？**

不建议简单设置为相等。容器内存还包括非 Go 堆内存、栈、运行时元数据和 native 分配，应预留安全余量并通过压力测试校准。

**Q8：HPA 为什么不一定能及时解决流量突增？**

指标采集、决策、Pod 调度、镜像拉取和应用预热都需要时间。突发流量必须由预留容量、限流、队列缓冲和快速降级共同应对。

**Q9：Deployment 滚动升级如何避免服务容量下降？**

合理配置 maxUnavailable 和 maxSurge，确保新 Pod Ready 后再替换旧 Pod，同时预留节点容量、配置正确的 Readiness，并验证新旧版本兼容。

**Q10：PDB 能保证服务不会中断吗？**

不能。PDB 主要限制自愿中断时的驱逐行为，不防止节点故障、进程崩溃或所有副本同时失效。

**Q11：ConfigMap 更新后 Go 应用会自动读取新值吗？**

不会自动更新进程内配置。环境变量通常要重启容器；Volume 文件更新后应用也需要主动检测和重新加载，动态切换应采用校验后的不可变配置快照。

**Q12：HPA 扩容越多越好吗？**

不是。扩容会增加数据库、缓存和消息系统压力。必须将副本数、每 Pod 并发、连接池和下游容量放在统一预算中设计。

## 15. 两分钟面试表达

我会把 Go 服务的云原生运行治理拆成构建、资源、健康检查、生命周期、发布和弹性六个方面。构建阶段采用多阶段镜像，运行容器尽量使用非 root 和最小运行环境，同时确认 CGO 与证书等依赖。资源方面结合压测设置 CPU 和内存 requests/limits，并关注 CPU throttling、OOM 和 GOMEMLIMIT 的余量。探针上区分 startup、readiness 和 liveness，避免把依赖抖动变成重启风暴。终止时处理 SIGTERM，先摘流，再停止领取新任务并排空在途请求。发布使用滚动升级，结合 maxSurge、maxUnavailable、PDB 和新旧版本兼容策略。HPA 不只看 CPU，也要结合队列积压等业务指标，同时保护数据库和 Redis 等下游。最后通过 Pod 删除、滚动升级、OOM、依赖故障和节点驱逐演练验证设计。

## 16. 自测清单

- [ ] 能解释多阶段构建、非 root 和最小运行镜像。
- [ ] 能说明 CGO_ENABLED 对部署的影响。
- [ ] 能区分 Pod、Deployment、ReplicaSet 和 Service。
- [ ] 能解释 CPU throttling 与 OOMKilled。
- [ ] 能区分 startup、readiness 和 liveness。
- [ ] 能实现 Go SIGTERM 处理和 HTTP 优雅关闭。
- [ ] 能解释 maxSurge、maxUnavailable 和 PDB 的边界。
- [ ] 能设计 HPA 指标并考虑扩容延迟。
- [ ] 能说明 ConfigMap 更新与进程内配置热加载的差异。
- [ ] 能设计跨节点/可用区的副本分布。
- [ ] 能排查 Pending、CrashLoopBackOff 和发布卡住。
- [ ] 能把 Kubernetes 扩容与下游容量预算关联起来。

## 17. 参考资料

- Kubernetes: [Configure Liveness, Readiness and Startup Probes](https://kubernetes.io/docs/concepts/configuration/liveness-readiness-startup-probes/)
- Kubernetes: [Pod Lifecycle](https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/)
- Kubernetes: [Deployments](https://kubernetes.io/docs/concepts/workloads/controllers/deployment/)
- Kubernetes: [Resource Management for Pods and Containers](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/)
- Kubernetes: [Horizontal Pod Autoscaling](https://kubernetes.io/docs/tasks/run-application/horizontal-pod-autoscale/)
- Kubernetes: [Pod Disruption Budgets](https://kubernetes.io/docs/tasks/run-application/configure-pdb/)
- Go: [信号通知与 Context](https://pkg.go.dev/os/signal)
- Go: [net/http Server.Shutdown](https://pkg.go.dev/net/http#Server.Shutdown)
- Go: [运行时环境变量 GOMEMLIMIT](https://pkg.go.dev/runtime)
