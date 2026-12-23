# CDN Live Platform Interview Preparation

> CDN 直播平台研发工程师专项准备：CDN 架构、直播流媒体、网络协议、Go 高并发、Linux、调度、监控与系统设计。

## 目标

围绕 CDN 直播平台研发岗位建立可持续复习、可验证、可实战的知识体系。重点不是堆积资料，而是形成以下能力：

1. 能解释 CDN 直播平台的端到端架构和关键数据链路。
2. 能分析 RTMP、HTTP-FLV、HLS、WebRTC 等协议的适用场景与性能取舍。
3. 能深入解释 TCP/IP、HTTP/2、HTTP/3、QUIC 及 Linux 网络 IO。
4. 能使用 Go 设计高并发网络服务，并定位性能与稳定性问题。
5. 能设计 CDN 节点管理、智能调度、监控告警和故障处置系统。
6. 能将已有 CDN 节点管理、Go 配置下发和平台研发经历转化为可信的项目表达。

## 学习原则

- **先建立全局模型，再深入单点原理**：每个模块先说明它在系统中的位置。
- **原理、流程、代码、实验、面试表达闭环**：避免只背结论。
- **区分事实与假设**：项目经历只描述本人实际参与和能够举证的内容。
- **用实验验证关键结论**：记录环境、步骤、观测指标和结论。
- **滚动复习**：在 `PROGRESS.md` 记录状态，在面试题库中记录薄弱点。

## 知识地图

| 模块 | 范围 | 内容形态 | 优先级 |
|---|---|---|---|
| [01 CDN](01-cdn/README.md) | 架构、缓存、回源、边缘节点 | 系统课程与专题 | P0 |
| [02 直播流媒体](02-live-streaming/README.md) | 推拉流、协议、音视频基础 | 系统课程 | P0 |
| [03 网络协议](03-network/README.md) | TCP/IP、HTTP、QUIC、网络诊断 | 系统课程 | P0 |
| [04 Go](04-golang/README.md) | Go 语言、Runtime、并发、网络编程、性能 | 系统课程 | P0 |
| [05 Linux](05-linux/README.md) | 进程、内存、文件系统、块设备 IO、网卡收发路径、CPU 调度与隔离、高 PPS 与性能排障 | 正式课程（28、53–62）+ 网络深度专项补充（独立编号 54–58） | P1 |
| [06 调度](06-scheduling/README.md) | DNS/GSLB、用户到 Edge 的智能调度 | 独立专题课程（79–101），基础课程关联 01 CDN | P0 |
| [07 监控](07-monitoring/README.md) | 指标、日志、追踪、告警、SLO 与遥测平台 | 跨系统平台课程 + 场景化专题 | P1 |
| [08 稳定性](08-reliability/README.md) | 限流、熔断、背压、降级、容灾、发布回滚 | 方法论、场景演练与专题课（63–76） | P1 |
| [09 系统设计](09-system-design/README.md) | 需求建模、容量估算、架构决策与综合案例 | 方法论课程 + 场景化案例索引 | P0 |
| [10 实战项目](10-project-practice/README.md) | 节点管理、流媒体实验、调度模拟 | 项目一 P0–P3 代码、Prometheus 指标、仪表盘及 Linux CI 真实多进程故障实验已交付；目标机器手工演练可继续补充；项目二、三仍按计划 | P1 |
| [11 云原生](11-cloud-native/README.md) | Kubernetes、容器、GitOps、服务网格、生产治理 | 分阶段课程（42–52） | P1 |
| [面试题库](interview/question-bank.md) | 高频问题、答案提纲、复盘 | 题库与复盘模板 | P0 |

> 导航约定：各模块 README 是本模块课程索引的权威入口；根 README 提供全局导航与重点入口。课程编号不保证全仓唯一，跨模块引用请以完整目录路径为准。

## 每个知识点的标准模板

1. **定义与边界**：解决什么问题，不解决什么问题。
2. **系统位置**：上下游依赖、数据面/控制面归属。
3. **工作原理**：关键组件、状态变化、时序流程。
4. **关键参数**：性能指标、配置项及其影响。
5. **故障场景**：症状、定位路径、根因、修复和预防。
6. **代码/实验**：最小可运行示例或可复现验证。
7. **面试表达**：2 分钟概述、深入追问、设计取舍。
8. **自测**：能够不看资料讲清楚的检查项。

## 建议学习顺序

按目标岗位优先完成 P0 主线，再补充 P1 平台与工程专题；不需要把 11 个模块机械地顺序学完。

1. **业务主线：**先学 [01 CDN](01-cdn/README.md) 和 [02 直播流媒体](02-live-streaming/README.md)，建立 CDN 分发与直播端到端链路。
2. **通用基础：**学习 [03 网络协议](03-network/README.md) 和 [04 Go](04-golang/README.md)，掌握传输机制、网络服务与并发实现。
3. **系统支撑：**按薄弱点补 [05 Linux](05-linux/README.md)，再学习 [06 CDN 调度](06-scheduling/README.md)、[07 监控](07-monitoring/README.md) 和 [08 稳定性](08-reliability/README.md)。其中 06 是 P0 专项；07、08 是 P1 横向能力框架。
4. **综合表达：**进入 [09 系统设计](09-system-design/README.md) 和 [面试题库](interview/question-bank.md)，把业务、基础和工程能力组合成可推导、可解释的方案。
5. **实现验证：**根据薄弱点选择 [10 实战项目](10-project-practice/README.md)，项目一 P0–P3 工程代码、Prometheus 指标、仪表盘和 Linux CI 真实多进程故障实验已交付；项目二、三尚未完成，不能将计划视为实现成果。
6. **按需扩展：**[11 云原生](11-cloud-native/README.md) 属于 P1 平台能力，建议在 Go/Linux 基础后，结合目标岗位 JD 学习 Kubernetes、GitOps 和生产治理，不作为所有岗位的前置条件。

[14 天面试准备路线](ROADMAP.md) 是压缩版冲刺计划，不覆盖全部模块和所有专题；应结合岗位要求与个人薄弱点调整。

## 项目经历表达边界

已有经历可重点梳理：CDN 节点管理、Go 配置下发和平台服务研发。公开简历不披露内部业务规模、客户信息或未经确认的指标；具体职责、架构细节和效果必须以本人真实经历为准。未实际做过的直播数据面、调度算法或音视频处理，应标注为学习/实验，不包装成生产经验。

## 目录

- `01-cdn/`：CDN 核心架构
- `02-live-streaming/`：直播与音视频
- `03-network/`：网络协议
- `04-golang/`：Go 语言与系统研发
- `05-linux/`：Linux 系统
- `06-scheduling/`：CDN 流量调度
- `06-go-high-concurrency-lab/`：可运行的 Go 高并发与 CDN 缓存实验（补充实验项目，不是独立知识模块）
- `07-monitoring/`：监控系统
- `08-reliability/`：稳定性
- `09-system-design/`：系统设计
- `10-project-practice/`：实验项目
- `11-cloud-native/`：Kubernetes 与云原生
- `interview/`：题库与模拟面试
- `scripts/`：Markdown / Mermaid 文档校验脚本

## Go 高并发实验

- [Go 高并发网络服务实验室](06-go-high-concurrency-lab/README.md)：可运行的标准库实验项目，覆盖有界并发、超时、重试、熔断、指标与优雅关闭。

## 学习管理

- [学习进度跟踪](PROGRESS.md)：记录掌握状态、薄弱点与复习动作。
- [14 天面试准备路线](ROADMAP.md)：按天安排学习、实验和口头复述。
- [面试题库](interview/question-bank.md)：沉淀高频问题与复盘记录。

## Mermaid 图表校验

- Markdown 中使用 `mermaid` 代码围栏（支持反引号和波浪线围栏）。
- 本地执行：先安装 `@mermaid-js/mermaid-cli@11.4.2`，再运行 `node scripts/check-mermaid.mjs`。
- GitHub Actions 会在 Markdown、校验脚本或工作流变更时自动扫描全部 Markdown，并使用 Mermaid CLI 解析/渲染每个图表；语法错误或未闭合围栏会使检查失败。
- 新增图表后，应先在本地运行校验；CI 报错时根据文件路径和行号修复，不要通过跳过检查掩盖问题。
