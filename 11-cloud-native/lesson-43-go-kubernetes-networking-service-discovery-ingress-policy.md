# 第四十三课：Kubernetes 网络实战——Service、DNS、Ingress、网络策略与故障排查

> 目标：理解 Kubernetes 集群内流量如何从客户端到达 Go 服务，掌握 Service、EndpointSlice、DNS、Ingress/Gateway、CNI 与 NetworkPolicy 的职责边界，并能从应用、Service、节点和网络插件多个层次定位连接失败、超时、偶发丢包和流量不均问题。

## 1. 本课知识地图

本课重点是容器编排环境中的网络路径，不重复上一课的镜像、资源、探针和滚动升级内容。

- Pod 网络模型与 CNI。
- ClusterIP、NodePort、LoadBalancer。
- Service Selector 与 EndpointSlice。
- CoreDNS、服务发现与 DNS 缓存。
- kube-proxy 与 iptables/IPVS/eBPF 数据面。
- Ingress Controller 与 Gateway API。
- NetworkPolicy 与零信任网络边界。
- Go HTTP/gRPC 客户端连接复用、DNS 与超时。
- conntrack、MTU、SNAT、连接跟踪和端口耗尽。
- 集群网络故障排查。
- CDN 控制面与边缘节点管理服务案例。

## 2. Kubernetes Pod 网络模型

Kubernetes 网络模型的核心约定：
- 每个 Pod 拥有自己的 IP 地址。
- 同一网络内的 Pod 通常可以直接通过 Pod IP 通信，不需要应用感知 NAT。
- Pod 可以通过 Service 获得稳定的服务访问入口。
- 容器共享 Pod 网络命名空间，通常共享 IP、端口空间和 loopback。

Pod 网络由 CNI 插件实现。CNI 负责将容器网络接口接入集群网络，具体实现可能使用路由、Overlay、隧道、BGP、eBPF 等机制。

常见网络方案的取舍：
- Overlay：跨节点通信通过封装隧道，部署灵活，但有额外封装开销和 MTU 约束。
- 路由型网络：通过路由协议或云路由实现 Pod 网段可达，减少封装，但依赖底层网络能力。
- eBPF 数据面：可在内核中实现转发、负载均衡和可观测能力；具体能力取决于实现与内核版本。

不要把 CNI、Service 和 Ingress 混为一谈：CNI 解决 Pod 网络连通基础，Service 提供服务级稳定寻址和转发，Ingress/Gateway 负责 HTTP 等入口流量治理。

## 3. Service 类型与适用场景

| 类型 | 作用 | 常见用途 |
|---|---|---|
| ClusterIP | 集群内稳定虚拟 IP | 服务间调用 |
| NodePort | 在每个节点暴露端口 | 特定外部接入或负载均衡器后端 |
| LoadBalancer | 请求云或外部负载均衡能力 | 公网/专网入口 |
| ExternalName | DNS CNAME 别名 | 将集群服务名映射到外部域名 |

Service 通过 selector 选择后端 Pod，并由 EndpointSlice 表达可用后端地址及端口。无 selector 的 Service 可以配合手工维护 EndpointSlice，用于访问集群外部服务等场景。

注意：
- ClusterIP 是稳定虚拟入口，不是某个 Pod 的真实 IP。
- Pod 重建后 IP 可能变化，客户端不应将 Pod IP 当作永久地址。
- Headless Service 不分配普通 ClusterIP，DNS 可返回后端 Pod 地址，常用于需要直接发现实例的场景。
- Service 的端口字段需要区分 port、targetPort 和 nodePort。

## 4. Service 到 Pod 的流量路径

典型 ClusterIP 流程：

1. 客户端解析 Service DNS 名称。
2. DNS 返回 Service ClusterIP。
3. 客户端连接 ClusterIP 和 Service Port。
4. 节点数据面根据 Service 规则选择一个可用 Endpoint。
5. 流量转发到目标 Pod IP 和 targetPort。
6. 根据网络实现进行必要的转发、SNAT/DNAT 和回包处理。

简化示意：

~~~mermaid
flowchart TD
  A[Go Client Pod] --> B[CoreDNS]
  B --> C[Service ClusterIP]
  C --> D[Service Dataplane]
  D --> E[EndpointSlice Backend]
  E --> F[Go Server Pod]
~~~

数据面可能由 kube-proxy 的 iptables 或 IPVS 模式实现，也可能由 CNI/eBPF 方案承担部分或全部 Service 转发能力。不要假设所有集群都运行相同的数据面。

## 5. EndpointSlice 与后端健康

EndpointSlice 将 Service 后端地址拆分为多个切片，便于大规模服务端点管理。

排查 Service 无法访问时，首先检查：
- Service selector 是否与 Pod labels 匹配。
- Pod 是否处于 Ready 状态。
- EndpointSlice 是否存在。
- EndpointSlice 中的地址、端口和条件是否正确。
- Service port / targetPort 是否与容器实际监听端口一致。
- 是否存在 publishNotReadyAddresses 等特殊配置。

常见错误：
- selector 标签写错，导致没有后端。
- Go 服务只监听 127.0.0.1，Pod 外部无法访问。
- targetPort 与应用监听端口不一致。
- Readiness 失败，后端没有进入可用端点。
- 使用命名端口时，Pod 端口名称与 Service targetPort 不一致。

Go 服务在 Pod 内对外提供服务时，通常应监听 :8080 或 0.0.0.0:8080，而不是仅监听 127.0.0.1:8080。

## 6. Kubernetes DNS 与服务发现

集群内通常由 CoreDNS 为 Service 和 Pod 提供 DNS 解析。

常见 Service DNS 格式：

<service>.<namespace>.svc.<cluster-domain>

同一 Namespace 内通常可直接使用 Service 名称；跨 Namespace 调用应显式带上 Namespace。集群域名并不一定固定为 cluster.local，应以集群配置为准。

DNS 排查维度：
- Pod 的 resolv.conf 是否指向预期 DNS。
- CoreDNS Pod 是否正常，Service 是否有 Endpoint。
- 查询名称、Namespace 和集群域名是否正确。
- DNS 查询是否超时或返回 NXDOMAIN。
- NetworkPolicy 是否阻断到 DNS 服务的 UDP/TCP 53。
- 节点本地 DNS 缓存、应用 DNS 缓存是否造成旧记录继续使用。

DNS TTL 与客户端缓存行为可能影响故障恢复速度。应用不能简单假设 DNS 记录变化后，所有已建立连接都会自动切换到新地址。

## 7. Go 客户端的 DNS 与连接复用

Go 的 HTTP 客户端通常应复用 http.Client 和 http.Transport，避免每个请求重新创建连接池。

示例：

~~~go
transport := &http.Transport{
    MaxIdleConns:          500,
    MaxIdleConnsPerHost:   100,
    MaxConnsPerHost:       200,
    IdleConnTimeout:       90 * time.Second,
    TLSHandshakeTimeout:   5 * time.Second,
    ResponseHeaderTimeout: 3 * time.Second,
}

client := &http.Client{
    Transport: transport,
    Timeout:   8 * time.Second,
}
~~~

参数必须按服务调用模式压测调整。还要注意：
- http.Client 和 Transport 可并发复用。
- ResponseHeaderTimeout 只约束等待响应头的时间，不等于整个请求 deadline。
- Client Timeout 覆盖连接、重定向和响应体读取的整个请求过程。
- 请求级 Context 应传播业务 deadline。
- DNS 解析发生在建立新连接时；连接池复用期间不会每次请求都重新解析。
- 长连接可能继续使用旧后端连接，DNS 更新本身不会强制断开已有连接。
- 对 gRPC，应复用 ClientConn，谨慎设置 keepalive，并考虑连接状态和服务端负载均衡策略。

## 8. Ingress 与 Gateway API

Ingress 是 Kubernetes HTTP/HTTPS 入口 API，实际流量处理由 Ingress Controller 完成。仅创建 Ingress 资源并不会自动提供代理能力。

Ingress 常见能力：
- 基于 Host 和 Path 路由。
- TLS 终止。
- 基础重定向和请求转发。
- 由 Controller 提供的限流、超时、Header 等扩展能力。

Gateway API 将网关基础设施和路由配置分离，提供 GatewayClass、Gateway、HTTPRoute 等资源，适合更清晰地划分平台团队和应用团队职责。

选型注意：
- 新系统应评估 Gateway API 的集群实现成熟度和运维能力。
- Ingress 仍广泛存在，具体能力依赖 Controller。
- 不要把某个 Controller 的 Annotation 当成 Kubernetes 通用标准。
- TLS 证书、域名、DNS、负载均衡器和后端 Service 应一起设计。
- 大文件上传、流式响应和 WebSocket 需要单独验证代理超时与缓冲行为。

## 9. NetworkPolicy 与网络隔离

NetworkPolicy 用于声明 Pod 级网络流量准入规则，实际是否生效取决于 CNI 是否支持并启用 NetworkPolicy。

设计原则：
- 从默认拒绝开始，再按业务依赖显式放行。
- 分别考虑 ingress 和 egress。
- 放行 DNS、监控、必要的数据库和内部 API 流量。
- 标签选择器要稳定、可审计，避免误选整个集群。
- 规则变更纳入代码审查和发布流程。
- 不要将 NetworkPolicy 误认为完整的 L7 API 授权系统。

示例策略（仅展示结构，需按实际 Namespace、标签和 DNS 部署调整）：

~~~yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: allow-api-from-gateway
  namespace: production
spec:
  podSelector:
    matchLabels:
      app: control-api
  policyTypes:
    - Ingress
  ingress:
    - from:
        - namespaceSelector:
            matchLabels:
              kubernetes.io/metadata.name: gateway-system
      ports:
        - protocol: TCP
          port: 8080
~~~

注意：只定义 Ingress policyTypes 并不会自动限制 Egress；是否默认拒绝取决于对应方向是否有策略选择该 Pod。NetworkPolicy 通常是 L3/L4 控制，不能替代身份认证、资源授权和 mTLS。

## 10. 连接跟踪、SNAT 与端口资源

集群网络可能依赖 Linux conntrack 跟踪连接状态。高并发短连接可能造成：
- conntrack 表项增长甚至耗尽。
- SNAT 端口资源紧张。
- TIME_WAIT 数量上升。
- 节点 CPU 因连接跟踪和规则处理增加。
- 连接建立失败或偶发超时。

优化方向：
- 复用 HTTP/gRPC 长连接，避免无意义短连接。
- 合理设置连接池上限和空闲连接回收。
- 评估客户端与服务端 keepalive 行为。
- 监控 conntrack 使用量、丢弃和插入失败。
- 结合节点和云网络配置评估 SNAT 端口容量。
- 不要仅通过无限提高 conntrack 上限解决问题，还需检查内存和真实连接模式。

## 11. MTU、分片与网络性能

Overlay 网络可能增加封装头部，导致 Pod 可用 MTU 小于底层网卡 MTU。

MTU 不匹配可能表现为：
- 小请求正常，大响应或特定路径超时。
- TLS 握手或大包传输偶发失败。
- ICMP Packet Too Big 无法正确返回。
- 某些跨节点流量异常，而同节点流量正常。

排查方法：
- 对比 Pod、节点网卡和隧道接口 MTU。
- 使用 ping 的 DF 行为或 trace 工具验证路径 MTU（需考虑网络是否允许 ICMP）。
- 抓包检查重传、分片和 ICMP 错误。
- 确认 CNI Overlay 封装后的 MTU 配置一致。
- 不要盲目调大 MTU，必须符合端到端链路能力。

## 12. Go 服务网络超时分层

网络超时应按阶段拆分，而不是只配置一个很大的全局超时。

| 阶段 | 典型控制项 | 目的 |
|---|---|---|
| DNS | Resolver / 上下文与系统配置 | 限制名称解析等待 |
| TCP 建连 | Dialer.Timeout | 限制连接建立 |
| TLS 握手 | TLSHandshakeTimeout | 限制 TLS 协商 |
| 等待响应头 | ResponseHeaderTimeout | 限制首部等待 |
| 整体请求 | Context deadline / Client.Timeout | 控制端到端耗时 |
| 空闲连接 | IdleConnTimeout | 回收闲置连接 |

下游调用的总 deadline 应小于上游剩余 deadline，并为业务处理和响应写回留出时间。重试必须受总 deadline 和重试预算约束，不能在网络故障时形成重试风暴。

## 13. 网络故障排查方法

推荐沿数据路径逐层缩小范围：

1. 应用进程是否监听正确地址和端口。
2. 同 Pod 内通过 localhost 是否可访问。
3. 同节点其他 Pod 是否可访问目标 Pod IP。
4. 跨节点 Pod IP 是否可达。
5. Service 是否有正确 EndpointSlice。
6. 通过 Service ClusterIP 是否可达。
7. DNS 是否正确解析到 Service。
8. Ingress/Gateway 到 Service 的后端路径是否正常。
9. NetworkPolicy、节点防火墙和云安全组是否允许流量。
10. 检查 conntrack、SNAT、MTU、丢包、重传和节点资源。

常用命令：

~~~bash
kubectl get svc,endpointslice -n production
kubectl describe svc control-api -n production
kubectl get pods -o wide -n production
kubectl get networkpolicy -A
kubectl logs deploy/coredns -n kube-system
kubectl exec -it deploy/debug -- nslookup control-api.production.svc
kubectl exec -it deploy/debug -- wget -S -O- http://control-api.production:8080/health
~~~

命令中的资源名称和镜像工具需按集群实际情况调整。生产环境应使用经过批准的诊断容器，不应随意向业务镜像安装调试工具。

## 14. CDN 控制面网络案例

假设控制面包含 API、发布 Worker、节点状态接入服务和内部配置服务：

- API 通过内部 ClusterIP 暴露给其他控制面组件；公网入口由受控 Gateway/Ingress 承担。
- 发布 Worker 使用 Service DNS 访问配置服务，复用 HTTP/gRPC 连接，并传递 deadline。
- 节点状态接入服务根据连接规模和网络模式评估是否需要独立 Service 或专用入口。
- NetworkPolicy 只允许 API、Worker、监控和必要依赖之间通信。
- DNS 解析异常、EndpointSlice 为空、Pod 只监听 loopback，分别纳入告警和 Runbook。
- 对跨节点通信监控延迟、丢包、重传、conntrack 和 MTU 异常。
- 扩容 Worker 前检查数据库、Redis 和消息系统连接预算，避免网络连接数同步放大。

不要把 Kubernetes Service 当作全局 CDN 流量调度器。它解决集群内部服务寻址和转发，不替代跨地域流量调度、边缘节点选路或 CDN DNS 调度系统。

## 15. 故障演练与验收

至少覆盖以下场景：

1. 修改 Service selector：验证 EndpointSlice 为空时能快速定位。
2. 将 Go 服务监听地址改为 127.0.0.1：确认 Service 访问失败并能识别原因。
3. 阻断 DNS 查询：验证解析失败告警和恢复行为。
4. 添加默认拒绝 NetworkPolicy：逐项恢复必要流量，验证依赖清单完整。
5. 模拟 CoreDNS Pod 重启：验证 DNS 可用性和客户端恢复。
6. 增加短连接压力：观察 conntrack、TIME_WAIT 和端口资源。
7. 模拟跨节点 MTU 不匹配：观察大包传输和重传。
8. 让后端 Endpoint 发生变化：验证客户端连接池和重连行为。
9. 模拟 Gateway 后端超时：确认超时配置、日志和 Trace 能定位故障。
10. 在网络故障期间执行重试：确认总 deadline 和重试预算有效。

## 16. 高频面试题

**Q1：CNI、Service 和 Ingress 分别解决什么问题？**

CNI 建立 Pod 网络连通能力；Service 提供稳定服务入口和后端转发；Ingress/Gateway 管理集群入口的 HTTP 等路由流量。

**Q2：ClusterIP 是 Pod IP 吗？**

不是。ClusterIP 是 Service 的虚拟服务地址，数据面会将流量转发到 EndpointSlice 中的后端 Pod 地址。

**Q3：Service 没有后端时如何排查？**

检查 selector 与 Pod labels、Pod Ready 状态、EndpointSlice、端口映射和命名端口配置，确认应用确实监听 Pod 可达地址。

**Q4：Headless Service 有什么用途？**

它不提供普通 ClusterIP，DNS 可返回后端 Pod 地址，适合需要发现具体实例的场景，例如某些有状态集群。

**Q5：DNS 记录变化后，Go 客户端会立即切换吗？**

不一定。已有连接池可能继续复用旧连接，解析缓存也可能延迟更新。需要理解 Resolver、DNS TTL、连接池和重连行为。

**Q6：为什么 Go 服务不能只监听 127.0.0.1？**

127.0.0.1 只在当前网络命名空间内可达。其他 Pod 通过 Pod IP 访问时无法连接，应监听 Pod 可达的地址，例如 :8080。

**Q7：NetworkPolicy 为什么配置后可能不生效？**

集群 CNI 可能未支持或未启用 NetworkPolicy；也可能 selector、Namespace 标签、方向或端口规则不匹配。

**Q8：Ingress 与 Gateway API 有什么关系？**

两者都涉及集群入口流量管理。Ingress 是较早的 HTTP 入口 API；Gateway API 提供更丰富的角色分离和路由模型，实际能力取决于实现。

**Q9：高并发短连接为什么可能造成网络故障？**

可能耗尽 conntrack 表项或 SNAT 端口，增加 TIME_WAIT 和内核处理开销。应先优化连接复用，再结合节点指标评估容量。

**Q10：如何定位只有大包请求失败的问题？**

重点检查端到端 MTU、Overlay 封装、路径 MTU、ICMP Packet Too Big、分片和 TCP 重传，比较同节点与跨节点路径。

**Q11：Service 负载均衡是否保证请求严格均匀？**

不保证。数据面可能按连接或流选择后端，长连接会造成连接分布与请求分布不一致；应结合实际实现和业务负载观察。

**Q12：Kubernetes Service 能替代 CDN 全局调度吗？**

不能。Service 主要处理集群内服务发现和转发；跨地域、跨运营商和边缘节点选路属于更高层的流量调度问题。

## 17. 两分钟面试表达

我会从 Pod 网络、Service 发现、入口路由和网络隔离四层理解 Kubernetes 网络。CNI 负责 Pod 网络连通，Service 通过稳定虚拟地址和 EndpointSlice 管理后端，CoreDNS 提供服务名称解析，Ingress 或 Gateway 负责入口流量路由。Go 客户端应复用 HTTP Transport 或 gRPC ClientConn，合理设置连接池和分阶段超时，同时理解 DNS 变化不会自动迁移已有连接。安全上使用 NetworkPolicy 限制 Pod 间的 L3/L4 通信，但身份认证和资源授权仍由应用层负责。排障时沿数据路径从监听地址、Pod IP、EndpointSlice、ClusterIP、DNS 到 Gateway 逐层检查，并结合 CNI、conntrack、SNAT、MTU 和抓包数据定位内核与网络层问题。对于 CDN 控制面，还要区分集群内部 Service 发现与跨地域 CDN 流量调度，不能混为一谈。

## 18. 自测清单

- [ ] 能解释 Kubernetes Pod 网络模型和 CNI 职责。
- [ ] 能比较 ClusterIP、NodePort、LoadBalancer 和 ExternalName。
- [ ] 能解释 Service selector 与 EndpointSlice 的关系。
- [ ] 能定位 selector、targetPort 和监听地址错误。
- [ ] 能说明 CoreDNS 服务发现与 DNS 缓存影响。
- [ ] 能解释 Go HTTP Transport 连接复用和 DNS 更新的关系。
- [ ] 能比较 Ingress 与 Gateway API。
- [ ] 能设计默认拒绝的 NetworkPolicy。
- [ ] 能解释 conntrack、SNAT 端口和短连接风险。
- [ ] 能定位 MTU 不匹配导致的大包异常。
- [ ] 能按数据路径系统化排查网络故障。
- [ ] 能区分集群内 Service 与 CDN 全局调度。

## 19. 参考资料

- Kubernetes: [Services, Load Balancing, and Networking](https://kubernetes.io/docs/concepts/services-networking/)
- Kubernetes: [Service](https://kubernetes.io/docs/concepts/services-networking/service/)
- Kubernetes: [DNS for Services and Pods](https://kubernetes.io/docs/concepts/services-networking/dns-pod-service/)
- Kubernetes: [Network Policies](https://kubernetes.io/docs/concepts/services-networking/network-policies/)
- Kubernetes: [Ingress](https://kubernetes.io/docs/concepts/services-networking/ingress/)
- Kubernetes: [Gateway API](https://gateway-api.sigs.k8s.io/)
- CNI: [Container Network Interface](https://github.com/containernetworking/cni)
- Go: [net/http Transport](https://pkg.go.dev/net/http#Transport)
- Go: [net.Dialer](https://pkg.go.dev/net#Dialer)
