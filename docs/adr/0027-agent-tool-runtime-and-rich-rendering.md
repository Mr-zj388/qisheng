---
status: accepted
---

# M3 Agent 运行时与富内容渲染：持久步进工具循环、解析过渡落点与 Mermaid 沙箱例外

M3 在现有日常会话基础上接入工具调用、审批、网页检索、外部 MCP 与完整回复形态。为了在支持进程外插件运行（[ADR-0026](0026-out-of-process-plugin-runtime.md)）、保持会话日志单一事实来源（[ADR-0011](0011-runs-live-in-conversations.md)、[ADR-0012](0012-conversation-items-jsonl.md)）及严格前端 CSP 防护（[ADR-0009](0009-egress-by-destination.md)）的前提下落地这些能力，M3 确立三项架构决策。

### 持久步进工具循环与“未派发 / 结果未知”恢复区分

`conversations` 负责驱动多步工具循环，`agents` 保持无状态，提供模型步进（`AdvanceRun`）与新增的工具步进能力。每次模型产出一批工具调用后，`conversations` 先将对应的 `ToolCallItem` 与“本批已派发”标记写入会话日志并刷盘，再派发工具执行，消除进程外调用在派发后、落盘前崩溃导致的日志空窗，确保不违背 [ADR-0011](0011-runs-live-in-conversations.md) 的可靠性要求。

同一批工具调用中，仅显式声明可并行的工具允许并发执行；默认不可并行，且严格按序推进，不得越过前面尚未完成审批的调用。进程重启或崩溃恢复时，严格区分两类未闭环的工具调用：

- **未派发**：工具尚未发出，恢复后直接续走审批与执行流程。
- **已派发无结果**：只读工具直接重做；会改动数据或危险工具标记为“结果未知”，在会话流中就地提供二选一决策（重新执行，或跳过并告知模型该调用结果未知）。

单次运行默认设置最大 25 步上限，并辅以重复调用提醒：交互会话到达上限后可由用户点击“继续”续接步数额度；自动化会话到达上限则直接结束本次运行。

### 文档解析能力的终态归属与 M3 过渡落点

解决需求第 6 节 #22：文档解析能力的终态归属确立为独立业务插件 `parser`（取代原架构说明中挂在 `knowledge` 下的 `knowledge.v1.Parser`），供 `web`、知识库与会话文档附件共用，MinerU 作为 `parser` 的提供方插件接入。

因 M3 仅有 `web` 单一使用方，且公开 Protobuf 契约已受 `buf breaking`（`FILE` 级）门禁保护，在缺乏多格式文档树、页码、位置映射与图片节点等真实调用需求前提前定义 `parser.v1` 容易锁死不成熟的接口。因此 M3 先在纯工具层 `pkg/htmltext`（纯 Go，基于 `go-trafilatura/v2`）落地 HTML 正文抽取，待 M4 实现知识库多格式文档解析时一并定型 `parser.v1` 并抽出独立的 `parser` 插件。

### 严格 CSP 下的富内容渲染与 Mermaid 沙箱例外

本机实测表明：数学公式采用 KaTeX `output: 'mathml'` 可在严格 CSP 下零违规渲染；而 `mermaid@12.4.1` 在 `render()` 期间因 d3 写入内联样式及内置 DOMPurify 解析，共触发 389 条 `style-src` 违规，仅对最终 SVG 做后处理无法规避。

据此确立：**主页面严格 CSP 一字不放宽**，仅针对专用无状态静态页 `/plugins/conversations/mermaid-frame.html` 开放三处受控路由例外：

1. 响应头允许同源嵌入（`frame-ancestors 'self'`）。
2. 页内 CSP 放宽 `style-src 'self' 'unsafe-inline'`，脚本及其他资源仍严格限定同源且禁止外发。
3. 免登录访问且受控脚本加载，页面本身无状态，不持有凭据也不访问业务接口。

会话页面通过带 `sandbox="allow-scripts"`（不带 `allow-same-origin`）的 `iframe` 隔离加载该静态页；父页面严格校验 `event.source`、消息结构、Mermaid 源码大小上限与渲染超时。

会话图片上传采用选图或粘贴即上传的方式，预览统一走同源附件接口，不为主页面放开 `blob:` 或 `data:` 图片来源。

## Considered Options

- **由 `agents` 在内部以单向流驱动完整多步工具循环**：`agents` 与 `conversations` 在进程外模式下跨进程通信，工具派发动作与会话日志落盘之间会出现崩溃窗口，无法准确区分工具是否已派发，且破坏“会话日志先刷盘、由 `conversations` 掌握运行生命周期”的边界（ADR-0011）。
- **批内工具默认并发或越过待审批项先执行后续工具**：会改变有副作用工具的先后顺序，也可能在用户拒绝前置操作时提前触发本应取消的后续调用。
- **M3 直接新建 `parser` 插件并定义 `parser.v1`**：此时只有 HTML 正文抽取一个使用方，过早落入受 `buf breaking` 保护的公开契约会在 M4 接入 PDF、Office 与文档图片抽取时造成不必要的兼容性负担。
- **放宽主页面 CSP（允许 `style-src 'unsafe-inline'`、`blob:` 或 `data:`）或仅靠后处理渲染 Mermaid**：放宽主页面 CSP 会削弱整站防注入边界（ADR-0009）；Mermaid 的 389 条违规发生在 `render()` 执行过程中，纯后处理不可行。

## Consequences

- `conversations` 新增工具调用与派发标记的持久日志事件，以及“结果未知”就地交互状态；`agents` 保持无状态，接口扩展为模型步进与工具步进。
- 需求第 6 节 #22 转为已确认；`docs/architecture.md` 将文档解析的终态归属从 `knowledge` 调整为规划中的独立业务插件 `parser`，M3 阶段由 `pkg/htmltext` 承担 HTML 正文抽取。
- `docs/conventions.md` 登记 `/plugins/conversations/mermaid-frame.html` 的三处受控 CSP 路由例外，主页面及所有其他生产路由继续维持原有严格 CSP；端到端测试须覆盖该沙箱帧隔离与主页面零 CSP 违规。
- M3 图片上传与预览复用同源附件接口与 [ADR-0005](0005-per-plugin-sqlite-database.md) 修订引入的只读文件句柄，不放宽浏览器来源策略。
