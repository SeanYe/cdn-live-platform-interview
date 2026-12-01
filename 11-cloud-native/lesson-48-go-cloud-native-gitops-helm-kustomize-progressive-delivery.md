# 第四十八课：云原生持续交付——Helm、Kustomize、GitOps 与渐进式发布

> 本课目标：掌握 Kubernetes 应用交付从配置模板、环境差异管理到 GitOps 同步和渐进式发布的完整链路，理解 Helm、Kustomize、Argo CD、Flux 的职责边界，并能为 Go 服务设计可审计、可回滚、可验证的发布流程。

## 1. 从部署命令到声明式交付

手工执行 kubectl 命令可以完成一次部署，但难以回答：
- 当前集群运行的配置来自哪个版本？
- 谁在什么时间批准并发布了变更？
- 不同环境之间有哪些差异？
- 配置漂移如何发现和纠正？
- 发布失败如何自动停止或回滚？
- 如何证明线上运行的是经过测试和签名的镜像？

持续交付需要将应用制品、部署配置、审批、同步、验证和回滚串成可追溯流程。核心原则是：构建一次、制品不可变、环境配置可审计、发布状态可观测。

## 2. 应用制品与部署配置分离

建议区分两类内容：

**应用制品**
- Go 二进制及运行镜像。
- 镜像 digest、构建版本、Git commit。
- SBOM、签名和来源证明。
- 自动化测试与安全扫描结果。

**部署配置**
- Deployment、Service、ConfigMap 等 Kubernetes 对象。
- 副本数、资源 requests/limits、探针和滚动更新策略。
- 环境差异、域名、资源配额和策略。
- Secret 引用，而不是明文密钥。

同一镜像应提升到测试、预发和生产环境，不应在每个环境重新构建不同镜像。环境差异通过配置管理，而不是通过不可追踪的镜像分叉实现。

## 3. Helm：参数化应用包管理

Helm 将 Kubernetes 资源组织为 Chart，使用 values 为不同环境提供参数。

常见结构：

```text
my-service/
  Chart.yaml
  values.yaml
  values.schema.json
  templates/
    deployment.yaml
    service.yaml
    configmap.yaml
    _helpers.tpl
```

关键概念：
- Chart：应用部署模板与元数据。
- Release：一次安装或升级的实例。
- Values：模板参数。
- Template：渲染 Kubernetes 资源。
- Repository/OCI Registry：Chart 的分发位置。

常用命令：

```bash
helm lint ./my-service
helm template my-service ./my-service -f values-prod.yaml
helm upgrade --install my-service ./my-service \
  --namespace production --create-namespace \
  -f values-prod.yaml
helm history my-service -n production
helm rollback my-service 3 -n production
```

生产建议：
- values.yaml 放安全默认值，不放真实凭据。
- 为 values 建立 schema，限制类型、范围和必填字段。
- 对渲染结果执行 kubeconform、策略检查和差异审查。
- 固定 Chart 版本，避免生产直接依赖浮动版本。
- 注意 Helm hook、CRD 生命周期和资源所有权的特殊行为。

Helm 负责模板化和 Release 管理，不等同于完整的 GitOps 控制器，也不自动保证应用数据可以回滚。

## 4. Kustomize：基于 Patch 的环境差异管理

Kustomize 通过 base 与 overlays 管理不同环境的 Kubernetes YAML，不要求把资源改写为模板语言。

典型目录：

```text
deploy/
  base/
    kustomization.yaml
    deployment.yaml
    service.yaml
  overlays/
    staging/
      kustomization.yaml
      replicas-patch.yaml
    production/
      kustomization.yaml
      replicas-patch.yaml
```

常用命令：

```bash
kubectl kustomize deploy/overlays/staging
kubectl diff -k deploy/overlays/production
kubectl apply -k deploy/overlays/staging
```

适合场景：
- 基础资源在各环境高度一致。
- 环境差异主要是镜像、副本数、资源配置和少量 Patch。
- 希望保持原生 Kubernetes YAML 的可读性。

需要治理 Patch 的复杂度，避免 overlays 之间层层覆盖、最终配置难以理解。

## 5. Helm 与 Kustomize 如何选择

| 维度 | Helm | Kustomize |
|---|---|---|
| 核心机制 | Go template 风格的模板渲染与 Release | Base + Overlay + Patch |
| 参数表达 | Values、模板函数 | Patch、替换与资源组合 |
| 复用方式 | Chart 分发和依赖 | Base 目录复用 |
| 复杂应用打包 | 较强 | 更偏资源定制 |
| 原生 kubectl 集成 | 需 Helm CLI | kubectl 原生支持 |
| 主要风险 | 模板复杂、Values 过度参数化 | Patch 叠加导致差异难追踪 |

选择标准是团队维护成本和配置复杂度，而不是工具流行度。两者可以组合，但要明确谁负责生成最终清单，避免多层渲染产生难以调试的配置链。

## 6. GitOps 的核心模型

GitOps 将 Git 中声明的期望状态作为交付源，集群内控制器持续比较期望状态与实际状态，并协调差异。

基本循环：

1. 开发提交应用代码，CI 构建并测试镜像。
2. CI 推送不可变镜像，并获取 digest。
3. 自动化流程更新环境配置仓库中的镜像引用。
4. Pull Request 审查配置差异并完成审批。
5. GitOps Controller 监听或轮询仓库变更。
6. Controller 渲染并应用声明式资源。
7. 控制器持续比较实际状态与 Git 期望状态。
8. 通过健康状态、指标和发布验证决定是否晋级或回滚。

GitOps 关键属性：
- Declarative：描述目标状态，而非手工操作步骤。
- Versioned：期望状态纳入版本控制。
- Pulled：集群侧控制器主动拉取配置，减少 CI 持有集群高权限凭据的需求。
- Reconciled：持续协调漂移，而不是只执行一次部署命令。

GitOps 不意味着 Git 仓库中可以存放明文 Secret，也不意味着任何 Git 提交都应无审批地自动进入生产。

## 7. Argo CD 与 Flux 的职责

Argo CD 和 Flux 都是 Kubernetes GitOps 工具，负责将 Git 中声明的配置同步到集群。

常见能力：
- 监听 Git 仓库和分支/目录。
- 渲染 Helm Chart 或 Kustomize。
- 比较 Desired State 与 Live State。
- 展示 OutOfSync、Synced、Healthy 等状态。
- 执行同步、健康检查和漂移修复。
- 支持多环境、多集群和权限边界。

实践中应明确：
- GitOps Controller 的运行身份和 RBAC 权限。
- 哪些 Namespace/集群由哪个 Application 或 Kustomization 管理。
- 自动同步、手工审批和自动修复策略。
- 忽略差异规则的范围，避免掩盖真实漂移。
- CRD 与 Operator 的安装顺序和依赖关系。

不要把 Synced 等同于业务可用。资源已同步只说明声明式对象匹配，业务是否健康仍需探针、指标和端到端验证。

## 8. 配置漂移、同步冲突与所有权

常见漂移来源：
- 运维人员直接 kubectl edit。
- 控制器自动修改副本数或状态字段。
- 多个 GitOps Application 管理同一资源。
- Helm、Operator 和 GitOps 对同一对象重复拥有写入权。
- Admission Webhook 对对象进行默认值注入或修改。

治理方法：
- 每个资源明确唯一的期望状态管理者。
- 区分 Spec 与 Status，避免 Git 管理控制器生成的状态字段。
- 对 HPA 管理的 replicas 等字段明确所有权和差异策略。
- 直接修改生产资源应通过紧急变更流程，并及时回写 Git。
- 定期检查 OutOfSync 和被忽略差异，避免长期漂移。

## 9. 渐进式发布：金丝雀与流量分析

渐进式发布不是简单地把 Deployment 副本从 1 改为 2，而是控制新版本接收流量的比例，并基于指标逐步扩大。

典型阶段：
1. 新版本部署少量实例。
2. 通过 Readiness、启动检查和合成测试。
3. 将少量流量路由到新版本。
4. 比较新旧版本错误率、延迟、资源使用和业务指标。
5. 指标达标后逐步提高流量比例。
6. 任一关键指标越界则停止晋级并回滚流量。
7. 全量完成后观察稳定窗口。

流量切分可由 Ingress Controller、Gateway API 实现，也可由服务网格或渐进式交付控制器编排。具体能力取决于所用实现。

## 10. 蓝绿、滚动与金丝雀发布的比较

| 策略 | 工作方式 | 优点 | 风险与约束 |
|---|---|---|---|
| Rolling Update | 逐步替换旧 Pod | 原生、资源开销较低 | 新旧版本短暂共存，兼容性要求高 |
| Blue-Green | 两套环境切换入口 | 切换明确，回退较快 | 资源开销较大，状态迁移需谨慎 |
| Canary | 小比例流量先进入新版本 | 可用真实流量验证风险 | 指标归因、流量路由和自动分析更复杂 |
| Shadow/Mirror | 复制请求到新版本但不返回用户 | 验证兼容性和性能 | 可能产生重复写入副作用，必须隔离 |

镜像流量默认不应触发真实写操作。对支付、配置变更、消息投递等有副作用的请求，应使用只读模式、影子数据或专门隔离的测试后端。

## 11. 发布分析与自动回滚

发布分析应事先定义：
- 指标名称与数据来源。
- 基线版本和候选版本。
- 分析窗口与最小样本量。
- 错误率、延迟和业务指标阈值。
- 指标缺失时的处理策略。
- 暂停、终止、回滚和人工介入条件。

常见指标：
- HTTP 5xx 比例、请求成功率。
- p95/p99 延迟。
- CPU throttling、OOM、重启次数。
- 队列积压、消费延迟。
- 数据库连接数和错误率。
- CDN 配置下发成功率、ACK 延迟和节点覆盖率。

不能仅因短时间内没有错误就判定成功；需要足够样本和稳定观察窗口。指标缺失不应默认解释为健康。

## 12. Go 服务的发布兼容性

滚动发布和金丝雀会导致新旧版本并存。Go 服务需要考虑：
- API 请求和响应的向前/向后兼容。
- 数据库 Schema 的 Expand-and-Contract。
- 消息事件 Schema 的兼容演进。
- 配置字段新增、默认值和废弃策略。
- 缓存 Key 与序列化格式兼容。
- 后台任务是否可能被两个版本同时消费。
- 新版本是否能读取旧版本写入的数据。

安全的数据库迁移通常分阶段：先增加兼容字段或表结构，再发布同时兼容新旧 Schema 的代码，最后迁移数据并移除旧结构。不要将不可逆数据迁移与应用回滚假设混为一谈。

## 13. 回滚不等于恢复数据

应用版本回滚可以恢复旧镜像或旧配置，但不能自动撤销：
- 已提交的数据库数据变更。
- 已发送的外部消息或通知。
- 已下发到边缘节点并生效的配置。
- 已执行的不可逆任务。
- 已轮换并撤销的凭据。

因此发布设计必须区分：
- 代码回滚：恢复旧制品。
- 配置回滚：恢复旧声明式配置。
- 流量回滚：将请求切回稳定版本。
- 数据补偿：通过反向迁移或业务补偿恢复语义。
- 外部状态对账：确认下游系统和边缘节点达到目标状态。

## 14. CDN 控制面案例：配置发布服务的 GitOps

假设 Go 控制面负责管理配置发布服务及其 Worker：

- CI 构建 Go 镜像，执行单元、集成、竞态和安全扫描。
- 镜像以 digest 固定，生成 SBOM 和签名。
- 配置仓库通过 PR 更新镜像 digest、资源配额和发布参数。
- GitOps Controller 同步控制面 Deployment、Service、ConfigMap 等对象。
- Worker 以有界并发消费配置发布任务，副本扩缩容受下游预算约束。
- 发布时先让少量控制面实例承接请求，观察错误率和任务处理延迟。
- 配置下发成功率、边缘 ACK 延迟和节点覆盖率作为业务验证指标。
- 失败时先停止流量晋级，再回滚应用/配置，并对已下发的边缘状态执行独立对账。

GitOps 管理的是控制面基础设施和应用期望状态；边缘配置本身的版本一致性、乱序事件处理和回源并发治理仍属于独立的数据面一致性设计，不应由 GitOps 自动替代。

## 15. 发布流水线质量门禁

建议按阶段设置门禁：

| 阶段 | 检查内容 | 失败处理 |
|---|---|---|
| Code | gofmt、go vet、单元测试、race | 阻断构建 |
| Build | 可复现构建、镜像生成 | 阻断制品发布 |
| Security | 依赖扫描、镜像扫描、SBOM、签名 | 阻断或走审批例外 |
| Manifest | Helm lint/template、Kustomize build、Schema 校验 | 阻断配置合并 |
| Policy | RBAC、Pod Security、资源配额、镜像来源 | 阻断部署 |
| Deploy | 同步状态、Pod Ready、启动检查 | 暂停晋级 |
| Verify | SLI、业务指标、合成测试 | 停止或回滚 |
| Audit | commit、制品 digest、审批、发布结果 | 保留审计记录 |

## 16. 面试高频问题

### Q1：GitOps 与传统 CI/CD 有什么区别？

传统流水线常由 CI 直接调用集群 API 执行部署；GitOps 将期望状态放在版本控制中，由集群内控制器持续拉取并协调。GitOps 强调可审计、声明式和持续纠偏，但仍需要 CI 构建制品与质量门禁。

### Q2：Helm 与 Kustomize 如何选择？

Helm 更适合参数化打包、Chart 分发和 Release 管理；Kustomize 更适合以原生 YAML 为基础，通过 Base/Overlay 管理环境差异。按模板复杂度、复用方式和团队维护能力选择。

### Q3：GitOps Controller 显示 Synced，是否代表业务可用？

不代表。Synced 说明期望资源与实际资源同步；还需检查 Pod Ready、业务指标、端到端请求和依赖服务。

### Q4：如何处理生产配置漂移？

明确资源唯一所有者，通过 Git PR 管理变更，持续检测 OutOfSync。紧急手工操作要有审批、审计和事后回写机制。

### Q5：金丝雀发布如何决定是否晋级？

预先定义候选版本与基线的错误率、延迟、资源和业务指标阈值，确保样本量和观察窗口充分；指标越界或数据缺失时暂停或终止晋级。

### Q6：蓝绿发布一定能快速回滚吗？

流量入口切换通常较快，但数据库 Schema、消息、外部副作用和持久数据未必能回滚。必须提前设计兼容迁移和补偿策略。

### Q7：为什么镜像流量不能直接复制所有请求？

请求可能产生写入、扣费、发消息或配置变更等副作用。Shadow 环境必须隔离写操作或使用只读处理。

### Q8：如何保证测试、预发和生产运行同一制品？

CI 构建一次并生成不可变镜像 digest，各环境只改变部署配置并引用同一 digest，同时保留制品来源和审批记录。

### Q9：HPA 管理的副本数与 GitOps 配置冲突怎么办？

明确 replicas 字段所有权，避免 GitOps 持续把 HPA 调整值覆盖回静态配置；使用工具支持的忽略差异或字段管理策略，并验证不会掩盖其他漂移。

### Q10：发布回滚为什么不能只回退 Git commit？

回退声明式配置不一定撤销数据库数据、已发送消息、外部调用和边缘节点状态。需要分别处理代码、配置、流量、数据补偿和外部状态对账。

## 17. 两分钟面试表达

我会把持续交付拆成制品和期望状态两条链路。CI 负责 Go 代码测试、构建不可变镜像、漏洞扫描、生成 SBOM 和签名；部署配置通过 Helm 或 Kustomize 管理环境差异，并进入 Git 审查流程。GitOps Controller 从仓库拉取配置，持续协调集群实际状态与期望状态。发布策略上，根据风险选择滚动、蓝绿或金丝雀，并使用错误率、延迟、资源和业务指标判断是否晋级。特别要注意新旧版本共存时的 API、数据库和消息兼容；回滚镜像不等于撤销数据和外部副作用。对 CDN 控制面，还要用边缘 ACK、配置覆盖率和下发延迟验证业务结果，而不能只看 Kubernetes 对象是否 Synced。

## 18. 自测清单

- [ ] 能区分应用制品与部署配置。
- [ ] 能使用 Helm Chart、Values 和 Release 管理部署。
- [ ] 能解释 Kustomize Base/Overlay 的组织方式。
- [ ] 能根据场景选择 Helm 或 Kustomize。
- [ ] 能说明 GitOps 的声明式、版本化、Pull 和 Reconcile 特征。
- [ ] 能解释 Argo CD/Flux 的同步与健康状态边界。
- [ ] 能识别配置漂移和资源所有权冲突。
- [ ] 能比较滚动、蓝绿、金丝雀和镜像流量。
- [ ] 能设计发布分析指标、样本量和观察窗口。
- [ ] 能说明应用回滚与数据补偿的区别。
- [ ] 能为 Go 服务建立发布质量门禁。
- [ ] 能设计 CDN 控制面的 GitOps 与业务验证闭环。

## 19. 参考资料

- Helm Docs: https://helm.sh/docs/
- Kustomize: https://kubectl.docs.kubernetes.io/references/kustomize/
- Kubernetes Declarative Management: https://kubernetes.io/docs/tasks/manage-kubernetes-objects/declarative-config/
- Argo CD: https://argo-cd.readthedocs.io/
- Flux: https://fluxcd.io/flux/
- Argo Rollouts: https://argo-rollouts.readthedocs.io/
- Kubernetes Deployment: https://kubernetes.io/docs/concepts/workloads/controllers/deployment/
- Kubernetes API Compatibility: https://kubernetes.io/docs/reference/using-api/deprecation-policy/
