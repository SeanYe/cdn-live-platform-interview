# HTTP 缓存响应头实战：Age、Freshness、ETag 与 304

> 本文用真实格式的 HTTP 请求/响应头练习 CDN 缓存判定。重点不是背指令，而是把对象年龄、共享缓存新鲜度、验证器和 stale 策略串成一条判断链。
>
> 为简化案例，除特别说明外，假设都是 GET 请求、请求 URI 相同、没有 Vary 变体差异、没有身份隔离问题，也没有 CDN 厂商强制 TTL 等覆盖规则。

## 1. 判定模板

每次分析缓存问题，按以下顺序回答：

1. **Storage**：响应是否允许当前缓存存储？有没有 no-store、private、Authorization 等限制？
2. **Selection**：当前请求能否匹配这个对象？检查 URI、方法和 Vary。
3. **Freshness lifetime**：当前缓存类型使用哪个 TTL？shared cache 优先看 s-maxage，其次 max-age，再看 Expires。
4. **Current age**：结合 Age、Date、请求/响应时间及本地驻留时间计算对象当前年龄。
5. **Reuse**：fresh 可直接复用；stale 则检查是否允许 stale，否则发条件请求验证。
6. **Validation result**：304 更新匹配对象的元数据并保留原实体；200 使用新的完整响应替换/满足本次请求。

核心判定：

```text
response_is_fresh = freshness_lifetime > current_age
```

注意是严格大于：current_age 等于 freshness_lifetime 时，已经不能按 fresh 处理。

## 2. 案例 A：Edge 收到 Age 后，怎么判断还有多少新鲜时间？

源站返回：

```http
HTTP/1.1 200 OK
Date: Tue, 22 Dec 2026 04:00:00 GMT
Cache-Control: public, max-age=60, stale-while-revalidate=30
ETag: "asset-v10"
Content-Type: application/javascript
```

Edge 从上游缓存层收到该响应时：

```http
HTTP/1.1 200 OK
Date: Tue, 22 Dec 2026 04:00:00 GMT
Age: 20
Cache-Control: public, max-age=60, stale-while-revalidate=30
ETag: "asset-v10"
```

假设 Edge 收到响应时的校正初始年龄约为 20 秒，之后本地保存了 45 秒。

计算：

```text
freshness_lifetime = 60 秒
initial_age        = 20 秒
resident_time      = 45 秒
current_age        = 20 + 45 = 65 秒

staleness          = 65 - 60 = 5 秒
```

**结论：**

- 对象当前 stale 了约 5 秒，不是还有 60 秒。
- 响应包含 `stale-while-revalidate=30`，且没有禁止 stale 的指令时，缓存可以在 stale 窗口内先返回旧对象，同时异步重新验证。
- 不能把 stale-while-revalidate 当作 freshness lifetime；对象仍然是 stale。
- 若没有 SWR 或其他 stale 授权，不能仅凭“本地还有对象”就直接返回旧内容。

> 说明：真实 Age 计算还要考虑 response_delay 和 apparent_age。这里把上游 Age 简化为 Edge 收到时的校正初始年龄，便于先理解多级驻留时间如何累加。

## 3. 案例 B：为什么 s-maxage 会改变 stale 策略？

响应：

```http
HTTP/1.1 200 OK
Date: Tue, 22 Dec 2026 04:00:00 GMT
Cache-Control: public, max-age=60, s-maxage=300, stale-while-revalidate=30
ETag: "asset-v10"
```

假设当前响应 Age 为 320 秒。

### 浏览器与 CDN 的判定

| 缓存类型 | Freshness lifetime | Current age | 结果 |
|---|---:|---:|---|
| 浏览器 private cache | 60 秒 | 320 秒 | stale |
| CDN shared cache | 300 秒 | 320 秒 | stale |

共享缓存优先使用 `s-maxage=300`，而不是 `max-age=60`。

### 关键陷阱

`s-maxage` 对 shared cache 隐含 `proxy-revalidate` 语义。RFC 9111 规定，shared cache 在成功向源站验证之前，不得复用带 s-maxage 的 stale 响应。

因此即使响应还写了：

```http
stale-while-revalidate=30
```

也不能仅凭该扩展指令就忽略 `s-maxage` 的 stale 禁止约束。这里应先进行成功验证，再复用对象。

**面试表达：**

> s-maxage 不只是给 CDN 一个独立 TTL，它还隐含 proxy-revalidate 语义。对象过期以后，shared cache 不能未经成功验证就返回 stale。SWR 不能被当成绕过协议约束的万能开关。

## 4. 案例 C：过期后发起条件请求，304 到底更新什么？

Edge 当前保存：

```http
HTTP/1.1 200 OK
Date: Tue, 22 Dec 2026 04:00:00 GMT
Cache-Control: public, s-maxage=300
ETag: "asset-v10"
Content-Type: application/javascript

[原始响应实体内容]
```

对象已经 stale。Edge 向源站验证：

```http
GET /assets/app.js HTTP/1.1
Host: static.example.test
If-None-Match: "asset-v10"
```

如果同时有 Last-Modified，也可能一起发送：

```http
If-Modified-Since: Tue, 22 Dec 2026 03:50:00 GMT
```

如果两个条件同时存在，`If-None-Match` 的优先级高于 `If-Modified-Since`。

### 上游返回 304

```http
HTTP/1.1 304 Not Modified
Date: Tue, 22 Dec 2026 04:06:00 GMT
Cache-Control: public, s-maxage=300
ETag: "asset-v10"
```

处理结果：

1. 304 没有返回新的完整实体。
2. 缓存根据验证器识别可以更新的存储响应。
3. strong ETag 匹配 `"asset-v10"` 时，更新该对象的响应元数据。
4. 保留原来缓存的实体内容，不需要重新下载完整 body。
5. 根据 304 更新后的 Date、Age、Cache-Control 等元数据重新计算 Age 和 freshness。

**重要：304 不是“对这个 URI 下所有缓存对象统一续期”。** 它必须更新本次请求可能选中的、且符合验证器匹配规则的存储响应。如果 304 带有 strong validator，但与候选存储对象都不匹配，缓存不得把这份 304 用来更新那些对象。

### 上游返回 200

如果源站认为资源已经变化：

```http
HTTP/1.1 200 OK
Date: Tue, 22 Dec 2026 04:06:00 GMT
Cache-Control: public, s-maxage=300
ETag: "asset-v11"
Content-Type: application/javascript

[新版本实体内容]
```

Edge 使用新的完整响应满足请求，并在满足存储条件时替换旧对象。

## 5. 案例 D：Age 的完整计算

RFC 9111 通过两个独立估计计算校正初始年龄，再累加本地驻留时间。

已知：

| 变量 | 时间或数值 |
|---|---:|
| Date | 10:00:00 |
| request_time | 10:00:04 |
| response_time | 10:00:05 |
| Age header | 3 秒 |
| now | 10:00:45 |

计算过程：

```text
apparent_age
  = max(0, response_time - date_value)
  = 5 秒

response_delay
  = response_time - request_time
  = 1 秒

corrected_age_value
  = age_value + response_delay
  = 3 + 1
  = 4 秒

corrected_initial_age
  = max(apparent_age, corrected_age_value)
  = max(5, 4)
  = 5 秒

resident_time
  = now - response_time
  = 40 秒

current_age
  = corrected_initial_age + resident_time
  = 45 秒
```

如果共享缓存 freshness lifetime 为 60 秒，则当前还剩约 15 秒 fresh 时间。

不能只用 `now - Date` 作为所有场景的实现公式，也不能在每层缓存都重新从 0 开始计时。

## 6. 综合决策表

| 条件 | Edge 应如何处理 |
|---|---|
| 找到对象，匹配当前请求且 fresh | 直接复用 |
| 找到对象，但 Vary 不匹配 | 不得把该变体当成当前请求的匹配对象 |
| stale，且允许 SWR，且无禁止 stale 的指令 | 可先返回 stale，同时异步验证 |
| stale，带 applicable s-maxage | 必须先成功验证，不能未经验证复用 stale |
| stale，带 must-revalidate / proxy-revalidate | 必须先成功验证 |
| stale，源站返回 304 且 validator 匹配 | 更新匹配对象的元数据，保留原实体 |
| stale，源站返回 200 新实体 | 使用新响应满足请求，并按规则更新缓存 |
| 验证失败或源站 5xx | 依据 stale-if-error、其他 stale 约束和产品策略处理；不能无条件返回旧对象 |

## 7. 自测：先自己判断，再看答案

### 题目 1

```http
Cache-Control: public, max-age=60, s-maxage=300
Age: 280
```

当前缓存是 CDN Edge。对象还 fresh 吗？大约还剩多少 fresh 时间？

**答案：** fresh，约剩 20 秒。shared cache 使用 s-maxage=300，不能使用 max-age=60 作为其 freshness lifetime。

### 题目 2

```http
Cache-Control: public, max-age=60, s-maxage=300, stale-while-revalidate=30
Age: 320
```

CDN 是否可以直接返回 stale，同时后台验证？

**答案：** 不可以仅凭 SWR 这样做。s-maxage 对 shared cache 隐含 proxy-revalidate 语义，必须先成功验证才可复用 stale。

### 题目 3

缓存中保存 ETag `"v10"`，对象 stale。向源站发送 If-None-Match 后收到 304，且 304 返回相同 ETag。是否需要重新下载 body？

**答案：** 不需要。符合条件的存储响应保留原实体，缓存更新 304 提供的响应元数据。

### 题目 4

响应有 `Cache-Control: no-cache`，对象已 stale。即使同时出现 `stale-while-revalidate=30`，是否可以直接复用？

**答案：** 不能忽略 no-cache 的验证要求。应遵循规范中对明确禁止 stale 指令的约束。

### 题目 5

同一个 URI 存在两个 Vary 变体，304 带 strong ETag，但只匹配其中一个存储对象。是否可以同时更新两个变体？

**答案：** 不可以。必须根据候选响应和 validator 匹配规则识别可更新对象。

## 8. 延伸追问

1. 如果 Parent 的 Age 不断增长，但 Edge 仍显示 HIT，怎样判断是哪一层在错误重置 Age？
2. 如果源站错误地给个性化响应设置了 public 和 s-maxage，CDN 可能出现什么数据隔离问题？
3. 如果 Origin 304 返回了更新后的 Cache-Control，但 Edge 没有合并新元数据，会出现什么表现？
4. 如果 1000 个 Edge 同时对同一热点对象进行重新验证，如何将验证流量合并到 Parent / Shield？
5. 如果节点离线时无法访问源站，哪些响应允许 stale，哪些必须失败？如何把协议约束和业务一致性等级结合？

## 9. 规范依据

- [RFC 9111 — HTTP Caching](https://www.rfc-editor.org/rfc/rfc9111.html)：新鲜度、Age、stale、缓存验证和 304 元数据更新。
- [RFC 9110 — HTTP Semantics](https://www.rfc-editor.org/rfc/rfc9110.html)：条件请求和字段语义。
- [RFC 5861 — HTTP Cache-Control Extensions for Stale Content](https://www.rfc-editor.org/rfc/rfc5861.html)：stale-while-revalidate、stale-if-error 扩展。

规范与产品实现要分开：厂商可以提供强制 TTL、缓存规则覆盖和额外 stale 策略，但应明确这些是产品配置，不是 HTTP 通用语义。
