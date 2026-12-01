# Go 高并发网络服务实验室

> 目录说明：这是 Go 课程的可运行配套实验，不是独立编号知识模块。课程入口见 [04 Go 系统研发](../04-golang/README.md)，全局导航见[仓库根 README](../README.md)。

将第三十课的关键设计落成可运行的最小服务。项目优先使用 Go 标准库，便于阅读和扩展。

## 分布式刷新租约续期与故障恢复

启用 `NewCDNProxyWithCoordination` 后，刷新租约默认 TTL 为 10 秒。CDNProxy 会在租约有效期内按 TTL 的约三分之一周期续租：

- Redis Lua 原子比较 owner 与 fencing token，只有当前持有者可以执行 `PEXPIRE`。
- 冷 miss 和 SWR 后台刷新都启用续租；续租失败或租约已被接管时，取消当前回源请求。
- 回源完成后先停止并等待续租协程退出，再释放租约，避免请求结束后继续续租。
- fencing token 仍是最终写入保护；即使请求取消不及时，旧持有者也不能覆盖新持有者的缓存。
- 持有者进程崩溃时不会续租，Redis 租约到期后其他实例可自动接管。

教学实验可通过 `CDNProxy.leaseTTL` 调整租约时长；生产环境应结合回源超时、Redis 延迟和调度抖动设置 TTL，并监控续租失败率、租约争抢次数及刷新耗时。当前实现未做续租失败的独立指标上报。

新增测试覆盖续租延长租约、旧 owner 不能续租新 owner 的租约、长回源期间不发生重复回源，以及持有者停止续租后的自动接管；Redis 7 集成测试验证真实 Lua/PEXPIRE 行为。

## 环境与启动

- Go 1.23+
- 默认监听 :8080，可通过 PORT 修改

```bash
cd 06-go-high-concurrency-lab
go test ./...
go test -race ./...
go run .
```

Redis 真实集成测试通过 `REDIS_ADDR` 启用；未设置时对应测试会 `t.Skip`，普通 `go test ./...` 不代表已经验证真实 Redis。先启动隔离的 Redis 7 实例，再设置地址运行：

```bash
REDIS_ADDR=127.0.0.1:6379 go test -run Integration -v ./...
```

PowerShell：

```powershell
$env:REDIS_ADDR = "127.0.0.1:6379"
go test -run Integration -v ./...
```

另开终端：

```bash
curl 'http://localhost:8080/health'
curl 'http://localhost:8080/work?delay_ms=200'
curl 'http://localhost:8080/proxy?delay_ms=100'
curl 'http://localhost:8080/metrics'
```

## 实验端点

| Endpoint | 用途 |
|---|---|
| GET /health | 健康检查 |
| GET /work?delay_ms=200 | 模拟耗时工作；并发上限 64，超限快速返回 429 |
| GET /proxy?delay_ms=100 | 调用 mock 下游，演示超时、有限重试和熔断 |
| GET /downstream?delay_ms=100 | 模拟下游服务 |
| GET /metrics | JSON 请求、在途、拒绝和失败指标 |
| GET /cdn/{path} | CDN 反向代理：轮询健康源站、GET 缓存与请求合并 |
| PURGE /cdn/{path} | 精确清除缓存；`X-Purge-Scope: prefix` 时按路径前缀批量清除 |
| GET /origin-health | 查看每个源站的健康状态 |

## CDN 回源代理实验

默认源站为 `http://127.0.0.1:8080`。可通过 `ORIGINS` 配置多个逗号分隔的源站地址：

```bash
ORIGINS='http://127.0.0.1:8081,http://127.0.0.1:8082' go run .
curl 'http://localhost:8080/cdn/downstream?delay_ms=100'
curl 'http://localhost:8080/origin-health'

# 精确清除 /cdn/assets/app.js?v=1 对应的缓存项
curl -X PURGE 'http://localhost:8080/cdn/assets/app.js?v=1'

# 清除 /cdn/assets 及其子路径下的所有缓存变体
curl -X PURGE -H 'X-Purge-Scope: prefix' 'http://localhost:8080/cdn/assets'
```

- 使用 `httputil.ReverseProxy` 转发 `/cdn/` 请求，并剥离 `/cdn` 前缀；同一个 `OriginPool` 共享一个 `http.Transport`，避免每次请求重建连接池。
- 回源 Transport 显式设置连接建立超时 1 秒、TLS 握手超时 2 秒、响应头等待超时 3 秒、空闲连接回收 90 秒；每个源站最多 100 条并发连接、最多保留 20 条空闲连接；另有每源站 100 个活动代理请求的非排队 semaphore，满载快速返回 503。后者用于约束 HTTP/2 多路复用下单连接承载大量请求的情况。两项限制均为单进程、按源站生效，不等于跨实例全局限流。
- `ResponseHeaderTimeout` 只限制请求写完后等待响应头的时间，不限制响应体传输时长；它与连接超时、TLS 握手超时是不同阶段。反向代理没有额外设置整体请求超时，客户端取消/截止时间会通过 request context 传递到源站。HTTP Server 不设置固定 `WriteTimeout`，因为它是整个响应生命周期的绝对写入期限，会中断超过该时长的大文件下载和慢速流式响应；因此需通过客户端 deadline、入口层连接/速率限制及监控控制慢客户端风险。
- 源站采用轮询选择；后台启动时立即探测一次，之后每 5 秒探测源站 `/health`，不健康源站不参与选择。健康检查请求总超时 2 秒，响应体最多读取 64 KiB 后关闭，探测按源站串行执行。
- 源站健康状态采用滞回阈值：连续 2 次探测/回源失败才摘除，连续 2 次成功才恢复；成功会清零连续失败计数，失败会清零连续成功计数。单次瞬时错误不会触发状态切换，降低网络抖动导致的摘除/恢复振荡。初始状态仍为健康，启动后的首次失败不会立即摘除；若希望严格做到启动探测成功后再接流量，应另行引入 `unknown / healthy / unhealthy` 三态启动门禁。
- 下游客户端主动取消或截止时间到期不会计入源站失败；其他回源代理错误计入一次失败。当前实现是简单连续计数滞回，不是完整熔断器：没有独立 Open 冷却计时器、Half-Open 探测配额、按错误类型分类或时间窗口统计。
- GET 请求默认缓存 5 秒；相同 URL 的并发冷请求通过 singleflight 合并为一次回源。默认 TTL 向下随机抖动 0%–20%，降低同批缓存同时过期的风险；404 默认负缓存 2 秒，并受源站更短 freshness 限制。若源站声明 `stale-while-revalidate=N`，对象过期后在 N 秒窗口内可先返回旧对象；每个 Key 每实例至多一个后台条件刷新任务，且每实例同时最多运行 32 个不同 Key 的后台刷新，达到上限时继续返回 stale、不启动新任务；若声明 `stale-if-error=M`，在 M 秒容忍窗口内遇到源站 5xx / 网络错误时可回退到旧对象。刷新失败后有 1 秒本地退避，避免热点请求连续冲击故障源站。
- 带 `Authorization`、`Cookie`、`Range`、`If-Range` 或请求 `Cache-Control: no-store` 的请求绕过缓存，避免个性化响应串缓存及部分内容污染完整对象；即使非 Range 请求意外收到 `206 Partial Content`，也不会缓存。源站返回 `private`、`no-store`、`no-cache`、`Set-Cookie` 或任意非空 `Vary` 时不写入缓存。
- 缓存保护：单对象最大 1 MiB，超限响应仍完整流式返回但不缓存；缓存最多 1024 个对象，满时使用简单任意淘汰。
- 新鲜度优先级：响应 `Cache-Control: s-maxage` > `max-age` > `Expires` > 本地配置 TTL；`no-store` / `no-cache` 不写缓存。当前仅实现常见指令，不是完整 RFC 缓存实现。
- 命中时返回动态 `Age`；缓存条目包含 `ETag` 时支持客户端 `If-None-Match`，匹配返回 304。请求 `Cache-Control: no-cache` / `Pragma: no-cache` / `max-age=0` 强制重新验证。
- 缓存过期后，回源请求自动携带缓存实体的 `If-None-Match` 和/或 `If-Modified-Since`。源站返回 304 时复用本地 body，合并 `Cache-Control`、`Expires`、`ETag`、`Last-Modified`、`Date`、`Age` 等验证响应元数据并刷新新鲜度；对客户端仍返回缓存实体的正常状态码，而不是把源站 304 直接透传。
- 源站返回新的 2xx 实体时替换旧缓存；超大对象仍在超过 1 MiB 缓冲阈值后切换为流式透传，不完整缓存。
- 为避免不同表示内容串缓存，当前对所有非空 `Vary` 响应采取保守绕过策略；尚未实现 `Vary` 维度 cache key、源站 304 合并的全部 RFC 规则、完整 Age 计算和完整 HTTP 缓存语义。SWR / SIE 仅支持源站显式声明的扩展窗口；后台刷新合并和失败退避均是单进程内实现。
- 支持 `PURGE /cdn/{path}` 精确清除（包含完整 query string）；增加 `X-Purge-Scope: prefix` 后按路径前缀清除该路径及子路径的全部 query 变体，并使用路径边界避免 `/assets` 误删 `/assets-old`。每次 Purge 都递增缓存 generation，并移除目标 key 对应的 in-flight 合并记录：Purge 前启动的请求仍可完成并响应原客户端，但不能重新填充缓存；Purge 后的新请求会独立回源，不会加入旧请求。当前 generation 是全局的，因此任意一次 Purge 都会阻止当时所有在途请求写缓存（即使它们与清除目标无关），这是教学实现的简化取舍。
- Purge 接口当前没有内置认证，仅用于本地实验。生产环境必须限制网络访问，并增加鉴权、权限隔离、审计日志、速率限制和批量清除保护。该缓存仍是进程内教学实现，没有磁盘/分布式缓存。任意淘汰仅用于演示容量边界，生产环境应采用 LRU/TinyLFU 等策略并按字节数统计容量。

### 回源 Transport 与健康状态验证

- `TestOriginPoolConfiguresSharedBoundedTransport`：验证共享 Transport 的连接池上限、空闲连接回收和响应头/TLS 超时配置。
- `TestCDNProxyRejectsWhenOriginConcurrencyLimitReached`：验证单个源站达到活动请求上限后快速返回 503，不继续压入源站。
- `TestOriginPoolSkipsSaturatedOrigin`：验证轮询选中的源站已满时，会跳过该源站并选择仍有并发容量的健康源站。
- `TestCDNProxyClientCancellationDoesNotMarkOriginUnhealthy`：验证下游取消不会被误判为源站故障。
- `TestOriginHealthHysteresisRequiresConsecutiveResults`：验证连续失败/成功阈值及计数重置，避免单次抖动导致状态切换。
- `TestOriginHealthCheckRunsImmediately`：验证启动立即探测，并在连续失败达到阈值后摘除源站。

### 本轮验证点

- `TestCDNProxySingleflightConcurrentMiss`：20 个并发客户端请求同一冷 key，断言源站只收到一次请求。
- `TestCDNProxyCacheBackendOutageFallsBackWithLocalSingleflight`：模拟 Redis 缓存读取持续失败，验证熔断器限制 Redis 重试，并由本地 singleflight 合并同 Key 回源。
- `TestCDNProxyCoordinationFailureDoesNotWriteUnfencedSharedCache`：模拟分布式租约获取失败，验证请求可在本地降级回源，但不会使用普通 `Set` 绕过 fencing 写入共享缓存。
- `TestCDNProxySingleflightSharesNonCacheableOriginFailure`：同一冷 key 的并发请求遇到 `no-store` 源站 503 时，共享 leader 的有界响应副本，不因 flight 失败而集体再次回源；超大响应无法保留副本时，等待者收到 502 而不是触发回源风暴。
- `TestCDNProxyCanceledSingleflightWaiterDoesNotCancelLeader`：验证等待者取消只结束自身等待，不会取消 leader 的源站请求。
- `TestCDNProxyNegativeCachesNotFound` / `TestCDNProxyNegativeCacheDoesNotStoreNoStore404`：验证短 TTL 负缓存抑制不存在资源的重复回源，同时尊重 `no-store`。
- `TestCDNProxyTTLJitterOnlyShortensLifetime`：验证 TTL 抖动范围及其不会延长源站 freshness。
- `TestCDNProxyStaleWhileRevalidateServesStaleAndRefreshesOnce`：验证 SWR 窗口内先返回旧对象、后台刷新只执行一次，刷新完成后缓存被新实体替换。
- `TestCDNProxySWRRefreshConcurrencyIsBounded`：验证不同 Key 的后台刷新达到实例级并发上限时，仍返回 stale 且不会继续启动刷新 goroutine。
- `TestCDNProxyStaleIfErrorServesStaleOnOriginFailure`：验证源站 503 时在 SIE 窗口内回退到旧对象，并通过短暂退避抑制连续回源。
- `TestCDNProxyStreamsOversizedObjectWithoutCaching`：超过 1 MiB 的对象完整返回，但不会进入缓存。
- `TestCDNProxyETagOriginRevalidation304` / `TestCDNProxyLastModifiedOriginRevalidation304`：覆盖 ETag 与 Last-Modified 条件回源、304 复用旧 body 和新鲜度元数据更新。
- `TestCDNProxyOrigin200ReplacesStaleEntity`：覆盖源站返回 200 时新实体替换旧缓存。
- `TestCDNProxyPurgeExactURL` / `TestCDNProxyPurgePathPrefix`：覆盖精确 URL 清除、路径前缀清除、query 变体及相邻路径隔离。
- `TestCDNProxyPurgePreventsInflightRequestFromRefillingCache`：覆盖 Purge 与在途回源竞争时，旧请求不能重新填充缓存。
- `go test -race ./...`：检查并发访问下的竞态。

### 缓存主动失效验证点

- `PURGE /cdn/assets/app.js?v=1`：仅清除指定 URL 缓存项。
- `PURGE /cdn/assets` + `X-Purge-Scope: prefix`：清除目录路径及子路径的所有 query 变体。
- Purge 与在途回源并发：验证请求仍可完成，但其结果不会重新进入缓存。

### 协商缓存验证点

- `TestCDNProxyETagOriginRevalidation304`：过期 ETag 缓存携带 `If-None-Match` 回源；源站 304 后复用旧 body，并验证刷新后的缓存可再次命中。
- `TestCDNProxyLastModifiedOriginRevalidation304`：过期缓存携带 `If-Modified-Since` 回源，源站 304 后复用旧 body。
- `TestCDNProxyOrigin200ReplacesStaleEntity`：源站返回 200 新实体时替换旧缓存。

## 核心设计

- **有界并发**：`/work` 使用全局固定容量 semaphore；CDN 回源另按源站使用固定容量 semaphore，满载快速拒绝；SWR 后台刷新另有实例级 32 个任务上限，避免不同 Key 同时过期时无界创建刷新 goroutine。Transport 连接池上限不能替代 HTTP 请求并发上限。
- **超时与取消**：Server 设置请求头/读取/空闲超时；不设置全局写超时以支持长下载和流式响应。下游请求使用 context 并继承客户端取消，Transport 单独限制连接、TLS 握手和响应头等待。
- **有限重试**：最多两次，使用简单递增等待。生产环境应加入指数退避、抖动、错误分类和重试预算。
- **下游熔断器（`breaker.go`）**：连续失败达到阈值后 Open；冷却结束后只放行一个 Half-Open 探测请求，其余并发请求继续快速失败。探测成功关闭熔断，探测失败重新进入 Open；请求 context 的主动取消/截止时间不计为下游故障（通过 `ExecuteContext` 区分调用方取消与下游自身超时），取消的 Half-Open 探测会释放探测槽，允许后续请求重试。当前仍是简单连续失败计数，没有滑动窗口、错误分类策略或指标。
- **优雅关闭**：SIGINT/SIGTERM 后先取消并等待源站健康检查 goroutine 退出，再停止接收新请求，最多等待 10 秒排空连接；`App.Close()` 可供测试或嵌入式调用方显式释放后台任务。
- **指标**：请求总量、在途请求、拒绝量、失败量。尚未提供直方图、P95/P99 和 Prometheus 格式。



### 下游熔断器状态机（本轮）

- `CircuitBreaker` 在冷却期结束后只允许一个请求进入 Half-Open；探测成功后关闭熔断，探测失败则重新 Open，探测期间其他请求快速返回 `ErrCircuitOpen`。
- 调用方 context 主动取消或截止时间到期不累计为下游故障；`ExecuteContext` 只排除调用方 context 已结束的情况，下游自身超时仍按故障计数。若取消发生在 Half-Open 探测期间，会释放探测槽但保留待探测状态，后续请求可重新尝试。
- `TestCircuitBreakerAllowsOnlyOneHalfOpenProbe`、`TestCircuitBreakerDoesNotCountClientCancellation`、`TestCircuitBreakerCanceledHalfOpenProbeCanRetry` 和 `TestCircuitBreakerExecuteContextIgnoresCallerDeadline` 和 `TestCircuitBreakerLateSuccessCannotCloseNewOpenState` 覆盖上述边界。
## 压测

安装 hey 后运行：

```bash
hey -z 30s -c 100 'http://localhost:8080/work?delay_ms=100'
```

也可使用 wrk：

```bash
wrk -t4 -c200 -d30s 'http://localhost:8080/work?delay_ms=100'
```

观察请求量、并发上限、拒绝量，以及延迟随 delay_ms 和并发数变化的趋势。

## 建议实验

1. 将 NewApp(64) 改为 8、32、128，对比吞吐和 P99。
2. 将快速拒绝改为 context 可取消的等待式 semaphore，比较排队延迟。
3. 将下游延迟改为 1500ms，观察超时和重试。
4. 连续触发下游失败，观察熔断开启与冷却恢复。
5. 压测期间发送 Ctrl+C，观察优雅关闭。
6. 执行 `go test -race ./...`，再对比缓存命中、singleflight 和超大对象绕过时的源站请求量。
7. 给源站响应增加 `Cache-Control: stale-while-revalidate=10`，观察缓存过期后用户请求延迟、后台刷新次数和缓存更新时序。

## 生产化差距

本项目是原理实验，不是生产网关。生产环境还需补齐指标直方图、结构化日志、分布式追踪、缓存后端熔断器的 Half-Open 探测配额、按错误类型重试、租户级限流、请求体限制、认证鉴权、配置热更新和安全审查。


当前同进程 singleflight 不仅合并成功缓存结果，也会将有界缓冲范围内的不可缓存失败响应（例如 `no-store` 的 5xx）交给已加入该 flight 的等待者，避免等待者在 leader 失败后同时重新回源。超过对象缓冲上限的响应不会复制给等待者，等待者收到 502；这优先保护源站，代价是等待者无法获得 leader 已流式透传的完整大对象。flight 结束后新到达的请求仍可发起新一轮回源，持续故障场景还需要结合退避、熔断和源站限流。

### 缓存击穿、雪崩与穿透治理

| 风险 | 本实验方案 | 作用与边界 |
|---|---|---|
| 热点 Key 击穿 | 同 key 请求合并（singleflight） | 同一进程、同一 key 的并发回源收敛为一次；多实例部署仍需分布式协调或边缘层分片 |
| 大量 Key 同时过期 | TTL 向下随机抖动 0%–20% | 分散过期时间；不能替代容量规划、回源限流和预热 |
| 不存在资源反复请求 | 404 负缓存，默认 2 秒 | 降低重复回源；需谨慎处理权限相关 404、动态路由及源站缓存策略 |
| 源站明确禁止缓存 | 尊重 `Cache-Control: no-store` / `no-cache` | 不因负缓存策略覆盖源站明确禁止缓存的语义 |

注意：当前 singleflight 是进程内实现；多个 CDN 进程之间不会自动合并请求。缓存穿透还可结合参数校验、鉴权、Bloom Filter（适用于可维护的静态/准静态资源集合）和源站限流治理。不要把 Bloom Filter 当作权威存在性判断，也不要对所有 404 无条件长时间缓存。


### Redis 缓存后端故障时的降级策略（当前实现）

- `CacheStore.Get` 连续失败达到 3 次后，实例级缓存后端熔断器打开 5 秒；打开期间跳过 Redis 缓存读写，避免每个请求都等待 Redis 操作超时。到期后采用请求触发的恢复探测：下一次缓存读取尝试访问 Redis，成功则关闭熔断并清零失败计数，失败则继续累计。
- 缓存读失败按 cache miss 处理；本实例仍使用 `flights` 合并同一 Key 的请求，并继续受每个源站 100 个活动请求的上限保护。不同 Key、不同 CDN 实例仍可能并发回源；源站容量不足时会快速拒绝，不保证全局回源量为零。
- Redis 分布式租约获取失败时，不再让本地 flight 失败后直接绕过合并；当前请求继续作为本地 leader 回源，其他实例可能各自回源，因此降级模式不具备跨实例 singleflight 保证。由于无法证明 fencing 所有权，降级请求不会写入或删除共享缓存，避免无 fence 的普通写覆盖其他实例的受保护结果。
- **缓存后端熔断器**是 `CDNProxy` 内独立的单实例、固定阈值/固定时长实现：连续 3 次缓存后端操作失败后打开 5 秒，到期后由后续缓存读取请求触发恢复探测；它目前没有 Half-Open 并发探测配额、滑动窗口、指标或按错误类型分类。不要将它与 `/proxy` 使用的 `breaker.go` 下游熔断器混为一谈；后者已实现单探测 Half-Open。生产环境还应配合全局回源预算、令牌桶、熔断恢复探测和多层缓存。
### 多实例部署边界：为什么本地 singleflight 不是分布式锁

当前 `flights` map、SWR 后台刷新任务和 1 秒失败退避都只在单个进程内生效。假设同一热点 URL 同时命中 5 个 CDN 实例，每个实例仍可能各自启动一次回源刷新，无法凭借本地互斥消除跨实例重复回源。

生产方案通常需要把缓存协调能力放到共享层：

1. **分布式互斥锁**：使用 Redis `SET key token NX PX ttl` 争抢刷新权；释放时必须通过 Lua 比较 token 后删除，避免误删其他实例续租后的锁。
2. **锁租期与 fencing**：刷新耗时可能超过锁 TTL；需要续租、超时和 fencing token / 版本校验，避免失去锁的旧持有者覆盖新数据。
3. **未拿到锁的实例**：短暂等待后重新读共享缓存，或在允许的 SWR 窗口内直接返回 stale；不能无限自旋。
4. **锁故障时的保护**：配合源站并发上限、回源令牌桶、请求超时和熔断，不能把 Redis 锁当作唯一的过载保护。

当前已提供 `NewCDNProxyWithCoordination(pool, ttl, store, locker)`，将 `FencedRefreshLocker` 与 `FencedCacheStore` 接入冷缓存 miss 路径；SWR 后台刷新也会竞争同一分布式租约。Redis 真实集成测试由 GitHub Actions 的 Redis 7 service 执行。

### Redis 分布式刷新租约适配器（已接入 CDNProxy）

新增 `redis_lock.go`，实现 `RefreshLocker` 接口：

- 抢锁：`SET {prefix}{key} {token} NX PX {ttl_ms}`，由 Redis 原子保证同一租约只有一个持有者。
- 释放：执行 Lua 脚本，只有当 Redis 中的 token 与当前持有者 token 相等时才执行 `DEL`，避免旧持有者误删新租约。
- 支持 Redis AUTH、SELECT、连接/IO 超时与 context cancellation；取消 context 会关闭正在执行读写的连接，不必等待 IO timeout 到期。AUTH / SELECT 响应必须是 `+OK`。
- RESP2 解析严格校验 CRLF，bulk string 上限为 16 MiB，避免异常长度导致无界内存分配；当前仅覆盖本实验使用的 simple string、error、integer、bulk string，不是完整 RESP3 客户端。
- 每次操作创建短连接，便于教学和理解协议；生产环境应替换为连接池客户端，并补充 TLS、哨兵/集群拓扑、指标和故障策略。

**当前状态：**锁已接入 `NewCDNProxyWithCoordination`。同一缓存 Key 的冷 miss / SWR 刷新先竞争 Redis 租约；未获锁实例轮询共享缓存，命中新鲜实体后直接返回。请确保所有实例使用相同 Redis 地址、DB、`KeyPrefix`，且 `RedisRefreshLocker.KeyPrefix` 与 `RedisCacheStore.KeyPrefix` 一致。

**阶段状态说明（后续已增强）：**本段描述的是仅使用 owner token 释放锁时的早期限制。当前实现已通过 `AcquireFenced` 生成单调递增 fencing token，并由 `RedisCacheStore.SetFenced` 在 Redis Lua 脚本中校验 fence 后写入；租约续期也已加入。当前剩余限制见文末“生产化限制”，包括固定租约配置、续租指标、连接池和 Redis 拓扑支持等。

### Redis 共享缓存存储适配器

新增 `redis_cache.go`，定义 `CacheStore` 接口并提供 `RedisCacheStore`：

- `Get`：从 Redis 读取 JSON 编码的缓存实体，并恢复响应头、实体 body、存储时间、新鲜度、SWR / SIE 窗口等元数据。
- `Set`：使用 Redis `SET ... PX` 写入实体；调用方必须传入剩余 freshness 作为 TTL，不能用原始 TTL 重置缓存新鲜度。
- `Delete`：删除共享缓存项。
- 默认 key 前缀为 `cdn:cache:`，可通过 `KeyPrefix` 覆盖。
- 复用标准库 RESP 连接实现，没有新增第三方依赖。

验证：`TestRedisCacheStoreRoundTripAndDelete` 使用本地 RESP 测试服务器验证序列化、反序列化、读取和删除；这不是连接真实 Redis 的集成测试。

**当前状态：**`NewCDNProxyWithCacheStore` / `NewCDNProxyWithCoordination` 已将读写路径接入 CacheStore。启用协调模式时，缓存写入必须通过 `SetFenced` 原子校验 Redis 当前 fence；Purge 会删除缓存、清理对应锁，并递增持久化 fence，阻止 Purge 前持有者迟到回写。

### CDNProxy 接入共享 CacheStore（本阶段）

`NewCDNProxyWithCacheStore(pool, ttl, store)` 允许为 CDNProxy 注入共享缓存后端；原来的 `NewCDNProxy` 保持内存缓存行为不变。

- 缓存查询、回源后写入、304 再验证、SIE 退避、SWR 后台刷新和缓存删除均通过 `CacheStore` 边界执行。
- Redis 后端使用 `RedisCacheStore`；`PURGE` 精确清理和路径前缀清理通过 Redis Lua 脚本执行，避免在应用层扫描后逐条删除。
- Redis TTL 不只保留 freshness，还会保留 freshness + 最长 SWR/SIE 窗口；否则 Redis 会在进入 stale 窗口前提前淘汰实体。
- 新增双 CDNProxy 实例共享同一个测试 CacheStore 的测试：实例 A 回源写入后，实例 B 从共享缓存读取，源站只收到一次请求。

**验证边界：**fake coordinator 测试覆盖两个 CDNProxy 实例并发冷 miss 只回源一次，以及 Purge 后拒绝旧 fence 写入；另有真实 Redis 集成测试覆盖 SET NX 竞争、Lua fencing 写入、Purge 后旧 token 失效和路径前缀隔离。GitHub Actions 会启动 Redis 7 service 执行这些集成测试。


### 共享缓存并发边界修正（本轮）

- Redis `Get` 不再在 `CDNProxy.mu` 持锁期间执行，避免慢读取阻塞其他 Key 的本地请求协调。
- `PurgeWithError` 将共享存储的 Purge 操作放在互斥锁外执行；HTTP PURGE 在 Redis 清理失败时返回 `502 Bad Gateway`，不再把失败伪装成成功。
- 新增测试覆盖共享缓存读取期间锁可用、共享 Purge 期间锁可用，以及 Purge 后端错误向 HTTP 层传播。

**阶段状态说明（已被后续实现更新）：**本节记录的是当时的中间状态，不代表当前代码状态。后续“共享缓存写入与删除的锁域重构”已将共享存储变更移出 `CDNProxy.mu` 锁域；“Redis 分布式刷新与 fencing（当前实现）”已将 Redis 租约、fencing 条件写入和 PURGE 失效机制接入 `NewCDNProxyWithCoordination`。当前实现的准确边界以该后续章节及生产化限制为准；不要将其表述为端到端强一致或无条件 exactly-once。


### 共享缓存写入与删除的锁域重构（本轮）

- Redis `Set` / `Delete` 不再持有 `CDNProxy.mu`；新增实例内 `storeMu` 串行化共享存储变更与 Purge。
- 写入/删除在等待 `storeMu` 后重新检查本地 generation。若本实例已发生 Purge，则丢弃排队中的旧操作；若旧写入先获得变更锁，Purge 会随后执行并清除它。
- 新增测试覆盖 Set/Delete 阻塞时全局互斥锁仍可用、Purge 与排队写入的顺序，以及写入错误时不会死锁。

**边界：**`storeMu` 和 generation 只负责单实例内锁域与写入顺序；跨实例正确性由 Redis 持久化 fence key + Lua 条件写入负责。Fence key 不设置 TTL，避免过期后旧 token 复活；代价是需要设计长期的 fence 元数据回收策略。


### Redis 分布式刷新与 fencing（当前实现）

- `RedisRefreshLocker.AcquireFenced` 使用 Lua 原子完成“锁不存在 → `INCR` 单调 fence → 写入带 TTL 的 owner/fence 租约”。
- `ReleaseFencedIfOwner` 通过 Lua 比较 owner 与 fence，过期持有者不能释放新持有者的锁。
- `RedisCacheStore.SetFenced` 通过 Lua 检查持久化 fence 与写入 fence 完全相等后才更新缓存实体；旧持有者即使在租约过期后继续执行，也不能覆盖新结果。
- Redis `PURGE` Lua 同时清理缓存和对应租约，并递增 fence；这会使 Purge 前持有者的迟到写入失效。Exact scope 保留 query string 精确匹配，prefix scope 按路径边界清理。
- `NewCDNProxyWithCoordination` 将上述机制接入冷 miss 和 SWR 后台刷新；未获锁实例等待并重读共享缓存。每个实例仍保留本地 flights map，用于减少本进程内等待开销。
- 新增 `distributed_refresh_test.go`：双实例并发冷 miss 只回源一次、Purge 后拒绝旧 fence、旧 owner 不能释放新租约。
- 新增 `redis_integration_test.go`，GitHub Actions 使用 `redis:7-alpine` 验证真实 Redis 的 Lua / RESP 路径。

**运行配置要求：**`RedisCacheStore.KeyPrefix` 与 `RedisRefreshLocker.KeyPrefix` 必须一致（默认均为 `cdn:cache:`）。所有参与同一缓存命名空间的实例都必须启用 `NewCDNProxyWithCoordination`；混用不带 fencing 的普通 `Set` 写入者会绕过版本保护。

**生产化限制：**当前代码已实现租约续期，默认 TTL 为 10 秒，续租周期约为 TTL 的三分之一；续租失败或 owner/fence 不再匹配时会取消回源任务。它仍不是严格的执行硬截止：进程暂停、网络分区或取消不及时期间，旧任务可能继续运行，因此最终保护仍依赖资源端 fencing 校验。另需注意，fencing token 当前由 Redis `INCR` 生成；若 Redis 异步复制故障切换丢失已确认的计数递增，令牌单调性可能被破坏，不能把此教学实现直接视为跨故障切换的线性一致协调服务。

RESP adapter 每次操作建立短连接，生产环境应改用连接池客户端，并补充 TLS、Redis Cluster/Sentinel 支持、连接池/命令指标、fence 元数据回收策略，以及 PURGE 鉴权和审计。当前 `PURGE` Lua 为定位缓存项会在脚本内循环 `SCAN` 整个 Key 前缀空间；Lua 执行期间会阻塞该 Redis 实例处理其他命令，因此只适合教学规模或严格受控的小命名空间。大规模生产环境应改为可分页、限速的失效流程或可定位的索引/版本机制，且需重新设计与并发写入的原子边界。


```go
redis := RedisRefreshLocker{
    Address: "127.0.0.1:6379",
    KeyPrefix: "cdn:cache:", // 必须与 RedisCacheStore.KeyPrefix 一致
}
store := RedisCacheStore{Client: redis, KeyPrefix: "cdn:cache:"}
proxy := NewCDNProxyWithCoordination(pool, 5*time.Second, &store, &redis)
```

- `TestTwoCDNInstancesColdMissUsesOneDistributedRefresh`：两个 CDNProxy 实例并发请求同一冷 Key，验证只产生一次源站请求。
- `TestFencingTokenRejectsLateWriteAfterPurge`：验证 Purge 后旧 fence 无法写回。
- `TestExpiredRefreshOwnerCannotReleaseNewLease`：验证租约过期后的旧持有者不能释放新租约。
- `TestRedisFencedRefreshAndPurgeIntegration`：真实 Redis 验证租约互斥、fencing 条件写、Purge 失效和 owner-safe release。
- `TestRedisPrefixPurgePreservesSiblingPathsIntegration`：真实 Redis 验证路径前缀边界。
- GitHub Actions 的 `go-lab.yml` 使用 Redis 7 service 执行集成测试，并运行 `go test -race ./...` 与 `go build ./...`。


### SWR 后台刷新协调故障退避（本轮）

- SWR 后台刷新只有在缓存后端熔断器未打开时才尝试 Redis 租约；熔断期间继续返回 stale，不再额外触发协调层 Redis 请求。
- 分布式租约获取失败或租约竞争失败时，不回源、不写入无 fencing 的共享缓存，并在当前实例按 Key 退避 1 秒，避免每个后续请求立即重复争抢租约。
- 本地退避只约束当前进程；其他实例仍独立执行自己的退避策略。PURGE 会清理匹配 Key 的本地退避状态。
- 新增 `TestCDNProxySWRLeaseFailureUsesLocalBackoff`，验证租约故障时 stale 可用、源站不被请求、连续热点请求不会重复尝试租约。




### 冷缓存 singleflight leader 生命周期（本轮）

- 冷缓存请求成为某个 Key 的 flight leader 后，回源任务不再继承首个客户端的取消信号；使用 `context.WithoutCancel` 保留请求上下文值，再设置独立的 5 秒任务超时。
- 客户端取消只结束该客户端的等待/响应，不会直接取消其他 waiter 共享的源站请求；所有 waiter 都离开后，leader 任务仍最多运行到任务超时。
- 分布式租约获取、续租和源站回源均使用该任务 context；租约丢失仍会取消任务并阻止缓存发布。
- `TestCDNProxyCanceledFlightLeaderDoesNotCancelSharedOriginFetch` 验证首个客户端取消后，后续 waiter 仍能取得同一次回源结果，且不会产生第二次源站请求。

### 冷缓存 miss 的租约丢失保护（本轮）

- 冷缓存回源结束后，先停止并等待续租协程退出，再检查 `leaseLost`；不能只依赖 context cancellation，因为回源完成与租约丢失可能发生竞态。
- 若续租失败或 owner/fence 校验失败，本次响应仍按正常 HTTP 回源结果处理，但禁止写入或删除共享缓存；不会降级为无 fencing 的普通 `Set`。
- `TestCDNProxyColdMissDoesNotPublishAfterLeaseRenewalFailure` 覆盖冷 miss 续租失败后不执行 fenced/plain shared-cache write，并验证续租协程退出后才释放租约。

### SWR 租约续期失败后的结果隔离（本轮）

- 后台刷新回源结束后，会先停止并等待续租协程退出，再判断刷新任务是否仍在有效期内。
- 续租返回错误、owner/fence 不匹配，或刷新任务总超时，都会将本次刷新标记为失败；即使源站在取消后仍尝试返回部分响应，也不会发布该结果或删除已有缓存对象。此时只更新当前实例的短暂退避状态，不再回写共享缓存。
- 释放仍使用 owner + fencing token 条件删除；旧任务不能删除后来持有者的租约。共享缓存最终写入仍必须由 fencing 写入原子校验兜底，不能只依赖请求取消。
- 新增 `TestCDNProxySWRDoesNotPublishAfterLeaseRenewalFailure`，覆盖续租失败取消回源、旧结果不覆盖 stale，以及 owner 条件释放。
- 单次续租命令超时取 `min(租约 TTL / 3, 2s)`，避免固定 2 秒超时长于短租约；`TestLeaseRenewalTimeoutIsBoundedByLeaseTTL` 覆盖续租命令阻塞时及时取消。

### 刷新任务超时、租约 TTL 与流式响应边界（本轮）

- 冷缓存 flight leader 与 SWR 后台刷新统一使用 `refreshTaskTimeout = 5s`。该预算从任务启动时开始计算，包含分布式租约等待、源站连接、响应头和响应体读取；它不是单纯的“等待响应头”超时。
- 默认分布式租约 TTL 为 10s，续租周期约为 TTL / 3（约 3.33s）；单次续租命令超时不超过 TTL / 3，且最多 2s。任务总超时先于默认租约 TTL 到达时，会取消源站请求并停止续租。
- 回源结束后先停止并等待续租 goroutine，再检查租约状态；释放使用独立的 2s context 和 owner + fence 条件。释放命令失败不会延长旧任务，租约最终由 Redis TTL 回收；条件释放可避免旧 owner 删除新 owner 的租约。
- **重要限制：**响应记录器只缓存最多 1 MiB，超出后会转为流式透传；但流式 body 仍受 5s 任务总超时约束，慢源站或大文件可能在传输中途被取消。3s 的 `ResponseHeaderTimeout` 只约束响应头等待，不约束 body；这里的 5s 总超时才会终止整个刷新任务。
- 因此，5s 是本实验用于限制共享任务生命周期的安全上限，不代表生产 CDN 的下载时限。生产化应按路由/对象类型配置任务预算，区分可缓存小对象与长流式对象，并结合源站 body deadline、下游写入超时/慢客户端治理；不能把“超过 1 MiB 不缓存”误解为“可以无限时长流式传输”。


### SWR 租约释放与本地 flight 清理顺序（本轮）

- 后台刷新完成缓存发布/保留旧实体及退避状态后，先释放分布式租约，再从本地 `flights` map 删除 flight 并关闭 `done`。
- 释放 Redis 租约时不持有 `CDNProxy.mu`，避免网络 IO 阻塞其他 Key；但本地 flight 在释放完成前仍保持注册，避免本实例在旧租约仍有效时启动下一轮刷新并遭遇一次无意义的租约竞争。
- 若 `PURGE` 在租约释放期间发生，后台任务在重新取得本地锁后检查 generation，并将 flight 标记为失效，等待者不会把 PURGE 前的刷新结果当作有效结果返回。
- `TestCDNProxySWRKeepsFlightUntilLeaseReleaseCompletes` 使用阻塞式 release fake 验证：释放未完成时 flight 仍存在、后续请求继续返回 stale 且不会再次申请租约；释放完成后才清理 flight。
