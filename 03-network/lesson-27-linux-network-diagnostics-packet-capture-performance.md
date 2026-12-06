# 第二十七课：Linux 网络诊断、抓包与性能实战

> 目标：建立从应用症状到网卡、内核协议栈、TCP 连接和链路质量的分层排障方法；能够使用 ip、ss、tcpdump、ethtool、nstat、iperf3 等工具验证假设，而不是凭单一指标下结论。

**本课边界：**本课主责是工具使用、分层取证和跨层指标关联；Socket/epoll 与 TCP 连接队列机制见[第二十六课](lesson-26-linux-network-io-and-socket-programming.md)。本课会读取网卡驱动计数器、Ring、RSS 和 softirq 等证据，但 NIC DMA、NAPI、RSS/RPS/RFS/XPS 的内部处理路径见 [Linux 第五十六课](../05-linux/lesson-56-linux-nic-rx-tx-napi-softirq-rss-high-pps.md)；CPU run queue、IRQ affinity、NUMA 和 cgroup throttling 的机制见 [Linux 第五十七课](../05-linux/lesson-57-linux-cpu-scheduler-cfs-eevdf-affinity-numa-cgroup.md)。遇到具体故障时按证据链跨课程引用，不重复定义同一机制。

## 1. 本课知识地图

- 网络故障分层：应用、Socket、TCP/UDP、IP、路由、链路、网卡。
- 诊断顺序：确认影响面、建立时间线、定位故障域、验证根因、评估恢复。
- 地址与路由：ip addr、ip route、策略路由、邻居表。
- 连接与队列：ss、TCP 状态、Send-Q/Recv-Q、重传与拥塞。
- 抓包：tcpdump 过滤表达式、抓包范围、文件轮转、Wireshark 分析。
- 网卡与内核计数器：ethtool、ip -s link、nstat、/proc/net。
- 性能测量：RTT、丢包、吞吐、PPS、连接建立速率、P99。
- 常见故障：DNS、路由、MTU/PMTUD、防火墙、端口耗尽、网卡丢包、队列积压。
- CDN 场景：用户访问异常、边缘节点回源慢、节点间链路抖动、局部丢包。

## 2. 网络排障的基本方法

不要从“重启服务”或“抓一份全量包”开始。先把问题描述成可验证的现象：

1. **影响范围**：单用户、单运营商、单地域、单节点、单机房，还是全局？
2. **影响方向**：客户端到服务端、服务端到客户端、节点到源站，还是双向？
3. **时间特征**：持续故障、周期抖动、流量高峰、发布后出现，还是偶发？
4. **业务表现**：连接失败、首包慢、吞吐低、丢包、重置、超时，还是只有特定大包失败？
5. **基线对照**：同地域其他节点、同节点其他端口、同一目标不同网络、故障前后指标。

建议按以下顺序推进：

| 层次 | 核心问题 | 常用工具 |
|---|---|---|
| 应用 | 请求是否发出、是否被业务逻辑阻塞？ | 应用日志、APM、pprof |
| Socket | 连接是否建立、队列是否积压？ | ss、lsof |
| TCP/UDP | 重传、RST、窗口、超时是否异常？ | ss、nstat、tcpdump |
| IP/路由 | 地址、下一跳、路径是否正确？ | ip addr、ip route、ip neigh、traceroute |
| 链路/网卡 | 接口是否丢包、错误、队列拥塞？ | ip -s link、ethtool |
| 外部路径 | 运营商、跨地域、源站链路是否异常？ | mtr、多点探测、对端抓包 |

**原则：每个结论都要有证据。** ping 正常不能证明 TCP 应用正常；单端抓包看到重传，也不能直接证明本机网卡或对端就是根因。

## 3. 地址、路由与邻居表

### 3.1 检查接口和地址

```bash
ip -br addr
ip link show
ip -s link show dev eth0
```

关注：

- 接口是否 UP，地址、掩码、MTU 是否符合预期。
- RX/TX errors、dropped、overruns 是否持续增长。
- 容器、虚拟网卡、物理网卡之间是否存在多层转发。

计数器应比较一段时间内的增量，不要只看累计值。接口重置、驱动重载或主机重启可能使计数器归零。

### 3.2 路由选择

```bash
ip route
ip route get 203.0.113.10
ip rule
ip route show table all
```

- `ip route get` 可以查看到指定目标时内核实际选择的路由、出口接口和源地址。
- 多网卡、多出口、策略路由环境中，不能只看 main 路由表。
- 检查默认路由、网关、源地址选择、策略规则和隧道/VPN 路由。

### 3.3 邻居表（ARP / NDP）

```bash
ip neigh show
ip neigh get 192.0.2.1 dev eth0
```

邻居项处于 INCOMPLETE、FAILED，可能意味着二层邻居解析失败；但还需结合 VLAN、网关、交换机和抓包验证。不要把 ARP 问题误判为 DNS 问题。

## 4. 使用 ss 观察连接和队列

### 4.1 常用命令

```bash
# 汇总 socket 状态
ss -s

# TCP 监听端口及监听队列
ss -lnt

# 已建立连接，显示进程信息
ss -ntp state established

# 查看重传、RTT、拥塞窗口等 TCP 信息
ss -ti

# 查看指定端口
ss -ntpi '( sport = :8080 or dport = :8080 )'

# 查看某个状态的连接
ss -ant state time-wait
ss -ant state close-wait
```

### 4.2 Recv-Q / Send-Q 的解释

- 对 LISTEN socket，Recv-Q 通常表示已完成握手、等待 accept 的连接数量；Send-Q 通常表示监听队列上限（具体展示受内核和工具版本影响）。
- 对已连接 TCP socket，Recv-Q 表示已到达本机、尚未被应用读取的数据；Send-Q 表示已由应用写入、尚未被对端确认的数据。
- 已连接 socket 的 Send-Q 持续增长，可能与对端接收慢、链路拥塞、丢包或应用发送过快有关。
- Recv-Q 持续增长，可能意味着应用读取不及时、线程/协程调度受阻或业务处理速度不足。

队列是定位线索，不是根因。需要与应用消费速率、TCP 窗口、重传、CPU 和对端状态联合判断。

## 5. TCP 统计与内核计数器

```bash
# TCP/IP 统计快照
nstat -az

# 传统统计
netstat -s

# 内核协议统计文件
cat /proc/net/snmp
cat /proc/net/netstat
```

重点关注的计数器类别：

- TCP 重传：例如 TcpRetransSegs。
- 主动/被动连接建立：ActiveOpens、PassiveOpens。
- 连接失败/重置：AttemptFails、EstabResets、OutRsts。
- 监听队列溢出：ListenOverflows、ListenDrops（具体字段依内核版本而异）。
- IP 层丢弃、分片和重组异常。

注意：

1. 计数器通常是累计值，重点看单位时间增量和增速。
2. 重传增加不等于本机出口丢包；可能由路径丢包、乱序、拥塞或对端问题触发。
3. 不同 Linux 内核版本的字段、语义和统计口径可能不同，应以当前系统文档和源码为准。
4. 统计值需要按接口、连接、目标地址和时间窗口进一步归因。

## 6. tcpdump 抓包实战

### 6.1 基础抓包

```bash
# 指定接口、数字地址和端口
sudo tcpdump -i eth0 -nn 'tcp port 443'

# 指定主机
sudo tcpdump -i eth0 -nn 'host 203.0.113.10'

# 只看 SYN（不含 ACK）
sudo tcpdump -i eth0 -nn 'tcp[tcpflags] & (tcp-syn|tcp-ack) == tcp-syn'

# 查看 RST
sudo tcpdump -i eth0 -nn 'tcp[tcpflags] & tcp-rst != 0'

# 保存 pcap，供 Wireshark 分析
sudo tcpdump -i eth0 -nn -s 0 -w /tmp/trace.pcap 'host 203.0.113.10 and tcp port 443'

# 读取 pcap
tcpdump -nn -r /tmp/trace.pcap
```

过滤表达式中的逻辑关系要明确括号。抓包前确认接口、方向、目标和时间窗口，避免无关流量淹没证据。

### 6.2 生产环境抓包控制

```bash
# 限制抓包时长和文件大小，达到大小后轮转
sudo timeout 60 tcpdump -i eth0 -nn -s 128 \
  -C 100 -W 3 -w /tmp/capture.pcap 'tcp port 443'
```

建议：

- 先窄过滤器，再逐步扩大范围。
- 仅在需要完整载荷时使用 `-s 0`；普通 TCP 时序分析通常不需要保存全部业务载荷。
- 使用权限控制、脱敏和加密存储；pcap 可能包含 Cookie、Token、个人数据或业务内容。
- 控制磁盘空间、抓包时长和 CPU 开销；高 PPS 环境下抓包本身可能丢包或影响性能。
- 记录抓包主机时钟、时区、接口和过滤条件；多机对照需要校准时间。

### 6.3 Wireshark 重点观察

常见显示过滤器：

- `tcp.analysis.retransmission`：重传分析标记。
- `tcp.analysis.fast_retransmission`：快速重传标记。
- `tcp.analysis.duplicate_ack`：重复 ACK。
- `tcp.flags.reset == 1`：RST。
- `tcp.flags.syn == 1 && tcp.flags.ack == 0`：初始 SYN。
- `dns`：DNS 报文。
- `icmp`：ICMP 报文。

重点分析：

1. 三次握手是否完成，SYN 到 SYN-ACK 的时间是否异常。
2. 是否存在重传、重复 ACK、乱序、零窗口和窗口更新。
3. FIN/RST 是谁发起，发生在请求哪个阶段。
4. 应用请求发出到首个响应字节的时间。
5. 是否出现 MSS、窗口缩放、SACK、时间戳等 TCP 选项差异。

Wireshark 的 TCP Analysis 是基于抓到的报文进行推断；抓包点丢包、非对称路由、网卡卸载都会影响分析结果，不能把每个标记都当成绝对事实。

## 7. 网卡与链路层诊断

### 7.1 网卡统计

```bash
ip -s link show dev eth0
ethtool -i eth0
ethtool eth0
ethtool -S eth0
```

关注：

- 驱动和固件版本、链路速率、双工模式。
- RX/TX errors、dropped、missed、no buffer。
- ring buffer、队列数量、中断和 RSS 配置。
- CRC、frame、carrier 等链路错误计数（字段依驱动而异）。

不要直接套用某个网卡厂商的计数器名称；先确认驱动提供哪些字段及其含义。

### 7.2 MTU 与路径 MTU

- MTU 是链路层可承载的 IP 包大小；MSS 是 TCP 单段数据部分的最大长度，通常会扣除 IP/TCP 首部。
- IPv4 分片、IPv6 路径 MTU 发现机制不同；IPv6 路由器不会替转发包进行分片。
- PMTUD 依赖必要的 ICMP 错误报文。如果 ICMP 被错误过滤，可能出现小包正常、大包卡住的 PMTU black hole。

检查：

```bash
ip link show dev eth0
tracepath 203.0.113.10
# Linux ping：指定 ICMP 数据长度并禁止分片（IPv4）
ping -M do -s 1472 203.0.113.10
```

以太网 MTU 1500 时，IPv4 + ICMP 常见数据长度测试值为 1472（不含 IP/ICMP 首部）；实际还要考虑隧道、PPPoE、VPN、IPv6 等额外开销。不要在生产环境未经评估就修改 MTU。

## 8. RTT、丢包与路径诊断

```bash
ping -c 20 203.0.113.10
traceroute -n 203.0.113.10
mtr -rwzc 100 203.0.113.10
```

解释边界：

- ping 测量 ICMP 往返时间，不等于 TCP/HTTPS 请求延迟。
- traceroute/mtr 中间跳丢包，可能只是路由器对探测报文限速；若后续跳和终点正常，不能直接判定该跳转发丢包。
- 终点持续丢包、应用 TCP 重传和业务失败同时出现，证据更强。
- 单条路径结果不能代表某运营商、地域或全部用户。

建议从多个探测点执行相同测试，并与真实业务请求、TCP 连接统计、服务端日志进行时间对齐。

## 9. iperf3：测量链路吞吐

服务端：

```bash
iperf3 -s
```

客户端：

```bash
# 单 TCP 流，持续 30 秒
iperf3 -c 203.0.113.10 -t 30

# 反向测试（服务端向客户端发送）
iperf3 -c 203.0.113.10 -t 30 -R

# 多并发流
iperf3 -c 203.0.113.10 -t 30 -P 4

# UDP 测试，指定目标速率
iperf3 -c 203.0.113.10 -u -b 500M -t 30
```

测试注意事项：

- 先测单流，再测多流；多流更高不代表单连接业务也能达到该吞吐。
- UDP 测试必须关注接收端丢包、抖动和实际接收速率，不能只看发送端目标速率。
- 测试前确认链路容量、CPU、网卡速率、虚拟化限速和对端资源。
- 不要在共享生产链路上直接发起高带宽压测；先审批并限定速率、时段和目标。
- iperf3 测的是测试端点之间的网络能力，不等于 CDN 业务吞吐或用户 QoE。

## 10. 高频故障场景与排查路径

### 场景 A：TCP 建连超时

排查顺序：

1. 客户端是否发出 SYN？客户端抓包确认。
2. 服务端是否收到 SYN？服务端抓包确认。
3. 服务端是否发出 SYN-ACK？检查监听状态、防火墙、SYN 队列和路由。
4. 客户端是否收到 SYN-ACK 并发出 ACK？
5. 若服务端收到 SYN 但未完成握手，检查内核队列、SYN cookies、资源和异常流量。
6. 若三次握手完成但应用仍超时，转向 accept、业务线程/协程、鉴权和下游依赖。

### 场景 B：连接成功，但请求首包慢

- 对齐客户端请求时间、服务端收到请求时间、业务处理开始/结束时间、首字节发送时间。
- 检查 DNS、TLS 握手、连接复用、服务端排队和下游调用。
- 用抓包区分网络往返时间与服务端处理时间。
- 检查 TCP 重传、窗口、拥塞和发送队列。

### 场景 C：吞吐低、重传高

- 对照单流/多流 iperf3，确认是否为单流限制。
- 查看 ss -ti 的 RTT、重传、拥塞窗口等信息。
- 对比两端抓包，判断报文在哪一段消失或延迟。
- 检查网卡丢包、CPU softirq、队列、限速策略和路径变化。
- 根据 BDP 判断窗口是否足够；不要只通过增大 socket buffer 盲目调参。

### 场景 D：小请求正常，大文件下载卡住

- 怀疑 MTU/PMTUD、隧道封装开销或 ICMP 过滤。
- 使用不同长度的 DF 探测，逐步确定可达包长。
- 检查 TCP MSS、重传和 ICMP Fragmentation Needed / Packet Too Big。
- 对比不同网络、不同出口和不同协议路径。

### 场景 E：大量连接但服务端响应慢

- 看 accept 队列、Recv-Q/Send-Q、FD、CPU、softirq 和应用队列。
- 区分连接数高与活跃请求数高。
- 检查慢客户端、每连接缓冲、goroutine 数、GC 和下游背压。
- 结合限流、连接准入、超时和队列上限处理过载。

## 11. CDN 场景化排障

### 11.1 用户访问某个边缘节点慢

采集同一请求的：

- 用户地域、运营商、出口 IP、DNS 解析结果。
- 命中的边缘节点 IP、连接建立耗时、TLS 耗时、TTFB、下载耗时。
- 边缘节点 CPU、网卡、TCP 重传、连接队列和出口带宽。
- 同节点其他用户、同地域其他节点的对照结果。

先判断是调度错误、用户到边缘链路问题、边缘节点负载问题，还是缓存未命中导致回源慢。

### 11.2 边缘节点回源慢

从边缘节点执行：

```bash
dig origin.example.com
ip route get <origin_ip>
curl -sS -o /dev/null -w \
  'dns=%{time_namelookup} connect=%{time_connect} tls=%{time_appconnect} ttfb=%{time_starttransfer} total=%{time_total}\n' \
  https://origin.example.com/path
ss -ti dst <origin_ip>
```

再结合源站侧日志与抓包，区分 DNS、建连、TLS、源站处理、回源链路和响应下载阶段。注意 curl 的计时字段是客户端视角的阶段累计时间，不能简单相加或直接等同于纯网络时延。

### 11.3 区域性丢包或抖动

- 按运营商、地域、节点和目标网段聚合，而不是只看全局平均值。
- 多探测点对照同一目标，识别问题是否集中在某一入口或出口。
- 将 mtr、TCP 重传、接口错误和业务 QoE 按时间关联。
- 若只在某条跨网路径出现，保留双端抓包、路由变化和时间窗口证据，便于与网络服务商协同。

## 12. 诊断记录模板

每次线上排障建议记录：

| 字段 | 内容 |
|---|---|
| 现象 | 用户可感知症状、错误码、开始时间 |
| 影响面 | 地域、运营商、节点、业务、比例 |
| 对照组 | 正常节点/地域/运营商/请求 |
| 初始假设 | DNS、路由、丢包、过载、应用等 |
| 证据 | 命令、抓包、指标、日志及时间范围 |
| 根因 | 已验证的直接原因及证据链 |
| 处置 | 临时恢复与长期修复 |
| 验证 | 指标恢复、用户请求成功、回归测试 |
| 预防 | 告警、自动化检测、容量或架构改进 |

## 13. 容易混淆的面试点

1. ping 丢包不必然等于业务丢包；ICMP 可能被限速或过滤。
2. mtr 中间节点丢包不等于该节点转发丢包；看终点及后续路径。
3. TCP 重传是现象，不是根因；需要双端抓包和路径证据。
4. Send-Q 持续增长表示发送数据未被确认，不等于应用 send 调用失败。
5. 网卡 dropped、TCP retrans、应用超时属于不同层次，不能直接画等号。
6. 单端抓包可能受到非对称路由、卸载特性和抓包丢包影响。
7. iperf3 的带宽结果不能直接代表真实业务的首包延迟和 QoE。
8. 小包正常、大包异常时，应考虑 MTU/PMTUD black hole。
9. 累计计数器要看增量、速率和时间关联，不应只比较绝对值。
10. 抓包文件可能包含敏感业务数据，必须控制范围、权限和保留时间。

## 14. 实验建议

### 实验 A：TCP 建连与关闭抓包

1. 启动一个 TCP 服务端和客户端。
2. 使用 tcpdump 抓取握手、数据传输和连接关闭。
3. 标记 SYN、SYN-ACK、ACK、FIN、RST。
4. 主动停止客户端/服务端，比较不同关闭方向的报文序列。

### 实验 B：制造慢消费者与队列积压

1. 编写 TCP 服务端，故意降低读取速度。
2. 客户端持续发送数据。
3. 观察服务端 Recv-Q、客户端 Send-Q、TCP 窗口和发送速率。
4. 恢复读取速度，观察队列是否回落。

### 实验 C：iperf3 单流与多流

1. 在两台可控机器上启动 iperf3。
2. 分别测试单流、多流、反向和 UDP。
3. 记录吞吐、CPU、重传、丢包、抖动。
4. 解释不同测试结果的原因和边界。

### 实验 D：MTU / PMTU 验证

1. 在自有测试环境中确认接口 MTU。
2. 使用 DF 探测逐步改变包长。
3. 观察 ICMP 错误、tracepath 结果和 TCP 大包传输。
4. 记录隧道/虚拟网络对有效 MTU 的影响。

### 实验 E：网卡与内核计数器

1. 记录 ip -s link、ethtool -S、nstat 的初始值。
2. 执行受控流量测试。
3. 再次采集并计算增量。
4. 区分接口丢包、协议栈丢弃和 TCP 重传。

## 15. 面试题与回答提纲

### Q1：线上接口超时，你如何从网络层排查？

先明确影响范围和时间窗口，再拆解 DNS、TCP 建连、TLS、请求发送、服务端处理和响应下载阶段。通过 curl 分段耗时、ss、tcpdump、服务端日志和指标建立证据链；从客户端与服务端双端对照，判断问题位于哪一段。最后验证根因并观察恢复。

### Q2：tcpdump 看到 TCP 重传，如何定位？

先确认重传报文的方向、序列号和时间间隔；再结合重复 ACK、SACK、RTT、窗口和两端抓包，判断报文是未到达、ACK 未返回还是乱序。检查接口丢包、路由、拥塞、限速和对端负载。不能仅凭单端重传标记断言本机出口丢包。

### Q3：mtr 某一跳丢包 50%，但终点不丢包，说明什么？

该跳可能对发往自身控制平面的探测报文限速或低优先级处理，而正常转发流量没有同等丢包。应观察后续各跳和终点；只有丢包持续传递到终点并与业务异常相互印证，才支持路径转发丢包判断。

### Q4：如何判断是网卡丢包还是 TCP 重传？

网卡统计关注接口/驱动层的 RX/TX errors、dropped、missed 等；TCP 重传是传输层对未确认数据的恢复行为。对比计数器增量、抓包、softirq、队列和双端数据，确定是否存在因果关系。没有网卡错误也不能排除链路中间设备丢包。

### Q5：为什么小包正常、大包超时？

可能是路径 MTU 低于发送端假设，且 PMTUD 所需 ICMP 报文被过滤，形成 PMTU black hole。应通过 DF 探测、tracepath、双端抓包检查 ICMP、MSS 和隧道封装开销。

### Q6：如何判断网络慢还是服务端处理慢？

用客户端分阶段计时和服务端时间戳拆分 DNS、connect、TLS、TTFB、响应下载；服务端同时记录请求排队、业务处理和下游调用耗时。结合双端抓包判断数据到达与响应发出的时间，避免将 TTFB 全部归因于网络。

### Q7：CDN 边缘节点回源慢如何定位？

先按域名解析、路由、TCP 建连、TLS、源站处理、响应下载分段。对照多个边缘节点和源站日志，检查 DNS 结果、回源连接池、TCP 重传、连接复用、源站负载和跨网链路。区分缓存未命中导致的回源请求增加与回源链路自身退化。

## 16. 2 分钟面试表达

网络排障我会先明确影响范围、方向和时间窗口，再按应用、Socket、TCP、IP 路由、链路网卡分层定位。先用应用日志和分阶段耗时确定是 DNS、建连、TLS、TTFB 还是下载阶段；用 ss 看连接状态、收发队列和 TCP 指标；用 nstat 观察重传、连接失败和监听队列溢出等计数器的增量；用 ip route get、ip neigh、mtr 检查路由和路径；必要时在客户端与服务端双端抓包，分析握手、重传、窗口、RST 和 MTU 相关 ICMP。

对于网卡问题，会结合 ip -s link、ethtool -S 和 CPU softirq 观察接口及驱动计数器；对于链路吞吐，会在可控环境用 iperf3 区分单流、多流和 UDP 能力。CDN 场景还要区分用户到边缘、边缘到源站两段链路，并把探测结果与业务 QoE、节点指标和源站日志对齐。最终结论必须由多层证据相互印证，而不是依据 ping 或单个重传指标下判断。

## 17. 本课掌握检查表

- [ ] 能按应用、Socket、TCP、IP、链路和网卡分层排障。
- [ ] 能使用 ip addr、ip route get、ip neigh 检查地址与路由。
- [ ] 能解释 ss 中 LISTEN 与 ESTABLISHED 的 Recv-Q / Send-Q。
- [ ] 能通过 nstat 比较 TCP 计数器增量。
- [ ] 能编写 tcpdump 过滤表达式并安全保存 pcap。
- [ ] 能在 Wireshark 中识别握手、重传、重复 ACK、零窗口和 RST。
- [ ] 能使用 ethtool、ip -s link 检查网卡统计。
- [ ] 能解释 MTU、MSS、PMTUD 与 PMTU black hole。
- [ ] 能正确解释 ping、traceroute、mtr 的证据边界。
- [ ] 能使用 iperf3 测试单流、多流、反向和 UDP。
- [ ] 能定位 TCP 建连超时、首包慢、吞吐低和大包卡顿。
- [ ] 能将网络诊断方法应用到 CDN 用户访问和回源链路。

## 参考资料

- Linux man-pages：ip(8)、ss(8)、tcpdump(8)、ip-route(8)、ip-neighbour(8)、nstat(8)。
- Linux Kernel Documentation：Networking、Scaling in the Linux Networking Stack。
- tcpdump / libpcap 官方文档。
- Wireshark User's Guide 与 Display Filter Reference。
- iperf3 官方文档。
- RFC 1191（IPv4 Path MTU Discovery）、RFC 8201（IPv6 Path MTU Discovery）、RFC 9293（TCP）。
