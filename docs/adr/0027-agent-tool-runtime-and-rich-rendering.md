---
status: accepted
---

# M3 Agent 运行时与富内容渲染：持久步进工具循环、解析过渡落点与 Mermaid 沙箱例外

M3 在现有日常会话基础上接入工具调用、审批、网页检索、外部 MCP 与完整回答形态。为了在支持进程外插件运行（[ADR-0026](0026-out-of-process-plugin-runtime.md)）、保持会话日志单一事实来源（[ADR-0011](0011-runs-live-in-conversations.md)、[ADR-0012](0012-conversation-items-jsonl.md)）及严格前端 CSP 与资源隔离防护（[ADR-0007](0007-desktop-shell-over-local-http.md)、[ADR-0009](0009-egress-by-destination.md)）的前提下落地这些能力，M3 确立三项架构决策。

### 持久步进工具循环与“未派发 / 结果未知”恢复区分

`conversations` 负责驱动多步工具循环，`agents` 保持无状态，提供模型步进（`AdvanceRun`）与新增的工具步进能力。每次模型产出一批工具调用后，严格按单调用顺序落盘：先将 `ToolCallItem` 落盘 JSONL，真正开始派发某个具体调用前再按该调用的 `call_id` 单独落盘“已派发”标记，消除进程外调用在派发后、落盘前崩溃导致的日志空窗，确保不违背 [ADR-0011](0011-runs-live-in-conversations.md) 的可靠性要求。

同一批工具调用中，仅显式声明可并行的工具允许并发执行；默认不可并行，且严格按序推进，不得越过前面尚未完成审批的调用。进程重启或崩溃恢复时，严格区分两类未闭环的工具调用：

- **未落派发标记（未开始）**：视为尚未发出，恢复后照常走 `tools` 判定与审批流程。
- **已落派发标记但无结果**：会改动数据或危险工具标记为“结果未知”，在会话流中就地提供二选一决策（重新执行，或跳过并告知模型该调用结果未知）；只读工具自动重做。
- **重做前强制重走判定**：所有重做路径（包括只读工具自动重做与用户选择重新执行）在真正执行前都必须重新经过 `tools` 判定（审批模式、动态目的地校验与放行规则），不得绕过审批直接执行。

单次运行默认设置最大 25 步上限，并辅以重复调用提醒：交互会话到达上限后可由用户点击“追加步数”续接步数额度；自动化会话到达上限则直接结束本次运行。

### 文档解析能力的终态归属与 M3 过渡落点

解决需求第 6 节第 22 项：文档解析能力的终态归属确立为独立业务插件 `parser`（沿用 `web`、`search` 单数服务名先例，取代原架构说明中挂在 `knowledge` 下的 `knowledge.v1.Parser`），供 `web`、知识库与会话文档附件共用，MinerU 作为 `parser` 的解析提供方接入。

因 M3 仅有 `web` 单一使用方，且公开 Protobuf 契约已受 `buf breaking`（`FILE` 级）门禁保护，在缺乏多格式文档树、页码、位置映射与图片节点等真实调用需求前提前定义 `parser.v1` 容易锁死不成熟的接口。因此 M3 先在纯工具层 `pkg/htmltext`（纯 Go，基于 `go-trafilatura/v2`）落地 HTML 正文抽取，待 M4 实现知识库多格式文档解析时一并定型 `parser.v1` 并抽出独立的 `parser` 插件。

### 严格 CSP 下的富内容渲染与 Mermaid 沙箱例外

本机实测表明：数学公式采用 KaTeX `output: 'mathml'` 可在严格 CSP（[ADR-0007](0007-desktop-shell-over-local-http.md)）下零违规渲染；而 `mermaid@12.4.1` 在 `render()` 期间因 d3 写入内联样式及内置 DOMPurify 解析，共触发 389 条 `style-src` 违规，仅对最终 SVG 做后处理无法规避。

据此确立：**主页面严格 CSP 一字不放宽**，仅针对专用无状态静态页 `/plugins/conversations/mermaid-frame.html` 开放受控生产路由例外，并强制执行以下五条硬约束：

1. **服务端强制沙箱与受控响应头**：服务端对该页响应头强制附加 CSP `sandbox allow-scripts`（不含 `allow-same-origin`，即便被任何网页在顶层直接打开也强制处于不透明沙箱，无法读写 Cookie、`localStorage` 或调用本机接口），同时仅对该页设置 `frame-ancestors 'self'` 与 `style-src 'self' 'unsafe-inline'`，脚本及其他资源仍禁止外发。
2. **严格校验消息来源**：沙箱帧仅接受 `event.source === window.parent` 的消息；父页面同步校验 `event.source`、消息结构、Mermaid 源码长度上限与渲染超时。
3. **一张图一个帧与导航隔离**：每张 Mermaid 图使用独立 `iframe`（带 `sandbox="allow-scripts"`，不带 `allow-same-origin`）；父页面经 `postMessage` 传入受长度限制的源码，若帧被图内链接导航走或发生超时、异常，立即销毁并重建，绝不向导航后的帧发送后续源码。
4. **SVG 不进入主页面 DOM**：沙箱帧仅向父页面回传渲染尺寸与状态，渲染出的 SVG 始终留在沙箱帧内，不回传也不注入主页面 DOM。
5. **CORP 下的不透明源脚本加载**：帧页免登录且不含任何用户数据；在全局响应头 `Cross-Origin-Resource-Policy: same-origin`（[ADR-0007](0007-desktop-shell-over-local-http.md)）下，不透明源脚本要么以带 nonce 的内联脚本随帧页输出，要么仅对该帧专用静态脚本放宽 CORP 并通过普通 `<script>` 加载（不使用需要 CORS 的 ES module）。

会话图片上传采用选图、粘贴或拖拽即上传的方式，预览统一走同源附件接口，不为主页面放开 `blob:` 或 `data:` 图片来源。

## Considered Options

- **由 `agents` 在内部以单向流驱动完整多步工具循环**：`agents` 与 `conversations` 在进程外模式下跨进程通信，工具派发动作与会话日志落盘之间会出现崩溃窗口，无法准确区分工具是否已派发，且破坏“会话日志先刷盘、由 `conversations` 掌握运行生命周期”的边界（ADR-0011）。
- **批内工具默认并发或越过待审批项先执行后续工具**：会改变有副作用工具的先后顺序，也可能在用户拒绝前置操作时提前触发本应取消的后续调用。
- **M3 直接新建 `parser` 插件并定义 `parser.v1`**：此时只有 HTML 正文抽取一个使用方，过早落入受 `buf breaking` 保护的公开契约会在 M4 接入 PDF、Office 与文档图片抽取时造成不必要的兼容性负担。
- **放宽主页面 CSP（允许 `style-src 'unsafe-inline'`、`blob:` 或 `data:`）或仅靠后处理渲染 Mermaid**：放宽主页面 CSP 会削弱整站防注入边界（ADR-0007、ADR-0009）；Mermaid 的 389 条违规发生在 `render()` 执行过程中，纯后处理不可行。

## Consequences

- `conversations` 新增工具调用与按 `call_id` 落盘派发标记的持久日志事件，以及“结果未知”就地交互状态；`agents` 保持无状态，接口扩展为模型步进与工具步进。
- 需求第 6 节第 22 项转为已确认；`docs/architecture.md` 与 `docs/design/knowledge-base.md` 将文档解析的终态归属从 `knowledge` 调整为规划中的独立业务插件 `parser`，M3 阶段由 `pkg/htmltext` 承担 HTML 正文抽取。
- 修订 [ADR-0007](0007-desktop-shell-over-local-http.md) 并在 `docs/conventions.md` 登记 `/plugins/conversations/mermaid-frame.html` 的受控 CSP 与 CORP 生产路由例外，主页面及所有其他生产路由继续维持原有严格 CSP；端到端测试须覆盖该沙箱帧隔离与主页面零 CSP 违规。
- M3 图片上传与预览复用同源附件接口与 [ADR-0005](0005-per-plugin-sqlite-database.md) 修订引入的只读文件句柄，不放宽浏览器来源策略。
