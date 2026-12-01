# 第五十三课：Linux 进程生命周期、信号与资源限制实战

> 学习目标：从 Linux 进程模型出发，理解进程创建与退出、信号交付、文件描述符继承和资源限制；能够分析僵尸进程、FD 耗尽、进程被 OOM 终止及服务无法创建新线程等生产问题。重点放在主机与内核机制，网络协议和 Kubernetes 对象不在本课展开。

## 1. 知识地图与边界

本课覆盖：

- 进程、线程、PID/TID、父子关系与进程状态。
- `fork`、`execve`、`wait/waitpid` 与 Copy-on-Write。
- 僵尸进程、孤儿进程、进程组和 Session。
- 信号的来源、屏蔽、处理、默认动作及安全边界。
- 文件描述符表、继承、CLOEXEC 和资源泄漏。
- RLIMIT、ulimit、systemd 限制与 cgroup v2。
- OOM Killer、memory.events、PSI 与故障证据链。
- pipe、FIFO、共享内存和 Unix Domain Socket 等 IPC 选型。

与相邻课程的分工：

- [Linux 性能分析与故障排查](lesson-28-linux-performance-analysis-troubleshooting.md)侧重指标、工具和性能定位；本课解释进程及资源控制的底层机制。
- [网络协议模块](../03-network/README.md)负责 TCP、Socket、epoll 和网络收发路径；本课只讨论 FD 的通用生命周期与资源上限。
- [云原生模块](../11-cloud-native/README.md)负责容器和 Kubernetes 的平台行为；本课解释其依赖的 Linux 进程、namespace、cgroup 与信号机制。

## 2. 进程与线程：内核调度的执行实体

### 2.1 基本概念

- 进程是资源与地址空间等执行环境的组织单位。
- Linux 内核以 task（任务）作为调度实体；线程是共享部分进程资源的一组 task。
- 同一线程组中的线程通常共享虚拟地址空间、文件描述符表、信号处理 disposition 等资源，但拥有各自的栈、寄存器上下文、线程 ID 和调度状态。
- 用户态常说的 PID 通常表示线程组 ID；具体线程可通过 TID 标识。Linux 中每个线程都有内核 task 结构。

常用观察命令：

```bash
ps -eo pid,ppid,pgid,sid,stat,nlwp,comm --sort=pid
ps -T -p <PID>
cat /proc/<PID>/status
ls /proc/<PID>/task
```

不要把“一个进程”等同于“一个线程”。排查线程数异常时，应同时观察进程线程数、线程栈、FD、内存和应用任务队列。

### 2.2 常见进程状态

| 状态 | 含义 | 排查提示 |
|---|---|---|
| R | Running 或 Runnable | 正在运行或等待 CPU |
| S | Interruptible Sleep | 可被信号唤醒的睡眠 |
| D | Uninterruptible Sleep | 常见于内核 IO 等待；普通信号通常不能立即打断 |
| T | Stopped | 被作业控制或信号停止 |
| t | Tracing Stop | 被调试/跟踪机制暂停 |
| Z | Zombie | 已退出但父进程尚未回收退出状态 |
| X | Dead | 短暂内部状态，通常不会作为稳定观测状态 |

状态是瞬时观测，不应仅凭一次 `ps` 输出断定根因。D 状态需要结合 `wchan`、内核栈、存储和设备状态继续分析。

## 3. fork、exec 与进程退出

### 3.1 fork：创建子进程

`fork()` 创建一个子进程。父子进程从 fork 返回点继续执行，但返回值不同：

- 父进程得到子进程 PID。
- 子进程得到 0。
- 失败时父进程得到 -1，并设置 errno。

现代 Linux 通常通过 Copy-on-Write（写时复制）降低创建成本：父子进程最初可以共享只读映射的物理页；当任一方写入时，再触发复制。它不意味着 fork 完全没有成本，页表复制、内核对象管理和后续缺页仍有开销。

### 3.2 exec：替换当前进程映像

`execve()` 不创建新 PID，而是用新程序映像替换当前进程的地址空间。成功后不会返回；失败才返回错误。

常见启动模式是：

1. 父进程 fork 子进程。
2. 子进程设置必要的 FD、环境和工作目录。
3. 子进程 exec 启动目标程序。
4. 父进程通过 wait/waitpid 回收子进程。

`exec` 默认会保留未设置 close-on-exec 的文件描述符，因此启动子进程前要明确哪些 FD 应继承。

### 3.3 wait 与僵尸进程

子进程退出后，内核需要保留其退出状态，等待父进程通过 `wait()` 或 `waitpid()` 回收。父进程长期不回收，子进程会以 Zombie 状态存在。

僵尸进程已经停止执行，不再持有其原有用户态地址空间，但会保留少量内核进程表信息和 PID。大量僵尸进程可能耗尽 PID/进程表资源。

定位：

```bash
ps -eo pid,ppid,stat,comm | awk '$3 ~ /^Z/'
ps -o pid,ppid,stat,wchan:24,cmd -p <PID>
```

处理原则：

- 查明父进程是谁，修复其子进程回收逻辑。
- 对长期运行的服务，检查是否正确处理 SIGCHLD，或是否使用 wait/waitpid 循环回收已退出子进程。
- 不能通过直接向 Zombie 发送 SIGKILL 解决问题；Zombie 已经退出，必须由父进程回收，必要时处理父进程生命周期。

孤儿进程是父进程先退出、子进程仍在运行的进程；它会被重新托管给适当的 subreaper 或 PID namespace 的 init 进程。孤儿进程不等于僵尸进程。

## 4. 信号：异步通知与安全处理

### 4.1 信号的用途

信号是内核向进程/线程传递事件通知的一种机制，常见来源包括终端、内核、其他进程和定时器。

| 信号 | 常见用途 | 默认动作（典型） |
|---|---|---|
| SIGTERM | 请求进程终止 | 终止 |
| SIGINT | 终端中断（Ctrl-C） | 终止 |
| SIGQUIT | 终端退出并可能生成 core | 终止并生成 core |
| SIGKILL | 强制终止 | 终止，不可捕获/屏蔽 |
| SIGSTOP | 强制暂停 | 暂停，不可捕获/屏蔽 |
| SIGCHLD | 子进程状态变化通知 | 默认动作是忽略；显式设为 SIG_IGN 或使用 SA_NOCLDWAIT 会改变僵尸回收语义 |
| SIGHUP | 终端断开或应用约定的重载通知 | 默认终止 |

默认动作会受具体信号和进程上下文影响；SIGKILL、SIGSTOP 不能被捕获、阻塞或忽略。不要把 SIGHUP 在所有程序中都理解为“重载配置”，那是应用约定。

### 4.2 发送信号与排查

```bash
kill -TERM <PID>       # 请求优雅退出
kill -0 <PID>          # 检查 PID 是否存在及当前用户是否有权限
kill -KILL <PID>       # 最后手段：强制终止
kill -HUP <PID>        # 仅当应用定义了 HUP 行为时使用
```

`kill -0` 不会发送实际信号；它只执行存在性和权限检查。PID 可能在检查后退出，不能将检查结果当作后续操作的原子保证。

生产处置优先 SIGTERM，观察退出进度和资源释放；只有确认进程无法按预期退出且评估影响后，才考虑 SIGKILL。

### 4.3 信号处理的安全边界

信号处理函数可能在程序任意执行点被异步打断。处理函数中应尽量只做最小且异步信号安全的操作：

- 不要在 handler 中调用普通日志库、malloc/free、复杂锁或非 async-signal-safe 函数。
- 不要假设 handler 与主线程之间的普通变量访问天然安全。
- 常见设计是 handler 只设置可安全处理的标志，或通过 self-pipe/eventfd 等方式通知主循环；具体实现要符合语言和平台的信号安全规则。
- Go 程序通常使用 `os/signal` 将信号通知到 channel，再由正常 goroutine 执行优雅关闭逻辑，不应自行覆盖 Go runtime 的信号处理机制。

## 5. 文件描述符与资源泄漏

### 5.1 FD 的本质

文件描述符（FD）是进程 FD 表中的整数索引，指向内核打开文件描述（open file description）。后者维护文件偏移、状态标志等信息，并关联具体文件、管道或 Socket 等内核对象。

```bash
ls -l /proc/<PID>/fd
cat /proc/<PID>/limits
lsof -p <PID>
ls /proc/<PID>/fd | wc -l
```

通过 fork 创建子进程时，子进程会继承父进程打开的 FD；父子 FD 通常引用同一个 open file description，因此可能共享文件偏移和部分状态。通过 exec 启动新程序时，默认保留 FD，除非设置 close-on-exec。

### 5.2 CLOEXEC 与泄漏防护

- 对不应传给子进程的 FD，创建时优先使用带 CLOEXEC 的接口或原子设置 close-on-exec。
- 仅在创建后再调用 `fcntl(F_SETFD, FD_CLOEXEC)`，在多线程程序中可能存在 fork/exec 竞争窗口。
- 子进程启动时显式关闭无关 FD；父进程在不再需要时关闭自己的副本。
- 对管道而言，只要仍有写端 FD 打开，读端就可能收不到 EOF；多余的继承 FD 会导致进程看似“读不完”。

### 5.3 FD 上限

`RLIMIT_NOFILE` 限制进程可打开的 FD 数量。常见查看方式：

```bash
ulimit -Sn
ulimit -Hn
cat /proc/<PID>/limits
cat /proc/sys/fs/file-nr
cat /proc/sys/fs/file-max
```

需要区分：

- 进程级 RLIMIT_NOFILE：限制单个进程可分配的 FD 编号范围。
- 系统级 file-max：系统可分配的文件句柄总量上限。
- 应用自身连接池、监听队列和资源配额：属于另一层容量约束。

提高 ulimit 不能修复 FD 泄漏。应先统计 FD 类型和增长趋势，再定位未关闭的文件、管道、日志或 Socket。

## 6. 资源限制：RLIMIT、systemd 与 cgroup

### 6.1 RLIMIT

Linux 可对单个进程设置资源软限制和硬限制：

- Soft limit：当前生效限制，进程通常可在硬限制范围内调整。
- Hard limit：软限制可提升到的上界；普通进程通常不能提高超过硬限制。
- 常见项目：NOFILE、NPROC、CORE、CPU、AS、MEMLOCK 等；具体支持项以系统为准。

```bash
ulimit -a
ulimit -n
prlimit --pid <PID>
cat /proc/<PID>/limits
```

Shell 中的 `ulimit` 主要影响当前 shell 及其后代进程，不会自动修改已经运行的服务。

### 6.2 systemd 服务限制

systemd 管理的服务可能通过 unit 配置设置资源限制，例如：

```ini
[Service]
LimitNOFILE=65536
TasksMax=4096
MemoryMax=2G
CPUQuota=200%
```

这些值只是配置示例，不能直接复制到生产环境。应先依据进程连接数、线程数、内存峰值和主机容量推导，再通过 `systemctl show <unit>`、`systemctl cat <unit>` 和进程实际 limits 验证生效值。

### 6.3 cgroup v2

cgroup 对一组进程实施资源统计和控制，常用于服务管理与容器资源隔离。常见接口包括：

| 文件 | 作用 |
|---|---|
| cpu.max | CPU 配额与周期 |
| cpu.stat | CPU 使用与 throttling 统计 |
| memory.current | 当前 cgroup 内存使用 |
| memory.max | 内存硬上限 |
| memory.high | 内存压力控制阈值 |
| memory.events | high、max、oom、oom_kill 等事件计数 |
| pids.current | 当前任务数量 |
| pids.max | 任务数量上限 |
| io.stat | 块设备 IO 统计 |
| cgroup.events | cgroup 状态信息 |

实际路径由系统层级和服务管理器决定，可从进程的 `/proc/<PID>/cgroup` 找到所属 cgroup。不要假定所有发行版、容器运行时都使用相同挂载路径。

**RLIMIT 与 cgroup 不等价：** RLIMIT 通常限制单进程资源；cgroup 可以对一组进程统一统计和约束。服务可能同时受到两者约束。

## 7. OOM：区分主机内存压力与 cgroup 限额

OOM 不是简单的“机器物理内存用完”。常见情形包括：

1. 主机全局内存压力触发内核 OOM。
2. 某个 cgroup 达到 memory.max，触发该 cgroup 内的 OOM 处理。
3. 进程自身地址空间或其他资源限制导致分配失败，但并非 OOM Killer。
4. 应用主动退出或被外部守护进程终止，表象可能与 OOM 相似。

排查证据：

```bash
dmesg -T | grep -i -E 'oom|out of memory|killed process'
journalctl -k --since '30 min ago' | grep -i -E 'oom|killed process'
cat /proc/<PID>/oom_score
cat /proc/<PID>/oom_score_adj
cat /proc/<PID>/cgroup
```

在 cgroup v2 中，还要读取所属 cgroup 的 `memory.current`、`memory.max`、`memory.events`。若 `oom_kill` 计数增长，说明该 cgroup 范围内发生过 OOM kill；应结合时间线和内核日志确认具体受害进程。

OOM 处置顺序：

1. 确认被杀进程、时间点、影响范围和内核日志。
2. 判断全局内存压力还是 cgroup 限额触发。
3. 关联应用堆、缓存、连接数、队列、Page Cache 和内存峰值。
4. 先恢复关键业务并控制流量/负载，再修复泄漏或调整容量。
5. 重新评估 limit、requests、服务并发和主机余量；不要仅通过调高上限掩盖泄漏。

## 8. IPC：进程之间如何交换数据

| 机制 | 典型特征 | 适用场景与限制 |
|---|---|---|
| 匿名管道 pipe | 单向字节流，通常用于有亲缘关系的进程 | Shell 管道、父子进程通信 |
| FIFO | 有路径名的管道 | 无亲缘关系进程的本机字节流通信 |
| 共享内存 | 多进程映射同一内存区域 | 大量数据交换；必须自行设计同步和生命周期 |
| 消息队列 | 按消息边界组织数据 | 需要消息语义的本机 IPC；需考虑容量和阻塞 |
| Unix Domain Socket | 本机双向通信，可传递 FD | 本机服务通信、控制接口；不等同于 TCP 网络通信 |
| 信号 | 轻量事件通知 | 通知状态变化，不适合承载大量数据 |

共享内存通常具有较低的数据复制开销，但不自动提供并发安全。需要互斥锁、信号量、原子操作或其他同步协议，并设计进程崩溃后的恢复策略。

## 9. 生产故障排查案例

### 案例 A：服务频繁出现 Too many open files

1. 查看服务实际 FD 数量和 limits：`ls /proc/<PID>/fd | wc -l`、`cat /proc/<PID>/limits`。
2. 按 FD 指向分类：Socket、日志、普通文件、pipe、eventfd 等。
3. 观察 FD 数量是否随请求持续增长，还是稳定在高水位。
4. 检查错误路径是否遗漏 Close、连接池是否无界、子进程是否继承 FD。
5. 先保护服务并控制新建资源，再修复泄漏；最后验证 FD 曲线和错误率恢复。

### 案例 B：服务收到 SIGTERM 后无法退出

1. 确认信号是否发送给正确 PID/进程组。
2. 查看进程和线程状态、日志、阻塞调用与退出阶段。
3. 检查应用是否停止接收新请求、取消后台任务、设置退出 deadline。
4. 检查是否有 goroutine/线程、子进程、管道或文件句柄阻止退出。
5. 设定有界排空时间；超时后按应急策略处理，并记录未完成任务和数据一致性风险。

### 案例 C：进程被意外杀死

1. 先检查退出码、服务管理器日志和进程退出时间。
2. 查内核 OOM 日志及 cgroup memory.events。
3. 区分 SIGKILL、OOM kill、崩溃、管理员操作和守护进程重启。
4. 关联内存峰值、并发、缓存、队列和发布变更。
5. 修复后验证限额、内存曲线和业务 SLO。

### 案例 D：进程数量或线程数量持续增长

1. 观察 `ps -eLf`、`/proc/<PID>/status` 和 pids.current。
2. 判断增长来自子进程未退出、线程池无限扩张还是任务阻塞。
3. 检查 wait 回收、任务队列上限、超时取消和线程创建失败处理。
4. 对齐 PID/线程上限、cgroup pids.max 和系统负载。
5. 为进程/线程池设置边界并增加增长告警。

## 10. 实验：建立可复现的证据链

所有实验仅在本地或授权测试环境执行，不要在生产主机制造资源耗尽。

### 实验 A：观察 fork/exec 与进程关系

```bash
sleep 60 &
child=$!
ps -o pid,ppid,pgid,sid,stat,cmd -p "$child"
cat /proc/"$child"/status
kill -TERM "$child"
wait "$child"
echo "exit=$?"
```

记录父子 PID、状态变化和 wait 回收行为。

### 实验 B：观察 Zombie

在测试环境编写一个父进程短时间不调用 wait 的小程序，使子进程先退出；用 `ps` 观察 Z 状态，再让父进程调用 wait 回收。实验结束后确认没有遗留进程。

### 实验 C：信号与优雅退出

运行一个可处理中断信号的测试服务，分别发送 SIGTERM 和 SIGKILL。记录 handler 是否执行、退出码、清理动作及未完成任务；对比 SIGKILL 不可捕获的边界。

### 实验 D：FD 生命周期

使用测试程序打开文件或 pipe，观察 `/proc/<PID>/fd`；再通过 fork/exec 验证 FD 继承和 CLOEXEC 行为。确认每个打开的 FD 都有明确的关闭责任。

### 实验 E：资源限制与 cgroup 观测

```bash
ulimit -n
cat /proc/self/limits
cat /proc/self/cgroup
cat /proc/pressure/cpu
cat /proc/pressure/memory
cat /proc/pressure/io
```

在支持 cgroup v2 的测试环境中，读取对应 cgroup 的 cpu.stat、memory.current、memory.events、pids.current。只观察已有值，不要在不清楚影响的情况下修改系统级限制。

## 11. 高频面试问题

### Q1：fork 和 exec 的区别是什么？

fork 创建子进程，父子进程从 fork 返回点继续执行；exec 用新程序映像替换当前进程，不创建新 PID。常见启动流程是 fork 后由子进程 exec，父进程 wait 回收。

### Q2：为什么会出现僵尸进程？SIGKILL 能杀掉僵尸进程吗？

子进程退出后，内核保留退出状态等待父进程 wait 回收；父进程不回收就会留下 Zombie。SIGKILL 不能解决，因为 Zombie 已经退出，必须由父进程或接管它的进程回收。

### Q3：孤儿进程与僵尸进程有什么区别？

孤儿进程是父进程先退出、子进程仍在运行；僵尸进程是子进程已退出但退出状态未被父进程回收。孤儿进程可能继续运行，僵尸进程不再执行代码。

### Q4：SIGTERM 和 SIGKILL 有什么区别？

SIGTERM 是可捕获、可屏蔽的终止请求，应用可以完成清理；SIGKILL 由内核强制终止，不能被捕获、屏蔽或忽略。生产优先尝试有界优雅退出。

### Q5：为什么 exec 后有些 FD 仍然存在？

默认情况下 exec 会保留未设置 close-on-exec 的 FD。需要通过 CLOEXEC 或显式关闭避免无关 FD 泄漏到子进程。

### Q6：ulimit、RLIMIT 与 cgroup 有什么区别？

ulimit 是 Shell 层查看/设置资源限制的接口；RLIMIT 是进程级资源限制机制；cgroup 对一组进程统一统计和限制 CPU、内存、任务数、IO 等。服务还可能受 systemd unit 限制。

### Q7：如何判断进程被 OOM Killer 杀死？

检查内核日志、服务管理器退出记录、进程退出状态，并结合所属 cgroup 的 memory.events、memory.max 和 memory.current。不能只凭进程消失或退出码推断 OOM。

### Q8：FD 耗尽为什么不能只调高 nofile？

调高上限只扩大容量，不会修复泄漏。应先识别 FD 类型和增长趋势，确认是否存在未关闭资源、无界连接或子进程继承，再结合业务容量确定合理限制。

### Q9：线程数过多会造成什么问题？

会增加栈内存、调度和上下文切换开销，并可能触发 RLIMIT_NPROC、TasksMax 或 cgroup pids.max。应结合任务模型使用有界线程池/工作池和背压，而不是无限创建线程。

### Q10：PSI 能帮助定位什么问题？

Pressure Stall Information 用于量化任务因 CPU、内存或 IO 资源压力而发生的停顿时间。它补充传统利用率指标，帮助判断资源争用是否实际影响任务进展；需结合时间窗口、cgroup 范围和业务延迟解释。

## 12. 2 分钟面试表达

我理解 Linux 进程问题会从生命周期和资源边界两条线排查。生命周期方面，fork 创建子进程，exec 替换进程映像，父进程通过 wait 回收子进程；如果没有回收就会出现 Zombie。信号方面，SIGTERM 是可处理的退出请求，SIGKILL 是最后的强制终止手段，服务应实现有 deadline 的优雅关闭。

资源方面，FD 是进程级索引，底层引用内核打开文件描述，fork/exec 可能导致 FD 继承，因此要正确使用 CLOEXEC 并保证关闭责任。进程还可能受到 RLIMIT、systemd 和 cgroup 多层限制。出现 FD 耗尽、线程创建失败或进程被杀时，我会同时检查进程 limits、服务 unit、cgroup 统计和内核日志。尤其是 OOM，需要区分主机全局压力与 cgroup 内存上限触发。最后结合业务负载、资源曲线和故障时间线验证根因，而不是简单提高限制或直接重启。

## 13. 掌握检查表

- [ ] 能说明进程、线程、PID/TID 和常见进程状态。
- [ ] 能解释 fork、exec、wait 与 Copy-on-Write。
- [ ] 能区分 Zombie 和 Orphan，并说明正确回收方式。
- [ ] 能说明 SIGTERM、SIGKILL、SIGCHLD 的用途与边界。
- [ ] 能解释信号处理函数的安全限制。
- [ ] 能定位 FD 数量、类型、继承和泄漏。
- [ ] 能区分 RLIMIT、systemd 限制和 cgroup。
- [ ] 能通过内核日志和 memory.events 判断 OOM 范围。
- [ ] 能说明常见 IPC 的适用场景和同步要求。
- [ ] 能基于证据链处理 FD 耗尽、进程无法退出和线程数增长。

## 参考资料

- Linux man-pages：`fork(2)`、`execve(2)`、`wait(2)`、`signal(7)`、`signal-safety(7)`、`proc(5)`、`getrlimit(2)`、`prlimit(2)`。
- Linux Kernel Documentation：cgroup v2、PSI、OOM Killer。
- systemd 官方手册：`systemd.exec(5)`、`systemd.resource-control(5)`。
- The Linux Programming Interface：进程、信号、文件描述符与 IPC 章节。
