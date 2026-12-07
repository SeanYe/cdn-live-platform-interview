# 第一百一十九课：DNSSEC 生产运维、密钥生命周期与信任链治理

> **课程定位：**面向资深 DNS / CDN / Go 后端与平台工程研发。聚焦权威 DNSSEC 签名系统的生产运行：KSK/ZSK 生命周期、DS 父子区协同、信任锚更新、签名流水线、HSM 与密钥托管、多供应商签名、故障诊断和演练。
>
> **与已有课程的边界：**
> - 第 98 课解决权威 DNS 报文、UDP/TCP、EDNS、Zone/SOA、快照发布和查询热路径。本课不重复 DNS 协议服务实现，重点是 DNSSEC 控制面、签名系统及信任链生命周期。
> - 第 99 课处理客户端、递归与权威缓存层次。本课只分析密钥轮换涉及的 DNSKEY、DS、RRSIG 缓存时间，不展开一般缓存体系。
> - 第 107 课的 RPKI/ROV 是 BGP 路由起源授权；与 DNSSEC 的 DNSKEY/DS 信任链是两套完全不同的安全机制。
> - 第 119 课讨论单 Zone、单/多签名服务商的 DNSSEC 运维，不把它扩展成完整密码学算法课程。
>
> **核心原则：**DNSSEC 密钥轮换不是简单替换一份 DNSKEY。必须同时考虑父区 DS、子区 DNSKEY、RRSIG、递归缓存、签名流水线、注册局/注册商处理延迟和验证器信任状态。只要链条任一环节不一致，用户侧就可能看到验证失败。

## 1. DNSSEC 运维的真正边界：签名正确不等于信任链连续

DNSSEC 对 DNS RRset 提供数据来源认证与完整性验证，并通过父子区之间的 DS/DNSKEY 关系建立信任链。它不加密 DNS 查询，也不保证 DNS 服务本身可用，更不能替代对注册商、DNS 托管账户和密钥操作流程的权限保护。

生产问题通常不是某条 RRSIG 计算错误，而是多个管理域之间的时序与状态不一致：

- 子区已经切换 KSK，但父区 DS 仍指向旧密钥。
- 父区 DS 已经更新，但权威节点仍在提供不包含新 DNSKEY 的旧快照。
- 新 ZSK 已经开始签名，部分二级权威或递归缓存仍只持有旧 DNSKEY RRset。
- RRSIG 已经过期，签名任务却仍显示“成功”。
- DNSKEY RRset 可以验证，但某些普通 RRset 缺少签名或使用了不兼容算法。
- 注册商已受理 DS 变更，但注册局尚未发布，控制面把“工单成功”误当成“父区生效”。
- 多家 DNS Provider 各自签名，但没有把其他 Provider 的活动 ZSK 纳入各自发布的 DNSKEY RRset。
- KSK 私钥被误认为可以从数据库备份恢复；实际 HSM、密钥份额、审批和灾备流程并未演练。

必须区分以下四类状态：

| 状态域 | 主要对象 | 核心问题 |
|---|---|---|
| Key Lifecycle | KSK、ZSK、CSK、密钥材料 | 密钥是否已生成、发布、激活、退役和销毁 |
| Zone Signing | DNSKEY、RRSIG、NSEC/NSEC3 | 当前 Zone 数据是否完整签名且签名有效 |
| Parent Delegation | DS、CDS、CDNSKEY、注册商/注册局 | 父区是否发布了与子区密钥一致的 DS |
| Resolver Trust | Trust Anchor、RFC 5011 状态、缓存 | 验证器是否拥有正确的信任锚及可验证数据 |

**不要将这四类状态合并成一个 DNSSEC Enabled 布尔值。** 一个 Zone 可以显示已启用 DNSSEC，但当前父区 DS 与子区 DNSKEY 不匹配；也可能签名数据正确，但递归验证器仍缺少必要信任锚。

## 2. 信任链数据模型：从 Trust Anchor 到业务 RRset

### 2.1 记录与签名关系

DNSSEC 运行中最重要的记录：

| 记录 | 作用 | 运维关注点 |
|---|---|---|
| DNSKEY | 发布 Zone 的公钥 | Key Tag、Algorithm、Flags、Protocol、Public Key |
| DS | 在父区引用子区 DNSKEY 的摘要 | Key Tag、Algorithm、Digest Type、Digest |
| RRSIG | 对 RRset 进行数字签名 | Inception、Expiration、Algorithm、Key Tag、Signer Name |
| NSEC | 证明名称或类型不存在 | 链接关系、签名、Zone 更新与枚举暴露 |
| NSEC3 | 哈希名称空间中的否定证明 | Salt、Iterations、Opt-Out 与签名成本 |
| CDS | 子区发布的 DS 更新信号 | 父区是否支持、验证与审批策略 |
| CDNSKEY | 子区发布的 DNSKEY 更新信号 | 父区计算 DS、验证与同步策略 |

信任链的典型结构：

~~~text
Configured Root Trust Anchor
          |
          v
Root DNSKEY RRset
  - authenticated by Root KSK
          |
          v
Root Zone DS for TLD
  - signed by Root ZSK
          |
          v
TLD DNSKEY RRset
  - authenticated through DS -> DNSKEY
          |
          v
TLD DS for child zone
  - signed by TLD ZSK
          |
          v
Child DNSKEY RRset
  - authenticated through child DS -> DNSKEY
          |
          v
Child A / AAAA / CNAME / TXT / ...
  - authenticated by RRSIG
~~~

具体验证涉及父区 DS RRset 的签名、子区 DNSKEY RRset 的签名以及下一级 RRset 的签名。父区中的 DS 是对子区 DNSKEY 的摘要引用，而不是子区直接拿自己的 DNSKEY 给自己建立初始信任。

### 2.2 KSK、ZSK 与 CSK

常见角色划分：

- **KSK（Key Signing Key）：**通常负责签署 DNSKEY RRset，并作为 Secure Entry Point，供父区 DS 或本地 Trust Anchor 建立信任。
- **ZSK（Zone Signing Key）：**通常负责签署 Zone 中的普通 RRset，如 A、AAAA、MX、TXT、SOA、NS 及否定证明数据。
- **CSK（Combined Signing Key）：**同一密钥同时承担 KSK 与 ZSK 角色，减少密钥数量和协调复杂度，但会扩大单个密钥泄露或不可用时的影响范围。

KSK/ZSK 是运维角色分离，不意味着协议强制所有 Zone 必须使用两把独立密钥。选择分离密钥还是 CSK，应结合签名服务商架构、HSM 能力、父区协调成本、恢复时间和密钥权限边界。

### 2.3 DNSKEY 的 Flags 与概念边界

DNSKEY 中的 Zone Key、SEP（Secure Entry Point）等标志有各自定义。常见运维约定是 KSK 带 SEP 标志，ZSK 不带；但不能只看 Flags 就判断一把密钥当前是否正在用于签名。还需检查：

- 当前 DNSKEY RRset 是否发布该公钥。
- 是否存在对应 DS 或本地信任锚。
- DNSKEY RRset 的 RRSIG 是否由预期 KSK/CSK 签署。
- 普通 RRset 的 RRSIG 是否使用预期 ZSK/CSK。
- 密钥是否处于可用、启用、退役或撤销状态。

不要把 KSK 的 DS 摘要与 DNSKEY 的 Algorithm 混为一谈。DS Digest Type 是用于计算 DS 摘要的算法标识；DNSKEY Algorithm 是签名算法标识，两者属于不同字段。

### 2.4 根区 KSK 与普通子区 KSK 不同

根区 KSK 是递归验证器配置的根 Trust Anchor，根没有一个更高的 DNS 父区为它发布 DS。普通委派 Zone 的 KSK 则通过父区 DS 建立信任链。

因此：
- 根 KSK 轮换要考虑递归验证器 Trust Anchor 配置与 RFC 5011 更新。
- 普通子区 KSK 轮换要考虑父区 DS、注册商/注册局、子区 DNSKEY 与缓存时间。
- 不能将根 KSK 的更新流程原样复制给所有普通 Zone。
- 也不能将普通 Zone 的 DS 更新流程用于根 Trust Anchor 管理。

## 3. DNSSEC 生产架构：Key Custody、Signer 与 Zone Publisher 分离

建议将密钥控制、签名执行、区域数据发布和状态观测分开：

~~~text
                    DNSSEC Control Plane
                             |
          +------------------+------------------+
          |                  |                  |
    Key Inventory       KASP Policy        Parent DS Workflow
          |                  |                  |
          v                  v                  v
    HSM / KMS /         Rollover Plan      Registrar / Registry
    Key Ceremony             |
          |                  |
          +---------> Signer Fleet <---------+
                         |
                         v
               Signed Zone Artifact
                         |
             Verify / Hash / Serial Check
                         |
                         v
                 Zone Publisher
                         |
             +-----------+-----------+
             |           |           |
          Auth NS 1   Auth NS 2    Auth NS N
             |           |           |
             +-----------+-----------+
                         |
               DNSSEC Observability
                         |
               Validator Probes / RUM
~~~

### 3.1 Key Custody 与 Signer 的职责边界

- Key Custody 管理密钥创建、授权、生命周期、HSM 访问、密钥份额和审计。
- Signer 根据受控 KASP Policy 使用指定密钥签署 RRset，不应拥有任意创建/导出私钥的权限。
- Zone Publisher 只发布通过签名和完整性验证的产物，不应直接操作私钥。
- Parent Workflow 管理 DS/CDS/CDNSKEY 与注册商/注册局的状态同步。
- Validator Probe 从真实验证器视角检查信任链，而不是只检查内部签名作业日志。

建议将私钥操作与 Zone 数据管理权限分离。即使签名服务可以调用 HSM，也不意味着普通业务服务、运营控制台和日志系统可以读取私钥明文。

### 3.2 HSM、KMS 与密钥托管

生产密钥保护应至少有以下控制：

- 私钥生成在受控密码边界内完成，尽可能避免明文私钥离开 HSM。
- 签名操作通过授权接口完成，密钥权限与具体 Zone、用途、算法和环境绑定。
- KSK 的激活、导出策略、销毁和紧急撤销有更严格的双人审批或 M-of-N 授权。
- HSM 管理员、DNS 运维、应用开发、审计人员角色隔离。
- HSM 集群故障、主备切换、设备替换、密钥份额丢失和灾备恢复均有演练。
- 备份策略必须明确保护的是可恢复的密钥材料、HSM 备份对象还是密钥份额；不能把“数据库已备份”当作密钥可恢复证明。
- 所有密钥管理事件记录 actor、request ID、approval ID、key ID、HSM device、operation、time 和结果。
- 任何私钥、PIN、恢复份额和明文秘密不得进入日志、工单、代码仓库或普通配置中心。

HSM 可以降低私钥泄露风险，但不能防止已授权服务被滥用、错误 Zone 被签名、错误公钥被发布或错误 RRSIG 被分发。密钥保护和签名正确性是两个不同控制目标。

## 4. KASP：将密钥策略从脚本提升为可审计策略对象

Key and Signing Policy（KASP）应是版本化、可验证、可回放的配置对象，而不是散落在 Cron、Shell、Signer 配置和工单中的一组时间参数。

建议包含：

| 字段 | 示例语义 |
|---|---|
| zone_id | Zone 的稳定 ID |
| signing_profile | KSK/ZSK 分离或 CSK |
| dnskey_algorithm | DNSKEY 签名算法 |
| ds_digest_types | 父区 DS 摘要策略 |
| key_storage_profile | HSM 集群、分区与授权组 |
| ksk_lifetime | KSK 预期使用周期 |
| zsk_lifetime | ZSK 预期使用周期 |
| prepublish_interval | 新公钥预发布等待时间 |
| signature_validity | RRSIG 有效期 |
| signature_refresh | RRSIG 提前重新签名时间 |
| propagation_budget | 权威同步与传播预算 |
| parent_registration_budget | 注册商/注册局变更预算 |
| emergency_standby | 是否维护 Standby Key |
| nsec_mode | NSEC / NSEC3 参数与边界 |
| approval_policy | 操作审批与职责分离要求 |
| policy_version | KASP 版本 |

策略还应约束参数关系。例如，签名有效期、重新签名提前量、时钟偏差、发布延迟、权威同步和 TTL 必须共同满足安全窗口。不能只配置一个 key lifetime，然后期望签名系统自动推导出所有安全时序。

### 4.1 KASP 的验证规则

- KSK/ZSK/CSK 的用途与 DNSKEY Flags 对应。
- 算法必须处于组织允许且目标验证器可支持的范围。
- DS Digest Type 与注册局/注册商能力匹配，并遵循当前安全政策。
- 密钥长度、算法、签名时间窗口和 TTL 参数符合策略。
- KSK 轮换必须包含父区 DS 状态检查。
- ZSK 轮换必须覆盖全部活动签名节点和 DNSKEY 快照。
- 退役密钥仍需保留至缓存与签名有效期约束满足。
- HSM key handle、Zone、用途和环境不允许错配。
- 自动签名和自动发布不应绕过人工授权、影子检查或紧急变更策略。

## 5. 密钥生命周期状态机：不要将“已创建”当成“可安全切换”

建议对每把密钥使用显式状态机：

~~~text
GENERATED
    |
    v
STAGED
    |
    v
PUBLISHED
    |
    v
READY
    |
    v
ACTIVE
    |
    v
RETIRING
    |
    v
DEAD
    |
    v
REMOVED
    |
    v
DESTROYED
~~~

状态含义：

| 状态 | 意义 | 转换条件 |
|---|---|---|
| GENERATED | 密钥已生成 | HSM/KMS 记录与审计事件完整 |
| STAGED | 公钥与密钥元数据已准备 | 算法、用途、Key Tag、权限和 KASP 校验通过 |
| PUBLISHED | 公钥/关联数据已发布 | 权威节点和父区数据达到发布要求 |
| READY | 满足当前方法的缓存与传播前提 | 观测/时间门槛满足，不只依赖 Sleep |
| ACTIVE | 开始用于签名或验证 | DNSKEY、DS、RRSIG 的链路状态符合要求 |
| RETIRING | 已停止新签名/新使用 | 所有新数据不再依赖旧密钥 |
| DEAD | 没有缓存或有效签名再依赖旧密钥 | TTL、传播、RRSIG 过期等条件满足 |
| REMOVED | 公钥与关联数据已从相应 RRset 清除 | 权威和父区状态均确认 |
| DESTROYED | 私钥材料按策略销毁 | 保留审计证据，完成销毁审批 |

另需单独建模异常状态：

- COMPROMISED：密钥疑似或确认泄露。
- BLOCKED：前置条件失败，禁止继续。
- UNKNOWN：外部发布/签名/父区状态不可确认。
- RECOVERY：正在执行受控恢复或紧急替换。

**状态机必须是带外部证据的条件转换。** 例如 Parent DS 更新不能因为 API 返回 HTTP 200 就直接转成 ACTIVE；需要查询权威父区、验证 DS RRset，并留存快照和观察时间。

## 6. KSK 轮换：父区 DS 与子区 DNSKEY 必须连续匹配

KSK 轮换的主要难点是父区与子区由不同组织或不同控制系统管理。父区 DS 记录有 TTL，注册局发布有处理延迟，子区 DNSKEY RRset 也会被递归解析器缓存。

### 6.1 三种常见 KSK rollover 方法

常见方法的细节与时间关系见 RFC 7583。

| 方法 | 基本顺序 | 优点 | 代价/风险 |
|---|---|---|---|
| Double-KSK | 先发布新 DNSKEY，等待其进入缓存；再切换父区 DS；等待旧 DS 缓存消失后移除旧 Key | 阶段边界清楚 | 往往需要分步协调父区；总时长较长 |
| Double-DS | 先在父区同时发布新旧 DS；等待新 DS 传播后切换子区使用新 Key；之后等待再移除旧 DS | 父子区有重叠信任窗口 | 依赖父区支持多个 DS，并严格安排 TTL |
| Double-RRset | 新 DNSKEY 与 DS 在对应区域同时发布，等待旧缓存到期后移除旧数据 | 轮换窗口可较短 | 两侧协调要求高，DNSKEY/DS RRset 暂时增大 |

这些方法不是可以随意互换的几条 Shell 命令。应根据父区支持能力、DS 提交方式、TTL、注册局处理时间、权威传播延迟和验证器缓存状态选择。

### 6.2 轮换时间不能只靠固定 Sleep

至少需要纳入：

- Child Zone DNSKEY RRset TTL。
- Parent Zone DS RRset TTL。
- 父区和子区的发布/复制延迟。
- 注册商与注册局的工单/自动化处理延迟。
- 权威节点版本收敛时间。
- 签名器重新签名和快照发布耗时。
- 递归缓存与验证器刷新行为。
- 监测采样间隔与连续成功次数。

RFC 7583 用发布、准备、激活、退役、Dead、Remove 等状态描述轮换，并给出 TTL 和传播延迟的组合关系。实际系统应以权威 DNS 观察到的 DS/DNSKEY 变化为状态证据，而不是用“提交后固定等 30 分钟”代替确认。

Double-DS 的核心时间预算可概括为：

~~~text
Parent DS publication interval
    = parent propagation delay + DS TTL

Child DNSKEY publication interval
    = child propagation delay + DNSKEY TTL

Retire old key only after:
    relevant old cached references have expired
    AND new DS / DNSKEY chain is continuously valid
~~~

这里的表达是工程约束摘要，不替代 RFC 7583 的完整方法时序方程。实际时间窗需要使用真实 TTL、传播延迟及父区操作时延计算。

### 6.3 安全切换的验证步骤

一次普通 KSK 轮换至少应完成：

1. 确认当前 Zone、当前 DNSKEY、当前 DS 和签名链都健康。
2. 生成新 KSK，验证 HSM key handle 与公钥元数据。
3. 将新 DNSKEY 加入候选 Zone，使用旧 KSK（及按方法要求的新 KSK）签署 DNSKEY RRset。
4. 发布新快照，验证所有权威节点都包含预期 DNSKEY。
5. 按选定方法提交/更新父区 DS，确认实际父区权威答案。
6. 通过多个独立验证器观察 DS 到 DNSKEY 的链路连续有效。
7. 确认新 KSK 可以验证 DNSKEY RRset，完成签名切换。
8. 停止旧 KSK 的新签名使用，保留旧数据直到缓存和签名窗口安全结束。
9. 确认旧 DS、旧 DNSKEY 和旧 RRSIG 不再被依赖后，才允许移除旧密钥。
10. 更新 Key Inventory、KASP 状态、审计记录和灾备材料。

任何一步发生 Unknown，都应暂停后续不可逆操作。特别是 DS 已更新但子区未切换、或子区已切换但父区没有新 DS 的状态，不能通过简单回滚文件消除。

## 7. ZSK 轮换：重点管理 DNSKEY 缓存和旧 RRSIG 生命周期

ZSK 轮换通常不需要修改父区 DS，因为 DS 指向 KSK/SEP，而不是普通 ZSK。但验证器仍需同时获得正确的 DNSKEY RRset 和由相应 ZSK 创建的 RRSIG。

### 7.1 Pre-Publication 方法

常见流程：

1. 将新 ZSK 公钥加入 DNSKEY RRset。
2. 继续用旧 ZSK 签署普通 Zone RRset。
3. 等待 DNSKEY RRset 的旧缓存基本过期并完成权威节点传播。
4. 使用新 ZSK 开始签署普通 RRset。
5. 保留旧 DNSKEY，直到旧签名和缓存不再依赖它。
6. 满足 retire interval 后，移除旧 DNSKEY。

该方法的核心是先让新公钥可见，再让新签名出现，避免验证器看到新 RRSIG 时还只能使用旧 DNSKEY RRset。

RFC 7583 对 ZSK Pre-Publication 轮换给出旧密钥保留时间的计算关系，概念上包括：
- 完成全 Zone 重签所需时间（Dsgn）。
- 签名数据在权威层级传播所需时间（Dprp）。
- 旧 RRSIG 可能仍被缓存的有效 TTL（TTLsig）。

示意：

~~~text
Iret = Dsgn + Dprp + TTLsig
~~~

这不是可直接硬编码的固定值。若实际签名分批、Zone 数据持续更新、各权威节点发布延迟不同，必须使用完整作业观测来证明旧签名已退出。

### 7.2 ZSK 轮换常见故障

- 新 ZSK 已开始签名，但新 DNSKEY 尚未在全部权威节点可见。
- DNSKEY RRset 自身的 RRSIG 未由正确 KSK/CSK 签署。
- 部分 Zone 数据仍由旧 ZSK 签名，旧 Key 被过早删除。
- 旧 RRSIG 还在递归缓存，但 DNSKEY RRset 已移除旧公钥。
- 签名器和二级权威节点使用不同 KASP 版本。
- 密钥状态显示 ACTIVE，但只有一部分权威节点已经加载新 Key。

### 7.3 ZSK 轮换完成条件

不能只检查“Signer Job Success”。至少还要检查：
- DNSKEY RRset 包含新旧 Key 的预期集合。
- 普通 RRset 已按计划使用新 ZSK 签名。
- 权威节点签名版本和 SOA Serial 一致或符合已定义同步策略。
- RRSIG Inception/Expiration 在有效窗口内。
- 使用旧 ZSK 的签名不再被权威数据发布或缓存策略依赖。
- 删除旧 DNSKEY 后，真实验证器仍能完成校验。

## 8. CDS / CDNSKEY 与父区协同：把 DS 更新变成可核验工作流

### 8.1 RFC 7344 / RFC 8078 的用途

CDS 与 CDNSKEY 用于让子区向父区表达 DS 记录的同步意图。典型用途包括：
- 已安全委派 Zone 的 KSK 轮换。
- 新增/修改父区 DS。
- 通过约定的流程请求父区删除 DS、关闭 DNSSEC。

父区或 Parental Agent（注册局、注册商或受授权实体）必须有自己的接受策略。发布 CDS/CDNSKEY 不等于父区一定会自动执行，也不代表父区已经生效。

对于已存在可信链的更新，父区可以依赖现有 DNSSEC 信任链验证子区的 CDS/CDNSKEY。对于初始 DNSSEC Bootstrapping，子区尚无可信 DS 链，不能仅凭未经认证的 CDS/CDNSKEY 建立信任。

### 8.2 RFC 9615：初始 DS enrollment 的认证引导

RFC 9615 于 2024 年发布，更新 RFC 7344 与 RFC 8078，为初始 DNSSEC 委派建立提供了经认证的带内信号机制。它允许 DNS Operator 在具有可信 DNSSEC 链的 Signaling Zone 中发布与子区相关的 CDS/CDNSKEY 信号，父区 Parental Agent 验证这些信号后，再核验子区权威服务器上实际发布的 CDS/CDNSKEY。

工程上必须区分：

- **已有安全委派后的 KSK 轮换：**可以依赖现有父子信任链验证 CDS/CDNSKEY。
- **首次启用 DNSSEC：**没有既有 DS 信任链，需要 RFC 9615 的认证引导或经过明确风险评估的其他可信带外流程。
- **删除 DS / 返回 Insecure：**这是终止信任关系的高风险操作，不能与普通 KSK 更新混在同一个自动流程中。

RFC 9615 对初始 DS enrollment 的认证方案优先于 RFC 8078 中较弱的初始化接受方法。它也有适用条件和限制，例如某些仅使用域内 Nameserver 的场景不能直接套用。

### 8.3 Parent Agent 的状态机

建议将父区更新拆为：

~~~text
REQUESTED
    |
    v
AUTHENTICATING
    |
    v
CHILD_DATA_VERIFIED
    |
    v
PARENT_CHANGE_SUBMITTED
    |
    v
REGISTRY_ACCEPTED
    |
    v
PARENT_AUTHORITATIVE_CONFIRMED
    |
    v
VALIDATOR_CONFIRMED
    |
    v
COMPLETED
~~~

任何“提交成功”“注册商接口返回成功”都不能代替 Parent Authoritative Confirmed。必须通过父区权威服务器实际读取 DS RRset，并与预期 Key Tag、Algorithm、Digest Type、Digest 比较；然后再由独立验证器验证完整信任链。

### 8.4 DS 不一致的典型故障

- DS Digest 由错误 DNSKEY 计算。
- Key Tag 正确但 Digest Type 或 Digest 不一致。
- 注册商操作的是相似域名或错误 Zone。
- 父区多条 DS 记录更新时，只删除了新旧集合中的一部分。
- 新 DS 已发布，但子区 DNSKEY 未同步。
- 父区 DS TTL 尚未过期，部分递归解析器仍使用旧 RRset。
- DNS Operator 已删除旧 Key，但父区仍保留旧 DS。
- DNSSEC 关闭操作过早删除所有 DS，导致子区和父区状态不一致。

## 9. Root Trust Anchor 更新：RFC 5011、RFC 9718 与当前 KSK 轮换

### 9.1 RFC 5011 的自动信任锚更新

RFC 5011 描述了通过当前已信任的 DNSKEY 观察和确认新 DNSKEY，从而自动更新 Trust Anchor 的机制。它不等同于普通子区 KSK 的 DS rollover。

RFC 5011 关键参数包括：
- Add Hold-Down Time：30 天，或首次包含新 Key 的 Trust Point DNSKEY RRset 原始 TTL 到期时间，两者取较大值。
- 在 Add Hold-Down 过程中，Resolver 必须至少两次看到包含新 Key、且由当前信任锚验证成功的 DNSKEY RRset；新 Key 还必须持续满足 Hold-Down 观察条件，不能只凭一次查询或单次抓包认定已受信任。
- REVOKE 标志用于通知支持该机制的 Resolver 撤销既有 Trust Anchor。
- Remove Hold-Down Time：30 天。

重要工程含义：
- 自动更新有观察期，并不是新 Key 第一次出现就立刻被信任。
- Resolver 必须持续执行符合规范的 DNSKEY 验证与状态记录。
- 软件升级、手工 Trust Anchor 配置、持久化状态丢失和 Resolver 版本差异都会影响行为。
- 运维人员仍需要检查信任锚文件、RFC 5011 状态和验证成功率，不能假设所有节点都自动完成。

### 9.2 RFC 9718 与 IANA Trust Anchor 发布

RFC 9718（2025 年 1 月）取代 RFC 7958，描述 IANA 对 Root Zone Trust Anchor 的发布格式和分发机制。IANA 发布 XML Trust Anchor 数据，并提供用于校验发布文件的签名材料。

生产更新应遵循：
- 使用受信任来源取得 Trust Anchor 发布数据。
- 按适用流程验证文件签名/完整性，不把 HTTPS 下载成功等同于发布数据可信。
- 明确区分 Trust Anchor XML 与验证该文件发布签名的证书/签名链。
- 由 Resolver 厂商或运营策略明确数据更新方式。
- 保留 Trust Anchor 文件版本、获取时间、校验结果和部署覆盖情况。
- 对手工配置的 Resolver、老版本设备和自维护递归集群设置明确的更新检查。

RFC 9718 描述的是 Root Trust Anchor 的发布机制，RFC 5011 描述的是已建立信任后的自动更新协议；二者互为补充，不能互相替代。

### 9.3 当前 Root KSK 轮换案例（截至 2026-12-07）

IANA 当前公布的 Root Zone KSK 时间线：

| 事件 | 时间 | 状态 |
|---|---|---|
| KSK-2024 发布 | 2025-01-11 | 已完成 |
| RFC 5011 Resolver 信任 KSK-2024 | 2025-02-10 起 | 按机制进入信任观察/确认 |
| Root Zone 切换到 KSK-2024 签名 | 2026-10-11 | 已完成 |
| KSK-2017 发布 REVOKE 标志 | 预计 2027-01-11 | 未来计划 |
| KSK-2017 从 Root Zone 移除 | 预计 2027-03-22 | 未来计划 |

IANA 说明 KSK-2024 已于 2026-10-11 开始签署 Root Zone，KSK-2017 不再用于签名，但仍处于有效 Trust Anchor 状态；计划在 2027-01-11 撤销旧 Trust Anchor 并在 2027-03-22 移除旧 Key。ICANN 在 2026-10-11 的状态说明中表示，当时没有观察到广泛的运行中断，同时提醒 Resolver Operator 确认 Key Tag 38696 的 KSK-2024 已存在于 Trust Anchor 配置中，不要假定自动更新必然成功。

这次事件给递归 DNS 运营者的实际检查项：
1. 当前 Resolver 的根信任锚是否包含 KSK-2024（Key Tag 38696）。
2. RFC 5011 自动更新是否启用，状态存储是否持久化。
3. 手动 Trust Anchor 或老版本 Resolver 是否需要厂商升级/人工更新。
4. 多地域 Resolver 是否完成相同的信任锚版本部署。
5. 验证器在切换后是否持续成功验证 Root DNSKEY 与下游链路。
6. 在 KSK-2017 计划撤销前，是否能识别未更新或失去 RFC 5011 状态的验证器。

**不要把根 KSK 轮换计划当作所有运营商递归集群都已完成更新的证明。** 全球计划完成与每一家递归服务的本地配置状态是两个不同事实。

## 10. 签名流水线：从 Zone 数据到可发布的 Signed Artifact

建议将签名流程工程化为完整的构建流水线：

~~~text
Zone Source / Policy Snapshot
          |
          v
Normalize / Validate Zone
          |
          v
Load KASP Version
          |
          v
Resolve Active / Standby Keys
          |
          v
Build DNSKEY RRset
          |
          v
Sign DNSKEY RRset with KSK / CSK
          |
          v
Sign Zone RRsets with ZSK / CSK
          |
          v
Build NSEC / NSEC3 Denial Proof
          |
          v
Validate All RRSIG / DNSKEY / SOA
          |
          v
Check Signature Window / TTL / Serial
          |
          v
Build Immutable Artifact + Digest
          |
          v
Replicate to Authoritative Nodes
          |
          v
Read-back / DNSSEC Probe / Atomic Activation
~~~

### 10.1 签名输入必须有版本闭包

每份 Signed Artifact 至少记录：
- Zone Source Version。
- Zone SOA Serial。
- KASP Policy Version。
- DNSKEY RRset Hash。
- KSK/ZSK Key ID 与 Algorithm。
- Signer Software Version。
- RRSIG inception/expiration 范围。
- NSEC/NSEC3 参数版本。
- 签名时间、Artifact Hash 和发布目标。
- 上游密钥授权、审批与 HSM 操作 ID。

相同 Zone 数据不一定产生字节完全相同的签名工件，因为 RRSIG 时间、签名器配置或签名随机性等因素可能影响结果。因此要明确区分“输入版本一致”“语义数据一致”和“文件 Hash 完全一致”。

### 10.2 签名时钟与 RRSIG 时间窗

RRSIG 包含签名有效起始时间与结束时间。运维必须管理：
- 所有 Signer 与 Authoritative Node 的时钟同步。
- Inception 时间不能因节点时钟落后而导致验证器判定签名尚未生效。
- Expiration 必须覆盖正常刷新、发布、故障转移与递归缓存窗口。
- 重新签名任务应在剩余有效期达到阈值前启动。
- 签名失败、队列积压或 HSM 不可用时，应产生到期风险告警，而不是等到客户端 SERVFAIL 后才发现。

不能无限增大 RRSIG Validity 以掩盖签名流水线不可靠；签名有效期还涉及密钥暴露窗口、时钟误差和缓存行为。

### 10.3 签名与发布必须原子关联

不能出现以下混合状态：
- Zone 数据已更新，但 RRSIG 仍属于旧数据。
- DNSKEY RRset 已更新，但由旧 KSK 签名的版本仍在部分节点服务。
- 部分权威节点已切换新签名，部分节点使用未包含新 DNSKEY 的旧快照。
- SOA Serial 显示新版本，而 DNSKEY/RRSIG 实际来自旧版本。

发布前执行完整校验，发布时以不可变 Artifact 为单位分发。权威节点通过 Version、Digest、SOA Serial 与 DNSKEY Hash 共同确认激活版本。

## 11. 多供应商 DNSSEC：不能把普通 Multi-CDN Failover 直接套过来

使用两家或多家权威 DNS Provider 时，每家 Provider 可能独立签名，并使用自己的 ZSK。若 DNSKEY RRset 和父区 DS 未按多签名模型协同，递归解析器可能从 Provider-A 获取 DNSKEY RRset，却从 Provider-B 获取无法被该 RRset 验证的 RRSIG。

RFC 8901 描述两种多签名部署模型：

### 11.1 Model 1：Common KSK Set，Provider 独立 ZSK

- Zone Owner 持有共同 KSK 集合并管理父区 DS。
- 每个 Provider 使用自己的 ZSK 签名普通数据。
- Zone Owner 需要把所有 Provider 的 ZSK 公钥纳入共同 DNSKEY RRset，并由共同 KSK 签署。
- 各 Provider 必须发布能够覆盖所有参与 Provider 的 DNSKEY RRset。
- KSK 轮换和 ZSK 轮换仍需参与方协同更新相关 RRset。

优点是 Zone Owner 对 KSK 和父区 DS 有集中控制；代价是 DNSKEY RRset 签署和分发需要可靠协调。

### 11.2 Model 2：每个 Provider 独立 KSK 与 ZSK

- 每个 Provider 持有自己的 KSK/ZSK。
- DNSKEY RRset 包含所有 Provider 的活动 ZSK。
- 各 Provider 使用自己的 KSK 对 DNSKEY RRset 签名。
- 父区 DS RRset 包含各 Provider KSK 对应的 DS。
- 轮换时需要协调父区 DS 与所有 Provider 的 DNSKEY RRset。

该模型减少了共同 KSK 的集中托管需求，但父区 DS 管理和多供应商状态协调复杂度更高。

### 11.3 Multi-Signer 的硬性检查

- 每个 Provider 返回的 DNSKEY RRset 都要包含所有参与 Provider 的活动 ZSK。
- 解析器从任意 Provider 获取 DNSKEY，再从另一 Provider 获取普通 RRset 时，必须能完成验证。
- 各 Provider 必须采用兼容的签名算法集合。RFC 8901 指出多算法场景下，每个 Zone RRset 的算法签名要求会影响能否组合不同 Provider 的签名。
- NSEC/NSEC3 否定证明方式、参数与数据集合必须兼容。
- KSK/ZSK 轮换需要按照多签名模型执行，不得单边切换某个 Provider。
- Provider 迁移必须验证 DNSKEY、DS、RRSIG、SOA Serial 和真实验证器缓存交叉组合。
- DNS Provider 退出流程要确保其 ZSK、KSK 和 DS 引用按计划移除。

**健康检查不能只逐家查询 Provider 的 A/AAAA。** 还需要交叉验证 DNSKEY 来自 Provider-A、业务 RRset/RRSIG 来自 Provider-B 的组合是否有效。

## 12. 算法迁移与密钥轮换：分离风险面

Key Rollover 更换的是密钥材料；Algorithm Rollover 更换的是 DNSSEC 签名算法或摘要算法。两者不应被当成同一项普通密钥替换操作。

算法迁移需要考虑：
- 验证器对新 DNSKEY Algorithm 的支持比例。
- 父区 DS Digest Type 支持情况。
- 是否需要并行发布多个 DS。
- 是否需要同一 RRset 使用多个算法签名。
- 多签名 Provider 是否具有共同算法集合。
- HSM、Signer、Registrar/Registry 与监测平台的算法支持。
- 旧算法移除前的缓存与验证器覆盖证据。
- 算法弃用政策与紧急回退路径。

如果在同一时间同时执行 KSK 轮换、ZSK 轮换、Algorithm Rollover、DNS Provider 迁移和 NSEC/NSEC3 模式变化，故障原因会难以归因。建议把这些变更拆成独立阶段，每阶段通过验证后再进入下一阶段；必须组合时，应形成明确的依赖图、分步回滚与验证矩阵。

### 12.1 NSEC 与 NSEC3 的边界

NSEC/NSEC3 用于认证不存在的名称或类型。切换否定证明机制会影响 Zone 签名数据、响应行为、资源消耗和枚举风险。NSEC3 还有 Opt-Out、Salt、Iterations 等参数。不能只把 NSEC 与 NSEC3 视为“换一个 RR 类型”。

第 98 课讲权威 DNS 如何返回相关协议数据；本课只从签名运维角度要求：
- NSEC/NSEC3 参数纳入 KASP 与 Zone Version。
- 变更前完成全 Zone 重新签名和否定证明测试。
- 评估 NSEC3 计算与响应尺寸成本。
- 保障多 Provider 的否定证明数据兼容。
- 不把 NSEC3 Opt-Out 当成通用签名性能开关。

## 13. 故障诊断：按信任链层次定位 SERVFAIL

DNSSEC 故障在客户端通常表现为递归解析失败或 SERVFAIL，但根因可能位于多个层面。

| 故障 | 典型证据 | 优先检查 |
|---|---|---|
| DS/DNSKEY mismatch | 父区 DS 无法匹配子区 DNSKEY | Parent DS、Digest、Key Tag、DNSKEY |
| Missing DNSKEY | RRSIG 使用的 Key 不在 DNSKEY RRset | Zone 发布版本、DNSKEY RRset、Signer |
| Expired RRSIG | RRSIG Expiration 已过 | 签名队列、Signer、时钟和发布延迟 |
| Not-yet-valid RRSIG | Inception 晚于验证器当前时间 | 时钟同步、Signer 时间来源 |
| Unsupported Algorithm | 验证器不支持相关算法 | DNSKEY Algorithm、DS Digest Type、Resolver 能力 |
| Broken denial proof | NSEC/NSEC3 证明无法验证 | NSEC 链、NSEC3 参数、Zone 更新 |
| Partial Provider signing | 不同 Provider 的 DNSKEY 与签名不兼容 | RFC 8901 模型、DNSKEY 全量集合 |
| Stale secondary | 从属权威仍提供旧签名版本 | SOA Serial、IXFR/AXFR、发布收敛 |
| Trust Anchor stale | Resolver 缺少新 Root KSK | RFC 5011 状态、手动锚、软件版本 |

### 13.1 分层诊断流程

~~~text
Client / Application reports failure
              |
              v
Check recursive resolver result
              |
              v
Is failure DNSSEC-specific?
       |                |
      yes               no
       |                |
       v                v
Check DS at parent     Check ordinary DNS
       |
       v
Check DNSKEY at child
       |
       v
Verify DNSKEY RRset signature
       |
       v
Verify target RRset signature
       |
       v
Check RRSIG time / algorithm / denial proof
       |
       v
Compare all authoritative providers and regions
       |
       v
Compare validating resolver populations
~~~

### 13.2 工具使用边界

- dig +dnssec 常用于请求/观察 DNSSEC 相关记录与 DO 行为；它本身不等于完成了独立的递归 DNSSEC 验证。
- delv 可用于进行 DNSSEC 验证诊断，需结合其信任锚和 Resolver 环境。
- 使用受控的 validating recursive resolver，检查验证结果和 AD 标志；不要信任任意非受控服务返回的 AD。
- 对父区 DS、子区 DNSKEY、目标 RRset、RRSIG 分别向权威服务器查询，记录实际响应和时间。
- 多家 Provider 与不同网络位置分别采样，识别权威节点版本差异和缓存差异。
- 检查 HSM 签名调用、Signer 队列、KASP 版本、Zone Artifact Hash、SOA Serial 和发布日志。

单次 dig 成功只能说明该次查询得到一个回答，不能证明全球递归验证器都具有正确的缓存状态。

## 14. 应急响应：密钥疑似泄露与签名系统失效

### 14.1 先判断是哪一类事件

- **私钥泄露/疑似泄露：**需要重新评估密钥可信度，执行紧急密钥替换与父区/Trust Anchor 协同。
- **Signer 不可用：**重点是签名有效期剩余窗口、备用 Signer、HSM 可用性和签名任务恢复。
- **错误签名工件发布：**停止错误版本继续分发，恢复可信 Zone 快照，并重新签名和发布。
- **DS 错误更新：**先确认父区真实状态和递归缓存影响，再决定继续完成新链或按安全方案恢复。
- **Trust Anchor 更新失败：**区分手动信任锚、RFC 5011 状态丢失和 Resolver 软件不支持。
- **多 Provider 不一致：**暂时隔离有问题的 Provider 或签名版本，确保保留的 Provider 能够提供完整可验证链。

### 14.2 KSK Compromise

KSK 泄露影响 DNSKEY RRset 的信任建立，风险通常高于单把 ZSK 泄露。处理时至少需要：

1. 冻结非必要密钥管理操作和 Zone 签名变更。
2. 通过独立渠道确认事件范围、受影响 Zone 与密钥标识。
3. 生成替代 KSK，确保 HSM 和审批路径可信。
4. 按当前父区能力与验证器缓存情况制定 DS 替换或增加计划。
5. 按紧急方法发布并验证新的 DNSKEY/DS 链。
6. 在旧 Key 不再可信时停止使用，并按适用协议和父区流程处理旧 DS。
7. 重新签署 DNSKEY RRset 与 Zone 数据，完成全权威节点发布。
8. 用多家验证器确认链路有效，再逐步恢复自动操作。
9. 调查密钥访问日志、HSM 操作、签名任务和发布流水线，确定是否存在其他受影响密钥。
10. 复盘信任锚状态、Registrar/Registry 处理时延和恢复时间。

不能把普通 KSK 轮换中的重叠窗口不加判断地应用于已泄露密钥；如果旧密钥被攻击者控制，继续信任它可能扩大风险。应依据威胁模型、父区能力和验证器传播状态设计紧急切换。

### 14.3 ZSK Compromise

ZSK 泄露允许攻击者在一定条件下伪造该 Zone 的普通 RRset 签名。处置重点：
- 停止使用受影响 ZSK。
- 使用可信 KSK/CSK 发布新 ZSK 公钥。
- 重新签署 Zone 数据。
- 根据缓存和发布情况保留旧 DNSKEY 或执行紧急清理策略。
- 验证所有权威节点与递归验证器已使用新签名数据。
- 检查攻击者是否有机会修改 Zone Source 或签名输入。

### 14.4 Break-glass 与回滚

DNSSEC 回滚不是简单地把旧文件复制回去。父区 DS、DNSKEY、RRSIG 和递归缓存可能已经进入不同阶段。紧急操作至少要记录：
- 当前 Parent DS 的实际权威 RRset。
- 当前 Child DNSKEY 和 RRSIG 的实际权威 RRset。
- 当前活动与备用密钥 ID。
- 已发布快照和签名工件摘要。
- 受影响验证器、区域和 Provider。
- 回滚/前向修复各自依赖的前置条件。
- 操作人、审批人、恢复步骤和时间窗口。

能继续推进新可信链时，常常比在部分递归缓存已更新后盲目回退更安全。具体采用向前修复还是回退，必须由当前父子区实际状态决定。

## 15. Go 控制面：实现幂等的密钥生命周期编排器

Go 服务的主要职责是编排与对账，而不是自行实现 DNSSEC 密码算法或导出私钥。

### 15.1 推荐模块职责

~~~text
dnssec-control/
  inventory/
    zone.go
    key.go
    parent.go
  policy/
    kasp.go
    validation.go
  workflow/
    ksk_rollover.go
    zsk_rollover.go
    trust_anchor.go
    emergency.go
  adapters/
    hsm/
    signer/
    registrar/
    registry/
    authoritative_dns/
    validator/
  reconcile/
    parent_ds.go
    dnskey.go
    signatures.go
    authoritative_state.go
  evidence/
    snapshot.go
    observation.go
    approval.go
~~~

- inventory 管理 Zone、Key、Parent、Provider 和依赖关系。
- policy 管理 KASP 版本与轮换参数校验。
- workflow 只负责状态机、依赖与审批编排。
- adapters 封装 HSM、Signer、Registrar、Registry 和验证器接口。
- reconcile 对账预期状态与外部实际状态。
- evidence 留存不可变快照、观察结果、审批与执行回执。

### 15.2 工作流数据结构示意

~~~go
type KeyRole string

const (
    RoleKSK KeyRole = "ksk"
    RoleZSK KeyRole = "zsk"
    RoleCSK KeyRole = "csk"
)

type KeyState string

const (
    StateGenerated KeyState = "generated"
    StateStaged    KeyState = "staged"
    StatePublished KeyState = "published"
    StateReady     KeyState = "ready"
    StateActive    KeyState = "active"
    StateRetiring  KeyState = "retiring"
    StateDead      KeyState = "dead"
    StateRemoved   KeyState = "removed"
    StateUnknown   KeyState = "unknown"
    StateBlocked   KeyState = "blocked"
)

type KeyRef struct {
    ZoneID        string
    KeyID         string
    Role          KeyRole
    Algorithm     uint8
    KeyTag        uint16
    HSMKeyHandle  string
    KASPVersion   string
}

type RolloverEvidence struct {
    ParentDSDigest       string
    ChildDNSKEYDigest    string
    SignedArtifactDigest string
    SOASerial            uint32
    ObservedAt           time.Time
    ValidatorQuorum      int
    ValidationFailures   int
}

type RolloverWorkflow struct {
    WorkflowID string
    ZoneID     string
    OldKey     KeyRef
    NewKey     KeyRef
    State      KeyState
    Version    uint64
    Evidence   []RolloverEvidence
}
~~~

示意结构用于表达控制面责任。生产实现还需要严格定义错误类型、签名材料边界、密钥句柄访问控制、审计结构、时钟语义和版本迁移。

### 15.3 状态推进应采用 CAS 与幂等命令

- 每个工作流使用稳定 Workflow ID 与幂等命令 ID。
- 状态更新采用乐观并发控制（Version / Compare-And-Swap）。
- 对 Registrar/Registry 的外部操作要使用幂等请求或查询后对账，不能因超时直接重复提交。
- 每个阶段先读取外部状态，再计算动作；执行后再次读取外部状态确认。
- 超时但结果未知时，将工作流置为 UNKNOWN，先查询真实父区 DS 再决定是否重试。
- HSM、Signer、Authoritative Adapter 的版本都进入证据闭包。
- 任何密钥激活、旧 Key 删除与 DS 删除都要求满足各自前置条件。

推荐的核心控制流程：

~~~text
Load workflow + immutable evidence
            |
            v
Check CAS version and lease
            |
            v
Observe current external state
            |
            v
Evaluate transition guards
            |
            v
Issue idempotent command
            |
            v
Read back actual state
            |
            v
Persist evidence + new version
            |
            v
Schedule next eligible transition
~~~

不要用一个长时间运行的 Go goroutine 加 Sleep 控制整个数周轮换过程。应把计划持久化为状态机，基于事件、定时唤醒和对账任务推进；服务重启后能够从持久状态与外部真实状态恢复。

### 15.4 不应由 Go 服务承担的工作

- 不应自行实现密码算法、DNSSEC RRSIG 计算或 DS Digest 计算，除非明确采用经过验证的密码库并有独立安全评审。
- 不应把 HSM 私钥导出到 Go 进程内存。
- 不应把注册商 API 调用成功直接映射成 Parent DS 已经生效。
- 不应通过固定 Sleep 代替 DNS 权威查询和验证器探测。
- 不应将 Unknown、Timeout、Partial Success 合并成 Completed。
- 不应把旧密钥删除当成轮换最后一步的普通清理动作；它是依赖缓存和信任链证据的不可逆操作。

## 16. 可观测性与 SLO：从签名健康到真实验证成功

建议至少建立以下指标：

| 指标 | 含义 |
|---|---|
| dnssec_signer_job_total | 签名作业总量及结果 |
| dnssec_signer_queue_age_seconds | 最老待处理签名任务年龄 |
| dnssec_rrsig_expiry_seconds | 距关键 RRSIG 到期的剩余时间 |
| dnssec_rrsig_not_yet_valid_total | 因 Inception/时钟问题导致的异常 |
| dnssec_dnskey_rrset_version | DNSKEY RRset 版本 |
| dnssec_active_key_count | 每 Zone 活动 Key 数量 |
| dnssec_key_state | KSK/ZSK/CSK 生命周期状态 |
| dnssec_parent_ds_match | Parent DS 与子区 Key 的匹配结果 |
| dnssec_parent_change_age_seconds | DS 提交至父区确认的耗时 |
| dnssec_authoritative_serial_drift | 多权威节点 SOA Serial 偏差 |
| dnssec_signed_artifact_age_seconds | 当前签名工件年龄 |
| dnssec_validator_success_ratio | 独立验证器成功率 |
| dnssec_validator_bogus_total | 验证器观察到的 Bogus 结果 |
| dnssec_trust_anchor_key_present | Resolver 是否包含目标 Trust Anchor |
| dnssec_multi_provider_divergence | 多 Provider DNSKEY/RRSIG 差异 |

避免将完整域名、用户 IP、请求 ID 和 Key Material 放在高基数指标标签中。Key Tag 和 Key ID 可以用于受控诊断日志或审计系统，但要避免形成密钥元数据泄露面。

### 16.1 不同 SLO 目标要区分

- **Signing SLO：**在 RRSIG 到期安全窗口之前，完成 Zone 的重新签名和产物生成。
- **Publication SLO：**签名工件在约定时间内覆盖所有活动权威节点。
- **Parent DS SLO：**父区 DS 变更从提交到权威生效的时间分布。
- **Validation SLO：**从多地域、多个验证器观察的 DNSSEC 验证成功率。
- **Key Rollover SLO：**轮换过程中信任链连续有效，且旧 Key 在可证明安全后才退役。
- **Recovery SLO：**Signer/HSM/Parent Workflow 故障后恢复有效签名和可验证解析的时间。

不要只以签名任务成功率衡量 DNSSEC 健康。Signer 可以持续返回成功，但如果 DS 不匹配，用户仍可能解析失败。

## 17. 测试、演练与发布检查清单

### 17.1 测试层次

| 层级 | 测试内容 | 结论边界 |
|---|---|---|
| Key Metadata Unit | Key Tag、Algorithm、Flags、角色和 KASP 约束 | 元数据逻辑正确 |
| Signer Integration | HSM 签名、DNSKEY/RRSIG 生成 | 指定 HSM/Signer 组合可执行 |
| Zone Validation | Zone RRset、DNSKEY、RRSIG、NSEC/NSEC3 | 当前签名工件可验证 |
| Rollover Simulation | TTL、DS、DNSKEY、RRSIG 时间线 | 计划模型满足假设条件 |
| Parent Workflow Integration | Registrar/Registry API 与真实父区观察 | 指定父区流程能正确更新 DS |
| Multi-Provider Integration | Provider 间 DNSKEY/RRSIG 交叉组合 | 指定供应商组合可验证 |
| Resolver Compatibility | 多实现、不同版本、自动/手动 Trust Anchor | 覆盖所测试 Resolver 群体 |
| Chaos / Disaster Recovery | HSM 不可用、Signer 故障、延迟、状态丢失 | 恢复流程和故障边界被验证 |

模拟器通过不等于注册局处理成功；Registrar Sandbox 通过不等于生产 Parent Zone 已生效；单一 Resolver 验证成功也不等于所有验证器群体都已更新。

### 17.2 必须演练的故障

1. 新 KSK 已发布，但 Registrar/Registry DS 变更延迟。
2. Parent DS 已更新，但部分 Authoritative NS 未发布新 DNSKEY。
3. 新 ZSK 已启用，部分 RRset 仍由旧 ZSK 签名。
4. RRSIG 将在短时间内过期，但 Signer Queue 积压。
5. HSM 主设备不可用，备设备接管。
6. KSK 备份恢复失败或密钥份额不完整。
7. RFC 5011 Resolver 状态库丢失或自动更新未启用。
8. 多 Provider 各自发布不同 DNSKEY RRset。
9. Provider 算法不兼容，无法组成有效的多签名 Zone。
10. DS 删除工单误操作，父区信任链被提前移除。
11. 时钟漂移导致 Inception/Expiration 错误。
12. Zone Publisher 只完成部分地域的快照激活。

### 17.3 发布门禁

在普通 KSK 轮换进入 Active 前，至少确认：
- 新旧 KSK 身份、算法、Key Tag 和公钥指纹匹配。
- 子区 DNSKEY RRset 已按计划发布。
- 父区 DS 已被权威服务器观察到。
- 多个独立验证器都能验证目标 Zone。
- DNSKEY 与 RRSIG 的时间窗、TTL 和缓存条件满足。
- 所有权威节点都处于预期快照版本。
- 旧 Key 的 Retire 条件、保留时长和删除审批已明确。

在 ZSK 轮换移除旧 Key 前，至少确认：
- 新公钥已经预发布并覆盖全部权威节点。
- 普通 RRset 已由新 ZSK 完成重签。
- 旧 RRSIG 与 DNSKEY 缓存依赖已结束。
- 备用签名路径可用。
- 独立验证器持续成功。
- 旧 Key 删除动作具有明确审计证据。

## 18. 典型面试追问

### Q1：KSK 与 ZSK 为什么要分开？

分离角色可以把父区 DS 变更与日常 Zone 数据签名解耦。ZSK 可以按较高频率轮换而不频繁修改父区 DS；KSK 生命周期相对独立。但这不是强制要求，也可使用 CSK。选择要考虑密钥暴露面、HSM 权限、父区协调成本和灾备复杂度。

### Q2：KSK 换了，为什么不能直接把旧 DNSKEY 删掉？

因为父区 DS 与递归缓存可能仍指向旧 KSK。若旧 DNSKEY 被提前删除，部分验证器将无法建立信任链。轮换必须先让新 DS/DNSKEY 在对应区域与缓存中可用，再根据实际 TTL 和传播状态退役旧 Key。

### Q3：ZSK 轮换为什么通常不需要修改 DS？

因为父区 DS 通常引用子区的 KSK/SEP，而不是普通 ZSK。ZSK 公钥通过被 KSK 签署的 DNSKEY RRset 进入信任链。但验证器仍需要在缓存中获取新 ZSK，并且旧 DNSKEY 不能在旧 RRSIG 缓存仍可能被使用时删除。

### Q4：RFC 5011 能否解决所有 DNSSEC KSK 轮换？

不能。RFC 5011 主要解决 Resolver 对配置 Trust Anchor 的自动更新，尤其是根 Trust Anchor 的连续信任。普通子区 KSK 轮换通常通过父区 DS 与子区 DNSKEY 的协调完成。两种场景的信任入口不同。

### Q5：发布 CDS/CDNSKEY 后父区为什么还不更新？

父区或 Parental Agent 有自己的查询周期、认证条件、授权和接受策略。已有安全委派可以依赖当前信任链验证更新；首次启用 DNSSEC 则需要额外认证引导，例如 RFC 9615。发布 CDS/CDNSKEY 不是父区变更成功的回执。

### Q6：DNSSEC Bogus、Insecure 和 Secure 有什么运维区别？

Secure 表示数据可沿有效信任链验证；Insecure 表示该名字空间没有建立可验证的 DNSSEC 安全委派，不能简单当作“签名错误”；Bogus 表示数据按 DNSSEC 验证规则应当安全但验证失败。真实递归器可能将 Bogus 查询表现为 SERVFAIL。诊断必须区分 DS 缺失、DS/DNSKEY 不匹配、RRSIG 过期、算法不支持和否定证明失败。

### Q7：两家 DNS Provider 各自签名，为什么还要共享全部 ZSK？

因为递归解析器可能从一家 Provider 获取并缓存 DNSKEY RRset，再从另一家 Provider 获取业务 RRset 和 RRSIG。若前者的 DNSKEY RRset 缺少后者使用的 ZSK，验证器就无法验证签名。RFC 8901 的多签名模型要求各 Provider 的 DNSKEY RRset 覆盖所有参与 Provider 的活动 ZSK，并选择匹配的 KSK/DS 协同模型。

### Q8：Signer 日志显示签名成功，能否认定 DNSSEC 正常？

不能。签名成功只证明某个签名任务产生了结果。还要检查 DNSKEY RRset、父区 DS、RRSIG 时间窗、权威发布、缓存、Resolver 信任锚和多 Provider 兼容性。DNSSEC 的最终用户可用性必须由独立验证器与真实解析链路证明。

### Q9：能不能把 DNSSEC 轮换写成定时任务，到期自动切换？

不能只依赖定时任务。TTL、Parent Registry 延迟、权威传播和 Resolver 状态都可能偏离计划。正确设计是持久化状态机、幂等外部命令、观察实际 DS/DNSKEY、CAS 状态更新和 UNKNOWN 暂停机制；时间只是允许某个状态转换的必要条件之一。

### Q10：Root KSK 轮换后所有 Resolver 都自动更新了吗？

不能这样推断。RFC 5011 有观察与 Hold-Down 过程；一些系统使用手动 Trust Anchor 或依赖软件发行版更新。必须检查各 Resolver 是否确实包含新 Trust Anchor，并持续验证根区签名链。2026 年 KSK-2024 接管是全球层面的计划节点，不替代运营方本地证据。

## 19. 设计自测

以一个拥有自建权威 DNS、两个外部 DNS Provider、多个注册局/注册商渠道和自建递归验证集群的 CDN 平台为背景，设计 DNSSEC 生命周期治理系统，至少回答：

1. 如何划分 KSK、ZSK、CSK 的角色、HSM 权限和备份边界？
2. 如何把 Zone、KASP、DNSKEY、DS、RRSIG、Parent Agent 和 Trust Anchor 建模成独立状态域？
3. 如何选择 KSK 的 Double-KSK、Double-DS 或 Double-RRset 方法？
4. 如何根据 DNSKEY TTL、DS TTL、传播延迟、注册局处理时间和 RRSIG 时间窗计算轮换计划？
5. 如何设计 ZSK Pre-Publication 轮换和旧签名退役条件？
6. 如何区分已有安全委派后的 CDS/CDNSKEY 更新和 RFC 9615 初始 DS Bootstrapping？
7. 如何在 Resolver 手动 Trust Anchor 与 RFC 5011 自动更新共存时验证 Root KSK 覆盖率？
8. 如何设计 RFC 8901 Model 1/Model 2 多 Provider 签名拓扑与交叉验证？
9. 如何处理 DS 错误、Signer/HSM 故障、KSK/ZSK 泄露和多地域发布不一致？
10. 如何将签名作业成功、权威发布成功和真实验证成功拆成不同 SLO？
11. 如何用 Go 实现幂等轮换状态机，避免超时重试导致重复修改父区 DS？
12. 如何设计能够证明旧密钥不再被缓存/签名依赖的删除门禁？

## 20. 本课结论

DNSSEC 生产运维的核心不是“配置了 DNSSEC”或“签名任务成功”，而是维护从信任入口到业务 RRset 的连续、可观测、可恢复链路：

**Trust Anchor → Parent DS → Child DNSKEY → RRSIG → Authoritative Publication → Recursive Validation。**

工程上最重要的六点：

1. KSK、ZSK 和 CSK 的职责与父区 DS、普通 RRset 签名关系必须清楚。
2. 轮换采用状态机和实际 DNS 观察驱动；TTL、传播延迟与父区处理时间都要纳入计划。
3. CDS/CDNSKEY 只是更新信号；初始信任引导需要正确的认证机制，RFC 9615 更新了 RFC 7344/8078。
4. RFC 5011 根 Trust Anchor 自动更新与普通子区 DS rollover 是不同机制；不能假设所有 Resolver 自动更新成功。
5. 多 Provider DNSSEC 必须按 RFC 8901 的多签名模型协调 DNSKEY、DS、ZSK、KSK 和签名算法。
6. 旧密钥删除、DS 移除和紧急撤销是高风险操作，必须由外部证据与审批门禁驱动。

## 21. 参考标准与运维资料

- [RFC 4033 — DNS Security Introduction and Requirements](https://www.rfc-editor.org/rfc/rfc4033)：DNSSEC 概念、安全目标与验证架构。
- [RFC 4034 — Resource Records for the DNS Security Extensions](https://www.rfc-editor.org/rfc/rfc4034)：DNSKEY、DS、RRSIG、NSEC 等记录定义。
- [RFC 4035 — Protocol Modifications for the DNS Security Extensions](https://www.rfc-editor.org/rfc/rfc4035)：DNSSEC 协议处理与验证行为。
- [RFC 5011 — Automated Updates of DNS Security (DNSSEC) Trust Anchors](https://www.rfc-editor.org/rfc/rfc5011.html)：Trust Anchor 自动更新、Hold-Down 与 REVOKE。
- [RFC 6781 — DNSSEC Operational Practices, Version 2](https://www.rfc-editor.org/rfc/rfc6781.html)：DNSSEC 运维实践与密钥管理。
- [RFC 7583 — DNSSEC Key Rollover Timing Considerations](https://www.rfc-editor.org/rfc/rfc7583.html)：密钥状态、TTL 与 KSK/ZSK 轮换时序。
- [RFC 7344 — Automating DNSSEC Delegation Trust Maintenance](https://www.rfc-editor.org/rfc/rfc7344.html)：CDS/CDNSKEY 信任维护基础。
- [RFC 8078 — Managing DS Records from the Parent via CDS/CDNSKEY](https://www.rfc-editor.org/rfc/rfc8078.html)：父区 DS 自动管理和删除信号。
- [RFC 8901 — Multi-Signer DNSSEC Models](https://www.rfc-editor.org/rfc/rfc8901.html)：多 DNS Provider 多签名模型。
- [RFC 9615 — Automatic DNSSEC Bootstrapping Using Authenticated Signals from the Zone's Operator](https://www.rfc-editor.org/rfc/rfc9615.html)：初始 DS enrollment 的认证引导，更新 RFC 7344/8078。
- [RFC 9718 — DNSSEC Trust Anchor Publication for the Root Zone](https://www.rfc-editor.org/rfc/rfc9718.html)：IANA 根区 Trust Anchor 发布格式和机制，取代 RFC 7958。
- [IANA — Trust Anchors and Rollovers](https://www.iana.org/dnssec/files)：根区 Trust Anchor 数据及 KSK 轮换时间线。
- [ICANN — Root Zone KSK Rollover](https://www.icann.org/resources/pages/ksk-rollover-en)：2026 年根 KSK 轮换状态及 Resolver Operator 检查提醒。

