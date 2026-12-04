# 07 监控与可观测性

> **内容状态：**已建立跨系统可观测性平台设计课程；Go、CDN、Linux 与 Kubernetes 的场景化诊断仍分别归属各自模块。

## 课程归属与关联入口

本目录维护跨技术栈的监控与可观测性知识框架。具体课程按被观测系统和工程场景归档，当前主要入口如下：

- [CDN 可观测性与故障自动化](../01-cdn/lesson-27-cdn-observability-and-automated-incident-response.md)：CDN 指标、告警、根因定位、节点自动摘除与恢复验证。
- [Go 可观测性与 SRE 实战](../04-golang/lesson-36-go-observability-sre-slo-alerting.md)：Go 服务埋点、Prometheus、OpenTelemetry、日志、SLO 与告警治理。
- [Linux 性能分析与故障排查](../05-linux/lesson-28-linux-performance-analysis-troubleshooting.md)：主机资源和内核性能观测，见 Linux 模块课程索引。
- [Kubernetes 生产故障诊断](../11-cloud-native/lesson-49-go-kubernetes-production-troubleshooting-incident-response.md)：将 Metrics、Logs、Traces、Events 与变更记录组织为平台故障证据链；Kubernetes 对象和控制器的诊断步骤仍以云原生模块为准。

本目录定义跨系统通用观测模型、数据规范与平台能力，不复制各业务课程中的专属指标清单。Kubernetes 资源对象的诊断流程归入 [11 云原生](../11-cloud-native/README.md)，其指标、日志和追踪数据仍可复用本模块的统一规范。具体课程按场景分布在对应模块：Go 课程侧重服务埋点、遥测管道、SLO 与告警；CDN 课程侧重边缘分发指标和自动化处置；Linux 课程侧重主机与内核性能诊断。

## 课程

- [第七十七课：跨系统可观测性平台设计——指标、日志、链路与告警闭环](lesson-77-observability-platform-architecture.md)：从平台视角设计遥测采集、Metrics/Logs/Traces 关联、基数与采样治理、采集链路可靠性、告警事件关联及 SLO。

## 学习目标

能够为 CDN、直播、Go 服务和基础设施设计统一的指标、日志与追踪规范，理解采集、聚合、存储、告警和故障定位的完整链路，并能区分通用观测平台能力与具体系统的诊断方法。

## 模块边界

本模块定义跨系统的指标、日志、追踪、采集、告警与可观测性体系，不负责具体业务故障的稳定性策略。限流、熔断、降级、容灾、发布回滚与恢复演练归入 [08 高可用与稳定性](../08-reliability/README.md)；Kubernetes 资源和控制器的监控对象可在本模块统一观测，平台故障诊断方法归入 [11 云原生](../11-cloud-native/README.md)。

## 监控维度
- 主机：CPU、内存、磁盘、网卡、FD、进程。
- 网络：带宽、RTT、丢包、重传、连接数。
- CDN：QPS、带宽、命中率、回源率、状态码、响应时间。
- 直播：推流成功率、拉流成功率、首屏时间、卡顿率、延迟、断流率。
- 控制面：心跳延迟、配置版本、发布成功率、调度耗时。

## 架构组件
- Agent / Exporter。
- Pull 与 Push 采集模型。
- Prometheus / 时序数据库。
- Grafana。
- Alertmanager。
- 日志与链路追踪系统。

## 设计关注点
- 指标命名、单位、标签和基数控制。
- 采样间隔、数据保留和降采样。
- 高基数标签导致的存储与查询开销。
- 告警阈值、持续时间、去重、抑制和收敛。
- 节点失联时的监控盲区。
- 指标采集对业务节点的资源开销。
- 告警到自动摘除之间的安全边界。

## 自测问题
1. 如何监控几千个边缘节点？
2. 为什么 Prometheus 标签不能无限增加基数？
3. 如何设计节点假死检测？
4. 如何区分节点故障、采集链路故障和监控系统故障？
5. 如何避免告警风暴？
