---
status: accepted
---

# 对话调用由提供方插件直接实现，LangChainGo 只用于向量化和 VectorStore

需求原本规定用 LangChainGo 调用模型。核实 v0.1.15（2026-10-05 发布）的源码后发现，它在对话调用的关键路径上有缺口：Anthropic 的流式处理不接收 `signature_delta`，流式拿到的思考块没有签名，在"思考 + 工具调用"的循环中回传会被拒绝；兼容 OpenAI 接口的流式工具调用不看分片的 `index`，参数一律拼到最后一个调用上，遇到交错输出或每个分片都重复 `type` 字段的服务会拼错；不支持 OpenAI 的 Responses API，拿不到推理模型的加密推理内容。对话调用是产品最核心的路径，所以由提供方插件直接实现各家的流式协议——Codex 也是直接用 HTTP 和 SSE 解析实现模型客户端，不依赖任何框架。LangChainGo 继续用于向量化（`llamacpp` 提供方经它的 openai 客户端调用 llama-server）和知识库的 `VectorStore` 接口。

M1 开工前，我们照 DSH 确定了协议的组织方式。每个模型服务声明自己使用的协议，由一个通用提供方插件 `llmapi` 直接实现四种协议：Chat Completions、Responses、Anthropic Messages 和 Gemini。这四种正是 DSH 允许手动配置的协议（`packages/llm/llm-pi-ai/src/provider.ts`）。同一协议下各家的差异用兼容开关表达，常见厂商由内置目录给出预设。

## Considered Options

- **给上游提修复，合并前用 fork**：约束不变，但核心路径受制于上游的节奏。
- **完全使用 LangChainGo**：Anthropic 模型不能在流式输出时同时使用思考和工具，部分兼容服务的并行工具调用可能出错。
- **每种协议一个提供方插件**（本 ADR 原先的写法：`openai` 负责 OpenAI 的两种协议，Anthropic 另起插件）：兼容开关和厂商目录要在多个插件中各实现一遍。
- **只实现 Responses，完全对齐 Codex**：Codex 已删除 Chat Completions，配置 `wire_api = "chat"` 会直接报错（见 [openai/codex discussions/7782](https://github.com/openai/codex/discussions/7782)），但这样多数国内服务接不上。
- **使用各家官方 SDK**（DSH 经 pi-ai 库包装官方 SDK）：协议代码少，但非标准字段要从原始 JSON 中取，各 SDK 的错误类型、重试和 HTTP 客户端设置也各不相同。DSH 的文档列出了由此带来的限制：拿不到跨提供方一致的 HTTP 状态码，只能按错误文本分类；Gemini 在 Chat Completions 中的思考签名要打补丁才能保留。
- **一次实现六种协议，再加 Mistral 和 Bedrock**：Bedrock 需要 AWS SigV4 签名和区域，无法只用密钥、地址和请求头描述，DSH 也因此没有开放；Mistral 可以经 Chat Completions 接入。

## Consequences

- 每个模型服务声明自己用 Chat Completions、Responses、Anthropic Messages 还是 Gemini，四种都只需密钥、地址和请求头就能完整描述。Bedrock、Vertex、Azure、ChatGPT 账号登录等需要其他认证方式的接入，以后做成厂商插件。
- 通用提供方插件 `llmapi` 实现这四种协议，对应 DSH 的多协议适配器 `dsh-llm-pi-ai`。厂商特有的能力（如文件上传、账号登录）以后做成单独的厂商插件，对应 DSH 的 `dsh-llm-deepseek`。本地模型仍由 `llamacpp` 提供。
- 模型服务的登记、模型目录和 API Key 由 `models` 保存，API Key 存在 `secrets` 中 `models` 的命名空间，每个服务使用各自的密钥名前缀（ADR-0020）。提供方插件不保存状态，每次调用由 `models` 带上服务配置和凭据，对齐 Codex 集中配置 `model_providers` 的做法。提供方特有的配置字段由提供方用 JSON Schema 声明，设置页据此渲染表单。
- 同一协议下各家的差异由兼容开关表达，可以按服务和按模型设置，名称和含义照抄 pi-ai 的 compat。开关包括：系统提示用 `system` 还是 `developer` 角色，输出上限用 `max_tokens` 还是 `max_completion_tokens`，思考参数的格式（`thinkingFormat`），回放助手消息时是否带上 `reasoning_content`，流式输出是否返回用量和 `finish_reason` 等。各家思考内容的回传规则也由这些开关表达。
- OpenAI 预设使用 Responses。请求通过 `instructions` 传系统提示，固定 `store: false` 并显式请求 `reasoning.encrypted_content`。支持思考的模型请求 `summary: "auto"`，显式选择 `none` 时省略摘要。兼容开关 `supportsMaxOutputTokens` 缺省为 `true`，设为 `false` 时省略 `max_output_tokens`。启用此字段时，按 OpenAI 的约定校验至少为 16 token。同一模型的推理回放保留完成条目的上游 ID、摘要和密文，并与同一轮由上游确认结束的可见回答一起发送（ADR-0012）。
- Chat Completions 的空思考档位沿用上游默认值。显式关闭使用能力列表中的 `none` 或 `off`，由适配器映射到相应协议字段。支持独立开关的格式为具备思考能力的模型补充关闭档位。OpenRouter 的关闭能力由具体模型决定，通过模型自身的档位声明。
- `supportsUsageInStreaming` 控制是否发送 `stream_options.include_usage`，上游主动返回的统计照常读取。`supportsFinishReason` 决定收到 `[DONE]` 时是否允许推断缺省结束原因。上游在有效 `finish_reason` 后正常关闭也可确认结束。两种标记都缺失时，完整 SSE 帧之后的普通 EOF 也按断流处理。
- 思考和回答分别使用公共条目。回放时，思考与同一轮的助手消息重新组装，`requiresThinkingAsText` 按 pi-ai 的实现放入前置纯文本内容块。OpenRouter 的 `reasoning_details` 以及 Gemini 兼容接口的 `extra_content` 保存在对应条目的 `ProviderData` 中。流式推理详情按 pi-ai 的规则合并同一索引的相邻文本或摘要分片，密文和签名作为不透明数据回放。
- `requiresReasoningContentOnAssistantMessages` 单独控制历史的 `reasoning_content`，与当前可选思考档位无关。OpenRouter 只有明文思考且上游字段为 `reasoning_content` 时，以 `reasoning` 回传。Chat Completions 的思考档位没有预算字段，模板配置拒绝 `thinking.budget` 变量。
- Chat Completions 的思考回放须与同一次尝试的助手正文或工具调用配对。停止后的继续请求可使用已保存的半截正文及配对数据。Responses 的密文推理要求配对的可见正文已由上游确认结束。
- 内置厂商目录给已知厂商预设以下默认值：地址、协议、模型及其能力（上下文长度、输出上限、看图、工具调用、思考档位），以及兼容开关。目录随版本发布，不在运行时联网更新。添加服务时选择预设即可自动填写。
- 目录之外的服务由用户填写协议、地址和模型。模型列表可以经协议自带的列表接口拉取：Chat Completions 和 Responses 用 `GET {baseURL}/models`，Anthropic Messages 用 `GET /v1/models`，Gemini 用 `GET {baseURL}/models`。用户可以逐项覆盖模型能力；目录里没有的模型使用保守的默认值，并提示用户确认。
- 保留 Chat Completions 是对 Codex 的有意偏离：Codex 只剩 Responses，而国内服务大多以 Chat Completions 提供兼容接口，DeepSeek、Kimi、智谱等还提供 Anthropic Messages 兼容接口。
- 协议由我们自己实现，不使用官方 SDK。以下几点都由我们掌控：兼容开关、提供方专有数据（如 Gemini 的思考签名）、按 HTTP 状态码分类错误、统一经 `egress` 的出网客户端发出请求（ADR-0023），以及一套覆盖四种协议的假模型服务测试。
- 核实中发现的问题报告给上游。以后上游补齐时可以重新评估，提供方插件对外的契约不受影响。

## Gemini 文本会话

Google Gemini 预设使用原生 `v1beta` 地址。思考档位接受 `minimal`、`low`、`medium`、`high`。Gemini 2.5 Pro、Flash、Flash-Lite 使用各自的 `thinkingBudget` 映射，其余模型使用同名大写 `thinkingLevel`。具体可选档位由模型能力决定。留空时由模型选择默认策略。pi-ai 当前的 `supportsStrictMode` 控制工具调用的严格模式，随工具调用能力接入。依据见 [Google 的流式接口](https://aistudio.google.com/api-reference/generate-content/stream-generate-content) 和 [pi-ai 的 Google 适配器](https://github.com/badlogic/pi-mono/blob/203feefb97725c489576acdab3669b173778442d/packages/ai/src/api/google-shared.ts)。

回答和思考以条目增量传递。上游返回 `STOP` 并正常关闭流后，将思考和回答标记为完成，并随条目保存签名及 Part 边界。`MAX_TOKENS` 和 `CONTINUATION` 都按输出上限标为未完成。一次模型调用只发一个请求。上游拒绝或报告响应畸形时返回失败，失败条目省略专有数据。

用户主动停止时，快照保留收到的 Part 增量。`models` 统一校验服务、模型和服务修订号，Gemini 回放与完整回答或用户主动停止时已保留的可见回答配对的思考和签名。其他中断场景只按会话规则使用保留的可见文本。会话详情和 SSE 均省略专有数据。

公共输出用量包含 `candidatesTokenCount` 和 `thoughtsTokenCount`，同时单独记录思考用量。

## Anthropic Messages 的思考与回传

- 按 pi-ai 的 `packages/ai/src/api/simple-options.ts`，固定预算的 `minimal`、`low`、`medium`、`high` 分别使用 1,024、2,048、8,192、16,384 tokens，`xhigh` 和 `max` 按 `high` 处理。`enabled` 使用 Anthropic 的最低预算。预算和回答共用调用方的 `max_tokens`，先为回答留出 1,024 tokens，剩余空间低于最低预算时返回无效请求。
- `forceAdaptiveThinking` 按 pi-ai 强制使用 `thinking.type: adaptive` 和 `output_config.effort`，原生 Claude 请求思考摘要。原生预设里的新版 Claude 默认使用此开关，手动接入其他自适应模型也可设置。DeepSeek 接收相同格式。Kimi 和智谱的内置兼容地址使用 Bearer 认证和各自支持的 `output_config.effort`。
- 思考签名及加密思考块经条目开始或增量事件进入会话，停止时已收到的专有数据也会保存。普通思考块连同原文及原签名回传，未收到块结束事件的签名片段不回传。缺少签名时按 pi-ai 降为文本，`allowEmptySignature` 可让接受空签名的服务收到思考块。`models.Chat` 按服务 ID、模型 ID 和服务配置修订号检查来源（ADR-0012）。会话详情和浏览器 SSE 仅提供可展示的条目内容。
- Anthropic 的 `prompt is too long` 和 Kimi 的 `Input token length too long` 表示上下文超长。HTTP 413 表示请求的字节数超出接口限制。`timeout_error` 在 HTTP 和 SSE 中都表示可重试的超时。智谱的 HTTP 200 业务码 `1001` 映射为认证失败。
- SSE 事件会刷新 300 秒空闲计时，包括 `ping`。SSE 注释行不计。流须先收到非空 `stop_reason` 再收到 `message_stop`，才可标为完成。用量采用上游的累计值，输入用量包括缓存读写，缓存读取量单列。

依据见 [Anthropic 扩展思考](https://platform.claude.com/docs/en/build-with-claude/extended-thinking)、[Anthropic 自适应思考](https://platform.claude.com/docs/en/build-with-claude/thinking)、[上下文窗口](https://platform.claude.com/docs/en/build-with-claude/context-windows)和[内置预设中的厂商资料](../../plugins/models/catalog.json)。
