# 第五十二课：异步任务与 Kubernetes 批处理编排——Job、CronJob、KEDA 与可靠执行

## 一、学习目标

本课聚焦 Go Worker 在 Kubernetes 中的批处理和异步任务运行方式。重点是把任务语义、执行器生命周期、队列积压、弹性伸缩和失败恢复设计成一个完整系统，而不是只会编写 Job YAML。

完成本课后，应能够：

- 区分 Deployment、Job、CronJob 和事件驱动 Worker 的适用场景。
- 设计可重复执行、可恢复、可观测的 Go 批处理程序。
- 理解 Job 并行度、完成数、失败策略和 Pod 重试语义。
- 处理 CronJob 调度重叠、错过调度、时区和幂等问题。
- 根据队列积压设计 KEDA 等事件驱动伸缩策略。
- 防止扩缩容、任务重试和下游容量不足形成故障放大。
- 将任务执行、租约、检查点和结果对账应用到 CDN 运维任务。

## 二、先区分工作负载类型

| 类型 | 主要语义 | 典型场景 |
|---|---|---|
| Deployment | 长期运行、期望副本数 | HTTP API、常驻 Worker |
| StatefulSet | 稳定身份与持久化存储 | 有状态服务 |
| Job | 运行至成功完成 | 一次性迁移、离线计算 |
| CronJob | 按计划创建 Job | 定时清理、周期对账 |
| 事件驱动 Worker | 持续消费外部事件 | 消息队列消费者、任务处理器 |

选择工作负载时，先判断任务是否需要持续运行、是否有明确完成条件、是否由时间触发或事件触发。不要因为任务是异步的就一律使用 Job：持续消费队列通常更适合 Deployment，有限批次的工作更适合 Job。

## 三、Kubernetes Job 核心语义

### 3.1 Job 的关键字段

- completions：期望成功完成的 Pod 数量。
- parallelism：允许同时运行的 Pod 数量。
- backoffLimit：Job 的失败重试预算；默认值为 6。它不是业务任务的重试次数，具体计数会受到 restartPolicy 和 podFailurePolicy 影响。
- activeDeadlineSeconds：Job 的最长运行时间。
- ttlSecondsAfterFinished：完成后延迟清理 Job 的时间。
- completionMode：完成模式，可使用 Indexed 为并行任务提供索引。
- podFailurePolicy：按 Pod 失败原因决定 Ignore、Count、FailJob 或 FailIndex 等处理方式；该特性在 Kubernetes v1.31 稳定。使用时 Pod 模板的 restartPolicy 必须为 Never。

Job 管理的是完成目标，不提供业务层 exactly-once。Pod 可能因容器失败、节点故障、驱逐或控制器重建而再次运行。restartPolicy: Never 表示失败后由 Job 控制器创建替代 Pod；OnFailure 则由 kubelet 在同一 Pod 内重启容器。两种方式的日志、状态和失败计数表现不同，业务代码都必须容忍重复执行。activeDeadlineSeconds 限制整个 Job 的运行时长，达到期限后会终止仍在运行的 Pod；它优先于 backoffLimit。

### 3.2 并行执行模式

常见模式：

- 单任务：completions=1、parallelism=1。
- 固定并行批次：completions=N、parallelism=M。
- Indexed Job：每个完成索引对应一个可识别的任务分片。

Indexed Job 可以让程序通过完成索引确定分片范围，但任务分片仍应具备幂等和结果校验能力。不能假设每个索引在整个生命周期中只执行一次。

### 3.3 Job YAML 示例

```yaml
apiVersion: batch/v1
kind: Job
metadata:
  name: report-rebuild
spec:
  completions: 20
  parallelism: 4
  backoffLimit: 3
  activeDeadlineSeconds: 1800
  ttlSecondsAfterFinished: 86400
  completionMode: Indexed
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: worker
          image: example.com/report-worker:v1
          env:
            - name: TASK_SHARD
              valueFrom:
                fieldRef:
                  fieldPath: metadata.annotations['batch.kubernetes.io/job-completion-index']
```

Indexed Job 会在 Pod 上写入 batch.kubernetes.io/job-completion-index 注解；示例通过 Downward API 将该值注入环境变量。不要把这个自定义环境变量名 TASK_SHARD 与 Kubernetes 自动提供的 JOB_COMPLETION_INDEX 混为一谈。Indexed completionMode 在较新的 Kubernetes 版本中已稳定，仍应以目标集群 API 能力为准。生产环境还需配置 ServiceAccount、资源 requests/limits、镜像拉取策略、日志和安全上下文。

## 四、Go 批处理程序设计

### 4.1 程序生命周期

一个可靠的 Worker 通常包含：

1. 读取配置并校验必填参数。
2. 初始化日志、指标、Tracing 和依赖连接。
3. 获取任务分片或任务清单。
4. 在有界并发下处理任务。
5. 定期写入检查点或进度。
6. 遇到终止信号时停止领取新任务。
7. 在宽限期内完成在途任务或安全释放租约。
8. 汇总结果并以明确退出码结束。

退出码应表达执行结果：成功返回 0；不可恢复的输入或配置错误应失败退出；可重试的暂时性错误可以通过有限重试或任务重投处理。不要把所有错误都吞掉后返回成功。

### 4.2 有界并发

并发数不能只按 Pod CPU 核数决定，还要考虑下游数据库连接数、API 配额、文件句柄和每个任务的内存占用。

Go 示例（省略 import；假设 Task.ID 为 string，process(ctx, task) 由业务实现并尊重 Context 取消）：

```go
func run(ctx context.Context, tasks []Task, workers int) error {
    if workers < 1 {
        return fmt.Errorf("workers must be positive")
    }

    workCtx, cancel := context.WithCancel(ctx)
    defer cancel()

    jobs := make(chan Task)
    var wg sync.WaitGroup
    var once sync.Once
    var firstErr error

    setErr := func(err error) {
        once.Do(func() {
            firstErr = err
            cancel()
        })
    }

    for i := 0; i < workers; i++ {
        wg.Add(1)
        go func() {
            defer wg.Done()
            for {
                select {
                case <-workCtx.Done():
                    return
                case task, ok := <-jobs:
                    if !ok {
                        return
                    }
                    // select 在 Done 与 jobs 同时就绪时会选择其中一个；
                    // 再检查一次，避免取消后继续启动新的业务处理。
                    if workCtx.Err() != nil {
                        return
                    }
                    if err := process(workCtx, task); err != nil {
                        setErr(fmt.Errorf("process task %s: %w", task.ID, err))
                        return
                    }
                }
            }
        }()
    }

    go func() {
        defer close(jobs)
        for _, task := range tasks {
            select {
            case <-workCtx.Done():
                return
            case jobs <- task:
            }
        }
    }()

    wg.Wait()
    if firstErr != nil {
        return firstErr
    }
    return ctx.Err()
}
```

示例假设 Task 有 ID 字段，process(ctx, task) 必须尊重 Context 取消。首个任务错误会取消派生 Context，生产者停止继续投递；Worker 在从 jobs 取到任务后再次检查取消状态，避免 `select` 在 Done 与 jobs 同时就绪时仍启动新的业务处理。取消与任务到达可能并发发生，因此这仍不是“取消瞬间绝不再取出任务”的强保证；它保证的是取消已可见时不再开始新的 process 调用。生产实现还应明确部分成功语义、任务结果回收和错误分类；任务量很大时应流式读取任务，而不是一次性加载到 Slice。

### 4.3 优雅终止

Kubernetes 通常会先执行配置的 preStop hook（若有），随后向容器主进程发送 TERM 信号；宽限期结束后仍未退出的进程会被强制终止。terminationGracePeriodSeconds 是 Pod 级别的终止宽限期。

Go 程序应：

- 监听 SIGTERM/SIGINT 并取消根 Context。
- 停止领取新任务。
- 为在途任务设置明确的收尾时间。
- 在超时前提交检查点或释放租约。
- 避免退出时把未完成任务标记为成功。
- 通过 Pod 终止演练验证实际行为。

若任务执行时间可能超过 Pod 终止宽限期，应设计可恢复检查点或拆分任务，而不是单纯无限延长 grace period。

## 五、任务幂等、重试与检查点

### 5.1 至少一次执行是常见现实

Kubernetes Job 重试、消息系统重新投递和 Worker 崩溃都可能让同一任务再次执行。系统应把“任务可能重复”作为默认前提。

幂等设计方式：

- 任务具有稳定的 task_id。
- 写入操作带幂等键或唯一约束。
- 结果表按 task_id 做条件写入。
- 外部副作用使用 Outbox 或可查询的操作记录。
- 重复请求返回已有结果，而不是重复产生副作用。

### 5.2 检查点设计

对于长任务，将整体任务拆成可恢复的阶段：

- task_id：任务身份。
- partition_id：任务分片。
- checkpoint：最后确认完成的位置。
- attempt：执行尝试次数。
- lease_owner / lease_expire_at：租约归属和过期时间。
- status：Pending、Running、Succeeded、Failed 等状态。
- version：状态版本，用于条件更新。

检查点只能在对应工作已可靠提交后推进。若先推进检查点、后写入结果，进程崩溃会造成数据缺失；若先写结果、后推进检查点，则可能重复处理，因此结果写入必须幂等。

### 5.3 重试分类

| 错误类型 | 建议处理 |
|---|---|
| 参数或数据格式错误 | 标记永久失败，进入人工修复 |
| 临时网络错误 | 有限重试、退避和抖动 |
| 下游限流 | 遵守 Retry-After 或业务退避策略 |
| 资源不足 | 降低并发、调整容量后重试 |
| 进程崩溃 | 由任务状态和检查点恢复 |
| 权限或配置错误 | 停止盲目重试，告警并修复 |

Kubernetes 的 backoffLimit 是 Pod/Job 层面的失败控制，不理解业务错误分类。应用层和平台层的重试策略需要协调，避免重试次数相乘。

## 六、CronJob 的调度语义

### 6.1 关键配置

- schedule：Cron 表达式。
- timeZone：指定调度时区，字段在 Kubernetes v1.27 稳定；未设置时使用 kube-controller-manager 的本地时区。不要在 schedule 字符串中使用 TZ 或 CRON_TZ。
- concurrencyPolicy：Allow、Forbid 或 Replace。
- startingDeadlineSeconds：错过预期调度时间后允许补建的时间窗口。
- suspend：暂停后续调度。
- successfulJobsHistoryLimit / failedJobsHistoryLimit：历史 Job 保留数量。

### 6.2 并发策略

- Allow：允许多个调度周期对应的 Job 并行运行。
- Forbid：前一个 Job 尚未结束时，跳过新的调度。
- Replace：新调度到来时删除旧 Job 并创建新 Job；旧 Pod 的终止并非业务事务回滚，程序仍需处理终止信号和部分副作用。

这些策略只作用于同一个 CronJob 创建的 Job，不约束其他 CronJob 或手工创建的 Job。CronJob 的调度是近似语义：在某些情况下可能创建两次或漏掉一次，因此任务必须幂等。Forbid 会跳过与运行中 Job 重叠的调度，不应把它理解为可靠排队或补偿机制；startingDeadlineSeconds 决定错过调度后允许补建的时间窗口。

### 6.3 定时任务幂等

例如每天凌晨生成一次账单，建议使用业务周期作为唯一键：

```text
task_key = billing:tenant_id:2026-11-29
```

创建任务时对 task_key 建唯一约束，或使用条件状态迁移保证同一业务周期不会重复完成。调度时间、时区和业务日期要明确，避免夏令时或跨时区造成重复、遗漏。

## 七、事件驱动伸缩与 KEDA

### 7.1 为什么需要事件驱动伸缩

常驻 Worker 固定副本数可能出现两种浪费：

- 队列空闲时仍持续占用资源。
- 队列积压时副本不足，任务延迟持续上升。

KEDA 有两种不同的工作负载模型：ScaledObject 面向 Deployment、StatefulSet 等长期运行的工作负载，通过事件指标驱动副本数，并由 KEDA 与 HPA 协同完成伸缩；ScaledJob 面向按事件创建、执行完成后退出的批处理 Job。不要把 ScaledJob 称为 Job 类型的 ScaledObject。选择哪一种，取决于是否需要常驻消费者及其连接复用、消息顺序和消费状态。

### 7.2 伸缩信号

常见指标：

- 队列消息数。
- 最老消息等待时间。
- 每个消费者的未完成任务数。
- 任务处理速率与到达速率差。
- 下游依赖的剩余容量。

只看队列长度可能不足。例如少量慢任务也可能导致最长等待时间很高；应结合消息年龄和处理速率评估服务水平。

### 7.3 容量估算

设：

- 到达速率为 λ（任务/秒）。
- 单个 Worker 稳态处理速率为 μ（任务/秒）。
- Worker 副本数为 N。

理想化稳态条件是：

[
N \times \mu > \lambda
]

实际还要预留突发余量，并考虑任务耗时分布、冷启动、队列分区数和下游限制。若每个 Worker 同时最多处理 C 个任务，不能简单把 C 当作有效吞吐量；应通过压测得到 μ。

### 7.4 防止扩容压垮下游

KEDA 的扩容受 pollingInterval、Scaler 指标、HPA 决策和 Pod 启动时间影响，并非瞬时完成。副本数增加会同时增加数据库连接数、第三方 API 请求和存储负载；这些依赖未必能同步扩张。

建议：

- 设置 maxReplicaCount。
- 为每个 Pod 设置有界并发。
- 计算总连接池上限：副本数 × 单 Pod 连接池上限。
- 使用全局或租户级限流保护共享依赖。
- 观察扩容后的错误率和下游饱和度。
- 根据 ScaledObject 的 cooldownPeriod、HPA behavior 和目标工作负载特征设置缩容稳定窗口。注意 KEDA cooldownPeriod 主要控制缩容到 0 的等待时间，1 到 N 的扩缩容由 HPA 行为控制。
- 在队列积压消退后平滑缩容。

## 八、Job、CronJob 与队列 Worker 如何选型

| 需求 | 推荐形态 | 原因 |
|---|---|---|
| 一次性有限数据迁移 | Job | 有明确完成条件 |
| 固定时间周期对账 | CronJob | 时间触发 |
| 长期消费消息队列 | Deployment + Worker | 常驻拉取与消费 |
| 队列空闲时缩至零 | KEDA + Worker | 事件驱动伸缩 |
| 大批量可分片离线计算 | Indexed Job 或任务平台 | 分片并行与完成追踪 |
| 需要暂停、重试、审批和审计的复杂工作流 | 工作流/任务编排系统 | 状态机和执行历史更完整 |

## 九、CDN 控制面任务编排案例

### 场景：周期性校验边缘节点配置版本，并修复长期落后的节点

任务流程：

1. CronJob 按业务时区创建一次巡检任务。
2. 任务读取目标节点清单，并按地域或节点范围分片。
3. 每个分片使用稳定 task_id，记录检查点和执行状态。
4. Worker 有界并发查询节点上报版本与期望版本。
5. 对落后节点生成修复任务，不在巡检任务中无限等待。
6. 修复任务通过队列异步执行，按节点维度限流。
7. Worker 上报结果、错误分类和最后处理位置。
8. 汇总任务计算覆盖率、失败数、节点版本差距和修复耗时。

关键设计：

- 巡检与修复分离，避免大批量修复阻塞巡检。
- 每个节点的修复操作应幂等，并校验目标版本。
- 节点离线时采用退避和过期策略，不持续高频重试。
- 通过任务 ID、节点 ID 和配置版本串联日志与追踪。
- 控制并发，避免同时对大量边缘节点发起回源或配置拉取。
- 对无法自动修复的节点进入人工处理队列。

## 十、可观测性与运维

建议监控：

- Job 成功率、失败率、完成耗时和重试次数。
- CronJob 调度延迟、错过调度和并发冲突。
- 队列长度、最老消息年龄、消费速率和积压趋势。
- Worker 活跃任务数、处理耗时分布和失败分类。
- 检查点推进延迟、租约过期和重复执行次数。
- KEDA 期望副本数、实际副本数和伸缩延迟。
- 数据库连接数、API 限流和下游错误率。

排查命令：

```bash
kubectl get jobs -n <namespace>
kubectl describe job <job> -n <namespace>
kubectl get cronjobs -n <namespace>
kubectl describe cronjob <cronjob> -n <namespace>
kubectl get pods -n <namespace> -l job-name=<job>
kubectl logs job/<job> -n <namespace>
kubectl get scaledobjects -A
```

排查时先确认任务是否创建，再检查 Pod 调度、容器退出码、日志、事件和业务任务记录。Job 显示 Complete 不代表业务结果一定正确，还应核对输出记录和业务对账结果。

## 十一、面试高频问题

### 1. Kubernetes Job 能保证任务只执行一次吗？

不能。Pod 重试、节点故障和控制器恢复都可能导致任务再次运行。Job 管理期望完成状态，不提供业务层 exactly-once。应用需要稳定任务 ID、幂等写入和结果对账。

### 2. CronJob 的 Forbid 能否替代分布式锁？

不能。它限制同一个 CronJob 的调度重叠，但不能覆盖手工触发、其他 CronJob、跨集群重复执行或业务层重复请求。关键任务仍需业务唯一键、租约或条件状态更新。

### 3. Job 的 parallelism 应如何设置？

结合任务分片数量、单任务资源消耗、下游容量、节点可调度资源和目标完成时间压测确定。不能只按集群可用 CPU 设置最大并发。

### 4. 为什么队列长度不是唯一伸缩指标？

队列长度没有表达任务等待时间和处理成本。少量长任务也可能严重超时；大量轻任务可能很快被消费。应结合最老消息年龄、消费速率、任务耗时和下游容量。

### 5. KEDA 扩容后为什么下游可能更差？

Worker 副本增长会同时增加数据库连接、RPC 并发和外部 API 请求。若下游容量不变，扩容会将队列积压转化为下游过载。因此需要副本上限、单 Pod 并发上限和全局限流。

### 6. 长任务如何支持中断恢复？

把任务拆分成可重入的分片，使用稳定任务 ID 和检查点；结果先可靠提交，再推进检查点。终止时停止领取新任务，完成或释放在途任务租约。恢复时从最后确认的检查点继续，并依赖幂等处理重复区间。

## 十二、两分钟面试表达

我会先按任务生命周期选择 Kubernetes 工作负载：长期消费队列用 Deployment，有限批次用 Job，周期任务用 CronJob，队列驱动的常驻 Worker 可以用 KEDA 做事件驱动伸缩。Job 并不保证业务只执行一次，所以 Go Worker 要有稳定任务 ID、幂等写入、错误分类和检查点。并行度不能只看 CPU，还要受数据库连接、第三方 API 配额和队列分区数约束。CronJob 的并发策略只解决调度层重叠，不能替代业务锁。伸缩时要同时观察队列长度、最老消息年龄、消费速率和下游容量，设置副本上限和单 Pod 有界并发。最终通过任务结果对账、失败恢复和终止演练验证可靠性。

## 十三、自测清单

- [ ] 能区分 Deployment、Job、CronJob 和事件驱动 Worker。
- [ ] 能解释 completions、parallelism、backoffLimit 和 activeDeadlineSeconds。
- [ ] 能说明 Job 为什么不提供业务 exactly-once。
- [ ] 能设计 Go Worker 的有界并发、Context 取消和优雅终止。
- [ ] 能用 task_id、幂等键和检查点支持失败恢复。
- [ ] 能解释 CronJob 的 Allow、Forbid、Replace 和调度时区。
- [ ] 能说明 KEDA 与 HPA 的关系及其适用场景。
- [ ] 能根据队列积压和处理速率估算 Worker 容量。
- [ ] 能防止扩容导致数据库或下游 API 过载。
- [ ] 能设计 CDN 节点巡检与修复任务的分片、限流和对账流程。

## 十四、版本与语义注意事项

- Kubernetes Job、CronJob 和 KEDA 的字段与行为会随版本演进。上线前先核对集群版本、API schema、Feature Gate 和 KEDA CRD 版本，不要直接复制跨版本示例。
- CronJob 负责按计划创建 Job，Job 负责管理 Pod；两层控制器的状态都要检查。
- Job Complete 只说明 Kubernetes 的完成条件满足，不代表业务数据已通过完整性校验。
- KEDA ScaledObject 与 ScaledJob 是不同资源，前者伸缩长期工作负载，后者创建有限生命周期的 Job。

## 十五、参考资料

- Kubernetes Jobs — https://kubernetes.io/docs/concepts/workloads/controllers/job/
- Kubernetes CronJobs — https://kubernetes.io/docs/concepts/workloads/controllers/cron-jobs/
- Kubernetes Pod Lifecycle — https://kubernetes.io/docs/concepts/workloads/pods/pod-lifecycle/
- KEDA Concepts — https://keda.sh/docs/latest/concepts/\n- KEDA Scaling Jobs / ScaledJob — https://keda.sh/docs/latest/concepts/scaling-jobs/\n- KEDA ScaledObject Specification — https://keda.sh/docs/latest/reference/scaledobject-spec/\n- KEDA ScaledJob Specification — https://keda.sh/docs/latest/reference/scaledjob-spec/
- Go Context — https://pkg.go.dev/context
- Go os/signal — https://pkg.go.dev/os/signal
- Go Concurrency Patterns — https://go.dev/blog/pipelines
