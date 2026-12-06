# 第二十六课：Linux 网络 IO 与 Socket 编程

> 目标：从 Linux 内核网络栈和文件描述符模型出发，理解 Socket 的生命周期、阻塞与非阻塞 IO、IO 多路复用及 Reactor，并能解释 Go 网络服务的底层运行机制。

## 1. 本课知识地图

- Socket 是什么：通信端点、文件描述符、内核 socket 对象。
- TCP 服务端与客户端：创建、绑定、监听、连接、收发、关闭。
- 阻塞 IO、非阻塞 IO、IO 多路复用、信号驱动 IO、异步 IO。
- `select`、`poll`、`epoll` 的数据结构、事件通知与适用边界。
- 水平触发（LT）与边缘触发（ET）。
- Reactor 与 Proactor 模型。
- Linux TCP 收发路径、缓冲区、背压与零拷贝概念。
- Go netpoll、goroutine 与 epoll 的协作。
- 高并发服务的连接管理、资源限制、超时和故障排查。

**本课边界：**本课主责是 Socket API、TCP 连接与收发缓冲区、阻塞/非阻塞 IO、epoll 就绪通知和 Reactor；接收/发送路径中的 DMA、驱动、NAPI、RSS/RPS、softirq 仅作为端到端路径概览，不在这里展开硬件队列与内核包处理细节，深入内容见 [Linux 第五十六课：网卡收发路径、NAPI 与高 PPS 排障](../05-linux/lesson-56-linux-nic-rx-tx-napi-softirq-rss-high-pps.md)。softirq 与应用线程的 CPU 竞争、亲和性和 cgroup throttling 见 [Linux 第五十七课](../05-linux/lesson-57-linux-cpu-scheduler-cfs-eevdf-affinity-numa-cgroup.md)。本课中的 Go netpoll 段落只解释网络 IO 抽象如何使用就绪通知；G/P/M、pollDesc、netpoller 与 scheduler 的 Runtime 内部协作见 [Go 第二十九课](../04-golang/lesson-29-go-runtime-gmp-gc-memory-concurrency.md)。

## 2. Socket 与文件描述符

Socket 是进程使用内核网络协议栈的接口。Linux 将 socket 暴露为文件描述符（FD），应用通过 `read/write`、`recv/send`、`accept` 等系统调用操作它。

需要区分三个层次：

1. **进程 FD 表**：FD 是进程级整数索引，指向内核打开文件对象。
2. **内核 socket 对象**：维护协议状态、收发缓冲区、超时和错误等信息。
3. **TCP 连接状态**：例如 LISTEN、ESTABLISHED、FIN_WAIT、TIME_WAIT；它不是 FD 本身。

同一个 TCP 连接通常由本地 IP/端口、远端 IP/端口及协议共同标识。监听 socket 与 accept 返回的已连接 socket 是不同对象：监听 socket 继续接收新连接，已连接 socket 负责某一条连接的数据传输。

## 3. TCP 服务端生命周期

典型服务端流程：

```mermaid
flowchart TD
    A[socket] --> B[setsockopt]
    B --> C[bind]
    C --> D[listen]
    D --> E[accept]
    E --> F[recv/read]
    F --> G[业务处理]
    G --> H[send/write]
    H --> I{连接继续?}
    I -->|是| F
    I -->|否| J[close]
    E -->|新连接| F
```

关键系统调用：

| 调用 | 作用 | 常见错误/关注点 |
|---|---|---|
| `socket` | 创建 socket FD | FD 耗尽、协议族/类型错误 |
| `setsockopt` | 设置 socket 选项 | 选项必须在合适生命周期设置 |
| `bind` | 绑定本地地址和端口 | EADDRINUSE、权限问题 |
| `listen` | 将 socket 置为监听状态 | backlog 与内核队列上限 |
| `accept` | 取出已完成连接 | 阻塞、EINTR、连接突发 |
| `connect` | 发起连接 | EINPROGRESS、超时、拒绝 |
| `recv/send` | 收发字节流 | 短读短写、EAGAIN、对端关闭 |
| `shutdown` | 关闭读/写方向 | 半关闭语义 |
| `close` | 释放 FD 引用 | 引用计数与 TCP 状态不能混为一谈 |

TCP 是字节流协议，不保留应用层消息边界。一次 send 不保证对应一次 recv；应用协议必须自行定义长度字段、分隔符或固定长度帧，并处理粘包/拆包。

### 3.1 backlog 与连接队列

Linux TCP 服务端可从两个队列理解连接建立：

- **SYN 队列**：保存收到 SYN、尚未完成握手的请求（具体实现受内核版本和 SYN cookies 等机制影响）。
- **Accept 队列**：保存已完成握手、等待应用 accept 的连接。

`listen(fd, backlog)` 的 backlog 主要影响已完成连接等待 accept 的队列上限；实际值还受内核参数限制。不要把 backlog 简化成“最大连接数”。

排查方向：

- `ss -lnt`：观察监听 socket 的 Recv-Q/Send-Q。
- `netstat -s`、内核计数器：观察 listen overflow、SYN cookies 等。
- 检查 accept 是否及时、业务线程是否被慢操作阻塞、CPU 是否饱和。

## 4. 五种 IO 模型

这里讨论的是一次网络 IO 操作从应用视角经历的等待和数据拷贝。传统教材常归纳为五类：

| 模型 | 等待方式 | 数据从内核到用户空间 | 特征 |
|---|---|---|---|
| 阻塞 IO | 系统调用等待数据就绪及拷贝完成 | 通常由调用线程完成 | 编程直观，线程容易被阻塞 |
| 非阻塞 IO | 未就绪立即返回 EAGAIN | 就绪后仍需调用 recv 等取数据 | 需要主动重试，忙轮询可能浪费 CPU |
| IO 多路复用 | select/poll/epoll 等待一组 FD 事件 | 收到就绪通知后再调用 recv | 单/少量线程管理大量连接 |
| 信号驱动 IO | 内核以信号通知事件 | 通常仍需应用调用 recv | 信号处理复杂，网络服务中较少作为主模型 |
| 异步 IO | 提交操作后由内核完成 IO 并通知结果 | 取决于具体 API/实现 | 真正完成通知，不等同于“非阻塞” |

**关键辨析：**

- 非阻塞描述单个 FD 操作未就绪时的行为。
- IO 多路复用描述一个线程如何等待多个 FD 的就绪事件。
- epoll 本身不替应用完成 TCP 数据读取；它通知“现在可以尝试读/写”。
- POSIX AIO、Linux native AIO、io_uring 的语义和适用对象不同，不应把它们统称为 epoll 式就绪通知。

## 5. select、poll、epoll

### 5.1 select

- 使用固定大小的 FD 集合（常见 glibc 接口受 FD_SETSIZE 限制，通常为 1024）。
- 每次调用需要传入/拷贝并检查集合；返回后应用遍历集合找出就绪 FD。
- 连接数大时，集合扫描和重复传递开销明显。
- 可移植性较好，适合规模较小或兼容性优先的场景。

### 5.2 poll

- 使用 pollfd 数组，不受 select 固定 FD_SETSIZE 位图限制。
- 每次调用仍需传递并遍历关注的 FD 数组。
- 解决了 select 的集合大小限制，但没有从根本上消除 O(n) 扫描成本。

### 5.3 epoll

典型流程：

1. `epoll_create1` 创建 epoll 实例。
2. `epoll_ctl` 添加、修改或删除关注的 FD 和事件。
3. `epoll_wait` 等待就绪事件并取得事件列表。
4. 应用对对应 FD 执行非阻塞读写，直到 EAGAIN（ET 模式尤其重要）。

优势是内核维护关注集合，并在就绪时向应用返回事件，不需要每次把完整 FD 集合重新传入。它并不意味着所有场景都严格 O(1)：事件数量、活跃比例、内核版本、FD 生命周期和应用处理成本都会影响实际性能。

| 对比 | select | poll | epoll |
|---|---|---|---|
| 关注集合 | 位图 | pollfd 数组 | 内核维护 |
| FD 数量限制 | 常见接口有 FD_SETSIZE 限制 | 无固定位图上限 | 受系统 FD/内存资源限制 |
| 等待时扫描 | 通常 O(n) | 通常 O(n) | 返回就绪事件集合 |
| 重复传递集合 | 是 | 是 | 否（通过 ctl 管理） |
| 常见适用 | 小规模/可移植 | 中小规模/简单场景 | Linux 高并发网络服务 |

## 6. LT 与 ET 触发模式

- **LT（Level Triggered，水平触发）**：只要 FD 仍处于就绪状态，后续 epoll_wait 仍可收到通知。若一次只读一部分数据，剩余数据仍会使其保持可读。
- **ET（Edge Triggered，边缘触发）**：关注状态从未就绪变为就绪等边沿变化；应用通常必须使用非阻塞 FD，并在一次通知后持续读/写，直到返回 EAGAIN。

ET 读事件的正确处理思路：

```c
for (;;) {
    ssize_t n = recv(fd, buf, sizeof(buf), 0);
    if (n > 0) {
        // 消费 n 字节；继续读取
    } else if (n == 0) {
        // 对端有序关闭连接
        close(fd);
        break;
    } else if (errno == EINTR) {
        continue;
    } else if (errno == EAGAIN || errno == EWOULDBLOCK) {
        // 当前已读空，等待下一次事件
        break;
    } else {
        // 处理连接错误
        close(fd);
        break;
    }
}
```

常见错误：ET 模式收到事件后只读一次就返回，缓冲区仍有数据却没有新的边沿通知，造成连接“卡住”。写事件也要正确处理短写和 EAGAIN，不能假设一次 send 写完全部数据。

## 7. Reactor 与 Proactor

### Reactor：就绪通知

核心思想：IO 事件就绪后通知应用，由应用执行读写和业务处理。

```mermaid
flowchart LR
    A[连接/读写事件] --> B[Demultiplexer]
    B --> C[Reactor 分发事件]
    C --> D[Handler 执行 read/write]
    D --> E[业务处理]
```

典型组成：

- Event Demultiplexer：select/poll/epoll。
- Reactor：等待并分发事件。
- Handler：处理连接、读写和业务状态。

### Proactor：完成通知

核心思想：应用提交异步 IO 操作，底层完成操作后通知应用处理结果。应用拿到的是操作完成结果，而不是仅仅“可以开始读写”。

对比：

| 维度 | Reactor | Proactor |
|---|---|---|
| 通知含义 | IO 已就绪 | IO 操作已完成 |
| 读写执行者 | 通常由应用/工作线程执行 | 由异步 IO 子系统执行 |
| 典型关联 | epoll | 完成队列式异步 IO |
| 复杂度 | 状态管理与事件分发 | 异步操作生命周期与取消管理 |

不要把“使用线程池”直接等同于 Proactor，也不要把 epoll 说成完成通知模型。

## 8. Linux TCP 收发路径与缓冲区

简化理解：

- 发送方向：应用写入 socket → 内核发送缓冲区 → TCP 分段/拥塞控制 → IP 层 → qdisc/网卡队列 → 网卡发送。
- 接收方向：网卡收包 → DMA/驱动/NAPI 等机制 → 协议栈处理 → socket 接收缓冲区 → 应用 recv 读取。

注意事项：

1. `SO_SNDBUF`、`SO_RCVBUF` 影响 socket 缓冲区行为；Linux 可能对设置值进行调整，需通过 getsockopt 验证。
2. 缓冲区大不等于吞吐一定高；还要考虑 RTT、带宽时延积（BDP）、拥塞窗口、应用消费速度和内存成本。
3. 接收端读取不及时会造成接收缓冲区积压，最终通过 TCP 接收窗口形成背压。
4. 发送端写入过快、下游链路慢，会造成发送缓冲区积压；应用应设置写超时、队列上限和过载策略。
5. `sendfile` 可减少文件内容在用户态与内核态之间的往返拷贝，但并非所有路径都绝对零拷贝；TLS、网卡、文件系统和内核版本都会影响实际路径。

## 9. Go 网络 IO：goroutine 与 netpoll

Go 的网络 API 看起来是同步调用：

```go
conn, err := net.Listen("tcp", ":8080")
if err != nil {
    log.Fatal(err)
}
for {
    c, err := conn.Accept()
    if err != nil {
        // 生产代码应区分临时错误、关闭和资源耗尽
        continue
    }
    go handle(c)
}
```

但 Go runtime 会将网络 FD 设置为非阻塞，并通过 runtime netpoller 与操作系统事件通知机制协作（Linux 上通常使用 epoll）。当 goroutine 执行网络读写而 FD 尚未就绪时，runtime 可以挂起该 goroutine；FD 就绪后再使其可运行。

需要掌握：

- goroutine 不等于一个内核线程；大量网络连接不要求一连接一线程。
- netpoll 负责网络 FD 就绪事件的等待与唤醒，调度器负责 goroutine 的运行。
- 网络读写 API 的阻塞感是语言运行时提供的抽象，不代表底层 FD 使用阻塞 IO。
- 文件 IO、DNS 解析、cgo 调用等路径不一定与 TCP netpoll 完全相同。
- goroutine 数量仍需治理：每连接缓冲、业务状态、定时器、队列和下游资源都消耗内存。

## 10. 高并发 Socket 服务设计要点

### 10.1 连接生命周期

- 建连：连接限速、握手超时、认证与准入。
- 运行：读写超时、心跳、最大帧长度、协议校验。
- 过载：限制连接数、每连接待发送队列、全局内存和任务队列。
- 关闭：主动关闭、对端关闭、异常关闭、服务优雅退出。
- 回收：清理 goroutine、定时器、缓冲区、FD 和连接索引。

### 10.2 常见瓶颈

| 症状 | 可能原因 | 观测方向 |
|---|---|---|
| accept 延迟/队列溢出 | accept 不及时、CPU 饱和、连接突发 | ss 监听队列、listen overflow |
| too many open files | 进程/系统 FD 上限或 FD 泄漏 | ulimit、/proc/PID/fd、lsof |
| 大量 CLOSE_WAIT | 应用未关闭本端 socket | ss 状态、连接关闭路径 |
| 大量 TIME_WAIT | 短连接频繁、主动关闭方集中 | ss、连接复用设计、端口范围 |
| CPU 高、吞吐低 | 忙轮询、频繁系统调用、拷贝或锁竞争 | perf、strace、CPU profile |
| 延迟持续升高 | 发送队列积压、下游慢、GC/调度抖动 | socket 队列、应用队列、P99 |
| 内存随连接数增长 | 每连接缓冲/状态过大、泄漏 | RSS、堆 profile、连接数与内存比 |

## 11. Linux 诊断命令

```bash
# 查看 TCP 监听与连接状态
ss -lnt
ss -ant state established
ss -s

# 查看进程 FD 上限与当前 FD
ulimit -n
ls /proc/<PID>/fd | wc -l
lsof -p <PID>

# 查看 TCP 统计
nstat -az
netstat -s

# 观察系统调用（短时间采样，避免生产环境长期高开销）
strace -f -c -p <PID>

# 抓取指定端口流量
tcpdump -i any -nn 'tcp port 8080'
```

命令输出要结合场景解释。例如 ESTABLISHED 数量高不必然是故障；TIME_WAIT 多也不必然意味着泄漏。应将连接状态、速率、队列、错误、延迟和资源曲线关联分析。

## 12. 容易混淆的面试点

1. **非阻塞 IO 与 IO 多路复用不是一回事**：前者是 FD 操作行为，后者是等待多个 FD 事件的机制。
2. **epoll 通知就绪，不负责替应用读取数据**。
3. **LT/ET 是触发语义，不是阻塞/非阻塞的同义词**；ET 实践中应使用非阻塞 FD。
4. **TCP 是字节流**：send/recv 次数与应用消息边界无关。
5. **backlog 不是服务端最大连接数**：还受 FD、内存、端口、CPU 和应用处理能力限制。
6. **Go 网络 API 看起来同步，不代表一个连接独占一个 OS 线程**。
7. **零拷贝是减少数据拷贝/上下文切换的技术方向，不代表数据完全不经过内核或不发生任何拷贝**。

## 13. 实验建议

### 实验 A：阻塞与非阻塞 Socket

1. 编写一个 TCP Echo Server。
2. 分别使用阻塞 socket 和 `O_NONBLOCK`。
3. 观察无数据时 recv 的行为：阻塞等待与 EAGAIN。
4. 记录 CPU 使用率，验证忙轮询的成本。

### 实验 B：select、poll、epoll 对比

1. 编写客户端批量建立连接，服务端分别使用 select/poll/epoll。
2. 控制连接总数和活跃连接比例。
3. 记录 CPU、内存、上下文切换、吞吐和 P99 延迟。
4. 固定机器、内核、编译参数和压测模型，避免把单次结果当成普遍结论。

### 实验 C：LT 与 ET

1. 使用非阻塞 socket 注册 epoll。
2. 客户端一次发送多段数据。
3. LT 模式下每次只读取部分数据，观察重复通知。
4. ET 模式下分别测试“只读一次”和“读到 EAGAIN”，观察未读完导致的停滞。

### 实验 D：Go netpoll 观察

1. 编写 Go TCP Echo Server。
2. 使用多个客户端建立长连接并周期性发送数据。
3. 观察 goroutine 数、FD 数、RSS、CPU、P99。
4. 使用 pprof 查看 goroutine 和 heap；结合 strace/perf 观察系统调用与调度行为。

## 14. 面试题与回答提纲

### Q1：select、poll、epoll 的区别？

从 FD 集合表达、内核是否持久维护关注集合、每次调用的数据传递、就绪事件获取和适用规模回答。不要只背 O(n)/O(1)，还要说明活跃连接比例和业务处理成本。

### Q2：epoll 为什么适合高并发网络服务？

它允许内核维护关注集合，并向应用返回就绪事件，减少每次等待时重复传递和扫描大量 FD 的开销。但性能仍受活跃事件数、系统调用频率、连接管理和应用逻辑影响。

### Q3：ET 为什么要求读到 EAGAIN？

ET 依赖状态边沿通知。如果收到通知后未把当前可读数据处理完，FD 可能持续处于就绪状态而不再产生新的边沿，导致剩余数据迟迟得不到处理。

### Q4：Reactor 和 Proactor 有什么区别？

Reactor 通知 IO 就绪，应用再执行 IO；Proactor 通知异步 IO 已完成。epoll 常用于 Reactor；完成队列式异步 IO 更接近 Proactor。

### Q5：Go 的 net.Conn 为什么可以像阻塞调用一样使用？

Go runtime 将网络 FD 设为非阻塞，并通过 netpoller 等待就绪；暂时不可读写时挂起当前 goroutine，就绪后唤醒。调用体验由 runtime 封装，底层不是简单的一连接一线程。

### Q6：服务端连接数上不去，如何排查？

先确认目标连接数和压测模型，再看 FD 上限、进程 FD 使用量、监听队列、SYN/accept 失败、端口和内存、CPU、goroutine/线程、应用准入限制及下游依赖；用 ss、nstat、日志和指标交叉验证。

### Q7：如何避免慢客户端拖垮服务？

设置读写超时、限制单连接缓冲和待发送队列、实施全局内存预算、慢消费者隔离、必要时丢弃低优先级消息或断开连接，并监控队列长度和写阻塞时间。

## 15. 2 分钟面试表达

Linux 高并发网络服务的核心是把连接管理、IO 等待和业务处理解耦。传统阻塞 IO 往往需要线程等待连接数据；非阻塞 IO 可以让未就绪的操作快速返回，但如果不断轮询会浪费 CPU。IO 多路复用通过 select、poll、epoll 等机制，让少量线程等待大量 FD 的事件。

在 Linux 上，epoll 通过 epoll_ctl 维护关注集合，epoll_wait 返回就绪事件。LT 在条件持续满足时可以重复通知；ET 更依赖状态变化，因此通常配合非阻塞 FD，并在收到事件后持续读写直到 EAGAIN。Reactor 是就绪通知模型，应用收到事件后执行 IO；Proactor 则是异步操作完成后通知应用。

Go 的网络 API 提供了同步风格的编程体验，但 runtime 会结合非阻塞 FD 和 netpoller，在 Linux 上利用 epoll 等机制等待网络事件，并挂起/唤醒 goroutine。因此大量连接不等于大量 OS 线程。不过仍然要管理每连接内存、FD、超时、慢客户端和下游背压。实际排障会结合 ss、nstat、lsof、pprof、tcpdump 和系统指标定位瓶颈。

## 16. 本课掌握检查表

- [ ] 能画出 TCP 服务端 Socket 生命周期并说明每个系统调用。
- [ ] 能区分阻塞、非阻塞、多路复用和异步 IO。
- [ ] 能准确比较 select、poll、epoll。
- [ ] 能解释 LT/ET，并写出读到 EAGAIN 的处理逻辑。
- [ ] 能区分 Reactor 与 Proactor。
- [ ] 能解释 Go netpoll 与 goroutine 的协作关系。
- [ ] 能使用 ss、nstat、lsof、strace、tcpdump 排查连接问题。
- [ ] 能从 FD、内存、队列、超时和背压角度设计高并发连接服务。

## 参考资料

- Linux man-pages：socket(7)、tcp(7)、epoll(7)、select(2)、poll(2)、accept(2)、recv(2)、send(2)。
- Linux Kernel Documentation：Networking。
- Go 官方文档：net、runtime/pprof。
- Go 源码：runtime/netpoll 与操作系统相关实现（应结合具体 Go 版本阅读）。
