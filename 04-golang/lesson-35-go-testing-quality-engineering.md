# 第三十五课：Go 测试体系与质量工程实战

> 目标：建立从单元测试到集成测试、契约测试、并发测试、性能测试和故障演练的完整质量保障体系。能够为 Go 网络服务、RPC、消息消费者和 CDN 控制面设计可重复、可诊断的测试。

## 1. 测试策略：按风险分层

| 层级 | 主要验证对象 | 特点 |
|---|---|---|
| 单元测试 | 函数、组件、状态转换 | 快速、隔离、数量多 |
| 组件测试 | Repository、HTTP Handler、Worker | 使用真实或轻量依赖 |
| 集成测试 | 数据库、Redis、消息系统、RPC | 验证真实依赖协作 |
| 契约测试 | API、Proto、事件 Schema | 验证生产者与消费者兼容 |
| 端到端测试 | 完整业务流程 | 数量少，覆盖关键路径 |
| 性能与压力测试 | 吞吐、延迟、资源上限 | 在受控环境执行 |
| 故障与混沌测试 | 超时、断连、崩溃、重试 | 验证恢复能力 |

测试金字塔不是机械比例。核心原则是：尽可能在低成本层发现问题，同时对真实依赖和关键业务链路保留足够验证。

## 2. Go testing 基础

Go 内置 `testing` 包，测试文件以 `_test.go` 结尾。

常用命令：

```bash
go test ./...
go test -v ./...
go test -run TestCreateConfig ./internal/config
go test -count=1 ./...
go test -race ./...
go test -cover ./...
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

要点：
- 测试函数以 `TestXxx(t *testing.T)` 命名。
- 子测试使用 `t.Run`，便于按场景组织。
- `t.Helper()` 标记测试辅助函数，改善失败定位。
- `t.Cleanup` 注册清理动作。
- `t.Parallel` 只用于彼此隔离且不会争用共享状态的测试。
- 测试不要依赖执行顺序或真实时间窗口。

## 3. Table-Driven Tests

表驱动测试适合覆盖输入边界和状态组合：

```go
func TestValidatePort(t *testing.T) {
    tests := []struct {
        name    string
        port    int
        wantErr bool
    }{
        {name: "valid", port: 8080, wantErr: false},
        {name: "zero", port: 0, wantErr: true},
        {name: "too large", port: 65536, wantErr: true},
    }

    for _, tt := range tests {
        t.Run(tt.name, func(t *testing.T) {
            err := ValidatePort(tt.port)
            if (err != nil) != tt.wantErr {
                t.Fatalf("ValidatePort(%d) error = %v, wantErr %v",
                    tt.port, err, tt.wantErr)
            }
        })
    }
}
```

在旧版 Go 中，循环变量捕获可能导致并行子测试读到错误变量；Go 1.22 起，循环变量语义按声明位置变化。跨版本项目应了解 go.mod 的 Go 版本语义，必要时在循环体内显式创建局部副本。

## 4. 测试边界与依赖替身

常见替身：

- Stub：返回预设结果。
- Fake：提供简化但可工作的实现，例如内存 Repository。
- Mock：验证调用行为和参数。
- Spy：记录调用以供断言。

不要为了测试而把所有实现抽象成大量接口。优先在真正需要替换的外部边界定义小接口，例如数据库、时钟、消息发布器和 RPC Client。

依赖注入应让测试能够控制输入、时间和故障，而不是把生产代码改造成测试框架。

## 5. 时间、随机数与非确定性

直接依赖 `time.Sleep` 会使测试变慢且容易抖动。

建议：
- 将时钟抽象为小接口或注入 `now` 函数。
- 需要随机行为时注入可控随机源或固定 Seed。
- 用 Channel 同步并发步骤，而不是依赖任意 Sleep。
- 为异步测试设置整体 deadline，超时后输出 Goroutine 或状态信息。
- 测试清理逻辑必须关闭后台 Goroutine、Ticker、连接和临时资源。

测试应能在不同机器和负载下稳定重复。

## 6. HTTP Handler 测试

使用 `net/http/httptest` 可以在进程内测试 Handler：

```go
req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
rec := httptest.NewRecorder()

handler.ServeHTTP(rec, req)

if rec.Code != http.StatusOK {
    t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
}
```

重点验证：
- HTTP 状态码和响应 Schema。
- 参数校验与边界输入。
- 身份认证和资源级授权。
- 请求体大小限制。
- Context 取消和超时。
- 错误响应不泄露内部细节。
- 关键写操作的幂等语义。

Handler 测试不能替代真实网络、TLS、代理和负载均衡路径测试。

## 7. 数据库集成测试

数据库测试需要验证真实 SQL、事务和约束行为。

建议：
- 使用独立测试数据库或临时实例，避免连接生产数据。
- 每个测试使用隔离 Schema、事务回滚或唯一测试数据。
- 验证唯一索引、外键、事务隔离和并发更新。
- 测试迁移脚本从空库和上一版本升级的路径。
- 不要只用内存 Fake 替代所有数据库测试，因为它可能与真实 SQL 语义不同。
- 清理失败时保留必要诊断信息，但不得泄露敏感数据。

事务回滚隔离适合部分测试；涉及多连接并发、锁和事务提交行为时，必须使用真实独立数据库验证。

## 8. Redis 与缓存测试

覆盖：
- Key 命名、TTL 和过期行为。
- Cache Hit、Miss、失效和回源错误。
- Redis 不可用时的降级策略。
- 并发读写与热点 Key。
- Lua 脚本的原子性边界。
- 序列化兼容和缓存数据版本。

测试应明确缓存一致性目标：允许短暂陈旧、必须读己之写，还是强一致。不要只断言“返回了缓存值”，还要验证过期、失效和故障路径。

## 9. 消息消费者测试

消息消费者至少覆盖：

1. 正常消息成功处理。
2. 重复消息不会重复产生业务效果。
3. 参数错误消息进入隔离或 DLQ。
4. 临时错误按预算重试。
5. 业务处理失败时不提前确认消息。
6. 消费成功但 Offset 提交失败时可安全重复消费。
7. Context 取消和服务关闭能停止拉取并处理在途消息。
8. Rebalance 时不会提交未完成消息的 offset。

优先把“消息解析、业务处理、状态更新”拆成可单测的函数，再使用真实 Broker 做少量集成测试。

## 10. gRPC 与 API 契约测试

gRPC 测试可以使用进程内测试 Server 或独立测试进程，验证：
- Status Code 和错误映射。
- Deadline 与取消传播。
- 身份认证、授权和租户隔离。
- Proto 新旧客户端兼容。
- 重试和幂等键行为。
- Streaming 的关闭、背压和消息顺序。

契约测试重点检查：
- 字段编号不被复用。
- 删除字段有 reserved。
- 新增字段对旧消费者兼容。
- 错误码和业务语义保持稳定。
- 事件 Schema 的生产者和消费者版本组合可互通。

## 11. 并发测试与 Data Race

竞态检测：

```bash
go test -race ./...
```

它能发现本次测试实际执行路径中被触发的数据竞争，但不能证明程序不存在所有并发缺陷。它不会自动发现死锁、逻辑竞态、丢失更新或未执行路径中的竞争；检测结果也受平台、构建条件和测试覆盖路径限制。`-race` 有额外 CPU/内存开销，适合在 CI 或专门测试阶段运行，不应把一次通过当作并发正确性的证明。

并发测试还应验证：
- 共享状态不丢更新。
- Channel 关闭和发送没有竞态。
- Context 取消后 Goroutine 能退出。
- 锁的粒度和顺序不会导致死锁。
- Worker Pool 的并发上限生效。
- 关闭服务时不会继续接收新任务。
- 超时、重试与取消不会重复提交副作用。

使用 Barrier、WaitGroup、Channel 等明确同步点控制测试时序。不要通过增加 Sleep 时间来“修复”竞态。确实需要验证 TTL、退避或定时器时，优先注入时钟/定时器或使用带 deadline 的条件轮询；若必须等待真实时间，应留出足够时间裕量，避免把调度延迟误判为功能失败。

## 12. Fuzz Testing

Go 原生支持 Fuzz Test，可对解析器、协议边界和输入校验进行模糊测试。

```go
func FuzzParsePort(f *testing.F) {
    f.Add("8080")
    f.Add("0")
    f.Add("65536")

    f.Fuzz(func(t *testing.T, input string) {
        port, err := ParsePort(input)
        if err == nil && (port < 1 || port > 65535) {
            t.Fatalf("out of range port: %d", port)
        }
    })
}
```

适合测试：
- JSON、URL、Header 和配置解析。
- 自定义协议解析器。
- 文件名和路径规范化。
- 边界值与畸形输入。
- 不应 Panic 的公开输入函数。

Fuzz 测试应有明确不变量，避免只检查“没有崩溃”而遗漏错误语义。

## 13. Benchmark 与性能回归

```bash
go test -run=^$ -bench=. -benchmem ./...
go test -run=^$ -bench=BenchmarkEncode -count=10 ./internal/codec
```

关注：
- ns/op：单次操作耗时。
- B/op：每次操作分配字节数。
- allocs/op：每次操作分配次数。
- 吞吐和延迟分布：需要结合外部压测工具测量。

使用 benchstat 比较多次基准结果，避免凭单次运行判断优化有效。性能测试应尽量固定机器、Go 版本、CPU 频率策略、数据规模和并发度。

不要只优化微基准；必须验证端到端吞吐、P95/P99、CPU、内存和下游压力。

## 14. 压力测试与容量验证

压测计划应定义：
- 目标场景和请求比例。
- 并发用户数、连接数和请求速率。
- 预热、稳定压测和冷却阶段。
- 数据集大小和缓存冷热状态。
- 错误率、P50/P95/P99、吞吐和资源使用。
- 停止条件和过载保护阈值。

常见工具包括 `hey`、`wrk`、`vegeta` 和 k6。压测工具本身可能成为瓶颈，应监控压测机 CPU、网络和连接资源。

容量结论必须绑定测试环境与配置，不能把单机压测结果直接外推为生产集群容量。

## 15. 故障注入与恢复测试

故障注入要验证系统在异常条件下是否满足预期，而不是单纯制造故障。

典型场景：
- 数据库连接池耗尽。
- Redis 延迟升高或连接中断。
- RPC 下游超时。
- 消息 Broker 不可用。
- 消费者进程在关键提交窗口崩溃。
- 节点发布 ACK 延迟或丢失。
- 磁盘空间不足、文件句柄接近上限。
- 服务收到 SIGTERM 并在宽限期内关闭。

每个场景应定义故障注入、观测指标、预期行为、恢复步骤和退出条件。

## 16. CI 质量门禁

推荐流水线：

1. 格式与静态检查：`gofmt`、`go vet`。
2. 单元测试：`go test ./...`。
3. 竞态测试：`go test -race ./...`，按耗时安排。
4. 覆盖率采集：关注关键包和关键分支。
5. Fuzz Smoke：执行有限时长的基础模糊测试。
6. 构建与依赖安全检查。
7. 集成测试：启动隔离依赖并验证真实交互；明确区分使用 Fake/Mock 的组件测试与连接真实 DB、Redis、Broker 的集成测试，并确保 CI 确实启动所需服务。
8. 镜像构建与产物检查。
9. 部署后 Smoke Test 和健康检查。

质量门禁应避免只看一个覆盖率百分比。关键路径、异常分支、授权边界和恢复路径的覆盖更重要。

## 17. CDN 控制面测试案例

以配置发布为例：

- 单元测试：配置校验、发布状态机、权限决策和任务状态转换。
- Handler 测试：创建发布单、非法参数、重复请求和越权访问。
- 数据库集成测试：发布单与 Outbox 原子写入、状态条件更新。
- 消息集成测试：重复事件、消费失败、重试和 DLQ。
- RPC 契约测试：配置服务与编排服务的 Proto 兼容。
- 并发测试：同一配置重复提交、不同租户并发发布。
- 故障演练：节点 ACK 丢失、Worker 重启、消息积压和服务优雅关闭。
- 端到端测试：发布创建、任务派发、节点回执、状态汇总和审计记录。

测试数据应覆盖租户边界和节点状态差异。不要把测试成功等同于真实生产规模下已经满足容量要求。

## 18. 高频面试题

**Q1：单元测试和集成测试的边界是什么？**

单元测试隔离被测逻辑，快速验证规则；集成测试验证真实依赖之间的交互，如 SQL、事务、Redis 和 Broker。两者互补，不能完全互相替代。

**Q2：Mock 越多测试越好吗？**

不是。过度 Mock 会让测试只验证模拟行为，无法发现真实依赖语义差异。应只替换外部边界，对关键依赖保留真实集成测试。

**Q3：`-race` 能保证没有并发 Bug 吗？**

不能。它检测运行路径上实际发生的数据竞争，不能证明不存在死锁、逻辑竞态、丢失更新或未覆盖路径中的竞态。

**Q4：如何测试异步任务而不使用大量 Sleep？**

注入时钟，使用 Channel、WaitGroup 或显式状态通知同步步骤，并设置整体 deadline。测试应控制任务开始、完成和取消的时序。

**Q5：覆盖率 100% 是否代表质量高？**

不代表。覆盖率说明代码执行过，不说明断言正确、边界完整或业务语义符合预期。要结合风险分析和关键路径验证。

**Q6：如何验证消息消费者幂等？**

使用同一业务事件重复投递，验证 Inbox 唯一键与业务状态更新在同一数据库事务内提交；覆盖业务提交成功但 Offset 提交失败、进程在提交前后崩溃、并发重复消费等窗口。若处理包含外部副作用，不能仅靠本地 Inbox 保证 exactly-once：还需下游幂等键、Outbox 或可查询对账机制，并验证重复投递不会产生重复的业务效果。

**Q7：如何判断性能优化是否有效？**

在稳定环境多次运行基准并用 benchstat 比较，再用端到端压测观察吞吐、尾延迟和资源消耗，避免只看局部微基准。

**Q8：Fuzz Test 最适合什么场景？**

解析器、协议输入、配置文件、路径处理和复杂边界校验。需要定义不变量，并保存失败输入以便回归。

**Q9：如何设计可靠的 CI 质量门禁？**

分层运行格式检查、静态分析、单元测试、竞态检测、集成测试、安全扫描和部署 Smoke Test；关键业务路径比单一覆盖率阈值更重要。

**Q10：如何测试服务优雅关闭？**

启动真实服务和在途请求，触发 SIGTERM，验证不再接收新请求、在途请求在预算内完成、超时后正确取消，并确认连接和后台 Goroutine 退出。

## 19. 两分钟面试表达

我会按风险分层建立 Go 测试体系。纯业务规则用表驱动单元测试，HTTP Handler 和状态机用组件测试；数据库事务、Redis、消息 Broker 和 gRPC 契约用隔离环境做集成验证。并发路径使用 race detector 和确定性同步点，异步任务通过注入时钟和显式通知避免依赖 Sleep。解析器和边界输入使用 Fuzz Test，性能优化通过多次 Benchmark、benchstat 和端到端压测验证。对于生产可靠性，增加依赖超时、消息重复、Worker 崩溃、节点 ACK 丢失和优雅关闭等故障演练。CI 将格式、静态检查、测试、安全扫描和部署 Smoke Test 组合起来，质量判断关注关键业务路径和恢复能力，而不只看覆盖率数字。

## 20. 自测清单

- [ ] 能设计表驱动单元测试和子测试。
- [ ] 能区分 Stub、Fake、Mock 和 Spy。
- [ ] 能使用 httptest 测试 HTTP Handler。
- [ ] 能说明何时必须使用真实数据库集成测试。
- [ ] 能覆盖消息重复消费和 Offset 提交失败窗口。
- [ ] 能使用 race detector 并说明其局限。
- [ ] 能用确定性同步机制测试并发代码。
- [ ] 能编写具有明确不变量的 Fuzz Test。
- [ ] 能用 Benchmark、benchstat 和压测验证性能。
- [ ] 能为 CDN 配置发布设计分层测试与故障演练。

## 21. 参考资料

- Go Documentation: [Add a test](https://go.dev/doc/tutorial/add-a-test)
- Go Documentation: [The testing package](https://pkg.go.dev/testing)
- Go Documentation: [Fuzzing](https://go.dev/doc/security/fuzz/)
- Go Documentation: [Data Race Detector](https://go.dev/doc/articles/race_detector)
- Go Documentation: [Diagnostics](https://go.dev/doc/diagnostics)
- Go Blog: [Using Subtests and Sub-benchmarks](https://go.dev/blog/subtests)
- Go Blog: [Fuzzing is Beta Ready](https://go.dev/blog/fuzz-beta)
