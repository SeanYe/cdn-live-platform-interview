# 第四十五课：Kubernetes 有状态工作负载——StatefulSet、存储持久化与数据恢复

> 本课目标：理解 Kubernetes 有状态服务的身份、存储和生命周期模型，能够设计 StatefulSet、PersistentVolume、备份恢复与 Go 服务的数据安全策略，并识别存储故障对高并发系统的影响。

## 1. 为什么有状态工作负载更复杂

无状态实例通常可以替换，流量由 Service 分发；有状态实例还依赖稳定身份、持久数据和成员关系。Pod 重建不应意味着数据丢失，也不能假设新 Pod 与旧 Pod 可以无条件互换。

设计时需要分别回答：

- 实例身份是否稳定？
- 数据是否需要跨 Pod 重建保留？
- 多个实例能否同时挂载同一卷？
- 写入是否需要顺序、排他或一致性约束？
- 节点、可用区或存储系统故障时如何恢复？
- 数据备份是否可验证、可恢复？

Kubernetes 提供编排和存储抽象，但不自动提供应用层数据一致性、数据库复制或备份正确性。

## 2. Pod、Deployment 与 StatefulSet

**Deployment** 适用于可替换的无状态副本：
- Pod 名称和所在节点可能变化。
- 通常通过 ReplicaSet 管理副本。
- 滚动更新适合无状态服务。

**StatefulSet** 适用于需要稳定网络身份或持久卷关联的应用：
- Pod 名称具有稳定序号，例如 db-0、db-1。
- 配合 Headless Service 提供稳定 DNS 身份。
- volumeClaimTemplates 为每个 Pod 创建独立 PVC。
- 支持 OrderedReady 或 Parallel Pod 管理策略。
- 更新策略可采用 RollingUpdate 或 OnDelete。

StatefulSet 不等于数据库集群。它只提供稳定身份和编排语义；复制、选主、日志同步、数据修复仍由应用或数据库自身实现。

## 3. Headless Service 与稳定网络身份

StatefulSet 通常配合 Headless Service：

- Service 设置 clusterIP: None。
- StatefulSet 的 serviceName 指向该 Service。
- 每个 Pod 获得稳定 DNS 名称，常见形式为 pod-name.service-name.namespace.svc。
- DNS 记录是否可见取决于 Pod Ready 状态和 publishNotReadyAddresses 等配置。

Headless Service 负责发现，不负责健康仲裁或一致性选主。客户端应处理 DNS 缓存、连接失效、实例重启和连接重建。

## 4. Kubernetes 存储抽象

核心对象：

| 对象 | 作用 |
|---|---|
| Volume | Pod 生命周期内可挂载的存储卷抽象 |
| PersistentVolume (PV) | 集群可用的持久存储资源 |
| PersistentVolumeClaim (PVC) | 工作负载对存储容量和访问模式的请求 |
| StorageClass | 描述动态供应存储的类别和参数 |
| CSI | Container Storage Interface，连接 Kubernetes 与存储驱动 |

PVC 是应用声明需求的入口，PV 是满足需求的存储资源。动态供应时，StorageClass 与 CSI Provisioner 可以按 PVC 请求创建后端卷。

## 5. PV 生命周期与回收策略

PV 常见阶段：

- Available：可绑定。
- Bound：已绑定 PVC。
- Released：PVC 已删除，但资源尚未回收。
- Failed：回收或其他流程失败。

回收策略主要包括：

- Retain：保留底层数据，需要人工或自动化流程处理。
- Delete：删除 PVC 后由存储插件删除后端卷（具体行为取决于驱动和配置）。

生产环境不能只看 Kubernetes 对象是否删除，还要核对云盘、存储卷和快照是否仍存在。删除策略应与数据分级、备份策略和合规要求匹配。

## 6. Access Modes 与拓扑约束

常见访问模式：

- ReadWriteOnce (RWO)：卷可由单个节点以读写方式挂载；不应简单理解为只能被一个 Pod 使用，具体挂载约束取决于 CSI 和卷实现。
- ReadOnlyMany (ROX)：多个节点只读挂载，需驱动支持。
- ReadWriteMany (RWX)：多个节点读写挂载，需共享文件系统或驱动支持。
- ReadWriteOncePod (RWOP)：限制为单个 Pod 使用，需满足 Kubernetes 与 CSI 版本要求。

还要区分访问模式与卷实际文件系统语义。RWX 不代表应用并发写入天然安全，也不代表具备分布式锁或事务能力。

存储拓扑可能绑定可用区或节点。调度器需要同时满足 Pod 资源、亲和性、污点容忍和卷拓扑要求；否则可能出现 Pod Pending 或跨区访问成本增加。

## 7. PVC 生命周期与 StatefulSet

使用 volumeClaimTemplates 时，StatefulSet 通常为每个有序 Pod 创建独立 PVC。Pod 重建后，控制器可将对应 PVC 重新挂载，保持实例与数据卷关联。

需要明确：
- 缩容 StatefulSet 时，PVC 是否保留由配置和 Kubernetes 版本行为决定，必须显式检查 persistentVolumeClaimRetentionPolicy。
- 删除 StatefulSet 不等于所有 PVC 和底层数据一定被删除。
- 扩容 PVC 是否支持取决于 StorageClass、CSI 驱动和文件系统。
- PVC 绑定成功不代表应用内数据格式、权限和文件系统均可用。

对数据卷删除、缩容和重建操作，应设置审批、备份和回滚步骤。

## 8. 存储性能与容量规划

存储性能不能只看容量。需要评估：

- IOPS：每秒随机或顺序 I/O 操作数。
- Throughput：吞吐带宽。
- Latency：读写延迟及尾延迟。
- Queue Depth：设备或后端排队深度。
- 文件系统元数据操作、fsync 和小文件行为。
- 网络存储的网络带宽、丢包和跨区延迟。

容量估算应包括当前数据、增长率、日志、临时文件、快照保留和恢复空间。预留空间不足会导致写入失败、数据库只读或服务不可用。

## 9. Go 服务如何安全使用持久卷

Go 服务使用文件或本地持久卷时应注意：

- 文件操作始终检查错误，包括 Write、Sync、Close、Rename。
- 需要持久化保证时，理解 fsync 与目录同步语义，不能把 Write 成功等同于数据已安全落盘。
- 使用临时文件写入，再在同一文件系统内原子 Rename，避免读者看到半成品；原子可见性不等于掉电持久性。
- 对并发写入使用明确的锁、单写者模型或事务日志。
- 启动时校验目录权限、挂载点和剩余空间。
- 磁盘满、只读文件系统和 I/O 错误必须作为显式故障处理。
- 关闭流程应停止新写入、完成必要 flush/sync，再退出。

对于数据库，优先使用数据库自身的事务、WAL、checkpoint 和恢复机制，不要自行复制一套不完整的持久化协议。

## 10. StatefulSet 发布与故障恢复

StatefulSet 滚动更新通常按序进行，但并不保证应用协议层的安全升级。应设计：

- Readiness 只有在实例能够安全接收流量时才成功。
- 分区滚动更新可用于分批升级。
- PodDisruptionBudget 限制自愿中断，但不能防止节点故障或所有非自愿中断。
- 版本升级前验证数据格式兼容性和回滚路径。
- 处理启动时间、数据恢复时间和探针宽限期。
- 集群成员变化应由应用协议协调，避免同时重启多数节点。

数据库等有状态系统应优先采用 Operator 或官方 Helm Chart 提供的升级流程，并审查其故障恢复行为。

## 11. 备份、快照与恢复

备份策略至少要明确：

- RPO：可接受的数据丢失窗口。
- RTO：可接受的恢复时间。
- 备份频率、保留周期和异地副本。
- 一致性类型：崩溃一致、文件系统一致或应用一致。
- 加密、访问控制和密钥恢复。
- 备份完整性校验与定期恢复演练。

卷快照通常由 CSI Snapshot 能力支持，但快照不一定等同于应用一致性备份。数据库应结合 checkpoint、日志归档或数据库原生备份工具。跨多个卷的数据一致性需要额外协调。

**没有做过恢复演练的备份，不应视为已验证的恢复能力。**

## 12. 临时卷与持久卷的边界

- emptyDir：Pod 生命周期内临时共享空间；Pod 删除后数据丢失。
- memory-backed emptyDir：使用内存，受容器/Pod 内存资源约束。
- ConfigMap/Secret Volume：适合配置和敏感配置投射，不适合业务数据持久化。
- PVC：需要跨 Pod 生命周期保留的数据。
- hostPath：直接依赖节点路径，带来调度、隔离和节点故障风险，生产使用应非常谨慎。

不要把缓存、临时文件和权威业务数据混在同一生命周期策略中。

## 13. 存储故障排查路径

建议按层次排查：

1. Pod：describe、Events、容器日志、挂载状态。
2. PVC：是否 Pending、StorageClass 是否正确、请求容量和访问模式是否可满足。
3. PV：绑定关系、回收策略、节点/可用区拓扑。
4. CSI：Controller/Node 插件状态、Provisioner 和 Attach/Detach 事件。
5. 节点：磁盘、内核日志、挂载点、文件系统只读状态。
6. 存储后端：卷状态、配额、IOPS/吞吐限制、网络链路。
7. 应用：磁盘满、权限、锁、fsync 延迟、恢复日志和数据校验。

常见症状：
- PVC Pending：StorageClass、容量、访问模式或拓扑不匹配。
- FailedMount：CSI、节点挂载、权限或文件系统问题。
- I/O 延迟升高：存储限流、队列积压、网络或后端负载。
- 数据损坏：异常关机、应用写入协议缺陷或底层故障，需要按应用恢复流程处理。

## 14. CDN 控制面案例：持久化发布任务与节点状态

CDN 控制面可将任务元数据、发布批次和审计记录存储在数据库中。设计时：

- 权威业务状态放在可靠数据库，而不是把 Pod 本地文件当作唯一记录。
- 消息队列承担异步分发，任务状态可在数据库中恢复和对账。
- 临时下载文件、构建产物缓存与权威配置分离。
- 若某个组件确实需要本地持久数据，应明确 StatefulSet、PVC、备份和恢复责任。
- 控制面多副本部署时，不能依赖某个 Pod 的本地磁盘共享任务状态。
- 边缘节点配置分发结果应可重查、可对账，不能只依赖内存状态。

本案例不展开此前单独暂缓的缓存一致性代码待办：资源版本栅栏、Redis Lua 原子校验、乱序 PURGE、多实例并发回源、旧回源覆盖和离线节点补偿。

## 15. 高频面试题

**Q1：Deployment 和 StatefulSet 的核心区别是什么？**

Deployment 主要管理可替换的无状态副本；StatefulSet 提供稳定 Pod 身份、稳定网络标识和与实例关联的 PVC 生命周期管理。StatefulSet 本身不实现数据库复制或一致性协议。

**Q2：PVC 和 PV 分别是什么？**

PVC 是工作负载对存储的声明请求，PV 是集群中可绑定的持久存储资源。动态供应可由 StorageClass 和 CSI 驱动创建 PV。

**Q3：RWO 是否表示一个 Pod 独占卷？**

不准确。RWO 表示单节点读写挂载约束；同一节点上的多个 Pod 是否能使用同一卷，还取决于卷插件和挂载语义。RWOP 才是面向单 Pod 的访问约束。

**Q4：StatefulSet 删除后数据一定删除吗？**

不一定。PVC 保留行为与回收策略、persistentVolumeClaimRetentionPolicy、Kubernetes 版本和存储驱动相关。必须检查 PVC、PV 和后端卷的实际状态。

**Q5：为什么 Headless Service 常与 StatefulSet 配合？**

它为每个 Pod 提供稳定 DNS 身份，方便有状态集群发现成员；它不负责成员健康仲裁和一致性选主。

**Q6：PDB 能否保证数据库多数派始终可用？**

不能。PDB 主要约束自愿中断，不阻止节点故障、网络分区或其他非自愿中断。多数派可用性仍依赖应用复制协议和故障域设计。

**Q7：卷快照是否等价于数据库备份？**

不一定。快照可能只有崩溃一致性；数据库通常需要原生备份、WAL/日志归档或应用冻结机制保证可恢复性。

**Q8：Go 写文件成功后是否代表数据已持久化？**

不代表。Write 成功可能只意味着数据进入内核缓存；需要根据持久性要求处理 Sync、Close、原子替换和目录同步，并理解底层文件系统语义。

**Q9：如何排查 PVC Pending？**

检查 PVC Events、StorageClass、容量、访问模式、动态供应器状态和卷拓扑约束，确认 CSI Controller 能否创建后端卷。

**Q10：有状态服务如何滚动升级？**

先确认数据格式兼容和回滚方案，再按应用协议控制升级顺序；结合 Readiness、分区更新、PDB、备份与恢复演练，避免同时破坏多数派或数据格式。

**Q11：为什么不能把 hostPath 当作通用持久化方案？**

它绑定节点本地路径，Pod 调度到其他节点时数据不可见，且增加权限、隔离、节点故障和运维复杂度。

**Q12：如何定义备份是否有效？**

用 RPO/RTO 衡量目标，并定期在隔离环境执行恢复、完整性校验和业务验证。仅有备份任务成功日志不足以证明可恢复。

## 16. 两分钟面试表达

Kubernetes 有状态服务设计的重点是把实例身份、存储生命周期和应用数据一致性分开考虑。StatefulSet 提供稳定的 Pod 名称、网络身份以及 PVC 模板，但不替代数据库自身的复制和选主协议。存储层通过 PVC、PV、StorageClass 和 CSI 完成声明、绑定与供应，需要结合访问模式、拓扑、性能和回收策略评估。应用侧要明确写入持久性、磁盘满和 I/O 错误处理，数据库优先使用原生事务、WAL 和备份机制。发布和故障恢复需要考虑探针、PDB、滚动顺序、数据格式兼容、快照一致性以及 RPO/RTO。最后必须定期做恢复演练，因为备份存在不等于数据可以恢复。

## 17. 自测清单

- [ ] 能说明 Deployment 与 StatefulSet 的适用边界。
- [ ] 能解释 Headless Service 与稳定 Pod DNS。
- [ ] 能描述 PVC、PV、StorageClass、CSI 的关系。
- [ ] 能准确区分 RWO、RWX、RWOP。
- [ ] 能解释 PV 回收策略和 StatefulSet PVC 保留行为。
- [ ] 能规划卷容量、IOPS、吞吐和延迟。
- [ ] 能说明 Go 文件持久化与数据库 WAL 的区别。
- [ ] 能设计备份、快照、RPO/RTO 和恢复演练。
- [ ] 能排查 PVC Pending、FailedMount 和存储延迟。
- [ ] 能结合 CDN 控制面说明权威状态与临时存储的边界。

## 18. 参考资料

- StatefulSets: https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/
- Persistent Volumes: https://kubernetes.io/docs/concepts/storage/persistent-volumes/
- Storage Classes: https://kubernetes.io/docs/concepts/storage/storage-classes/
- CSI: https://kubernetes-csi.github.io/docs/
- Volume Snapshots: https://kubernetes.io/docs/concepts/storage/volume-snapshots/
- Pod Disruption Budgets: https://kubernetes.io/docs/concepts/workloads/pods/disruptions/

---

**本课完成标准：** 能够为一个有状态 Go 服务选择合适的工作负载与存储模型，解释数据持久化、升级、备份恢复和故障排查的关键边界。
