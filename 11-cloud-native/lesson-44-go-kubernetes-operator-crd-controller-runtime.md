# 第四十四课：Kubernetes Operator 实战——CRD、Controller 与声明式自动化

> 本课目标：理解 Kubernetes Operator 的设计模型，能够用 Go 和 controller-runtime 设计一个可恢复、幂等、可观测的控制器，并解释其在 CDN 配置与边缘节点管理中的应用。

## 1. 为什么需要 Operator

Kubernetes 内置控制器管理 Deployment、StatefulSet、Service 等通用资源，但业务系统通常还有更高层的运维意图，例如：

- 创建一组服务，同时配置依赖、权限、监控和发布策略。
- 按业务声明自动完成资源编排、升级、扩缩容和故障恢复。
- 把人工 Runbook 转化为持续运行的自动化控制逻辑。

Operator 将领域知识编码为 Kubernetes API 与控制循环。它不是简单的 YAML 模板，也不是一次性脚本；它持续比较期望状态与实际状态，并推动系统收敛。

## 2. 声明式 API 与控制循环

核心概念：

- **Spec**：用户声明的期望状态。
- **Status**：控制器观察到的当前状态、条件和进度。
- **Reconcile**：读取对象及其依赖，比较期望与实际状态，执行必要动作。
- **Event**：资源变化触发调谐的信号；事件不是业务事实的可靠消息队列。
- **Convergence**：在外部依赖最终可用且控制器持续运行的前提下，实际状态逐步接近期望状态。

典型循环：

1. Watch 监听主资源和关联资源变化。
2. 将对象 NamespacedName 放入 Workqueue。
3. Reconcile 根据 Key 重新读取最新对象。
4. 计算差异并创建、更新或删除子资源。
5. 更新 Status Conditions。
6. 若需要等待外部系统或重试，则返回 RequeueAfter 或错误，由控制器再次调谐。

控制器应当把 Reconcile 设计为可重复执行的状态协调函数，而不是假设每个事件只处理一次。

## 3. CRD 设计

CustomResourceDefinition 为 Kubernetes 扩展 API 类型。设计 CRD 时应关注：

- API Group、Version、Kind 和复数资源名。
- Spec 表达用户意图，避免把内部实现细节暴露成公共 API。
- 字段类型、必填项、默认值、枚举、范围约束。
- OpenAPI Schema 校验与 CEL Validation（需确认集群版本支持情况）。
- Status 子资源与状态写入权限。
- Printer Columns 便于 kubectl get 查看关键字段。
- 版本演进、存储版本和 Conversion Webhook。

示意资源：

```yaml
apiVersion: edge.example.io/v1alpha1
kind: EdgeFleet
metadata:
  name: production
  namespace: delivery
spec:
  replicas: 120
  configRef: edge-config-v3
  rollout:
    maxUnavailable: 5
    pauseOnDegraded: true
```

字段语义要明确：replicas 表示期望管理的节点数量还是目标副本数？maxUnavailable 是绝对值还是百分比？配置引用是否允许跨命名空间？这些都应在 API 契约中定义，而不是留给实现猜测。

## 4. Spec 与 Status 的边界

建议：

- Spec 由用户或上层自动化系统负责写入。
- Status 由控制器负责写入，反映观察结果而非重复保存 Spec。
- Status 不应成为控制器唯一的数据源；控制器重启后必须能从集群资源和外部系统重新观察状态。
- 避免每次调谐都无条件更新 Status，减少无意义的 API Server 写入和 Watch 风暴。
- 对异步操作记录可观察的阶段、时间戳、观测代次和错误原因。

常见 Conditions：

| Condition | 含义 |
|---|---|
| Ready | 整体是否达到可用状态 |
| Progressing | 是否正在执行变更 |
| Degraded | 是否存在阻止收敛的故障 |

Condition 应包含 Type、Status、Reason、Message、LastTransitionTime、ObservedGeneration。ObservedGeneration 用来说明状态对应哪个 Spec 版本，避免把旧调谐结果误认为新配置已生效。

## 5. controller-runtime 的核心组件

常见构件：

- **Manager**：管理 Controller、Cache、Client、Webhook、健康检查和 Leader Election。
- **Scheme**：注册 Go 类型与 Kubernetes GVK 的映射。
- **Client**：读取和写入 Kubernetes 对象。
- **Cache**：通过 Informer 维护本地观察视图，减少直接请求 API Server。
- **Reconciler**：实现核心协调逻辑。
- **Builder / Watches**：声明主资源和关联资源的 Watch 关系。
- **Predicate**：过滤不需要触发调谐的事件。
- **Workqueue**：排队、去重并协调并发调谐任务。

需要理解 Cache 的一致性边界：缓存读取可能短暂滞后；关键写入后不能假设下一次缓存读取立即反映最新值。对关键决策应结合 resourceVersion、冲突重试和幂等逻辑设计。

## 6. Reconcile 的工程设计

推荐结构：

1. 使用 NamespacedName 获取最新主资源。
2. NotFound 通常表示对象已删除，清理逻辑应依赖 Finalizer，而不是把 NotFound 当作异常。
3. 处理删除流程和 Finalizer。
4. 校验 Spec 与依赖引用。
5. 计算并协调子资源。
6. 观察外部系统状态。
7. 更新 Conditions 与 ObservedGeneration。
8. 根据异步进度返回 RequeueAfter。

关键原则：

- **幂等**：同一对象调谐多次，最终结果不发生错误累积。
- **小步操作**：一次 Reconcile 做有限工作，避免长时间阻塞工作队列。
- **可恢复**：进程重启后能从持久化资源和外部事实恢复。
- **冲突安全**：处理 optimistic concurrency 冲突，重新读取后再计算。
- **避免无意义写入**：只有目标字段发生变化时才 Patch。
- **限制外部调用**：设置超时、并发上限和重试预算，避免控制器放大下游故障。

## 7. Informer、Cache 与 Workqueue

Informer 通过 List + Watch 建立本地缓存，并在资源变化时通知处理逻辑。控制器通常不是直接在事件回调中完成业务操作，而是将对象 Key 入队。

Workqueue 的价值：

- 同一 Key 的重复事件可以合并。
- 失败任务可以按退避策略重新入队。
- 工作线程数量可以限制调谐并发度。
- 事件处理与业务调谐解耦。

不要把事件对象本身当成最新状态。事件可能重复、合并或延迟；Reconcile 应根据 Key 读取当前对象，再做状态协调。

## 8. OwnerReference 与 Finalizer

**OwnerReference / Owner 管理**

- 表达 Kubernetes 对象之间的所有权关系。
- 配合垃圾回收器，在 Owner 删除时回收受管理的依赖资源。
- 适用于生命周期确实由主资源管理的 Kubernetes 子资源。
- 跨命名空间引用、集群级资源和非 Kubernetes 外部资源需要额外设计，不能滥用 OwnerReference。

**Finalizer**

当资源删除请求到达时，API Server 先设置 deletionTimestamp；对象在 Finalizer 清理完成前仍然存在。控制器负责：

1. 正常阶段确保 Finalizer 已添加。
2. 观察到 deletionTimestamp 后进入清理分支。
3. 幂等地释放外部资源或撤销外部配置。
4. 清理成功后移除自己的 Finalizer。
5. 清理失败时保留 Finalizer，并暴露清晰状态与告警。

Finalizer 必须有超时、重试、人工处置和强制清理预案。不要在清理失败时直接移除 Finalizer，否则可能遗留云资源、边缘配置或外部租约。

## 9. RBAC 与安全边界

- 使用最小权限原则，为 Controller ServiceAccount 配置必要的 get/list/watch/create/update/patch/delete 权限。
- 主资源与 Status 子资源权限可以分开声明。
- 不要为了方便授予 cluster-admin。
- 明确控制器可管理的 Namespace、Kind 和字段范围。
- 对用户输入的外部地址、镜像、Secret 引用等进行校验，避免 SSRF、越权引用和凭据泄露。
- 日志避免输出 Secret 内容、Token 和敏感配置。
- 多租户场景必须验证对象归属和资源级授权，不能仅凭 Namespace 名称推断业务权限。

## 10. Webhook：Defaulting 与 Validation

Admission Webhook 在对象持久化前提供 API 入口治理：

- **Defaulting**：填充安全、稳定且有明确语义的默认值。
- **Validation**：拒绝非法字段组合和不支持的状态转换。
- **Conversion**：在多个 API 版本间转换对象结构与语义。

注意：

- Webhook 不替代 Reconcile 的运行时校验；依赖可能在对象创建后发生变化。
- Webhook 不应依赖不可用的外部系统完成简单校验。
- Webhook 是 API Server 写入路径的一部分，必须设置合理超时并保证高可用。
- CRD Schema 能表达的约束优先使用 Schema，减少额外服务依赖。

## 11. 并发、限速与故障隔离

- 设置 MaxConcurrentReconciles，依据下游 API 和外部系统容量调优。
- 使用 controller-runtime 的 RateLimiter 控制失败重试节奏。
- 区分瞬时错误、永久配置错误和需要等待的异步状态。
- 对外部 API 使用 Context Deadline、连接池和并发配额。
- 避免一个租户或一个异常对象占满全部调谐能力。
- 大规模资源变更时进行批次化处理，控制 API Server 写入速率。
- 关注 Reconcile 延迟、队列深度、重试次数、错误率和 API 请求限额。

返回普通错误通常会触发队列重试；RequeueAfter 适合明确的轮询等待。不要用极短固定间隔轮询所有对象。

## 12. CRD 版本升级与兼容性

- 新字段优先采用向后兼容的增量方式。
- 删除字段前先停止写入并完成迁移。
- Storage Version 与 Served Version 的区别必须清楚。
- 多版本转换需要 Conversion Webhook 或明确的兼容策略。
- 升级控制器时要考虑旧版本对象、缓存和滚动升级期间的新旧控制器行为。
- API 变更应配套升级测试与回滚策略。

CRD 是长期 API 契约。不能把 Go struct 的重命名视为无影响的内部重构。

## 13. 测试策略

建议分层：

1. **纯单元测试**：Spec 校验、差异计算、状态机和重试分类。
2. **Fake Client 测试**：快速验证基本 Reconcile 分支；注意 Fake Client 不完整模拟 API Server、缓存和资源版本语义。
3. **envtest**：使用真实 API Server 和 etcd 测试 CRD、Status、Finalizer、Webhook 和资源版本行为。
4. **集成测试**：在真实 Kubernetes 集群验证 RBAC、调度、网络与外部依赖。
5. **故障注入**：模拟 API 冲突、外部接口超时、控制器重启、重复事件和删除中断。
6. **升级测试**：验证旧 CR 对象在新 Controller / CRD 下仍能正常调谐。

关键用例：

- 重复 Reconcile 不产生重复子资源。
- 主资源删除后外部资源最终被清理。
- Finalizer 清理失败时不会错误报告完成。
- Status 更新冲突后能重新读取并收敛。
- Spec 更新期间旧调谐结果不会覆盖新一代状态。
- 控制器重启后能从当前事实恢复。
- 大量对象同时变化时队列和下游服务不会失控。

## 14. CDN 控制面案例：EdgeFleet Operator

假设控制面需要管理一组边缘节点配置，可以定义 EdgeFleet CR：

- Spec 描述目标节点集合、配置引用、发布批次和并发上限。
- Controller 创建或更新 Kubernetes 内部的任务资源，并协调控制面服务。
- 外部发布系统负责向边缘节点分发配置并收集 ACK。
- Status 展示期望节点数、已确认节点数、失败数、当前批次和 Conditions。
- Finalizer 在删除 EdgeFleet 时撤销仍由该资源拥有的外部任务或注册关系。

职责边界：

- Operator 负责声明式协调和 Kubernetes 资源生命周期。
- 发布服务负责具体分发协议、节点通信与状态采集。
- 边缘节点负责执行配置并上报实际状态。
- 观测系统负责延迟、失败率、积压和异常告警。

不要让 Reconcile 长时间等待几百台节点逐一 ACK。应创建异步发布任务、持久化进度并通过事件或定期观察推进状态。节点 ACK 是外部事实，控制器应能在重启后重新查询或对账。

本案例不展开此前单独暂缓的缓存一致性代码待办：资源版本栅栏、Redis Lua 原子校验、乱序 PURGE、多实例并发回源、旧回源覆盖和离线节点补偿。

## 15. 常见设计错误

- 把 Controller 写成一次性脚本，而不是持续协调循环。
- 在事件回调里直接执行耗时业务逻辑。
- 假设事件只到达一次且顺序可靠。
- 每次 Reconcile 都无条件 Update，造成写放大。
- 把所有错误都立即重试，形成重试风暴。
- Finalizer 清理逻辑不可重入或永远无法完成。
- 滥用 OwnerReference 管理外部资源。
- 把所有运行状态塞进 Spec，或把 Spec 原样复制到 Status。
- 未考虑 Cache 延迟、资源版本冲突和控制器滚动升级。
- 授予过宽 RBAC 权限。
- 只用 Fake Client 测试，忽略 API Server 真实语义。

## 16. 高频面试题

**Q1：Operator 和普通 Controller 有什么关系？**

Operator 是一种面向特定应用领域的控制器模式，通常通过 CRD 扩展 Kubernetes API，将应用运维知识编码为声明式资源和持续协调逻辑。Controller 是实现控制循环的组件。

**Q2：为什么 Reconcile 必须幂等？**

事件可能重复、合并、延迟，失败后也会重试；幂等才能让系统在不确定的执行次数下最终收敛，避免重复创建、重复副作用和状态倒退。

**Q3：Informer 事件为什么不直接作为最新状态？**

事件可能延迟或合并，缓存也可能短暂滞后。事件主要用于触发调谐，Reconcile 应按 Key 获取当前对象并基于当前事实计算。

**Q4：OwnerReference 和 Finalizer 的区别？**

OwnerReference 表达 Kubernetes 对象所有权并参与垃圾回收；Finalizer 让控制器在对象真正删除前执行清理，尤其适用于外部资源释放。

**Q5：Finalizer 清理失败怎么办？**

保留 Finalizer，记录可诊断的 Condition，按退避策略重试并告警；提供人工检查和受控强制清理流程，不能假装资源已经释放。

**Q6：Status 为什么要有 ObservedGeneration？**

它标记状态对应的 Spec 代次。若 ObservedGeneration 小于 metadata.generation，说明当前 Status 尚未处理最新期望状态。

**Q7：Cache 与 API Server 读取有什么差异？**

Cache 是 List/Watch 构建的本地观察视图，读取可能滞后；直接 API 读取通常更接近服务端当前状态但成本更高。设计必须明确一致性需求并处理冲突。

**Q8：Fake Client 能否替代 envtest？**

不能。Fake Client 适合快速单元测试，但无法完整模拟 API Server 的资源版本、Admission、CRD Schema、Status 子资源等行为；关键语义应通过 envtest 或集成测试验证。

**Q9：如何防止控制器打垮 API Server？**

限制并发、配置速率限制、减少无效写入、批量处理、合理设置重试退避，并监控队列深度和 API 请求限额。

**Q10：如何设计一个可恢复的异步 Operator？**

将任务进度持久化到资源 Status 或独立任务对象；Reconcile 每次从当前事实恢复阶段，外部操作采用幂等键，超时后重新观察结果而不是盲目重复副作用。

**Q11：CRD 版本升级要注意什么？**

关注 Served/Storage Version、字段兼容、默认值语义、转换逻辑和存量对象迁移，并验证新旧控制器滚动升级期间的兼容性。

**Q12：什么时候不应该使用 Operator？**

一次性脚本、简单静态资源部署或没有持续协调需求的场景通常不需要 Operator。引入 CRD、Webhook 和 Controller 会增加维护、权限、升级和排障成本。

## 17. 两分钟面试表达

设计 Kubernetes Operator 时，我会先定义清晰的领域 API，把用户期望放在 Spec，把控制器观察到的进度和结果放在 Status。Controller 通过 Informer 和 Workqueue 接收变化，但事件只负责触发调谐；Reconcile 每次按资源 Key 读取当前状态，幂等地协调子资源和外部系统。对于 Kubernetes 子资源使用 OwnerReference 管理生命周期，对于外部资源使用 Finalizer 保证删除前清理。工程上重点处理 Cache 延迟、资源版本冲突、限速、重试退避、RBAC 最小权限和控制器重启恢复。测试不能只依赖 Fake Client，还要用 envtest 验证 API Server、CRD、Status、Webhook 和 Finalizer 语义。最终通过 Conditions、ObservedGeneration、队列指标和端到端状态对账保证控制过程可解释、可观测、可恢复。

## 18. 自测清单

- [ ] 能解释声明式 API、Spec、Status 和 Reconcile。
- [ ] 能描述 Informer、Cache、Workqueue 的协作关系。
- [ ] 能设计 CRD Schema、Conditions 和版本演进策略。
- [ ] 能解释 OwnerReference 与 Finalizer 的区别。
- [ ] 能设计幂等、可恢复的 Reconcile。
- [ ] 能处理资源版本冲突、Cache 延迟和外部 API 超时。
- [ ] 能配置最小权限 RBAC、Webhook 和限速策略。
- [ ] 能说明 Fake Client、envtest 和集成测试的边界。
- [ ] 能结合 CDN 配置发布说明 Operator 的职责边界。

## 19. 参考资料

- Kubernetes Controllers: https://kubernetes.io/docs/concepts/architecture/controller/
- Custom Resources: https://kubernetes.io/docs/concepts/extend-kubernetes/api-extension/custom-resources/
- Garbage Collection: https://kubernetes.io/docs/concepts/architecture/garbage-collection/
- controller-runtime: https://github.com/kubernetes-sigs/controller-runtime
- Kubebuilder Book: https://book.kubebuilder.io/
- Operator pattern: https://kubernetes.io/docs/concepts/extend-kubernetes/operator/

---

**本课完成标准：** 能够独立解释 CRD 与控制循环的设计，写出幂等 Reconcile 的关键步骤，并说明 Finalizer、Status、Cache、RBAC、测试和故障恢复的工程边界。
