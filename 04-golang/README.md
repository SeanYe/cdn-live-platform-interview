# 04 Go 系统研发

## 学习目标

能够使用 Go 设计、实现和诊断高并发网络服务与分布式系统，覆盖语言运行时、网络编程、工程化、可靠性、数据与缓存、服务治理和生产故障处理。Kubernetes 平台及其云原生生态统一归入 [11 云原生](../11-cloud-native/README.md)。

## 模块边界

本模块关注 Go 应用自身的语言机制、运行时、并发模型、网络编程和工程实践。容器编排、Kubernetes API/控制器、集群网络、存储、调度器、GitOps、Service Mesh 与 KEDA 等平台级主题统一放在 [11-cloud-native](../11-cloud-native/README.md)。Go 程序在 Kubernetes 中的信号处理、资源限制和优雅终止等应用侧实现仍可作为 Go 知识点引用，平台行为以云原生模块为准。

## Go 代码示例的验证口径

- 标注为“完整示例”的代码应包含必要的 `package`、`import`、类型定义和可执行入口/测试，能够在注明的 Go 版本下独立构建。
- 未标注为完整示例的代码块默认是上下文片段，可以依赖课程中已定义的类型、变量、接口和辅助函数；应在片段附近明确关键前置条件，不应让读者误以为复制单个代码块即可编译。
- 涉及标准库 API 时，必须核对真实函数签名、返回值、资源释放责任和 Go 版本边界；第三方 API 必须注明依赖及版本范围。
- 代码审查应区分语法/类型检查、单元测试、竞态检测和运行时语义验证。文档片段通过临时组合编译，不等于仓库业务代码已通过测试。

## 课程职责与边界

| 课程 | 核心职责 | 与相邻课程的边界 |
|---|---|---|
| 29 Runtime 与并发 | GMP、pollDesc/Netpoller 与 scheduler 内部协作、GC、分配器、Memory Model、pprof/trace 的 Runtime 诊断 | 深入 Go Runtime 实现；Socket/epoll 就绪语义归 03 网络，NIC/NAPI 收发内部归 05 Linux |
| 30 高并发网络服务 | Go 服务容量应用、HTTP/TCP、连接池、Context/Deadline、有界并发、背压、压测与性能调优 | 聚焦 Go 服务侧实现；容量建模基线复用 62，跨服务过载与熔断机制深入见 08 的 63–65 课 |
| 31 生产工程化 | 配置、依赖隔离、发布、健康检查、应用生命周期与终止排空 | 只讲 Go 应用侧如何配合平台；Kubernetes 控制面和集群机制归 11 |
| 32 分布式任务 | 消息语义、Inbox/Outbox、任务租约、Worker、Saga | 聚焦异步任务与事件处理，不替代 39 的一致性理论 |
| 33 RPC/gRPC | Protobuf 契约、ClientConn、Resolver、Deadline、重试、Streaming | 聚焦同步服务间通信；异步消息语义归 32 |
| 34 安全 | 身份、授权、多租户、凭证、输入边界和供应链 | 讲应用安全控制，不替代平台安全和组织安全治理 |
| 35 测试质量 | 单测、集成、契约、竞态、Fuzz、Benchmark、故障注入 | 讲如何验证系统，不重复 30 的容量设计本身 |
| 36 可观测性/SRE | Go 服务埋点、Prometheus/PromQL、OpenTelemetry、服务 SLI/SLO、告警与事件响应 | 负责 Go 服务侧实现；跨系统 Collector/遥测管道/平台治理归 07 的 77 课，Runtime profile 归 29 |
| 37 数据库 | database/sql、连接池、事务、SQL 与迁移 | 聚焦关系型数据库访问；Redis 缓存归 38 |
| 38 缓存 | Go 缓存访问层、Redis、多级缓存、TTL/淘汰、热点加载与降级 | 聚焦 Go 服务侧缓存实现；跨数据库/缓存/地域副本的一致性语义与失效恢复归 08 的 70 课 |
| 39 分布式系统 | 一致性、CAP/PACELC、共识、锁、租约、Fencing 与恢复 | 讲跨节点正确性边界，不重复 32 的消息实现细节 |
| 40 软件架构 | 模块边界、依赖方向、DDD、事务边界与 Go 包设计 | 讲代码组织和领域建模，不绑定某一种基础设施 |
| 41 API 设计 | HTTP/REST、状态码、幂等、分页、ETag、OpenAPI | 聚焦对外/业务 API 契约；内部 RPC 归 33 |
| 42 语言机制与工具链 | 泛型、反射、unsafe、Modules、Workspace、工具链与构建治理 | 讲编译期机制和依赖/构建供应链，不重复 31 的完整 CI 发布流程 |

课程中的案例可以交叉引用，但应以“主责课程”深入讲解，其他课程只保留必要上下文和链接，避免同一知识点多处重复维护。

## 语言与运行时
- GMP、工作窃取、系统调用与抢占。
- Goroutine 生命周期与栈增长。
- Channel、Select、Mutex、RWMutex、Atomic。
- Context 取消传播、超时与资源释放。
- Go Memory Model、数据竞争与 happens-before。
- Map 并发安全、Slice 扩容与逃逸分析。
- GC 三色标记、写屏障、GC pacing。
- mcache、mcentral、mheap 的基本分工。

## 网络编程
- net/http 服务端生命周期。
- TCP/UDP Socket 编程。
- Runtime netpoller 与 Epoll/Kqueue/IOCP。
- 长连接管理、读写超时、心跳。
- 连接池、缓冲区复用、背压。
- 优雅关闭、连接排空和资源回收。

## 高并发设计
- 限流、熔断、降级。
- 有界队列与背压。
- Worker Pool、批处理。
- 超时、重试、指数退避和抖动。
- 幂等、去重、并发安全。
- FD、内存、Goroutine 和连接数容量估算。

## 性能诊断
- pprof：CPU、Heap、Goroutine、Block、Mutex。
- runtime trace。
- benchmark、benchstat。
- 火焰图、逃逸分析。
- GC、锁竞争、内存分配和 Goroutine 泄漏。

## 自测问题

1. Go 网络 IO 为什么不会让每个连接永久占用一个操作系统线程？
2. Goroutine 泄漏常见原因和定位方式是什么？
3. 如何设计有界并发的任务处理系统？
4. 如何实现 TCP 长连接服务的优雅关闭？
5. 如何从 pprof 判断 CPU、内存和锁竞争瓶颈？


## 面试口述训练

- [Go 资深后端面试口述训练](interview-oral-practice.md)：将课程知识整理为 1～2 分钟口述答案，覆盖机制、关键时序、故障边界、工程验证与高频追问；按题自评表达质量。

## 课程

- [第二十九课：Go Runtime 深入——GMP 调度、GC、内存管理与高并发实战](lesson-29-go-runtime-gmp-gc-memory-concurrency.md)：掌握 G/M/P 调度、Work Stealing、抢占、goroutine 生命周期、Netpoller/epoll、TCP 连接状态、FD/Socket、百万连接内存估算、mcache/mcentral/mheap、Tiny/Small/Large 分配、逃逸分析、三色标记与写屏障、GOGC/GOMEMLIMIT、sync.Pool、Mutex/RWMutex、Atomic/CAS、ABA、False Sharing，以及 benchmark、CPU/Heap/Allocs/Mutex/Block/Goroutine pprof、Execution Trace 和 runtime/metrics。服务级 RED/USE、Histogram、标签基数、告警与 SLO 体系统一由第三十六课负责。

- [第三十课：Go 高并发网络服务设计与性能调优实战](lesson-30-go-high-concurrency-network-service-tuning.md)：掌握容量估算、HTTP 连接管理、连接池、有界并发、背压、限流熔断、缓存、优雅关闭、可观测性与压测调优；进阶覆盖队列容量推导、多租户公平性、noisy neighbor 隔离、过载保护状态机、重试预算与故障演练。
- [第三十一课：Go 服务工程化、可靠性与生产交付](lesson-31-go-production-engineering-reliability-delivery.md)：掌握配置管理与原子切换、依赖隔离、API 兼容、灰度发布与回滚、健康检查、生命周期、安全工程、可复现构建、Runbook，以及 CDN 控制面/数据面职责与配置发布闭环。
- [第三十二课：Go 分布式任务处理与事件驱动架构实战](lesson-32-go-distributed-task-processing-event-driven-architecture.md)：掌握消息投递语义、幂等消费、分区顺序、消费者组与 Offset、有限重试和 DLQ、Outbox、Saga、分布式任务租约、Schema 演进、Go Worker 设计，以及 CDN 配置发布任务编排与可观测性。
- [第三十三课：Go RPC 与 gRPC 服务通信及韧性设计](lesson-33-go-rpc-grpc-service-communication-resilience.md)：掌握 HTTP 与 gRPC 选型、Protobuf 契约演进、Deadline 传播、重试与幂等、服务发现、负载均衡、连接复用、Streaming RPC、过载隔离、安全和优雅关闭。
- [第三十四课：Go 服务安全——认证、授权、密钥管理与安全边界](lesson-34-go-security-authentication-authorization-secrets.md)：掌握 JWT 校验、RBAC/ABAC、资源级授权、多租户隔离、CSRF/CORS、密钥轮换、密码存储、注入与 SSRF 防护、供应链安全和审计响应。
- [第三十五课：Go 测试体系与质量工程实战](lesson-35-go-testing-quality-engineering.md)：掌握单元/集成/契约/端到端测试、表驱动测试、依赖替身、HTTP/数据库/消息/gRPC 测试、竞态检测、Fuzz、Benchmark、压测、故障注入和 CI 质量门禁。

- [第三十六课：Go 可观测性与 SRE 实战——Metrics、Logs、Traces、告警与 SLO](lesson-36-go-observability-sre-slo-alerting.md)：掌握 RED/USE、Prometheus 指标建模与 PromQL、Histogram 分位数、OpenTelemetry 链路传播、结构化日志、采样、告警治理、SLI/SLO、错误预算、Burn Rate 和 CDN 配置发布可观测性。
- [第三十七课：Go 数据库工程实战——database/sql、事务、连接池与 SQL 性能](lesson-37-go-database-engineering-sql-transactions-connection-pools.md)：掌握 database/sql 生命周期、连接池容量、Context 超时、事务隔离、锁与死锁、幂等重试、索引和执行计划、分页、批量写入、集成测试及 Schema 安全迁移。
- [第三十八课：Go 缓存工程实战——Redis、缓存一致性、淘汰策略与热点治理](lesson-38-go-cache-engineering-redis-consistency-eviction-hotkeys.md)：掌握多级缓存、Cache-Aside 等读写模式、缓存一致性窗口、穿透/击穿/雪崩、热点 Key、TTL 与淘汰、Redis 数据结构、Go 缓存访问层、故障降级和 CDN 缓存观测。

- [第三十九课：Go 分布式系统设计——一致性、分布式锁、租约与故障恢复](lesson-39-go-distributed-systems-consistency-locks-leases-recovery.md)：掌握部分失败与超时语义、一致性模型、CAP/PACELC、Raft 基础、分布式锁安全边界、租约与 Fencing Token、Go 并发协调，以及故障恢复和 CDN 配置分发案例。

- [第四十课：Go 软件架构设计——分层架构、领域建模与依赖治理](lesson-40-go-software-architecture-ddd-clean-architecture.md)：掌握模块化单体、分层与依赖倒置、DDD 战略/战术设计、聚合边界、Go 包设计、事务边界、依赖装配、架构测试及 CDN 配置发布领域建模。

- [第四十一课：Go API 设计实战——HTTP、REST、契约治理与版本演进](lesson-41-go-api-design-http-rest-openapi-versioning.md)：掌握 REST 资源建模、HTTP 方法与状态码、请求校验、分页、幂等键、ETag 条件更新、OpenAPI、兼容性演进、Go Handler、中间件、限流与 CDN 控制面 API 设计。

- [第四十二课：Go 高级语言机制与工具链治理——泛型、反射、unsafe 与 Modules](lesson-42-go-advanced-language-mechanisms-toolchain.md)：掌握类型集与泛型约束、泛型和接口的选型、反射边界与性能治理、unsafe 指针规则、Go Modules/MVS/语义化版本、go.sum 与校验和数据库、私有模块代理、go.work、多模块协作、依赖漏洞检查、vendor 与工具链可复现构建。





## 可运行实验

- [Go 高并发网络服务实验室](../06-go-high-concurrency-lab/README.md)：将高并发服务设计落成代码，支持 go test、race 检查与 hey/wrk 压测。
