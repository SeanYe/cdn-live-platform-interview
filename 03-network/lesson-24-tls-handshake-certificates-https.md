# 第二十四课：TLS 握手、证书与 HTTPS

> 学习目标：从协议与密码学基础理解 HTTPS；能完整解释 TLS 1.2/1.3 握手、证书链验证、密钥交换、数字签名、会话恢复与 ALPN；能结合 CDN 边缘节点、反向代理和 Go 服务排查 TLS 故障。

## 1. HTTPS 的整体模型

HTTPS = HTTP over TLS。TLS 为上层应用提供机密性、完整性和对端身份认证能力；它不负责判断业务用户是否有权限访问某个资源。

典型 CDN 链路：

```text
Client
  | HTTPS (TLS session A)
  v
CDN Edge / Reverse Proxy
  | HTTPS or HTTP (TLS session B may be separate)
  v
Origin
```

关键点：
- 客户端到 Edge、Edge 到 Origin 是两段独立连接，可能采用不同 TLS 版本、密码套件、证书和 SNI。
- Edge 终止 TLS 后可以检查 HTTP 内容、执行 WAF、鉴权、缓存和路由。
- 若 Edge 到 Origin 再使用 HTTPS，需要独立验证源站证书和主机名。
- TLS 加密不等于端到端业务加密：TLS 在代理处终止后，代理可以看到明文 HTTP 内容。
- HTTPS 不能替代应用层鉴权、授权、输入校验和安全审计。

## 2. 密码学基础

### 2.1 对称加密

通信双方使用同一个秘密密钥加密和解密数据。

特点：
- 加解密速度快，适合大量应用数据。
- 需要安全地建立共享密钥。
- TLS 握手阶段协商密钥，后续记录层使用对称算法保护数据。

TLS 1.3 常见 AEAD 算法包括 AES-GCM 和 ChaCha20-Poly1305。AEAD 同时提供加密和完整性认证。

### 2.2 非对称密码与密钥交换

公钥密码体系通常包含公钥和私钥：
- 公钥可以公开。
- 私钥必须由持有者妥善保护。
- 数字签名使用私钥签署，使用对应公钥验证。
- 密钥交换协议可让双方在不直接发送最终共享秘密的情况下协商会话密钥。

不要把“数字签名”和“加密”混为一谈：签名主要用于认证与完整性证明，不是为了隐藏内容。

### 2.3 哈希与消息认证

- 哈希函数将任意长度输入映射为固定长度摘要。
- 哈希本身不提供身份认证，也不等于加密。
- HMAC 使用共享密钥和哈希构造消息认证码。
- TLS 1.3 使用 HKDF 从共享秘密派生不同用途的流量密钥。

### 2.4 AEAD 与完整性

AEAD（Authenticated Encryption with Associated Data）同时保护密文和关联数据的完整性。TLS 记录层使用 AEAD 防止数据被未授权读取或篡改。

## 3. PKI、证书与信任链

### 3.1 数字证书包含什么

X.509 证书通常包含：
- Subject：证书主体。
- Subject Alternative Name（SAN）：证书覆盖的 DNS 名称或 IP 标识。
- Issuer：签发者。
- Validity：有效期起止。
- Subject Public Key Info：主体公钥及算法。
- Key Usage / Extended Key Usage：密钥用途限制。
- Serial Number：序列号。
- Signature Algorithm 与 CA 签名。

现代 HTTPS 主机名验证主要检查 SAN；不能仅凭证书的 Subject CN 就认定主机名匹配。

### 3.2 证书链验证

常见证书链：

```text
Trusted Root CA (trust anchor)
          |
          | signs
          v
Intermediate CA
          |
          | signs
          v
Server Certificate (example.com)
```

客户端验证时通常需要检查：
1. 证书链能否构建到本地信任库中的可信根。
2. 每级证书签名是否有效。
3. 证书是否在有效期内。
4. SAN 是否匹配访问的主机名。
5. Key Usage / EKU 是否允许服务器认证用途。
6. Basic Constraints、路径长度等 CA 约束是否满足。
7. 证书是否被撤销（具体取决于客户端策略和机制）。
8. 算法和密钥长度是否满足安全策略。

根证书通常作为本地信任锚；服务器通常发送叶子证书和必要的中间证书，不需要发送根证书。

### 3.3 SAN、通配符与主机名校验

- SAN 可以包含 DNS 名称和 IP 地址。
- 通配符证书通常只匹配一个左侧标签，例如 `*.example.com` 可匹配 `a.example.com`，但不能据此匹配 `a.b.example.com`。
- 访问 IP 地址时，证书通常需要包含匹配的 IP SAN。
- SNI 是客户端在 TLS 握手中声明目标主机名的扩展；它用于服务器选择证书，不替代客户端对证书主机名的验证。

### 3.4 证书撤销：CRL 与 OCSP

- CRL：证书吊销列表，由 CA 发布。
- OCSP：在线证书状态协议，查询证书状态。
- OCSP Stapling：服务器在握手相关流程中提供 CA 签署的 OCSP 响应，减少客户端自行查询的延迟和隐私暴露。

实际客户端对撤销信息的获取与失败处理策略并不完全一致。不能笼统认为所有浏览器都会在每次握手时实时查询 OCSP。

### 3.5 证书透明度 CT

Certificate Transparency 通过公开日志提高证书签发可审计性。浏览器生态可要求证书满足 CT 策略，常见证明形式包括 SCT。CT 的目标是发现错误或恶意签发，不等于实时撤销机制。

## 4. TLS 1.2 握手

### 4.1 典型 ECDHE 握手流程

以下是常见的 TLS 1.2 完整握手简化流程，具体消息会因密码套件、扩展和客户端认证而不同：

```text
Client                                  Server
  |                                       |
  | -------- ClientHello ---------------> |
  | <------- ServerHello ---------------- |
  | <------- Certificate ---------------- |
  | <------- ServerKeyExchange ----------- |  (ECDHE parameters + signature)
  | <------- [CertificateRequest] -------- |
  | <------- ServerHelloDone ------------- |
  | -------- [Certificate] -------------> |
  | -------- ClientKeyExchange ---------- |  (client ECDHE public share)
  | -------- [CertificateVerify] -------> |
  | -------- ChangeCipherSpec ----------> |
  | -------- Finished ------------------> |
  | <------- ChangeCipherSpec ------------ |
  | <------- Finished -------------------- |
  |                                       |
  | ===== Encrypted Application Data ==== |
```

简化理解：
1. ClientHello：客户端提供支持的 TLS 版本、随机数、密码套件和扩展等。
2. ServerHello：服务端选择版本、密码套件和参数。
3. Certificate：服务端发送证书链。
4. ServerKeyExchange：在 ECDHE 等密钥交换模式下提供临时密钥交换参数，并由证书私钥对应的密钥进行签名认证。
5. ClientKeyExchange：客户端发送密钥交换材料。
6. 双方根据 ECDHE 共享秘密和握手随机数派生主密钥及流量密钥。
7. Finished：双方验证握手 transcript 的完整性和密钥一致性。
8. 握手完成后开始加密应用数据。

TLS 1.2 还存在 RSA 密钥传输等历史套件，但新部署应优先使用具备前向保密性的 ECDHE 套件，并禁用过时算法和协议。

### 4.2 ECDHE 与前向保密

ECDHE 是临时椭圆曲线 Diffie-Hellman 密钥交换：
- 双方分别生成临时私钥和临时公钥。
- 交换临时公钥后，各自计算相同共享秘密。
- 临时私钥在会话中使用，之后销毁。
- 服务器证书私钥用于签名认证临时参数，而不是直接加密整个应用数据。

前向保密（Forward Secrecy）：即使服务器长期证书私钥未来泄露，攻击者通常也不能仅凭历史抓包恢复此前使用临时密钥协商的会话流量。

### 4.3 TLS 1.2 握手耗时

完整 TLS 1.2 握手通常需要额外网络往返。实际耗时还受 TCP 建连、证书链大小、密码运算、网络 RTT、客户端验证和会话恢复影响。

在高 RTT 或跨境链路中，握手往返会显著影响首包时延，因此 CDN 常使用连接复用、会话恢复和 TLS 1.3 优化建连。

## 5. TLS 1.3 握手

### 5.1 完整握手流程

TLS 1.3 删除了许多旧算法和复杂分支，典型完整握手如下：

```text
Client                                      Server
  |                                           |
  | ClientHello                               |
  | - supported_versions                      |
  | - key_share (ephemeral)                   |
  | - signature_algorithms                    |
  | - server_name (SNI)                       |
  | ----------------------------------------> |
  |                                           |
  |                         ServerHello       |
  |                         - selected version|
  |                         - key_share       |
  |                         {EncryptedExtensions}
  |                         {Certificate}
  |                         {CertificateVerify}
  |                         {Finished}
  | <---------------------------------------- |
  |                                           |
  | {Finished}                                |
  | ----------------------------------------> |
  |                                           |
  | ===== Encrypted Application Data ======= |
```

花括号表示该消息在 TLS 1.3 中已被握手密钥加密保护。

关键变化：
- 版本通过 supported_versions 等扩展协商。
- 密钥交换通常通过 key_share 提前携带临时公钥材料。
- ServerHello 后尽早建立握手流量密钥。
- 证书、CertificateVerify 和 Finished 等握手消息受到加密保护。
- 删除静态 RSA 密钥交换和静态 DH 等不具备前向保密性的旧式密钥交换方式。
- 密码套件主要组合 AEAD 算法与 HKDF 哈希算法，密钥交换和签名算法由其他扩展协商。

### 5.2 TLS 1.3 为什么更快

常见完整握手可在 1-RTT（相对于 TLS 握手阶段）完成密钥协商并开始应用数据。相较常见 TLS 1.2 完整握手，减少了握手往返。

注意：
- HTTPS 首次访问仍可能先进行 TCP 握手；TCP + TLS 的总建连时延不能只计算 TLS RTT。
- TLS 1.3 并不意味着所有连接都是 0-RTT。
- 证书验证、签名运算、网络 RTT 和服务端负载仍会影响握手耗时。

### 5.3 0-RTT Early Data

TLS 1.3 会话恢复可允许客户端在 ClientHello 中携带早期数据（Early Data），实现 0-RTT 数据发送。

主要风险是重放（Replay）：
- 攻击者可能捕获并重放早期数据。
- 服务器或部署环境未必能在所有节点间可靠地实现全局防重放。
- 0-RTT 数据不具备与普通 1-RTT 应用数据完全相同的安全属性。

使用原则：
- 仅对可安全重放的操作开放。
- 不应用于转账、下单、扣费、状态变更等非幂等操作。
- 需要结合业务幂等键、重放窗口和部署拓扑评估。
- 服务端可以拒绝 Early Data，客户端随后按普通流程发送请求。

### 5.4 TLS 1.3 会话恢复

TLS 1.3 使用 NewSessionTicket 等机制发放 PSK（预共享密钥）材料。后续连接可以基于 PSK 恢复：
- PSK-only 模式可用于会话恢复。
- PSK + (EC)DHE 模式可在恢复时重新引入临时密钥交换，获得新的前向保密性。
- 票据生命周期、密钥轮换、集群共享和撤销策略需要服务端治理。

## 6. TLS 1.2 与 TLS 1.3 对比

| 维度 | TLS 1.2 | TLS 1.3 |
|---|---|---|
| 握手往返 | 常见完整握手通常更多 | 完整握手通常 1-RTT |
| 密钥交换 | 支持多种历史模式 | 仅保留现代临时密钥交换/PSK 模式 |
| 静态 RSA 密钥交换 | 历史上支持 | 移除 |
| 密码套件 | 组合项较多 | 主要指定 AEAD + HKDF 哈希 |
| 握手消息保护 | 较多握手消息在明文阶段传输 | ServerHello 后大部分握手消息加密 |
| 0-RTT | 不支持 TLS 1.3 Early Data 机制 | 支持 PSK Early Data，存在重放风险 |
| 会话恢复 | Session ID / Session Ticket 等 | PSK / Ticket |
| 前向保密 | 取决于密钥交换套件 | 常规证书握手使用临时密钥交换 |

## 7. SNI、ALPN 与虚拟主机

### 7.1 SNI

同一个 IP 地址可能承载多个 HTTPS 域名。客户端在 ClientHello 的 Server Name Indication 扩展中发送目标域名，服务端据此选择对应证书和 TLS 配置。

如果 SNI 缺失或不匹配，可能返回默认站点证书，导致客户端主机名验证失败。

### 7.2 ALPN

Application-Layer Protocol Negotiation 用于在 TLS 握手期间协商应用协议，例如：
- `h2`：HTTP/2 over TLS。
- `http/1.1`：HTTP/1.1。

ALPN 协商结果决定 TLS 连接上使用何种应用层协议。它不是 HTTP 请求头，也不是 DNS 调度字段。

### 7.3 ECH 延伸

Encrypted ClientHello（ECH）旨在保护 ClientHello 中部分敏感信息，尤其是传统 SNI 暴露的目标域名。其部署依赖客户端、服务端、DNS 配置和基础设施支持，不能假设所有网络都已启用。

## 8. CDN HTTPS 证书管理

### 8.1 证书生命周期

CDN 需要管理大量域名与边缘节点证书，生命周期通常包括：
1. 用户提交域名并完成控制权验证。
2. 申请或导入证书。
3. 验证证书链、SAN、有效期、私钥匹配和用途。
4. 将证书与域名、租户、站点配置绑定。
5. 分发到边缘节点并加载。
6. 监控部署状态与握手错误。
7. 到期前自动续期。
8. 灰度发布新证书并验证。
9. 失败回滚或切换到已知可用版本。
10. 证书过期、域名下线或密钥泄露时执行吊销/替换。

### 8.2 控制面与数据面

**控制面**
- 域名归属验证。
- 证书申请、签发、续期和吊销。
- 证书与租户/域名关系管理。
- 私钥安全存储和访问授权。
- 证书版本、发布批次、灰度和回滚。
- 部署结果收集与告警。

**数据面**
- 边缘节点接收证书配置。
- 安全加载证书和私钥。
- 根据 SNI 选择证书。
- 执行 TLS 握手和加解密。
- 暴露证书版本、握手成功率和错误指标。

数据面应避免每次握手都访问中心控制面；证书应在边缘可用，控制面不可用时已有配置仍能继续服务。

### 8.3 私钥安全

私钥比证书本身更敏感：
- 传输与存储均应加密。
- 限制读取权限，审计访问行为。
- 避免私钥进入普通日志、调试输出和工单附件。
- 支持密钥轮换和泄露应急替换。
- 可评估 HSM/KMS 或受保护密钥服务。
- 多租户场景需严格隔离租户密钥访问。

### 8.4 大规模证书发布

大规模边缘部署要解决：
- 版本一致性与幂等。
- 灰度分批、地域和机房维度发布。
- 节点加载失败重试与退避。
- 旧证书保留和快速回滚。
- 发布完成度与实际握手验证。
- 证书续期峰值与 ACME 限额治理。
- 避免控制面瞬时故障导致全网证书不可用。

不能只以“配置下发成功”作为完成标准；需要验证节点加载成功，并从真实握手侧确认域名返回正确证书。

### 8.5 ACME 自动签发与续期

ACME 常用于自动化证书签发和续期。常见域名控制权验证方式：
- HTTP-01：通过指定 HTTP 路径提供验证内容。
- DNS-01：通过 DNS TXT 记录验证。
- TLS-ALPN-01：通过特定 TLS ALPN 验证。

大规模 CDN 场景需考虑 DNS API 权限、挑战路由、CA 速率限制、续期调度、失败告警和证书部署流程。

## 9. TLS 性能优化

### 9.1 连接复用

减少重复握手通常是降低 TLS 成本的有效方式：
- HTTP Keep-Alive。
- HTTP/2 多路复用。
- 合理的客户端连接池。
- 边缘到源站的上游连接池。
- TLS Session Resumption。

连接复用也需要设置空闲超时、连接最大生命周期、并发上限和故障隔离。

### 9.2 会话恢复

TLS 1.2 Session ID / Session Ticket 和 TLS 1.3 PSK Ticket 可以降低后续连接握手开销。

集群化部署注意：
- 多节点是否能识别同一会话票据。
- Ticket 加密密钥如何轮换。
- 票据过期时间如何设置。
- 负载均衡切换后恢复是否仍有效。
- 共享票据密钥是否扩大安全影响面。

### 9.3 密码算法与硬件加速

AES-GCM 在支持 AES-NI 等硬件加速的平台上通常性能较好；ChaCha20-Poly1305 在缺少 AES 硬件加速的设备上可能更有优势。具体选择应通过真实 CPU、硬件和流量模型测试，而不是仅凭算法名称判断。

### 9.4 证书链与握手数据量

- 避免发送不必要的证书链内容。
- 确保中间证书完整。
- 合理选择密钥类型与证书链。
- 关注握手包大小、分片和高 RTT/丢包网络下的握手成功率。
- 不应为了减少字节而破坏客户端兼容性或证书验证。

## 10. TLS 故障排查

### 10.1 常见错误

| 现象/错误 | 常见原因 | 排查方向 |
|---|---|---|
| 证书过期 | 续期失败、部署滞后、节点时间错误 | 证书有效期、续期任务、节点时钟 |
| 主机名不匹配 | SAN 未覆盖访问域名、SNI 错误 | ClientHello SNI、证书 SAN |
| unknown CA | 缺少中间证书、客户端信任库不认可 | 证书链、根证书信任 |
| handshake failure | 版本/密码套件/签名算法不兼容 | ClientHello、ServerHello、TLS 日志 |
| protocol version | 客户端与服务端无共同 TLS 版本 | 支持版本和策略配置 |
| no application protocol | ALPN 没有共同协议 | ALPN 列表与代理配置 |
| 只在部分节点失败 | 证书分发不一致、节点时间/配置不同 | 节点版本、发布批次、SNI 路由 |
| 源站回源 TLS 失败 | Edge 未信任源站 CA、主机名验证失败 | 上游 CA、SNI、证书 SAN |
| 偶发握手超时 | 丢包、CPU 饱和、连接队列或握手资源不足 | RTT、重传、CPU、并发与队列 |

### 10.2 观测指标

建议按域名、地域、边缘节点、TLS 版本、客户端类型维度观察：
- TLS handshake attempts。
- Handshake success rate。
- Handshake latency p50/p95/p99。
- TLS alert/error code 分布。
- 证书剩余有效期和过期告警。
- 证书版本部署完成率。
- Session resumption rate。
- ALPN 协商结果分布。
- CPU、握手队列、连接数和网络重传。
- Edge 到 Origin 的 TLS 握手成功率和耗时。

### 10.3 排查流程

1. 明确失败发生在客户端到 Edge，还是 Edge 到 Origin。
2. 记录域名、时间、客户端 IP、边缘节点和请求 ID。
3. 检查 SNI、ALPN、TLS 版本和密码套件协商。
4. 检查证书 SAN、有效期、证书链和信任库。
5. 对比成功节点与失败节点的证书版本、配置版本和时间。
6. 查看 TLS Alert、CPU、连接队列、网络丢包和握手耗时。
7. 判断是否为客户端兼容性、证书发布、源站证书或网络问题。
8. 优先回滚错误证书/配置或切换健康节点，再逐步恢复。

## 11. Linux 与常用工具

### 11.1 OpenSSL 查看证书和握手

```bash
# 查看握手、证书链和 ALPN
openssl s_client -connect example.com:443 \
  -servername example.com \
  -alpn h2 \
  -showcerts

# 查看本地证书信息
openssl x509 -in server.crt -noout -subject -issuer -dates -ext subjectAltName

# 查看证书指纹
openssl x509 -in server.crt -noout -fingerprint -sha256
```

### 11.2 curl 验证 TLS 与协议

```bash
# 详细输出 TLS 与 ALPN
curl -v https://example.com/

# 指定 TLS 版本（具体选项取决于 curl 构建）
curl -v --tlsv1.2 --tls-max 1.2 https://example.com/
curl -v --tlsv1.3 --tls-max 1.3 https://example.com/

# 指定解析 IP，但仍保留域名用于 Host/SNI
curl -v --resolve example.com:443:203.0.113.10 https://example.com/
```

不要在生产排障中用 `-k` 作为长期解决办法；它会跳过证书验证，掩盖真实问题。

### 11.3 查看证书有效期

```bash
echo | openssl s_client -connect example.com:443 -servername example.com 2>/dev/null \
  | openssl x509 -noout -dates -subject -issuer
```

### 11.4 抓包与 TLS 解密

```bash
sudo tcpdump -i eth0 -nn -s 0 -w tls-handshake.pcap host <server-ip> and port 443
```

TLS 1.3 会加密 ServerHello 之后的大部分握手消息。普通抓包可观察 TCP 建连、ClientHello、ServerHello、Alert 等部分信息，但不能直接读取加密后的证书和 HTTP 内容。只有在合法授权的测试环境中结合会话密钥日志或 TLS 终止点日志才能解密分析。

## 12. Go HTTPS 工程实践

### 12.1 自定义 TLS 配置

Go 的 `crypto/tls` 提供 TLS 能力，`net/http` 负责 HTTP 客户端/服务端集成。

```go
tlsConfig := &tls.Config{
    MinVersion: tls.VersionTLS12,
    // ServerName 通常由请求目标主机名自动确定；
    // 只有特殊场景才显式设置。
}

transport := &http.Transport{
    TLSClientConfig:       tlsConfig,
    MaxIdleConns:          500,
    MaxIdleConnsPerHost:   100,
    MaxConnsPerHost:       200,
    IdleConnTimeout:       90 * time.Second,
    TLSHandshakeTimeout:   5 * time.Second,
}

client := &http.Client{
    Transport: transport,
    Timeout:   30 * time.Second,
}
```

注意：
- 以上参数仅为配置示意，需结合实际业务压测。
- 不要设置 `InsecureSkipVerify: true` 来绕过证书验证。
- 自定义证书校验应使用 `VerifyPeerCertificate` 或 `VerifyConnection` 时，必须清楚理解默认验证是否仍然执行；优先使用标准 RootCAs、ServerName 等配置。
- 生产服务应明确最低 TLS 版本、证书来源和信任根管理策略。

### 12.2 HTTPS 服务端证书加载

```go
srv := &http.Server{
    Addr:              ":443",
    Handler:           handler,
    ReadHeaderTimeout: 5 * time.Second,
    IdleTimeout:       90 * time.Second,
    TLSConfig: &tls.Config{
        MinVersion: tls.VersionTLS12,
    },
}

// 证书文件应受权限保护，并通过受控流程更新
err := srv.ListenAndServeTLS("server.crt", "server.key")
```

证书热更新可通过证书加载回调或安全的配置重载机制实现。更新过程应保证证书与私钥匹配、文件原子替换、加载失败保留旧版本，并记录版本和审计信息。

## 13. 高频面试问题

### Q1：HTTPS 为什么需要 TLS？

答题要点：TLS 提供传输机密性、完整性和服务器身份认证，避免明文传输和中间人篡改；业务授权仍由应用层负责。

### Q2：对称加密和非对称加密分别用于什么？

答题要点：对称加密高效，适合应用数据；非对称密码用于身份认证、签名和密钥交换相关机制。现代 TLS 通常协商共享秘密，再派生对称流量密钥。

### Q3：证书的作用是什么？

答题要点：证书把身份标识与公钥绑定，由 CA 签名；客户端验证信任链、SAN、有效期、用途和算法策略。

### Q4：证书链为什么需要中间 CA？

答题要点：根 CA 作为信任锚，通常离线保护；中间 CA 承担日常签发并形成链式信任。服务器需要发送客户端构建链所需的中间证书。

### Q5：SNI 和 SAN 有什么区别？

答题要点：SNI 是客户端在握手中声明希望访问的域名，帮助服务端选择证书；SAN 是证书声明其覆盖的身份，客户端用它验证访问主机名。

### Q6：TLS 1.2 与 TLS 1.3 握手有什么区别？

答题要点：TLS 1.3 将密钥交换材料前置到 ClientHello/ServerHello，减少握手往返；ServerHello 后多数握手消息加密，移除旧式密钥交换和弱算法。

### Q7：什么是前向保密？

答题要点：会话使用临时密钥交换材料，长期证书私钥泄露不应使历史会话可被直接解密。ECDHE 是典型实现。

### Q8：TLS 1.3 的 0-RTT 有什么风险？

答题要点：Early Data 可能被重放，不适合非幂等操作；应限制可发送请求类型，并结合幂等设计和重放防护。

### Q9：Session Ticket 是什么？

答题要点：服务端向客户端提供会话恢复材料，后续可通过 PSK 恢复握手；要治理票据密钥、过期、轮换和集群共享。

### Q10：ALPN 解决什么问题？

答题要点：在 TLS 握手阶段协商应用协议，如 h2 或 http/1.1，使双方确定后续协议解析方式。

### Q11：为什么 CDN 需要管理证书生命周期？

答题要点：大量域名、边缘节点和租户带来证书签发、续期、分发、加载、回滚、私钥隔离和到期监控问题。仅下发成功不够，还要从握手侧验证。

### Q12：客户端到 Edge 使用 HTTPS，Edge 到 Origin 也一定是 HTTPS 吗？

答题要点：不一定，两段连接独立配置；安全要求高时应启用回源 HTTPS，并验证源站证书链和主机名，防止回源链路被中间人攻击。

### Q13：证书明明有效，为什么浏览器仍然报错？

答题要点：可能 SAN 不匹配、缺中间证书、客户端信任库不同、SNI 选错证书、证书用途不符、节点时钟异常或算法策略不兼容。

### Q14：TLS 握手慢如何优化？

答题要点：先区分 TCP 与 TLS 建连耗时；复用连接、启用会话恢复、升级 TLS 1.3、优化证书链和握手 CPU、检查 RTT/丢包与服务端并发。

## 14. 故障场景演练

### 场景一：某域名仅部分 CDN 节点出现证书错误

排查框架：
1. 按边缘节点和发布批次统计失败率。
2. 比较各节点证书序列号、指纹、SAN、有效期和链。
3. 检查 SNI 到证书映射与配置版本。
4. 检查证书加载回调错误、文件权限和私钥匹配。
5. 回滚到上一个已验证证书版本，灰度重新发布。
6. 从真实客户端握手验证，不只看配置中心状态。

### 场景二：Edge 回源 HTTPS 失败，客户端到 Edge 正常

排查框架：
1. 分离两段 TLS 日志与指标。
2. 检查 Edge 使用的回源 SNI 是否正确。
3. 检查源站 SAN、证书链和 CA 信任配置。
4. 检查源站是否限制 TLS 版本、密码套件或客户端证书。
5. 通过 openssl/curl 在 Edge 网络环境复现。
6. 不要直接关闭证书验证作为修复。

### 场景三：TLS 1.3 上线后握手成功率下降

排查框架：
1. 按客户端类型、操作系统、地域和 TLS Alert 分类。
2. 检查旧客户端的 TLS 1.3、签名算法和曲线支持。
3. 检查中间代理、防火墙是否错误处理扩展或握手消息。
4. 对比灰度节点与旧配置。
5. 在兼容性与安全要求之间制定最低版本策略，逐步扩大流量。

### 场景四：证书自动续期成功，但线上仍然提示过期

排查框架：
1. 区分 CA 签发成功、控制面记录成功、边缘分发成功、进程加载成功和握手生效。
2. 检查边缘节点部署完成率和实际证书指纹。
3. 检查进程是否仍持有旧证书对象。
4. 检查域名是否被错误路由到旧节点或默认站点。
5. 建立到期前多阶段告警和线上握手探测。

## 15. 实验与动手练习

### 实验 A：查看 TLS 证书链

使用 openssl s_client 获取证书链，检查 Subject、Issuer、SAN、有效期和证书顺序。尝试访问错误 SNI 或使用 IP 访问，观察主机名验证差异。

### 实验 B：对比 TLS 1.2 与 TLS 1.3

使用 curl 或 openssl 指定 TLS 版本，记录：
- TCP 建连耗时。
- TLS 握手耗时。
- 协商版本和密码套件。
- 证书链大小。
- 完整握手与会话恢复差异。

### 实验 C：观察 SNI 与 ALPN

用 openssl s_client 分别指定不同 `-servername` 和 `-alpn` 参数，验证同 IP 多域名证书选择，以及 h2/http/1.1 协议协商。

### 实验 D：Go HTTPS 客户端

编写 Go 客户端访问测试 HTTPS 服务：
- 记录 TLS 版本、ALPN、握手耗时。
- 复用 Transport 与每次新建 Transport 做对照。
- 验证证书校验失败场景。
- 使用 Context 控制请求超时。
- 禁止通过跳过证书验证来“修复”错误。

### 实验 E：证书灰度发布模拟

在本地测试环境部署两个 TLS 服务节点：
- 节点 A 使用旧证书，节点 B 使用新证书。
- 模拟证书版本分发、加载失败和回滚。
- 从客户端分别访问节点并校验证书指纹。
- 验证控制面不可用时已有证书仍能完成握手。

## 16. 课后自测与验收标准

- [ ] 能解释 TLS 的机密性、完整性和身份认证。
- [ ] 能区分对称加密、非对称密码、哈希、HMAC、数字签名和 AEAD。
- [ ] 能解释 X.509 证书、SAN、Issuer、有效期和证书链。
- [ ] 能说明客户端如何验证证书链和主机名。
- [ ] 能画出 TLS 1.2 ECDHE 完整握手。
- [ ] 能画出 TLS 1.3 完整握手并说明 1-RTT。
- [ ] 能解释 ECDHE 和前向保密。
- [ ] 能说明 TLS 1.3 0-RTT 的重放风险与使用限制。
- [ ] 能解释 Session Ticket / PSK 会话恢复。
- [ ] 能区分 SNI、SAN 和 ALPN。
- [ ] 能设计 CDN 证书申请、续期、分发、灰度、回滚和私钥保护。
- [ ] 能区分客户端到 Edge 与 Edge 到 Origin 两段 TLS。
- [ ] 能使用 openssl、curl 和 tcpdump 排查证书与握手问题。
- [ ] 能提出 TLS 握手成功率、耗时和证书部署完成率的监控方案。

**验收要求：** 5 分钟讲清 TLS 1.2/1.3 握手差异；10 分钟讲清证书链验证与 SNI/ALPN；15 分钟设计一个多租户 CDN 证书生命周期与灰度发布系统。

## 17. 规范与延伸阅读

- RFC 8446：The Transport Layer Security (TLS) Protocol Version 1.3。
- RFC 5246：TLS 1.2（已由后续规范更新，作为历史协议机制参考）。
- RFC 5280：Internet X.509 Public Key Infrastructure Certificate and CRL Profile。
- RFC 6066：TLS Extensions（包含 SNI 等扩展）。
- RFC 7301：ALPN。
- RFC 6960：Online Certificate Status Protocol (OCSP)。
- RFC 9162：Certificate Transparency Version 2.0。
- RFC 8555：Automatic Certificate Management Environment (ACME)。
- Go 官方文档：`crypto/tls`、`crypto/x509`、`net/http`。

---

## 本课核心结论

1. HTTPS 使用 TLS 为 HTTP 提供机密性、完整性和身份认证，TLS 终止点决定明文信任边界。
2. 证书把域名身份与公钥绑定，客户端必须验证证书链、SAN、有效期和用途。
3. TLS 1.3 通过简化密钥交换和减少握手往返提升建连效率，但 0-RTT 存在重放风险。
4. SNI 用于服务端选择证书，SAN 用于客户端验证身份，ALPN 用于协商应用协议。
5. CDN 证书系统不仅是签发与下发，还必须具备私钥保护、灰度、回滚、边缘加载验证和全网到期监控。
