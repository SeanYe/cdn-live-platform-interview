# 第四十一课：Go API 设计实战——HTTP、REST、契约治理与版本演进

> 学习目标：能够设计稳定、可演进、可观测的 HTTP API；掌握资源建模、状态码、分页、过滤、幂等、错误契约、OpenAPI、兼容性与限流，并能在 Go net/http 服务中落地。

## 1. API 是长期契约

API 不只是 Handler 的输入输出，而是客户端与服务端之间长期维护的契约。设计时需要明确：
- 资源和操作的语义。
- 请求、响应和错误结构。
- 身份认证、资源授权和租户边界。
- 超时、重试、幂等和并发更新规则。
- 分页、排序、过滤和字段选择。
- 兼容性、版本策略和废弃流程。
- 限流、审计、指标和链路追踪。

好的 API 让调用方不需要了解服务端内部表结构、缓存实现或部署拓扑。

## 2. REST 资源建模

REST 风格通常以资源为中心，而不是把每个动作都设计成 RPC 式 URL。

示例：
- `GET /v1/configs/{configID}`：读取配置。
- `POST /v1/configs`：创建配置。
- `PATCH /v1/configs/{configID}`：局部更新配置。
- `DELETE /v1/configs/{configID}`：删除配置。
- `GET /v1/configs/{configID}/releases`：查询配置发布记录。

设计建议：
1. 资源使用名词，集合使用复数形式。
2. 层级只表达稳定的从属关系，避免 URL 过深。
3. 不要把数据库表名直接暴露为资源模型。
4. 对真正的业务命令，可使用明确的子资源或动作端点，例如 `POST /v1/releases/{releaseID}:cancel`，并在文档中说明其语义。
5. 不要为了形式上的 REST 把复杂业务命令硬塞进 CRUD。

## 3. HTTP 方法与安全语义

| 方法 | 常见语义 | 安全 | 幂等 |
|---|---|---:|---:|
| GET | 读取资源 | 是 | 是 |
| HEAD | 获取响应元信息，不返回响应体 | 是 | 是 |
| OPTIONS | 查询目标资源支持的通信选项 | 是 | 是 |
| TRACE | 诊断性地回显请求路径 | 是 | 是 |
| POST | 创建资源或执行命令 | 否 | 默认不保证 |
| PUT | 创建或完整替换目标资源状态 | 否 | 是 |
| PATCH | 对目标资源应用局部修改 | 否 | 取决于补丁语义 |
| DELETE | 删除目标资源 | 否 | 是 |

**安全（safe）**表示客户端不要求服务器改变目标资源状态；服务器仍可能产生访问日志等附带效果。按 RFC 9110，GET、HEAD、OPTIONS、TRACE 被定义为安全方法，安全方法也属于幂等方法。TRACE 通常不是业务 API 的常用方法，是否开放还应结合安全策略评估。

**幂等（idempotent）**表示相同请求重复执行时，目标资源的预期效果与执行一次相同；不要求每次响应完全一致。比如第一次 DELETE 返回 204，第二次可能返回 404，但资源最终都处于不存在状态。

GET 不应产生业务副作用。不要把删除、发布等写操作设计成 GET。

## 4. 状态码与错误契约

常用状态码：

| 状态码 | 使用场景 |
|---|---|
| 200 | 请求成功并返回响应体 |
| 201 | 创建成功，可通过 Location 指向新资源 |
| 202 | 已接受异步处理，尚未完成 |
| 204 | 成功且无响应体 |
| 400 | 请求格式或参数错误 |
| 401 | 缺少或无效身份认证；作为源站认证挑战时必须携带适用的 `WWW-Authenticate` |
| 403 | 已识别身份但无权执行 |
| 404 | 资源不存在，或按安全策略隐藏其存在 |
| 409 | 当前资源状态冲突 |
| 412 | 条件请求前置条件不满足 |
| 413 | 请求内容超过服务端处理上限（Content Too Large） |
| 415 | 请求媒体类型或内容编码不受支持 |
| 422 | 请求语法和媒体类型正确，但请求内容中的指令无法处理（Content Unprocessable；业务校验可采用此约定） |
| 429 | 触发限流 |
| 500 | 未预期的服务端错误 |
| 503 | 服务暂时不可用或过载 |

建议使用稳定错误结构：

```json
{
  "code": "CONFIG_VERSION_CONFLICT",
  "message": "配置版本冲突",
  "request_id": "req-123",
  "details": {
    "current_version": 12
  }
}
```

原则：
- `code` 是机器可读的稳定标识，不要让客户端解析 message。
- 源站返回 401 作为认证挑战时必须发送适用的 `WWW-Authenticate`；不要把 401 和 403 混为一谈。
- message 面向人类，可本地化或调整措辞。
- details 只返回允许暴露的字段，不能泄漏 SQL、堆栈、内部主机名或密钥。
- 统一错误格式，但保留适当的 HTTP 状态码。
- 服务端日志记录内部原因和关联 ID，不要将敏感内部错误原样返回。

## 5. 请求校验与 DTO 边界

校验分层：
1. 传输层：JSON 格式、必填字段、字段类型、长度和格式。
2. 应用层：当前用户是否能对目标资源执行用例。
3. 领域层：业务不变量和状态转换是否合法。
4. 持久化层：唯一约束、外键、事务和并发冲突兜底。

不要只依赖前端校验。对未知字段应制定统一策略：严格拒绝或兼容忽略，避免不同 API 行为不一致。

Go 示例：

```go
type CreateConfigRequest struct {
    Name    string            `json:"name"`
    Content map[string]string `json:"content"`
}

func (r CreateConfigRequest) Validate() error {
    if strings.TrimSpace(r.Name) == "" {
        return errors.New("name is required")
    }
    if len(r.Name) > 128 {
        return errors.New("name is too long")
    }
    if len(r.Content) == 0 {
        return errors.New("content is required")
    }
    return nil
}
```

对于复杂结构，考虑最大请求体、最大数组长度、嵌套深度和字段数量限制，防止资源消耗型请求。

## 6. 分页、过滤与排序

### 6.1 Offset Pagination

`GET /v1/configs?page=2&page_size=50`

优点：简单，适合数据规模较小、需要跳页的管理界面。

缺点：
- 大 Offset 可能导致数据库扫描和丢弃大量记录。
- 数据插入或删除时，不同页之间可能重复或遗漏。
- 排序字段必须稳定且有唯一 tie-breaker。

必须限制 page_size 上限，避免客户端请求无限量数据。

### 6.2 Cursor Pagination

`GET /v1/configs?limit=50&cursor=eyJpZCI6...`

游标通常编码最后一条记录的排序键，例如 `(created_at, id)`。查询使用稳定的组合排序和 seek 条件，避免大 Offset。

注意：
- 游标应不透明，客户端不应依赖其内部结构。
- 游标应绑定过滤条件和排序方式，防止跨查询误用。
- 排序字段应尽量不可变；若会变化，需要明确分页一致性语义。
- Cursor 分页不天然等于快照一致性，若需要固定结果集，应引入快照或版本边界。

### 6.3 过滤和排序白名单

不要将客户端输入直接拼接为 SQL 列名或 ORDER BY。通过白名单把 API 字段映射到固定查询表达式，并对值使用参数化查询。

## 7. 幂等键与安全重试

对创建订单、触发发布、扣减配额等写操作，客户端可能因为超时无法判断服务端是否完成。可设计 Idempotency-Key：

1. 客户端为一次逻辑操作生成唯一 Key。
2. 服务端按租户、调用方和操作范围确定 Key 的唯一域。
3. 服务端持久化 Key、请求摘要、执行状态和结果引用。
4. 相同 Key、相同请求返回已有结果或当前执行状态。
5. 相同 Key、不同请求摘要应拒绝，避免误用。
6. 设置保留期限，并考虑业务对象本身的唯一约束。

幂等记录与业务写入必须有可靠的一致性方案，例如同一数据库事务。并发请求不能采用“先查不存在、再分别执行业务、最后写记录”的非原子流程，否则两个请求可能同时通过检查并重复执行；应通过唯一约束/原子占位裁决唯一执行者，并定义处理中请求的等待、冲突或返回既有任务状态策略。

请求摘要应基于规范化后的业务语义或稳定的原始请求表示，明确哪些 Header/字段参与摘要，避免 JSON 字段顺序、默认值或无关传输字段导致误判。记录过期后，同一 Key 可能再次执行，因此保留期必须覆盖客户端重试窗口，并与业务唯一约束共同设计。若使用异步任务，返回 202 和任务资源，客户端通过任务状态查询结果。

## 8. 并发更新：ETag 与条件请求

客户端读取资源后，其他调用方可能先修改它。可通过版本号或 ETag 实现乐观并发控制：

- GET 响应携带 ETag。
- 客户端更新时发送 If-Match。
- 服务端仅在版本仍匹配时执行更新。
- 版本不匹配返回 412 Precondition Failed；若业务使用 409 表达状态冲突，应明确区分它与 HTTP 前置条件失败的语义。

If-Match 按强比较匹配；弱 ETag（形如 `W/\"...\"`）不会匹配。请求头允许单个标签、标签列表或 `*`（表示目标资源存在即可），服务端不能只按“一个版本字符串”解析。ETag 应代表所选表示的有效版本；若内容协商会产生不同表示，应正确处理表示变体。它能避免静默覆盖，但不替代数据库事务和原子条件更新：ETag 校验与持久化写入必须在同一原子条件下完成，不能先读版本、再无条件写入。

## 9. API 版本与兼容性演进

常见版本策略：
- URL 路径版本：`/v1/`，简单直观，适合公开 API。
- Header/媒体类型版本：表达力更细，但客户端和网关配置更复杂。
- 无显式版本：通过严格兼容规则持续演进，适合内部 API，但需要成熟契约治理。

兼容性规则：
- 新增可选字段通常向后兼容，但仍需关注严格反序列化客户端。
- 删除字段、重命名字段、改变字段类型通常是破坏性变更。
- 缩小枚举取值范围可能破坏客户端。
- 改变默认值、排序、错误码和时间语义也可能是破坏性变更。
- 新增必填字段通常会破坏旧客户端。
- 先扩展、双读/双写或兼容一段时间，再迁移和删除旧字段（Expand-and-Contract）。

废弃流程：
1. 明确替代接口和迁移文档。
2. 记录调用方和流量。
3. 发布 deprecation 通知和时间窗口。
4. 提供迁移支持。
5. 确认旧流量清零后再移除。

## 10. OpenAPI 契约优先

OpenAPI 可以作为 API 的机器可读契约：
- 描述路径、方法、参数、请求体、响应和错误。
- 定义鉴权方式、分页和公共 Schema。
- 生成客户端、服务端接口桩和文档。
- 在 CI 中执行 lint、Breaking Change 检查和示例校验。

契约治理建议：
- API 设计先评审 OpenAPI，再实现 Handler。
- 避免文档和代码分别维护导致漂移。
- 示例必须可解析，并覆盖错误响应。
- 对公共 Schema 的修改进行兼容性检查。
- 生成代码应固定工具版本并纳入构建流程。

## 11. Go net/http Handler 组织

建议将协议适配与业务用例分开：

```go
type CreateConfigUseCase interface {
    Execute(context.Context, CreateConfigCommand) (Config, error)
}

type ConfigHandler struct {
    create CreateConfigUseCase
}

func (h *ConfigHandler) Create(w http.ResponseWriter, r *http.Request) {
    r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
    defer r.Body.Close()

    var req CreateConfigRequest
    dec := json.NewDecoder(r.Body)
    dec.DisallowUnknownFields()

    if err := dec.Decode(&req); err != nil {
        writeProblem(w, http.StatusBadRequest, "INVALID_JSON")
        return
    }
    if err := req.Validate(); err != nil {
        writeProblem(w, http.StatusUnprocessableEntity, "VALIDATION_FAILED")
        return
    }

    result, err := h.create.Execute(r.Context(), CreateConfigCommand{
        Name:    req.Name,
        Content: req.Content,
    })
    if err != nil {
        writeMappedError(w, err)
        return
    }

    writeJSON(w, http.StatusCreated, toConfigResponse(result))
}
```

**Go 1.27 的 JSON 标准库边界：**

Go 1.27 新增 `encoding/json/v2` 与 `encoding/json/jsontext`。v2 API 默认更严格：拒绝 JSON 字符串中的无效 UTF-8，并拒绝同一个 JSON 对象中重复的成员名。`jsontext` 提供更底层的 Token/Value 语法处理能力。

原有 `encoding/json` API 继续保留兼容语义，虽然 Go 1.27 起其内部由 v2 实现支撑，序列化/反序列化行为保持兼容，但错误文本可能变化；因此现有代码不会因为升级工具链就自动采用 v2 的严格默认值。新接口若需要严格处理重复键和无效 UTF-8，可显式选择 `encoding/json/v2`，并用真实请求样本验证兼容性。不要把 `DisallowUnknownFields` 与重复成员名检查混为一谈，它们解决的是不同问题。

生产实现还应处理：
- 只允许预期的 HTTP 方法；不支持的方法返回 405，并设置 Allow。
- 校验 Content-Type：使用媒体类型解析逻辑（如 `mime.ParseMediaType`）处理合法参数，并明确是否接受 `application/*+json`；缺失或不支持的媒体类型按契约返回 415，不能只依赖 JSON Decoder 是否能解析。
- 请求体大小、读取超时和并发限制。`http.MaxBytesReader` 超限会使 Decode 返回 `*http.MaxBytesError`，应识别并映射为 413；不能把所有 Decode 错误都归为 400。语法错误、类型不匹配和尾随多余 JSON 值则按请求格式错误处理。
- JSON 必须恰好包含一个顶层值；第一次 Decode 成功后还要再次 Decode，并要求得到 io.EOF，拒绝第二个 JSON 值或尾随垃圾内容。
- 统一响应头、request ID 和 trace context。
- 认证、授权、审计与脱敏。
- 响应写入失败和客户端断开时的资源释放。

## 12. 中间件与请求生命周期

典型链路：

```text
Request
  -> Request ID / Trace
  -> Recovery
  -> Authentication
  -> Authorization
  -> Rate Limit
  -> Timeout / Body Limit
  -> Handler
  -> Application Use Case
  -> Response
```

中间件顺序需按职责确定。例如 Recovery 应覆盖后续 Handler；认证失败不应继续执行业务；限流维度要避免仅按 IP 导致 NAT 用户互相影响。若使用超时中间件，需确认它如何取消 Request Context，以及下游操作是否真正遵守 Context；仅向客户端返回超时响应不代表已经停止后端计算或撤销已发出的副作用。

不要在中间件中隐藏关键业务规则。资源级授权应在能获得资源归属信息的应用服务或领域边界执行。

## 13. 限流、配额与公平性

常见算法：
- Fixed Window：简单，但窗口边界可能产生突发。
- Sliding Window：更平滑，存储和计算成本更高。
- Token Bucket：允许一定突发，控制长期平均速率。
- Leaky Bucket：以相对平滑速率处理请求。

限流维度可包括租户、用户、API Key、资源和接口。多租户系统需要同时考虑：
- 全局容量保护。
- 租户级配额。
- 高成本接口单独限流。
- 并发数限制与请求速率限制的区别。
- 429 响应中的 Retry-After（可使用 HTTP-date 或非负秒数形式）；客户端应遵守服务端给出的重试时间，并对后续重试加入抖动，避免同步重试风暴。
- 限流状态的可观测性和配置热更新。

本地限流只能约束单实例。集群级配额需要共享协调或网关层能力，同时评估协调存储的延迟和故障模式。

## 14. 安全与隐私边界

- 使用 TLS；内部服务也要明确身份认证和授权。
- 每个请求都校验资源级权限，不能只校验是否登录。
- 防止 BOLA/IDOR：不能相信客户端提供的资源 ID 就代表有权访问。
- 对请求体、查询参数和 Header 设置大小与格式限制。
- 对日志中的 Token、Cookie、个人信息和业务敏感字段脱敏。
- CORS 不是身份认证机制。
- 不要把内部错误、数据库信息和堆栈返回给客户端。
- 关键写操作记录审计事件。

## 15. API 可观测性

建议至少采集：
- 请求量：按路由模板、方法和状态码统计。
- 延迟：Histogram，关注 p50/p95/p99。
- 错误率：按稳定错误码和状态码分类。
- 限流量：按租户和接口观察拒绝比例。
- 请求体大小和响应大小分布。
- 下游依赖耗时与错误。
- 幂等键命中、冲突和重复请求数。
- API 版本与废弃接口调用量。

标签使用路由模板，不要把原始 URL、用户 ID、资源 ID 或 request ID 作为 Prometheus 高基数标签。

## 16. CDN 控制面 API 案例

设计一组配置与发布 API：

| API | 语义 |
|---|---|
| `POST /v1/configs` | 创建配置 |
| `GET /v1/configs/{id}` | 查询配置 |
| `PATCH /v1/configs/{id}` | 条件更新配置 |
| `POST /v1/configs/{id}/releases` | 创建发布任务，支持 Idempotency-Key |
| `GET /v1/releases/{releaseID}` | 查询发布状态 |
| `GET /v1/releases/{releaseID}/nodes` | Cursor 分页查询节点执行结果 |
| `POST /v1/releases/{releaseID}:cancel` | 取消尚可取消的发布任务 |

设计注意：
1. 创建发布任务返回 202 和任务资源，不能把“已接收”描述成“所有节点已应用”。
2. 配置更新使用 ETag/版本条件避免覆盖他人修改。
3. 发布创建使用幂等键防止客户端超时重试生成重复任务。
4. 节点执行结果使用游标分页，避免大 Offset。
5. 资源级授权校验租户和配置归属。
6. 对高成本批量发布接口设置租户配额和并发上限。
7. API 返回任务状态，实际节点进度由异步状态更新驱动。

## 17. 高频面试题

### Q1：REST API 为什么建议以资源为中心？

资源模型能统一表达读取、创建、更新和删除语义，降低客户端理解成本。但复杂业务命令不必强行 CRUD 化，应明确表达动作和状态转换。

### Q2：PUT 和 PATCH 有什么区别？

PUT 通常表示完整替换目标资源，PATCH 表示按补丁语义局部修改。PATCH 是否幂等取决于具体补丁操作，不能简单断言所有 PATCH 都不幂等。

### Q3：POST 如何实现幂等？

使用作用域明确的 Idempotency-Key，持久化请求摘要、状态和结果；相同 Key 相同请求复用结果，不同请求摘要拒绝，并保证幂等记录与业务写入的一致性。

### Q4：为什么超时重试可能创建重复资源？

服务端可能已经提交，只是响应丢失。客户端无法仅凭超时判断结果，必须依赖幂等键、唯一约束或任务状态查询。

### Q5：Offset 和 Cursor 分页如何选择？

小数据量和跳页场景可用 Offset；大数据量、持续翻页和稳定排序场景优先 Cursor。Cursor 仍需定义数据变化时的一致性语义。

### Q6：如何避免 API 变更破坏旧客户端？

保持字段和语义兼容，新增字段尽量可选；删除或类型变化采用新版本或 Expand-and-Contract，并通过 OpenAPI Breaking Change 检查和调用量观测治理。

### Q7：ETag 和 If-Match 解决什么问题？

它们实现基于版本的条件请求，防止客户端基于旧版本静默覆盖新数据。底层仍需原子条件更新或事务保证。

### Q8：401 和 403 有什么区别？

401 表示缺少或无效的身份认证；403 表示身份已识别但不允许执行。部分系统会为防止资源枚举而将特定资源访问拒绝映射为 404。

### Q9：API 限流应该按什么维度？

结合资源成本和公平性，通常有全局、租户、用户、API Key 和接口多层维度。还需区分速率限制和并发限制。

### Q10：OpenAPI 契约优先有什么价值？

它让接口设计、实现、文档、客户端生成和兼容性检查共享一个机器可读契约，降低前后端理解偏差和文档漂移。

## 18. 两分钟面试表达

设计 API 时，我会先定义资源、操作语义和错误契约，再考虑具体 Handler 实现。HTTP 方法要符合安全性和幂等性约定；对异步任务使用 202 和任务资源，避免把“请求已接收”误表达为“业务已完成”。

对于可能因超时重试的写操作，我会设计作用域明确的幂等键，并将幂等记录与业务提交放在可靠的一致性边界内。并发更新使用 ETag/If-Match 或数据库版本条件，避免静默覆盖。大数据量列表优先考虑 Cursor 分页，排序和过滤使用白名单。

接口契约通过 OpenAPI 管理，在 CI 中检查文档、示例和破坏性变更。版本演进采用新增可选字段、Expand-and-Contract 和明确废弃窗口。Go 实现中，Handler 负责协议转换和基础校验，应用服务负责用例与资源授权，领域层维护业务不变量。最后通过统一错误格式、限流、审计、指标和链路追踪保证 API 可治理。

## 19. 自测清单

- [ ] 能设计资源导向的 REST API。
- [ ] 能解释 HTTP 方法的安全性和幂等性。
- [ ] 能正确选择状态码并定义稳定错误结构。
- [ ] 能设计请求体大小、字段和业务规则校验。
- [ ] 能比较 Offset 与 Cursor 分页。
- [ ] 能设计 Idempotency-Key 的原子占位、并发重复请求处理、请求摘要冲突和记录过期策略。
- [ ] 能用强 ETag/If-Match 防止并发覆盖，并保证校验与写入原子化。
- [ ] 能识别兼容性变更和设计废弃流程。
- [ ] 能使用 OpenAPI 做契约优先和 CI 检查。
- [ ] 能组织 Go Handler、中间件和应用服务，并校验方法、Content-Type 与单一 JSON 文档。
- [ ] 能设计多维限流、租户配额和 API 可观测性。
- [ ] 能把 API 设计应用到 CDN 配置发布控制面。

## 20. 参考资料

- [RFC 9110: HTTP Semantics](https://www.rfc-editor.org/rfc/rfc9110)（方法语义、状态码、If-Match/ETag）
- [RFC 9111: HTTP Caching](https://www.rfc-editor.org/rfc/rfc9111)
- [OpenAPI Specification](https://spec.openapis.org/oas/latest.html)
- [Google API Design Guide](https://cloud.google.com/apis/design)
- [Go net/http](https://pkg.go.dev/net/http)
- [Go 1.27 Release Notes：encoding/json/v2](https://go.dev/doc/go1.27)
- [encoding/json/v2](https://pkg.go.dev/encoding/json/v2)
- [encoding/json/jsontext](https://pkg.go.dev/encoding/json/jsontext)
- [OWASP API Security Top 10](https://owasp.org/www-project-api-security/)

---

**本课核心结论：** API 是需要长期维护的外部契约。资源语义、幂等、并发控制、兼容演进、安全和可观测性必须一起设计，而不是接口上线后再补。
