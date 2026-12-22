# 01 CDN 核心架构

## 模块边界

本模块聚焦 CDN 产品与分发系统本身，包括 DNS/GSLB 调度、缓存与回源、边缘节点、配置发布和 CDN 故障治理。直播媒体处理与播放器链路归入 [02 直播流媒体](../02-live-streaming/README.md)；通用 TCP/IP、HTTP、TLS、QUIC 协议原理归入 [03 网络协议](../03-network/README.md)；独立的 DNS/GSLB 调度算法与选路专题归入 [06 CDN 调度](../06-scheduling/README.md)。本模块会在 CDN 场景中引用这些能力，但不重复建设其原理课程。

## 学习目标

能够从用户请求出发，解释 DNS 调度、边缘节点、缓存、回源、内容分发和节点管理的完整链路；能够基于指标对常见 CDN 故障进行分层定位。

## 学习顺序

1. [端到端架构与请求链路](architecture.md)：建立全局模型，理解控制面/数据面和一次 CDN 请求。
2. [缓存与回源](cache-and-origin.md)：掌握缓存键、HTTP 缓存语义、重新验证、回源保护和缓存异常。
3. [边缘节点管理](edge-node-management.md)：掌握节点注册、心跳、健康状态、配置发布和容量管理。
4. [性能指标与故障排查](troubleshooting.md)：建立指标口径，练习从用户症状到根因的排查过程。

## 课程文档

1. [第一课：CDN 整体架构设计](lesson-01-overall-architecture.md)：理解核心组件、控制面/数据面和请求链路。
2. [第二课：DNS、GSLB 与 CDN 智能调度机制](lesson-02-dns-gslb-intelligent-scheduling.md)：理解解析链路、调度决策、容量感知和故障切流。
3. [第三课：HTTP 缓存机制与 CDN 缓存一致性](lesson-03-http-cache-and-consistency.md)：掌握 Cache-Control、Cache Key、条件请求、刷新、热点保护和回源治理。
4. [第四课：CDN 边缘节点管理与生命周期治理](lesson-04-edge-node-management.md)：掌握节点注册、心跳、状态机、健康检查、摘除恢复、配置同步和容量治理。
5. [第五课：配置中心与 CDN 大规模配置发布](lesson-05-config-center-and-large-scale-rollout.md)：掌握配置版本、灰度发布、大规模分发、并发控制、节点原子应用、最终一致性、失败重试和回滚。
6. [第六课：CDN 性能指标体系与故障排查](lesson-06-performance-metrics-and-troubleshooting.md)：掌握流量、缓存、延迟、可用性和容量指标，建立端到端故障定位与恢复方法。
7. [第七课：CDN 高并发与性能优化](lesson-07-high-concurrency-and-performance-optimization.md)：掌握 Go 并发模型、连接管理、缓存并发控制、资源优化、过载保护和压测方法。
8. [第八课：CDN 高可用架构与容灾设计](lesson-08-high-availability-and-disaster-recovery.md)：掌握故障域、多层冗余、健康检查、跨区域切流、源站保护、数据面自治和容灾演练。
9. [第九课：CDN 安全体系与边缘防护](lesson-09-security-and-edge-protection.md)：掌握 DDoS/CC 防护、WAF、Bot 管理、鉴权、防盗链、缓存安全、TLS、源站保护和安全策略发布。
10. [第十课：CDN 计费、流量治理与成本优化](lesson-10-billing-traffic-governance-and-cost-optimization.md)：掌握流量与带宽计量、计费模型、缓存与回源成本、流量治理、节点容量、调度优化和成本归因。

## 本模块验收标准

- 不看资料画出 CDN 请求链路，并解释 DNS 调度、边缘缓存和回源。
- 解释控制面与数据面的职责边界，以及控制面故障时的数据面保护。
- 正确区分 HIT、MISS、BYPASS、STALE，解释缓存键和 HTTP 缓存语义。
- 设计节点注册、心跳、健康判定、摘除、恢复和配置灰度流程。
- 根据 QPS、带宽、命中率、回源率、TTFB、错误率等指标定位问题。
- 独立回答本模块自测题，并结合真实项目经历说明自己做过的部分。

## 自测问题

1. 一次 CDN 请求从 DNS 到内容返回经过哪些组件？
2. DNS 调度为什么不能保证每次请求都落到物理距离最近的节点？
3. 缓存键由哪些因素组成？错误的缓存键会产生什么问题？
4. no-cache 与 no-store 有什么区别？
5. 如何实现大规模缓存刷新，避免源站瞬间过载？
6. 如何降低热点 Key 过期时的并发回源？
7. 为什么节点健康状态和调度管理状态应该分开？
8. 几千个节点如何管理心跳、状态和配置版本？
9. 如何判断是边缘节点故障、回源故障还是用户网络故障？
10. 一个区域节点故障时，如何避免流量迁移引发二次过载？

## 推荐实验

使用 Nginx 或其他 HTTP 缓存服务搭建最小缓存链路，验证 HIT/MISS、TTL、条件请求和 Range 请求。实验结论应记录环境与配置，不把实验数据描述为生产指标。


## 扩展课程

11. [多实例 CDN 热点 Key 防击穿与缓存协同](lesson-11-cache-hot-key-multi-instance-coordination.md)：掌握 SWR、分布式互斥锁、租约、唯一令牌、fencing token 和回源保护。
12. [CDN 多级缓存架构与回源链路优化](lesson-12-multi-tier-cache-and-origin-shield.md)：掌握 Edge、Parent、Origin Shield 多级缓存、分层请求合并、热点保护、回源预算和故障降级。
13. [CDN 回源调度与源站负载均衡](lesson-13-origin-routing-and-load-balancing.md)：掌握多源站选择算法、健康检查、动态权重、超时重试、熔断和跨地域故障切换。
14. [第十四课：CDN 回源动态调度算法设计](lesson-14-dynamic-origin-scheduling-algorithm.md)：掌握多指标归一化、动态评分、容量约束、EWMA 平滑和权重防抖；本课讨论 Edge 到 Origin 的回源选路，不是用户到 Edge 的 GSLB 调度。
15. [第十五课：CDN 调度系统的控制面与数据面](lesson-15-control-plane-data-plane-scheduling.md)：掌握策略生成、版本化发布、灰度回滚、数据面自治和控制面故障保护。
16. [第二十五课：CDN 核心架构综合设计与缓存一致性面试实战](lesson-25-cdn-cache-system-comprehensive-interview.md)：综合练习多级缓存、热点 Key 防击穿、PURGE、版本栅栏、Redis Lua 原子写入及 Redis 故障降级。
17. [第二十六课：CDN 真实故障场景深度分析与应急处置](lesson-26-cdn-fault-analysis-and-incident-response.md)：掌握缓存雪崩、回源风暴、配置错误扩散、Edge 大规模故障，以及综合指标排查、五分钟止损和故障复盘。
18. [第二十七课：CDN 可观测性与故障自动化](lesson-27-cdn-observability-and-automated-incident-response.md)：掌握 Metrics、Logs、Traces、告警关联、根因定位、节点自动摘除、自动化安全边界和恢复验证。
19. [第二十八课：CDN 全球系统设计综合实战](lesson-28-global-cdn-comprehensive-system-design.md)：综合练习全球 DNS/GSLB 调度、权威 DNS 高可用、缓存与网络质量、区域容量规划、流量迁移和成本优化。
20. [进阶补充：HTTP 缓存判定、Age 计算与重新验证](advanced-http-cache-semantics.md)：深入 shared cache 存储条件、请求/响应指令、freshness 优先级、Age 算法、Vary、304 验证与 stale 约束。
21. [实战训练：HTTP 缓存响应头判定](http-cache-header-lab.md)：通过 Age、max-age、s-maxage、SWR、ETag 和 304 的完整请求/响应案例练习缓存决策。
22. [第二十九课：CDN 缓存失效一致性与 PURGE 竞态](lesson-29-cache-invalidation-consistency-and-purge-races.md)：深入 purge_epoch 与 origin_revision、Transactional Outbox、节点幂等应用、多级缓存屏障、离线 Lease 和收敛验收。
23. [第三十课：CDN 组合故障推演](lesson-30-composite-cdn-incident-drills.md)：演练 PURGE 消费丢应用、Redis Failover、Edge 离线恢复、Parent 旧对象回填及源站回源风暴。
