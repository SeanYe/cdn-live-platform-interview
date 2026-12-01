# 第四十七课：Kubernetes 安全加固——Pod Security、RBAC、Secret 与供应链

> 本课目标：建立 Kubernetes 工作负载的纵深防御模型，理解身份认证与授权、Pod 安全上下文、Secret 管理、镜像供应链、准入控制和运行时隔离，并能为 Go 服务制定可执行的安全基线。

## 1. Kubernetes 安全边界

Kubernetes 安全不是单一的 RBAC 配置，而是多个边界共同作用：

1. 身份：谁在访问 Kubernetes API，工作负载以什么身份访问集群。
2. 授权：身份可以读取或修改哪些资源、作用域和操作。
3. 准入：对象创建或更新时是否满足组织策略。
4. 工作负载隔离：容器能访问哪些 Linux 能力、文件系统和宿主机资源。
5. 网络：Pod 可以与哪些服务通信。
6. 数据与密钥：敏感数据如何注入、访问、轮换和审计。
7. 供应链：镜像、依赖和构建产物是否可信。
8. 运行时：如何发现异常进程、权限提升和异常网络行为。

应按威胁模型确定控制措施，避免把“集群内网”误认为可信边界。

## 2. Kubernetes API 身份认证与授权

API Server 先认证请求身份，再通过授权机制判断是否允许操作。认证成功不代表授权成功。

常见身份来源：
- 用户身份：由集群集成的身份提供方或证书等机制认证。
- ServiceAccount：供 Pod 内工作负载访问 Kubernetes API。
- 外部自动化身份：通过受控的短期凭据或工作负载身份机制接入。

RBAC 核心对象：

| 对象 | 作用范围 | 用途 |
|---|---|---|
| Role | Namespace | 定义命名空间内权限 |
| ClusterRole | 集群级或可被复用 | 定义集群范围权限或可复用规则 |
| RoleBinding | Namespace | 将 Role/ClusterRole 绑定到主体 |
| ClusterRoleBinding | 集群 | 将 ClusterRole 绑定到主体 |

RBAC 规则由 apiGroups、resources、verbs 和可选 resourceNames 构成。遵循最小权限原则：
- 优先使用 Role + RoleBinding，而不是默认授予 ClusterRoleBinding。
- 避免通配符 `*`，尤其是对 secrets、pods/exec、roles、rolebindings 的权限。
- 将读取 Secret、创建 Pod、进入容器和修改 RBAC 视为高风险权限。
- 定期审计长期未使用的权限和绑定。

## 3. ServiceAccount 与 Go 工作负载身份

Pod 默认可能挂载 ServiceAccount Token。若应用不需要访问 Kubernetes API，应关闭自动挂载：

```yaml
spec:
  automountServiceAccountToken: false
```

若确实需要访问 API：
- 为应用创建专用 ServiceAccount。
- 仅绑定必要的 Role。
- 避免多个服务共享高权限身份。
- 优先使用短期、可轮换的 Token；现代 Kubernetes 可通过 TokenRequest 和投射卷提供有时效的 Token。
- 使用 audience 约束 Token 的目标受众。
- 不要把 Token 打入镜像、写入日志或复制到应用配置仓库。

Go 程序访问 Kubernetes API 时，应使用明确的身份和最小权限。客户端需要设置超时、处理 401/403、避免无限重试，并妥善关闭响应体。

## 4. Pod Security Standards 与安全上下文

Pod Security Standards 定义三种策略级别：

- Privileged：限制最少，适用于确有需要的系统级工作负载。
- Baseline：阻止已知的高风险配置。
- Restricted：更严格的安全基线，适合大多数普通应用逐步采用。

可通过 Pod Security Admission 在 Namespace 上设置 enforce、audit、warn 等策略模式。生产落地应先 audit/warn 观察存量工作负载，再逐步 enforce。

典型安全上下文：

```yaml
spec:
  securityContext:
    runAsNonRoot: true
    seccompProfile:
      type: RuntimeDefault
  containers:
    - name: app
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities:
          drop:
            - ALL
```

注意：
- 镜像必须支持非 root 用户运行。
- readOnlyRootFilesystem 启用后，确有写入需求的目录应显式挂载可写 Volume。
- capabilities 应按需添加，不应默认保留全部能力。
- seccomp 限制系统调用面，AppArmor/SELinux 可提供额外强制访问控制，是否可用取决于节点运行时与配置。
- privileged 容器、hostNetwork、hostPID、hostPath 和设备挂载都需要严格审查。

## 5. Linux 容器隔离与 Go 应用兼容性

容器不是完整虚拟机。容器进程仍共享宿主机内核，隔离依赖 Namespace、cgroups、Capabilities、seccomp 和 LSM 等机制。

Go 服务加固时需要验证：
- 非 root 用户是否能绑定所需端口、读取证书和写入临时目录。
- 是否真的需要 NET_RAW、SYS_ADMIN 等 Linux Capability。
- 是否依赖动态创建文件、写入工作目录或调用特定系统调用。
- 是否使用 cgo 或本地库，相关动态依赖是否纳入镜像扫描。
- 是否能在只读根文件系统和受限 seccomp 配置下正常启动。

不要为了让容器“跑起来”就直接改成 privileged 或 root。先定位具体权限或文件路径需求，再最小化授权。

## 6. Secret、配置与密钥轮换

Kubernetes Secret 是敏感数据对象，但不能把它等同于端到端加密的密钥管理系统。

需要注意：
- Secret 数据在 API 对象中以 Base64 表示，Base64 不是加密。
- 应启用并验证 etcd 静态加密，妥善管理加密密钥。
- 通过 RBAC 限制 Secret 的读取范围。
- 避免将 Secret 注入环境变量后被诊断输出、崩溃转储或子进程继承。
- 对高敏感凭据优先考虑外部 Secret Manager 与工作负载身份集成。
- 不要将密钥写入 Git、镜像层、Helm values 明文或 CI 日志。

轮换设计应包含：新密钥生成、双密钥过渡、应用加载新密钥、验证成功、撤销旧密钥，以及失败时的回滚策略。应用应支持安全重载或受控重启。

## 7. 镜像与软件供应链安全

镜像安全不仅是扫描 CVE，还包括来源、构建过程和发布完整性。

建议建立流水线：
1. 使用受信任的基础镜像，并固定到明确版本或 digest。
2. 多阶段构建，运行镜像只保留必要文件和证书。
3. 以非 root 用户运行，减少镜像内工具和包。
4. 扫描操作系统包与应用依赖漏洞。
5. 生成 SBOM，记录镜像内组件清单。
6. 对构建产物进行签名，并在部署准入阶段验证签名和来源。
7. 对高危漏洞设置风险接受、修复期限和例外审批流程。

标签可能被覆盖，digest 能标识不可变镜像内容。生产部署宜使用 digest 固定版本，并保留构建来源和发布记录。

## 8. Admission Control 与策略治理

准入控制发生在对象持久化之前，可用于执行组织安全策略。

常见机制：
- Pod Security Admission：执行 Pod Security Standards。
- Validating Admission Webhook：校验对象是否符合规则。
- Mutating Admission Webhook：对对象进行受控默认值注入或修改。
- ValidatingAdmissionPolicy：在支持的 Kubernetes 版本中使用 CEL 表达式实施验证策略。

适合实施的策略示例：
- 禁止 privileged 容器。
- 禁止 hostPath，或只允许明确的只读路径。
- 强制设置资源 requests/limits。
- 强制使用受信任 Registry 和镜像 digest。
- 要求非 root、禁止权限提升。
- 限制 hostNetwork、hostPID 和特权 Capability。
- 对生产 Namespace 要求安全标签与审计策略。

Webhook 必须考虑可用性、超时、证书轮换和故障策略。Fail-closed 能提高策略强制性，但 Webhook 故障也可能阻断发布；Fail-open 则可能放过不合规对象。应按风险分级设计。

## 9. 网络边界与服务间访问

NetworkPolicy 可约束 Pod 入站和出站流量，但前提是 CNI 实现支持并正确启用策略执行。

实践建议：
- 默认拒绝，再按业务依赖开放必要流量。
- 明确 DNS、监控、日志、数据库、Redis 和消息系统的访问规则。
- 对跨 Namespace 流量设置明确身份与端口边界。
- 不能只依赖 IP 白名单解决服务身份问题。
- 对跨集群或不可信网络的服务通信，结合 mTLS、证书身份和授权策略。

NetworkPolicy 主要解决网络可达性，不等价于应用层授权，也不能替代 API 的租户和资源级权限检查。

## 10. Go 服务中的凭据与安全实现

Go 应用侧需要落实：
- 配置和密钥分离，禁止把凭据写入错误消息和结构化日志。
- HTTP/gRPC 客户端验证服务端证书，禁止在生产中跳过 TLS 校验。
- 根据调用方身份和资源归属进行授权，不能只验证“已登录”。
- 对管理接口、调试端点和 pprof 设置独立访问控制。
- 解析外部输入时限制大小、深度、超时和资源消耗。
- 对外部 URL 请求实施 SSRF 防护，包括目标地址解析、重定向校验和内网地址限制。
- 使用固定依赖版本、自动化漏洞扫描和受控升级。

Kubernetes RBAC 控制的是 Kubernetes API 权限，不会自动为 Go HTTP API 提供业务授权。

## 11. 审计、检测与事件响应

安全日志应能回答：谁在何时对哪个资源执行了什么操作，结果如何。

建议：
- 启用 Kubernetes Audit Logging，并按风险配置审计级别。
- 重点关注 Secret 读取、RBAC 修改、Pod exec、特权 Pod 创建和准入策略变更。
- 将审计日志集中存储并设置访问控制和保留期限。
- 对异常身份、异常时间段和高风险操作建立告警。
- 运行时检测结合进程、文件、系统调用和网络行为。
- 预先准备凭据吊销、工作负载隔离、镜像回滚和证据保全流程。

检测规则应结合基线与业务场景，避免对正常发布和运维操作产生大量误报。

## 12. CDN 控制面案例：配置发布服务安全基线

针对管理边缘节点配置发布的 Go 控制面：

- API 服务使用独立 ServiceAccount，若不访问 Kubernetes API 则关闭 Token 自动挂载。
- Operator 或发布控制器仅获得管理目标 CRD、状态字段和必要关联资源的权限。
- 控制器不应拥有读取所有 Namespace Secret 或修改集群 RBAC 的权限。
- Web/API Pod 采用非 root、只读根文件系统、RuntimeDefault seccomp 和最小 Capability。
- 管理 API 的凭据通过 Secret Manager 或受控 Secret 分发，并支持轮换。
- 发布镜像固定 digest，生成 SBOM 并验证签名。
- 通过准入策略阻止特权容器和不受信任镜像。
- NetworkPolicy 仅允许访问 API Gateway、数据库、消息系统和必要监控端点。
- 审计配置变更、凭据读取、控制器权限变更和生产发布操作。

安全策略必须与可用性设计一起验证：密钥轮换不能导致全量发布中断，准入策略不能无意阻断紧急修复，网络隔离不能切断必要的 DNS、监控和控制面通信。

## 13. 常见误区

| 误区 | 正确认识 |
|---|---|
| Secret 是加密的 | Base64 只是编码；还需静态加密、访问控制和密钥治理 |
| Pod 在集群内就可信 | 应按身份、网络和资源边界实施最小权限 |
| 容器非 root 就足够安全 | 还需 Capability、seccomp、只读文件系统和宿主机边界 |
| RoleBinding 绑定 ClusterRole 就是集群权限 | RoleBinding 仍只在所在 Namespace 授权；ClusterRoleBinding 才是集群范围绑定 |
| NetworkPolicy 能替代业务授权 | 它控制网络流量，不替代 API 认证和资源级授权 |
| 镜像扫描通过就可信 | 还要验证来源、签名、SBOM 和构建流程 |
| Webhook 永远可用 | 需要超时、证书轮换、故障策略和回滚方案 |

## 14. 面试高频问题

### Q1：Kubernetes 认证和授权有什么区别？

认证回答请求主体是谁；授权判断主体能否对目标资源执行指定操作。认证通过不代表拥有访问权限。

### Q2：Role 与 ClusterRole、RoleBinding 与 ClusterRoleBinding 如何区分？

Role 定义 Namespace 级规则，ClusterRole 可定义集群级规则或复用规则。RoleBinding 在一个 Namespace 内绑定主体，即使引用 ClusterRole，授权范围仍受该 RoleBinding 的 Namespace 限制；ClusterRoleBinding 才将权限绑定到集群范围。

### Q3：为什么应用不需要访问 API 时应关闭 ServiceAccount Token 自动挂载？

减少凭据暴露面。若应用被攻陷，攻击者不能直接利用 Pod 内默认 Token 访问 Kubernetes API。

### Q4：Pod Security Standards 的 Restricted 级别意味着什么？

它是一组更严格的 Pod 安全配置要求，约束特权、用户身份、Capabilities、seccomp 等风险项。它不替代网络、身份、密钥和供应链治理。

### Q5：Secret 为什么不能直接视为安全的密钥库？

Secret 的 Base64 不是加密，且读取权限、etcd 静态加密、备份和日志暴露都需要额外治理。高敏感凭据应考虑外部密钥管理服务和短期身份凭据。

### Q6：如何限制容器逃逸后的影响范围？

使用非 root、drop capabilities、禁止权限提升、seccomp、AppArmor/SELinux、只读根文件系统、禁止不必要的 host namespace/hostPath，并保持宿主机内核和运行时更新。

### Q7：镜像供应链如何建立可信链？

固定基础镜像和依赖、构建隔离、漏洞扫描、SBOM、镜像签名、来源证明，并在部署准入阶段验证签名和来源。

### Q8：Admission Webhook 的 Fail-open 和 Fail-closed 如何选择？

Fail-closed 更严格，但 Webhook 故障会影响资源创建；Fail-open 提高可用性，但策略可能被绕过。按策略风险分级，并验证超时、证书和故障恢复。

### Q9：NetworkPolicy 与 mTLS 的边界是什么？

NetworkPolicy 控制网络层可达性；mTLS 提供通信双方的加密和身份认证。服务授权还需检查身份是否有权调用具体操作。

### Q10：Go 服务的 pprof 为什么需要保护？

pprof 可能暴露堆栈、内存对象、运行时状态和性能特征。应放在受控管理端口或内网，并使用独立认证授权，不应无保护地暴露公网。

## 15. 两分钟面试表达

Kubernetes 安全需要纵深防御，而不是只配置 RBAC。首先通过身份认证识别用户或 ServiceAccount，再用 Role、RoleBinding 等实现最小授权；其次通过 Pod Security Standards、安全上下文、非 root、Capability 收敛和 seccomp 限制容器权限；然后治理 Secret 的静态加密、访问控制和轮换；供应链侧使用镜像 digest、漏洞扫描、SBOM 和签名验证；准入控制负责在对象创建时执行策略，NetworkPolicy 与 mTLS 负责网络边界和服务身份。对 Go 服务，还要保护 Kubernetes Token、TLS 凭据、管理端点和 pprof，并把审计日志、运行时检测与事件响应纳入日常运维。

## 16. 自测清单

- [ ] 能区分认证、授权和准入控制。
- [ ] 能解释 Role/ClusterRole 与两种 Binding 的权限范围。
- [ ] 能为 Go 工作负载创建专用 ServiceAccount 和最小 RBAC。
- [ ] 能说明何时关闭 Token 自动挂载。
- [ ] 能配置非 root、只读根文件系统、drop capabilities 和 seccomp。
- [ ] 能解释 Pod Security Standards 三个级别。
- [ ] 能说明 Secret 的编码、加密、访问控制和轮换边界。
- [ ] 能描述镜像 digest、SBOM、签名和来源验证。
- [ ] 能权衡 Admission Webhook 的 Fail-open 与 Fail-closed。
- [ ] 能区分 NetworkPolicy、mTLS 与应用层授权。
- [ ] 能设计审计日志和高风险操作告警。
- [ ] 能为 CDN 控制面制定 Kubernetes 安全基线。

## 17. 参考资料

- Kubernetes Authentication: https://kubernetes.io/docs/reference/access-authn-authz/authentication/
- Kubernetes Authorization: https://kubernetes.io/docs/reference/access-authn-authz/authorization/
- RBAC: https://kubernetes.io/docs/reference/access-authn-authz/rbac/
- Service Accounts: https://kubernetes.io/docs/concepts/security/service-accounts/
- Pod Security Standards: https://kubernetes.io/docs/concepts/security/pod-security-standards/
- Security Context: https://kubernetes.io/docs/tasks/configure-pod-container/security-context/
- Secrets: https://kubernetes.io/docs/concepts/configuration/secret/
- Admission Control: https://kubernetes.io/docs/reference/access-authn-authz/admission-controllers/
- Network Policies: https://kubernetes.io/docs/concepts/services-networking/network-policies/
- Kubernetes Auditing: https://kubernetes.io/docs/tasks/debug/debug-cluster/audit/
- Go TLS: https://pkg.go.dev/crypto/tls
