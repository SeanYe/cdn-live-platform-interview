# CDN 进阶：HTTP 缓存判定、Age 计算与重新验证

> 本文补充 RFC 9111 / RFC 9110 中容易在面试和实现中被简化的细节。它不是另一篇缓存入门课，而是解释：缓存何时可以存、何时可以复用、如何判断新鲜、如何正确重新验证。
>
> 适用对象：CDN Edge / Parent / Origin Shield、反向代理缓存、HTTP 客户端缓存。

## 0. 先建立三个不同的问题

排查缓存问题时，不要把“能不能缓存”混成一个判断。至少拆成三个阶段：

1. **Storage（能否存储）**：这个请求方法和响应是否允许被当前类型的缓存保存？
2. **Selection（能否选中）**：已有对象是否与当前请求匹配，包括 URI、方法、Vary 维度和安全边界？
3. **Reuse（能否复用）**：选中的对象是否新鲜？若不新鲜，能否返回 stale，或必须重新验证？

因此，下面这些结论并不等价：

- 对象存在，不代表当前请求可以使用它。
- 对象可以被存储，不代表之后每次请求都能直接复用。
- 对象已经 stale，不代表必须丢弃；可能可以重新验证，或在明确授权的条件下返回 stale。
- CDN 产品配置允许缓存，也不代表可以忽略身份隔离、HTTP 语义和业务一致性。

RFC 9111 将缓存定义为存储响应消息并控制存储、检索和删除的子系统；它区分 private cache 与 shared cache。CDN 边缘缓存通常属于 shared cache，因为它可能为多个用户复用同一响应。

## 1. Storage：响应进入共享缓存前要过哪些门槛？

### 1.1 不是所有响应都能存

RFC 9111 的核心约束可以整理为以下检查表：

| 检查项 | 关键问题 |
|---|---|
| 请求方法 | 缓存是否理解该方法的缓存语义？ |
| 响应状态 | 响应是否为最终状态？缓存是否理解该状态码的缓存语义？ |
| no-store | 响应是否带有 `Cache-Control: no-store`？ |
| private | 当前是 shared cache 时，响应是否禁止共享存储？ |
| Authorization | 请求是否带 Authorization？若有，响应是否明确允许 shared cache 存储？ |
| 可缓存依据 | 是否有明确新鲜度、public 等授权，或状态码允许启发式缓存？ |

通常的 CDN 只缓存 GET，是常见实现选择，不是 HTTP 缓存模型唯一允许的方式。RFC 9111 的最小 Cache Key 包含请求方法和目标 URI；缓存若只缓存 GET，才通常可以只用 URI 做基础键。

### 1.2 Authorization 是共享缓存的重要边界

共享缓存收到带有 `Authorization` 的请求时，不能仅因为响应带了 `max-age` 就随意将其用于后续请求。

RFC 9111 规定：共享缓存不得使用带 Authorization 请求的缓存响应去满足后续请求，除非响应包含明确允许共享缓存存储的 Cache-Control 指令。规范列出的授权指令包括：

- `public`
- `s-maxage`
- `must-revalidate`

实际 CDN 还可能有额外产品规则，但不能反过来把产品规则误当成 HTTP 通用语义。

**设计原则：** 先判断响应是否与用户身份绑定，再设计 Cache Key 和共享策略。不能靠“把 token 拼进缓存键”掩盖错误的权限设计；也不能为了提高命中率直接忽略身份维度。

### 1.3 Cache-Control 的请求指令和响应指令不同

`Cache-Control` 可以出现在请求和响应中。指令是单向的：请求中的指令不意味着响应里也存在相同指令。

| 请求指令 | 含义 | 对 CDN 的理解 |
|---|---|---|
| `no-cache` | 客户端希望使用前进行验证 | 不等于响应禁止存储 |
| `no-store` | 本次请求及其响应不应被缓存存储 | 不等于清除此前已经存储的对象 |
| `max-age=N` | 客户端只接受 Age 不超过 N 秒的响应 | 是客户端偏好，缓存是否实现有规范空间 |
| `min-fresh=N` | 客户端希望对象至少还有 N 秒新鲜期 | 可能导致原本 fresh 的对象仍不满足本次请求 |
| `max-stale=N` | 客户端愿意接受最多 stale N 秒的响应 | 仍受响应端禁止 stale 的约束 |
| `only-if-cached` | 客户端只希望使用缓存，不希望向上游转发 | 无法满足时可返回 504 |

常见面试误区：

- 请求的 `no-cache` 是要求验证，不是要求 CDN 永不缓存。
- 请求的 `no-store` 不是 Purge，不会自动删除历史缓存。
- 请求的 `max-age=0` 与响应的 `max-age=0` 处在不同方向，不能混为一谈。

## 2. Freshness：新鲜度期限如何计算？

### 2.1 新鲜度优先级

计算 freshness lifetime 时，缓存按以下顺序使用第一个匹配项：

1. 当前为 shared cache，且响应有 `s-maxage`：使用它。
2. 否则，响应有 `max-age`：使用它。
3. 否则，响应有 `Expires`：使用 `Expires - Date`。
4. 否则，在满足条件时才考虑 heuristic freshness。

例如：

```http
Cache-Control: max-age=60, s-maxage=300
Date: Tue, 22 Dec 2026 02:00:00 GMT
```

- 浏览器等 private cache 通常依据 `max-age=60`。
- CDN 等 shared cache 依据 `s-maxage=300`。
- `s-maxage` 不只是“另一个 TTL”；它还隐含 shared-cache 的 proxy-revalidate 约束，即过期后不能直接复用 stale 响应，必须先成功验证。

因此，同一响应在浏览器与 CDN 中可以有不同的新鲜度生命周期。

### 2.2 没有显式 TTL 时的启发式新鲜度

当响应没有显式过期时间时，缓存可能对符合条件的响应计算 heuristic freshness。例如参考 `Last-Modified` 与当前时间之间的间隔，按某个比例推算 TTL。

这属于缓存实现策略，不应当成为业务对缓存时效的隐式依赖。对 CDN 重要资源，建议由源站明确设置 `Cache-Control` 或 `Expires`，避免不同缓存产品使用不同启发式算法。

### 2.3 新鲜的判定式

```text
response_is_fresh = freshness_lifetime > current_age
```

注意这里比较的是对象当前的 Age，而不是“对象在当前节点本地磁盘上存了多久”。

## 3. Age：多级缓存为什么不能每层重新赠送一个完整 TTL？

这是 CDN 多级缓存中非常重要的协议细节。

### 3.1 Age 表示什么？

`Age` 是缓存对响应自源站生成或成功验证以来已经经过时间的估计。它不仅包含对象在当前缓存层的驻留时间，还包含之前缓存层的驻留时间及传输过程中的时间。

所以：

- Edge 从 Parent 拿到 `Age: 240`，不能当作一个刚从源站生成的对象。
- Parent 将对象转发给 Edge 时，必须保留正确的年龄语义。
- 如果每层都重置 Age 或重新赋予完整 TTL，旧对象就可能在层级之间被不断“续命”。

### 3.2 RFC 9111 的 Age 计算模型

核心变量：

- `date_value`：响应的 Date。
- `age_value`：收到的 Age，没有则按 0 处理。
- `request_time`：发出请求的时间。
- `response_time`：收到响应的时间。
- `now`：当前计算时间。

计算过程：

```text
apparent_age = max(0, response_time - date_value)

response_delay = response_time - request_time

corrected_age_value = age_value + response_delay

corrected_initial_age =
    max(apparent_age, corrected_age_value)

resident_time = now - response_time

current_age = corrected_initial_age + resident_time
```

实现时要使用可靠的时间单位和单调时钟计算进程内耗时，避免仅依赖可能发生跳变的墙上时钟计算本地时间差；HTTP Date 本身仍是墙上时间语义。

### 3.3 手算一个例子

假设：

- 响应 Date：10:00:00。
- 收到响应 response_time：10:00:05。
- 请求开始 request_time：10:00:04。
- 响应已有 Age：3 秒。
- 当前时间 now：10:00:45。

那么：

```text
apparent_age          = 5 秒
response_delay        = 1 秒
corrected_age_value   = 3 + 1 = 4 秒
corrected_initial_age = max(5, 4) = 5 秒
resident_time         = 40 秒
current_age           = 5 + 40 = 45 秒
```

如果 shared cache 使用的 freshness lifetime 是 60 秒，那么此刻还剩约 15 秒新鲜期，而不是从 Edge 收到对象时重新开始计算 60 秒。

### 3.4 线上排查如何使用 Age？

观察响应头时至少联合看：

- `Age`：对象已经经历了多少时间。
- `Date`：响应生成或更新时间的时间基准。
- `Cache-Control`：新鲜度和复用约束。
- `ETag` / `Last-Modified`：验证器。
- CDN 厂商的 HIT/MISS、节点层级、缓存 TTL 字段：这些字段属于产品实现，需先明确各自口径。

单独看到 `Age` 很小，不能直接认定源站刚被访问；缺少 `Age` 也不能证明请求一定回源。

## 4. Vary：缓存键不是简单拼接所有请求头

### 4.1 Vary 声明表示变体的请求头

例如：

```http
Vary: Accept-Encoding
```

表示响应表示可能受到 `Accept-Encoding` 影响。缓存不能把一个请求得到的 gzip 表示，未经匹配就交给不支持 gzip 的请求。

缓存应对照原始请求中被 Vary 指定的请求头，确认当前请求是否匹配。比较时允许规范所规定的语义等价归一化，但不能擅自把有语义差异的值当作相同。

### 4.2 Vary: * 的含义

`Vary: *` 表示无法通过可比较的请求头字段确定响应变体；缓存不能把它当成普通的可复用变体进行匹配。

### 4.3 不要把所有请求头全部拼进 Cache Key

这会造成缓存碎片：

- User-Agent 细微差别导致大量对象。
- 无关追踪头导致重复缓存。
- Header 值随机化使命中率下降。

建议流程：

1. 找出真正影响响应内容的请求头。
2. 由源站通过 Vary 或明确的缓存契约声明变体维度。
3. 确认 CDN 对 Vary 的支持和产品限制。
4. 对身份、权限、语言、压缩编码等维度分别做安全验证。
5. 用样例请求验证不同变体不会串用。

## 5. Revalidation：304 不是“缓存里有内容就直接续期”

### 5.1 基本流程

```text
Edge 保存对象：
  Body = old representation
  ETag = "v10"
  Cache-Control = max-age=60

对象过期后：
  Edge -> Origin
  If-None-Match: "v10"

Origin:
  未变化 -> 304 Not Modified
  已变化 -> 200 OK + 新 Body
```

304 响应不携带新的完整表示内容。缓存可以复用已有实体数据，并根据 304 中提供的元数据更新存储响应。

### 5.2 If-None-Match 优先于 If-Modified-Since

当条件请求同时包含 `If-None-Match` 和 `If-Modified-Since` 时，`If-None-Match` 优先。不能把两个条件当作平级的 OR 判断。

`If-None-Match` 比较使用 weak comparison，因此弱 ETag 也可以用于缓存验证；但这不意味着弱 ETag 可以用来证明两个字节范围一定属于同一个完全一致的表示。

### 5.3 304 更新对象时的匹配约束

缓存收到 304 后，不应把它无条件应用到同 URI 下所有对象。

RFC 9111 要求缓存先筛选本次请求可能选中的存储响应，再根据验证器匹配：

- 304 带有 strong validator：用相同 strong validator 识别要更新的存储响应；找不到匹配对象时，不能随意更新其他对象。
- 没有 strong validator，但有 weak validator：按规范匹配相应对象。
- 没有 validator：只有满足特定唯一性条件时才允许更新。

对 CDN 实现来说，这意味着缓存对象的元数据更新必须与正确的表示版本绑定。

### 5.4 304 与 200 的区分

| 上游响应 | 缓存处理 |
|---|---|
| 304 Not Modified | 保留合适的已有响应内容，按规则更新元数据 |
| 200 OK | 使用新的完整响应替换/更新对象，满足存储条件时重新缓存 |
| 5xx | 可以将错误转发给客户端，也可以在允许 stale 的条件下使用旧对象，或按策略重试 |

## 6. Stale：旧对象什么时候可以继续返回？

不要把 stale serving 理解成“缓存过期了也没关系”。

### 6.1 先检查禁止条件

RFC 9111 明确要求：若协议指令禁止生成 stale 响应，缓存不得返回 stale。例如：

- 响应带 `no-cache`。
- 响应带 `must-revalidate`。
- shared cache 的适用 `s-maxage` 语义。
- 响应带 `proxy-revalidate`。

除此之外，缓存只有在断连，或客户端/源站明确允许（例如 `max-stale`、RFC 5861 扩展、明确的带外契约）时，才可以生成 stale 响应。

### 6.2 SWR 与 SIE 的职责不同

| 扩展指令 | 触发条件 | 主要目标 |
|---|---|---|
| `stale-while-revalidate=N` | 对象过期后的指定窗口内 | 先返回 stale，同时后台重新验证，降低用户等待 |
| `stale-if-error=N` | 重新验证/回源遇到允许的错误场景 | 上游不可用时在上限内返回 stale，提高可用性 |

二者都不等于延长原始 freshness lifetime。对象仍然是 stale，只是在明确条件下允许复用。

**不能只看 SWR/SIE 数字：** 还要检查 `no-cache`、`must-revalidate`、shared-cache 的 `s-maxage` 等约束，以及业务数据是否允许短暂陈旧。账户余额、权限和订单状态与公开静态图片不应采用同一策略。

## 7. Range / 206：部分内容不能随意拼接

大文件、视频和断点续传涉及 `Range`、`If-Range`、`206 Partial Content`。

缓存可以在满足规范条件时组合多个部分响应，但关键条件之一是这些部分必须属于同一个表示，并共享相同的 strong validator。弱 ETag 不足以证明分片可以安全拼接。

因此：

- 不要无条件将 Range 区间加入 Cache Key，否则会过度碎片化。
- 也不能忽略 Range 语义，拿任意完整对象或其他版本的分片应答。
- 对分片缓存、整文件缓存、回源 Range 合并，需要分别定义对象标识、表示版本和验证策略。

## 8. 一套可以用于排障的判断顺序

当用户报告“部分地区拿到旧内容”时，按以下顺序建立证据链：

1. **定位资源身份**：Host、Path、Query、方法是否一致？是否有重定向或 URL 版本变化？
2. **检查变体**：Vary 指定了什么？请求头、压缩格式、语言是否匹配？
3. **检查身份边界**：是否带 Authorization、Cookie 或个性化响应？是否有错误共享？
4. **确认存储依据**：请求方法、状态码、no-store、private、Cache-Control 是否允许存储？
5. **计算 freshness**：读取 Date、Age、max-age、s-maxage、Expires，计算当前 Age。
6. **检查验证器**：ETag / Last-Modified 是否正确？条件请求发了什么？上游返回 304 还是 200？
7. **确认实际缓存层级**：Edge、Parent、Shield 哪一层 HIT？每层 Age 和 TTL 如何变化？
8. **检查主动失效**：PURGE 是否发出、执行、覆盖所有层级？是否有迟到的旧回源写入？
9. **从不同节点验证**：不要用单个节点的响应推断全网状态。

## 9. 面试题：一个对象为什么在 Edge 仍显示 HIT，却已经不应该被用户复用？

参考答题结构：

- HIT 只表示缓存层找到了对象，不自动等于对象 fresh。
- 先检查当前请求能否选中该对象，包括 Cache Key、Vary 和身份边界。
- 再根据 shared cache 的 freshness lifetime 与 current_age 判断是否新鲜。
- 如果 stale，检查是否允许 stale serving；若不允许则必须验证或回源。
- 如果验证返回 304，需按 validator 匹配对象并更新元数据；不能无条件续期。
- 多级缓存要检查 Age 是否正确递增，不能每层重新发放完整 TTL。

## 10. 自测题

1. CDN 是 shared cache。请求带 Authorization，响应只有 `Cache-Control: max-age=600`。是否可以将该响应共享给其他用户？缺少什么条件？
2. 响应同时带 `max-age=60, s-maxage=300`，浏览器与 CDN 的 freshness lifetime 分别如何计算？
3. 为什么 Edge 收到 Parent 的 `Age: 240` 后，不能重新给对象 300 秒 TTL？
4. 当前请求的 Cache-Control 是 `no-cache`，这是否意味着 CDN 不得存储响应？
5. 同时有 If-None-Match 和 If-Modified-Since 时，哪个条件优先？
6. 304 带来的 ETag 与本地对象 ETag 不匹配时，是否可以直接刷新本地对象的元数据？
7. `stale-while-revalidate=30` 是否能无条件覆盖 `must-revalidate`？
8. 两个 206 分片分别来自相同 URL，但 strong validator 不同，能否合并？
9. 一个缓存对象 Age 为 240 秒，freshness lifetime 为 300 秒，经过 80 秒后是否仍 fresh？
10. HIT、FRESH、STALE、REVALIDATED 分别表达什么？为什么不能用一个 HIT 状态覆盖所有判断？

## 11. 与现有课程的关系

- [第三课：HTTP 缓存机制与 CDN 缓存一致性](lesson-03-http-cache-and-consistency.md)：先掌握基础缓存语义与缓存治理。
- [第九课：CDN 安全体系与边缘防护](lesson-09-security-and-edge-protection.md)：进一步理解缓存投毒、身份隔离与源站保护。
- [第十一课：多实例 CDN 热点 Key 防击穿与缓存协同](lesson-11-cache-hot-key-multi-instance-coordination.md)：理解请求合并、租约和 fencing token。
- [第十二课：CDN 多级缓存架构与回源链路优化](lesson-12-multi-tier-cache-and-origin-shield.md)：理解多级缓存收敛、Age 与回源预算。
- [第二十五课：CDN 核心架构综合设计与缓存一致性面试实战](lesson-25-cdn-cache-system-comprehensive-interview.md)：把 HTTP 缓存语义与 PURGE 版本栅栏放到一个系统中。

## 12. 规范依据

- [RFC 9111 — HTTP Caching](https://www.rfc-editor.org/rfc/rfc9111.html)：缓存存储、Cache Key、Vary、新鲜度、Age、验证、stale、Cache-Control。
- [RFC 9110 — HTTP Semantics](https://www.rfc-editor.org/rfc/rfc9110.html)：条件请求、ETag、If-None-Match、If-Modified-Since、Range 与状态码语义。
- [RFC 5861 — HTTP Cache-Control Extensions for Stale Content](https://www.rfc-editor.org/rfc/rfc5861.html)：stale-while-revalidate 与 stale-if-error。

> 学习时以 RFC 中的 MUST / MUST NOT / SHOULD / MAY 为规范边界；CDN 厂商的缓存规则、强制 TTL、刷新 API 和日志状态属于产品实现，需要单独验证。
