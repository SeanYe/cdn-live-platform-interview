# 11 云原生与 Kubernetes

## 模块定位

本模块覆盖 Kubernetes 平台能力及其云原生生态，重点回答：应用如何部署运行、网络如何连通、平台如何扩展、资源如何调度、变更如何交付，以及生产故障如何诊断和恢复。课程以 Go 服务和 CDN 控制面为贯穿案例，但知识边界属于云原生平台，不依赖 Go 语言本身。

学习顺序遵循“单集群基础运行 → 平台资源与安全 → 自动化和交付 → 生产治理 → 高阶架构扩展”。先掌握 Kubernetes 原生对象和运行机制，再学习 Operator、GitOps、服务网格与多集群，不建议一开始就引入完整云原生技术栈。

## 与其他模块的边界

- [04 Go](../04-golang/README.md)：Go 语言、Runtime、并发、网络服务及应用侧工程实现。
- [03 网络协议](../03-network/README.md)：通用 TCP/IP、HTTP、TLS、QUIC 和 Linux 网络 IO 原理。
- [05 Linux](../05-linux/README.md)：Linux 内核、进程、内存、IO 与系统性能排障。
- [06 CDN 调度](../06-scheduling/README.md)：DNS/GSLB 与用户到 CDN 边缘节点的流量调度；本模块第 46 课讨论 Kubernetes Pod 调度，两者不可混淆。
- [07 监控与可观测性](../07-monitoring/README.md)：跨平台监控指标、日志、追踪与告警体系；本模块第 49 课负责 Kubernetes 对象和集群故障的诊断流程。
- [08 高可用与稳定性](../08-reliability/README.md)：跨技术栈的限流、熔断、容灾、发布风险和恢复方法论；本模块负责 Kubernetes 平台上的具体机制与操作。

## 学习路径

### 阶段一：单集群基础运行

建议先完成这两课，建立 Kubernetes 工作负载、服务访问和集群网络的基础模型。

- [第四十二课：云原生部署与 Kubernetes 运行治理——容器、探针、资源与弹性伸缩](lesson-42-go-cloud-native-deployment-kubernetes-runtime-operations.md)：容器镜像、Pod/Deployment/Service、探针、资源约束、生命周期、滚动更新和基础 HPA。
- [第四十三课：Kubernetes 网络实战——Service、DNS、Ingress、网络策略与故障排查](lesson-43-go-kubernetes-networking-service-discovery-ingress-policy.md)：Pod 网络、CNI、Service、EndpointSlice、CoreDNS、入口流量和 NetworkPolicy。

**阶段目标：**能够部署一个 Go 服务，解释 Pod 生命周期和 Service 流量路径，并排查常见启动、探针和网络访问问题。

### 阶段二：资源、存储与安全基础

在掌握基础工作负载后，再深入有状态应用、资源调度和集群安全。

- [第四十五课：Kubernetes 有状态工作负载——StatefulSet、存储持久化与数据恢复](lesson-45-go-kubernetes-stateful-workloads-storage-persistence.md)：稳定身份、StatefulSet、PV/PVC、存储拓扑、备份与恢复。
- [第四十六课：Kubernetes 调度和容量治理——Requests、QoS、亲和性与弹性伸缩](lesson-46-go-kubernetes-scheduling-resource-management-autoscaling.md)：Scheduler Filter/Score、资源请求与限制、QoS、拓扑分布、HPA/VPA 和集群容量。
- [第四十七课：Kubernetes 安全加固——Pod Security、RBAC、Secret 与供应链](lesson-47-go-kubernetes-security-hardening-rbac-secrets-supply-chain.md)：身份认证、最小权限、Pod 安全、密钥、准入控制和镜像供应链。

**阶段目标：**能根据应用状态特征选择工作负载类型，解释 Pod 调度失败和资源争用，并为工作负载配置基本安全边界。

### 阶段三：平台自动化与持续交付

基础对象、资源和安全模型掌握后，再学习扩展 Kubernetes API 和规模化交付。

- [第四十四课：Kubernetes Operator 实战——CRD、Controller 与声明式自动化](lesson-44-go-kubernetes-operator-crd-controller-runtime.md)：CRD、Spec/Status、Reconcile、幂等控制循环和控制器故障恢复。建议先完成阶段一，并理解阶段二的资源与权限模型。
- [第四十八课：云原生持续交付——Helm、Kustomize、GitOps 与渐进式发布](lesson-48-go-cloud-native-gitops-helm-kustomize-progressive-delivery.md)：应用制品与部署配置分离、Helm、Kustomize、GitOps、渐进式发布和回滚验证。

**阶段目标：**能够解释声明式控制循环和 GitOps 同步机制，并设计可审计、可验证、可回滚的交付流程。

### 阶段四：生产诊断与多集群治理

在单集群部署、网络、资源和交付基础上，进入生产故障处理与跨集群架构。

- [第四十九课：Kubernetes 生产故障诊断——分层排查、证据链与应急处置](lesson-49-go-kubernetes-production-troubleshooting-incident-response.md)：从用户症状到应用、Pod、节点、网络、存储和控制面的分层诊断，建立证据链与恢复验证。
- [第五十课：Kubernetes 多集群架构——流量治理、故障切换与灾难恢复](lesson-50-go-kubernetes-multi-cluster-disaster-recovery.md)：多集群模式、跨集群流量、状态复制、故障切换、防脑裂及 RPO/RTO。

**阶段目标：**能够构建故障时间线、制定安全止损步骤，并根据业务目标判断是否需要多集群及其数据一致性代价。

### 阶段五：专项扩展

以下两课属于按业务需要选学的专项能力，不是所有 Go 服务都必须引入的基础组件。

- [第五十一课：微服务流量治理与服务网格——Gateway API、Istio、mTLS 与韧性](lesson-51-go-service-mesh-traffic-governance-gateway-api-istio.md)：Gateway API、服务网格、工作负载身份、mTLS、流量策略及代理层与应用层职责边界。建议先掌握第 43 课网络基础和第 47 课安全基础。
- [第五十二课：异步任务与 Kubernetes 批处理编排——Job、CronJob、KEDA 与可靠执行](lesson-52-go-kubernetes-batch-jobs-cronjobs-keda.md)：Job/CronJob、持续运行 Worker、事件驱动伸缩、任务幂等、重试和积压治理。建议先理解 Go Worker 与消息处理语义。

## 课程之间的边界

为避免相近主题重复学习，按以下原则理解课程深度：

| 主题 | 基础入口 | 深入专题 |
|---|---|---|
| 容器运行、探针、生命周期、基础资源配置 | 第 42 课 | 第 46 课深入调度、QoS、容量与伸缩 |
| Service、DNS、Ingress 基础流量路径 | 第 43 课 | 第 51 课深入 Gateway API、服务网格与 mTLS |
| Kubernetes 发布与工作负载变更 | 第 42 课介绍原生滚动更新 | 第 48 课深入 Helm、GitOps 和渐进式交付 |
| 资源故障和集群诊断 | 各基础课介绍对应对象的常见问题 | 第 49 课组织跨层证据链和生产应急流程 |
| 稳定性策略与平台实现 | [08 高可用与稳定性](../08-reliability/README.md)定义策略、判据和恢复目标 | 第 48、49、50 课分别覆盖交付、诊断和多集群平台实现 |

第 44 课 Operator 是平台扩展机制，不是部署普通 Go 服务的前置条件；第 50 课多集群和第 51 课服务网格也不应被视为默认架构选项。应先明确业务需求、运维能力和复杂度预算，再决定是否采用。

## 学习要求

每课至少完成与主题匹配的验证，不要求所有课程都搭建独立集群或完整生产级平台：

1. 解释核心 Kubernetes 对象、控制器及其职责边界。
2. 画出关键时序、资源关系或流量路径。
3. 说明容量、安全边界、故障域和版本兼容性。
4. 结合 Go 服务或 CDN 控制面给出设计案例。
5. 对关键机制执行实验、配置校验或故障演练，并记录结果。
6. 明确区分本地单节点实验、单集群实验和多集群验证，不将低规模实验结论外推为生产能力。

## 术语边界提醒

“Kubernetes 调度”指 Scheduler 为 Pod 选择节点；“CDN 调度”指根据用户位置、运营商、节点健康与负载选择边缘节点。两者虽然都叫调度，但对象、输入信号、决策周期和目标完全不同。
