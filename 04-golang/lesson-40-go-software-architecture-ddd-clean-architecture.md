# 第四十课：Go 软件架构设计——分层架构、领域建模与依赖治理

> 学习目标：能够从业务复杂度、变化边界和团队协作出发设计 Go 服务结构；理解分层架构、Clean Architecture、DDD 的适用范围，并能通过包边界、接口和测试控制复杂度。

## 1. 为什么需要架构

架构不是目录结构或设计模式的堆叠，而是对系统重要决策的组织：
- 业务能力如何拆分。
- 依赖关系如何约束。
- 变化如何局部化。
- 数据一致性和事务边界如何定义。
- 测试如何隔离外部依赖。
- 团队如何并行开发和演进。

架构设计的目标不是提前预测所有变化，而是让高概率变化的成本可控，同时避免过度抽象。

## 2. 从模块化单体开始

模块化单体（Modular Monolith）通常是 Go 业务服务的合理起点：
- 单一部署单元，降低分布式调用和运维成本。
- 内部按业务能力划分模块，模块间通过明确接口协作。
- 模块拥有自己的业务规则和数据访问边界。
- 不允许随意跨模块访问内部实现。

何时考虑拆微服务：
1. 模块有独立扩缩容或资源隔离需求。
2. 团队需要独立发布和治理。
3. 故障域需要隔离。
4. 数据所有权和业务边界已经稳定。
5. 拆分收益能够覆盖网络调用、分布式事务、部署和观测成本。

不要仅因为代码量变大或目录变多就拆微服务。

## 3. 常见分层与职责边界

一个常见结构：

```text
cmd/
  api/
    main.go
internal/
  transport/       # HTTP、gRPC、参数绑定
  application/     # 用例编排、事务边界
  domain/           # 领域模型、规则、领域服务
  infrastructure/  # DB、Redis、MQ、外部 API 适配器
  config/
  bootstrap/
```

职责说明：

| 层 | 负责 | 不应负责 |
|---|---|---|
| Transport | 协议解析、认证上下文、DTO 转换、状态码 | 核心业务规则 |
| Application | 用例编排、事务协调、权限检查入口 | 具体 SQL 和 HTTP 细节 |
| Domain | 业务不变量、实体、值对象、领域策略 | Web 框架、数据库驱动 |
| Infrastructure | 数据库、缓存、消息和外部系统适配 | 决定业务流程 |
| Bootstrap | 配置加载、依赖装配、生命周期 | 承载业务逻辑 |

分层不是强制每个简单 CRUD 都创建四套对象。结构应匹配业务复杂度。

## 4. 依赖倒置与接口设计

核心原则：高层策略不依赖低层细节；两者都依赖稳定的抽象。

Go 的接口通常由使用方定义，保持小而聚焦：

```go
type ConfigRepository interface {
    Get(ctx context.Context, id string) (Config, error)
    Save(ctx context.Context, config Config) error
}

type PublishConfig struct {
    repo ConfigRepository
}

func (uc *PublishConfig) Execute(ctx context.Context, id string) error {
    config, err := uc.repo.Get(ctx, id)
    if err != nil {
        return err
    }
    if err := config.Validate(); err != nil {
        return err
    }
    return uc.repo.Save(ctx, config)
}
```

设计建议：
- 接口由消费者定义，而不是为每个实现类机械创建接口。
- 优先小接口，避免大而全的 Repository 或 Manager。
- 不要为了 Mock 而把所有函数都抽象成接口。
- 接口应表达调用方需要的能力，而不是复制底层 SDK 的完整 API。
- 构造函数显式注入依赖，避免隐式全局状态。

## 5. DDD：从业务语言和边界开始

领域驱动设计（DDD）关注复杂业务领域的建模，不是实体类命名规范。

### 5.1 战略设计

- **领域（Domain）**：业务问题空间。
- **子域（Subdomain）**：核心、支撑、通用子域。
- **限界上下文（Bounded Context）**：模型和语言保持一致的边界。
- **上下文映射（Context Mapping）**：不同上下文之间的协作关系。

同一个词在不同上下文中可能代表不同概念。例如“发布”在配置管理中可能指创建发布版本，在节点执行上下文中可能指实际应用配置，不应强行共享一个模型。

### 5.2 战术设计

- **实体（Entity）**：具有身份标识，生命周期中状态会变化。
- **值对象（Value Object）**：由属性定义，通常不可变。
- **聚合（Aggregate）**：维护一组对象的一致性边界。
- **聚合根（Aggregate Root）**：外部访问聚合的唯一入口。
- **领域服务（Domain Service）**：不自然属于单个实体的领域规则。
- **领域事件（Domain Event）**：领域内已发生事实。
- **仓储（Repository）**：以领域视角抽象聚合持久化。

### 5.3 聚合边界与事务

聚合不是把相关表全部包在一个对象里。划分时应问：
- 哪些不变量必须在一个事务内维护？
- 哪些状态可以异步最终收敛？
- 并发修改时如何避免丢失更新？
- 聚合是否过大导致热点锁和高耦合？

通常优先让单个聚合内的强一致性边界清晰，跨聚合通过领域事件、应用服务编排或 Saga 协作。

## 6. DTO、领域模型与持久化模型

三类模型服务于不同边界：
- DTO：面向外部协议，考虑字段兼容、校验和安全。
- Domain Model：表达业务概念和不变量。
- Persistence Model：面向表结构、索引和 ORM/SQL 映射。

简单系统可以合并部分模型，复杂系统应避免把数据库表结构直接暴露为 API 契约。

转换应放在边界层，避免领域对象携带 JSON 标签、HTTP 状态码或 ORM 专属行为。

## 7. Go 包设计与可见性

Go 的包是重要的模块边界：
- 使用 `internal/` 限制包被仓库外部导入。
- 包名简短、清晰，表达业务概念或稳定技术职责。
- 避免 `common`、`utils`、`base` 变成无边界的杂物箱。
- 避免循环依赖；必要时调整所有权或提取稳定契约。
- 小写标识符默认包内可见，导出符号应有清晰 API。
- 不要为了目录对称而拆出只有一个薄包装的包。

示例：

```text
internal/
  config/
    domain/
    application/
    adapter/
      postgres/
      redis/
    transport/
      http/
```

也可以按业务能力组织：

```text
internal/
  config/
    model.go
    service.go
    repository.go
    handler.go
  node/
    model.go
    service.go
    repository.go
```

两种方式没有绝对优劣。选择标准是依赖是否清晰、代码是否容易定位、团队是否能独立演进。

## 8. 事务边界与应用服务

应用服务负责协调一个用例的步骤，并明确事务边界：

```go
type TxManager interface {
    WithinTransaction(ctx context.Context, fn func(context.Context) error) error
}

type PublishUseCase struct {
    tx   TxManager
    repo ConfigRepository
}

func (uc *PublishUseCase) Execute(ctx context.Context, id string) error {
    return uc.tx.WithinTransaction(ctx, func(ctx context.Context) error {
        cfg, err := uc.repo.Get(ctx, id)
        if err != nil {
            return err
        }
        if err := cfg.MarkPublishing(); err != nil {
            return err
        }
        return uc.repo.Save(ctx, cfg)
    })
}
```

注意：
- 不要在数据库事务中执行耗时外部 RPC，避免长时间占用连接和锁。
- 若需要可靠发布消息，考虑 Outbox，而不是事务提交后直接发送且忽略崩溃窗口。
- 事务重试必须考虑幂等和隔离级别。
- Context 取消后应尽快释放资源。

## 9. 错误处理与边界转换

Go 常见错误设计：
- 使用 sentinel error 表达稳定、可比较的错误类别。
- 使用自定义错误类型携带结构化上下文。
- 使用 `%w` 包装错误，调用方通过 `errors.Is` / `errors.As` 判断。
- 在边界层把内部错误映射为 HTTP/gRPC 状态。
- 日志记录应避免同一个错误在每层重复打印。

示例：

```go
var ErrConfigNotFound = errors.New("config not found")

if errors.Is(err, ErrConfigNotFound) {
    // map to the appropriate transport response
}
```

不要把 SQL 错误、Redis 错误原样返回给客户端；也不要用字符串包含判断错误类型。

## 10. 依赖装配与生命周期

推荐在启动入口显式组装依赖：

1. 加载并校验配置。
2. 初始化日志和指标。
3. 创建数据库、Redis、消息客户端。
4. 创建 Repository 和外部适配器。
5. 创建 Application Use Case。
6. 注册 HTTP/gRPC Handler。
7. 启动服务并监听退出信号。
8. 按依赖顺序优雅关闭。

避免在包级变量中创建网络连接，避免 import 时产生副作用。资源创建失败应让启动失败，而不是带着半初始化状态运行。

## 11. 测试策略与架构验证

- Domain：纯单元测试，验证不变量和状态转换。
- Application：使用内存 Fake 或窄接口 Stub 验证用例编排。
- Infrastructure：通过集成测试验证真实数据库、缓存和消息行为。
- Transport：验证协议映射、参数校验、鉴权和错误响应。
- Architecture：检查禁止的依赖方向和跨模块访问。

测试替身选择：
- Stub：提供预设结果。
- Fake：轻量可运行实现，例如内存仓储。
- Mock：验证交互次数和参数，避免过度依赖调用顺序。

架构测试应约束真正重要的规则，例如 Domain 不得依赖 Infrastructure，而不是机械限制所有包名。

## 12. CDN 控制面案例：配置发布领域

可以从业务概念划分模块：

- **配置管理**：配置内容、版本、校验和生命周期。
- **发布编排**：发布批次、策略、灰度范围和任务状态。
- **节点管理**：节点身份、区域、能力和在线状态。
- **执行回执**：节点 ACK、失败原因、实际应用版本。
- **审计**：谁在何时对什么资源执行了什么操作。

建议边界：
1. 配置管理负责版本内容，不负责具体节点调度。
2. 发布编排负责协调流程，不直接拼装底层 SQL。
3. 节点管理提供节点能力和状态查询，不持有发布流程。
4. 执行回执按发布任务和节点维度幂等记录。
5. 跨模块流程通过应用服务或事件协作，避免模块互相写对方的表。

这只是领域边界示例，不代表用户现有系统已经采用该实现，也不引入此前暂缓的 CDN 缓存一致性代码专项。

## 13. 常见架构反模式

| 反模式 | 问题 | 改进方向 |
|---|---|---|
| 巨型 Service | 业务规则、SQL、RPC 混杂 | 按用例和领域职责拆分 |
| 万能 Repository | 抽象泄漏、接口臃肿 | 按消费者需求定义小接口 |
| 贫血模型滥用 | 规则散落在 Handler/Service | 将稳定不变量放回领域模型 |
| 过度 DDD | 简单 CRUD 也建立复杂聚合 | 按业务复杂度选择模型 |
| 全局单例 | 测试困难、生命周期不清 | 显式依赖注入 |
| 跨模块读写表 | 模块边界失效 | API、事件或明确查询接口 |
| 过早微服务化 | 运维和一致性成本陡增 | 先模块化单体 |
| 共享 DTO 当领域模型 | 外部协议变化污染业务核心 | 边界转换和模型隔离 |

## 14. 高频面试题

### Q1：Clean Architecture 和传统三层架构有什么区别？

传统三层常按表现、业务、数据访问组织；Clean Architecture 更强调依赖方向，业务核心不依赖外部框架和基础设施。两者可以结合，不必拘泥名称。

### Q2：为什么 Go 接口通常由使用方定义？

使用方最清楚自己需要的最小能力，接口因此更小、更稳定，降低对实现细节的耦合，也方便测试替身。

### Q3：什么时候应该使用 DDD？

当业务规则复杂、术语容易歧义、状态转换和不变量重要、多个团队需要稳定边界时，DDD 的收益更明显。简单 CRUD 不必强行引入完整战术模型。

### Q4：聚合边界如何划分？

围绕必须原子维护的业务不变量和事务边界划分，而不是按数据库表关系或对象引用关系机械聚合。

### Q5：为什么不建议一开始就拆微服务？

微服务引入网络失败、数据一致性、部署治理、链路观测和运维复杂度。先建立模块化边界，再根据独立部署、扩缩容和团队自治需求拆分更稳妥。

### Q6：DTO、领域模型和数据库模型是否必须分开？

不必须。简单场景可以合并以减少样板代码；当外部契约、业务模型和存储结构变化节奏不同时，应隔离模型并在边界转换。

### Q7：Go 如何实现依赖注入？

通常通过构造函数传入接口或具体依赖，在 main/bootstrap 中显式装配。依赖关系清晰可见，不一定需要 DI 框架。

### Q8：跨聚合业务如何保证一致性？

先判断是否真的需要强一致事务。若跨服务或长流程，通常通过领域事件、Outbox、Saga、幂等和对账实现最终一致性。

### Q9：如何防止架构逐渐腐化？

建立模块所有权、依赖方向约束、代码评审规则、架构测试和定期重构；规则应自动化且聚焦关键边界。

### Q10：如何向面试官解释一个已有系统的架构？

按业务目标、核心模块、关键数据流、依赖方向、事务边界、故障处理、扩展点和权衡展开；区分真实做过的设计与自己提出的改进方案。

## 15. 两分钟面试表达

我设计 Go 服务时，会先识别业务能力和变化边界，而不是先决定要不要上微服务。对于大多数中等规模业务，模块化单体是不错的起点：部署简单，模块内部保持高内聚，通过清晰接口协作。

代码组织上，我会让 Transport 处理协议和参数，Application 编排用例和事务，Domain 承载业务规则，Infrastructure 适配数据库、缓存和外部系统。依赖方向尽量指向业务核心，Go 接口由使用方定义，保持小而聚焦，并在启动入口显式装配依赖。

业务复杂时再引入 DDD，围绕限界上下文、聚合和业务不变量划分边界。聚合边界取决于必须原子维护的规则，不是把相关表全部放在一起。跨聚合流程则通过事件、Outbox 或 Saga 协作。

最后通过单元、集成和架构测试验证规则。架构的目标不是模式越多越好，而是让变化局部化、依赖可理解、测试可执行，并使复杂度与业务规模匹配。

## 16. 自测清单

- [ ] 能说明模块化单体与微服务的权衡。
- [ ] 能画出 Transport、Application、Domain、Infrastructure 的依赖关系。
- [ ] 能解释依赖倒置和 Go 接口由消费者定义。
- [ ] 能区分 DDD 战略设计和战术设计。
- [ ] 能按业务不变量划分聚合边界。
- [ ] 能解释 DTO、领域模型和持久化模型的差异。
- [ ] 能设计 Go 包结构并避免循环依赖。
- [ ] 能定义事务边界并避免事务内长时间 RPC。
- [ ] 能说明错误包装和边界错误映射。
- [ ] 能设计依赖装配、生命周期和架构测试。
- [ ] 能把领域边界应用到 CDN 配置发布案例。

## 17. 参考资料

- [The Go Programming Language Specification](https://go.dev/ref/spec)
- [Effective Go](https://go.dev/doc/effective_go)
- [Go Code Review Comments](https://go.dev/wiki/CodeReviewComments)
- [Clean Architecture — Robert C. Martin](https://www.oreilly.com/library/view/clean-architecture-a/9780134494272/)
- [Domain-Driven Design — Eric Evans](https://www.domainlanguage.com/ddd/)
- [Microsoft: DDD-oriented microservice](https://learn.microsoft.com/en-us/dotnet/architecture/microservices/microservice-ddd-cqrs-patterns/)

---

**本课核心结论：** 先识别业务边界，再决定模块和依赖方向；先用模块化单体控制复杂度，只有当独立部署、扩缩容或故障隔离收益明确时再拆分服务。
