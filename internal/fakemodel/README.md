# 假模型服务

Go 测试可将 `fakemodel.New(script, nil)` 返回的 `http.Handler` 传给 `httptest.NewServer`。需要控制慢响应时，可传入响应上下文取消的等待函数。`Requests()`、`TitleRequests()` 和 `CompactionRequests()` 分别返回普通、标题和压缩请求快照。快照包含方法、请求目标（含查询串）、请求头（含 `Host`）和原始请求体。用测试凭据和测试数据发请求，请求记录保存在进程内存中。

`task e2e` 构建 `bin/fakemodel-e2e.exe`。端到端测试先把剧本写成 UTF-8 JSON，再启动 `bin/fakemodel-e2e.exe --script <文件>`。进程校验完整剧本后，监听 `127.0.0.1` 的随机端口，并在标准输出写一行 `127.0.0.1:<端口>`。测试结束时应终止进程并等待退出。

## 可控时序

在需要暂停的数据块里设置 `"beforeGate": "answer-tail"`。模型在写出该块前等待，之前的块照常发送。关闭请求会取消等待。相同名字共用同一个闸门，放行后无需再次放行。名称只使用英文字母、数字、短横线或下划线。

- 进程内用 `server.ReleaseGate("answer-tail")` 放行，可以先通过 `server.Requests()` 检查收到的请求。
- 独立进程用 `--script <文件> --control` 启动。向假模型回环地址发出 `POST /__fakemodel/gates/answer-tail/release` 放行，成功返回 204，未知名称返回 404。
- 带 `--control` 时，`GET /__fakemodel/requests` 返回普通聊天请求体，按接收顺序排列，省略请求头。加 `?purpose=title` 或 `?purpose=compaction` 可分别查询标题和压缩请求。要在首块输出前检查请求，可以把闸门设在首块，通过请求快照确认请求已到达，再放行。

例如，首块发送 `"第一块"`，第二块设为 `{"text":"第二块","beforeGate":"answer-tail"}`。测试等首块到达后，可以关闭订阅，再放行并检查最终结果。

## 捕获请求到达时的文件

要断言模型收到请求前会话日志已经写入，在剧本顶层设置 `snapshotFile`，指向测试数据目录中的日志文件。假模型在聊天请求进入处理器时读取该文件，早于读取请求体和发送响应。文件使用 UTF-8 文本，可提供绝对路径或相对于假模型进程工作目录的路径。

- 进程内设置 `Script.SnapshotFile`，从 `server.Requests()[i].Snapshot` 读取 `Content`。读取失败时查看 `Error`。
- 独立进程设置 JSON 字段 `snapshotFile`，并使用 `--control`。请求 `GET /__fakemodel/requests?snapshot=1` 返回记录数组，每条记录含 `body` 和可选的 `snapshot`，快照含 `content` 和可选的 `error`。可叠加 `&purpose=title` 或 `&purpose=compaction` 查看对应请求的日志快照。省略 `snapshot` 时只返回请求体数组。

读取失败也会保存当时的错误，剧本照常回放。配置文件路径来自测试剧本，快照供本地测试断言使用。

## 剧本

```json
{
  "models": ["demo"],
  "responses": [
    {
      "chunks": [
        { "reasoning": "核对上下文", "fields": { "reasoning_details": [{ "signature": "demo-signature" }] } },
        { "text": "你好" },
        { "text": "，世界" }
      ],
      "usage": { "inputTokens": 10, "outputTokens": 4 },
      "finishReason": "stop",
      "delayMs": 100
    },
    { "fault": { "kind": "http", "status": 429, "retryAfter": "3" } },
    {
      "chunks": [{ "text": "部分回答" }],
      "fault": { "kind": "disconnect", "afterChunks": 1 }
    }
  ]
}
```

`GET /models` 返回 `models` 中的 ID，可供两种 OpenAI 协议的模型列表和连接测试使用。有效的普通聊天请求按接收顺序领取一个 `responses` 条目。四种协议共用该序列。模型列表查询、无效请求、标题和压缩请求保留普通剧本进度，剧本耗尽后新的普通聊天请求收到 500。

## 标题请求

四种协议都从系统指令的位置识别会话插件的标题提示，提示以“根据用户的提问生成一个便于识别会话的简短标题”开头。Chat Completions 检查 `system` 或 `developer` 消息，Responses 检查 `instructions`，Anthropic Messages 检查 `system`，Gemini 检查 `systemInstruction.parts`。标题请求独立按接收顺序领取 `titleResponses`，配置缺省或用完后返回固定标题“测试会话标题”。

只测试普通对话时保留原来的 `responses` 即可。需要断言生成结果、回退或生成中的时序时，在顶层配置 `titleResponses`。它支持与普通响应相同的文本块、闸门和故障字段，成功响应省略结束原因时使用 `stop`。

```json
{
  "models": ["demo"],
  "responses": [
    { "chunks": [{ "text": "会话正文" }], "finishReason": "stop" }
  ],
  "titleResponses": [
    { "chunks": [{ "text": "自定义标题", "beforeGate": "title-ready" }] },
    { "fault": { "kind": "http", "status": 401 } }
  ]
}
```

## 压缩请求

四种协议都检查最后一条用户消息或其最后一个文本块是否为实际摘要指令。压缩请求按接收顺序使用独立的 `compactionResponses`，支持和普通剧本相同的文本块、闸门和故障。成功条目省略结束原因时使用 `stop`，剧本缺省或耗尽时返回 500。

## OpenAI 格式

Chat Completions 将每个 `chunks` 条目编码为一个 SSE 数据块并立即刷新。`text` 映射到 `content`，`reasoning` 映射到 `reasoning_content`，`fields` 中的 JSON 值写入 `delta`。首块的 `role` 固定为 `assistant`，填写了 `text` 或 `reasoning` 时由对应字段决定输出。`finishReason` 和 `usage` 各占一个末尾数据块，省略时跳过相应数据块。默认流以 `[DONE]` 结束。`omitDone: true` 省略该标记并正常结束 HTTP 响应，可模拟完整 SSE 帧之后的普通 EOF。

Responses 以 `response.output_item.added` 和 `response.output_item.done` 标记回答与思考条目。每个数据块的 `text` 和 `reasoning` 分别发出文本和思考摘要增量，`fields` 用于 Chat Completions。要模拟密文，设置响应的 `encryptedReasoningContent`，它会出现在思考条目的完成事件中，也可以单独生成没有摘要的思考条目。用量写在终态事件的 `response.usage` 中，`cachedInputTokens` 和 `thinkingTokens` 分别填写输入缓存和推理用量。`outputTokens` 包含 `thinkingTokens`。

例如，对 `POST /responses` 使用以下剧本。带 `--control` 时，第二轮开始后可从 `GET /__fakemodel/requests` 检查客户端是否在 `input` 中原样回传 `encrypted_content`。

```json
{
  "models": ["demo"],
  "responses": [
    {
      "chunks": [{ "reasoning": "核对上下文" }, { "text": "你好" }],
      "encryptedReasoningContent": "demo-encrypted",
      "usage": { "inputTokens": 10, "outputTokens": 4, "cachedInputTokens": 2, "thinkingTokens": 1 }
    },
    { "chunks": [{ "text": "继续回答" }] }
  ]
}
```

Responses 正常结束时发送 `response.completed`。`finishReason` 设为 `length` 或 `content_filter` 时发送 `response.incomplete`，原因分别是 `max_output_tokens` 和 `content_filter`。

## Gemini

服务地址填写 `http://127.0.0.1:<端口>/v1beta`。`GET /v1beta/models` 返回支持 `generateContent` 的模型列表。`POST /v1beta/models/{model}:streamGenerateContent?alt=sse` 接受带 `contents` 数组的 JSON 请求。

`text` 输出为普通 Part，`reasoning` 输出为 `thought: true` 的 Part。`fields` 写入该块的最后一个 Part，可以用 `thoughtSignature` 模拟不透明签名，也可以发出只有空文本和签名的 Part。例如：

```json
{
  "chunks": [
    { "reasoning": "核对上下文", "fields": { "thoughtSignature": "AQI=" } },
    { "text": "你好" },
    { "fields": { "text": "", "thoughtSignature": "AwQ=" } }
  ],
  "usage": {
    "inputTokens": 10,
    "outputTokens": 4,
    "cachedInputTokens": 3,
    "thinkingTokens": 2
  },
  "finishReason": "stop"
}
```

结束块使用 Gemini 的 `finishReason` 和 `usageMetadata`，随后关闭 SSE。`stop`、`length`、`content_filter` 分别编码为 `STOP`、`MAX_TOKENS`、`SAFETY`，也可直接填写 Gemini 的枚举值。`outputTokens` 只填写回答用量，总用量包含输入、回答和思考 token，缓存输入已计入输入用量。

## 故障与时序

| 剧本字段 | 行为 |
| --- | --- |
| `delayMs` | 相邻内容块之间等待指定毫秒数，首块立即发送。 |
| `fault.kind: "disconnect"` | 发送 `afterChunks` 个内容块后中止 HTTP 响应。 |
| `fault.kind: "idle"` | 发送 `afterChunks` 个内容块后停止输出，保持连接直到客户端断开。 |
| `fault.kind: "http"` | 返回 `status` 指定的 400、401、403、404、429 或任一 5xx。`retryAfter` 接受秒数和 HTTP 日期，429 默认 `"1"`。 |
| `fault.kind: "contextOverflow"` | 返回 HTTP 400。Chat Completions 和 Responses 使用 `context_length_exceeded`，参数名分别为 `messages` 和 `input`。Anthropic Messages 使用 `invalid_request_error` 及超长提示。Gemini 使用 `INVALID_ARGUMENT` 及输入 token 超限说明。 |
| `fault.kind: "quotaExceeded"` | Chat Completions 和 Responses 返回 HTTP 429 `insufficient_quota`。Anthropic Messages 返回 HTTP 402 `billing_error`。Gemini 返回 HTTP 429 `RESOURCE_EXHAUSTED`，结构化错误细节的原因是 `RESOURCE_QUOTA_EXCEEDED`。 |
| `fault.kind: "overloaded"` | Chat Completions 和 Responses 返回 HTTP 529。Gemini 返回 HTTP 503 和 `UNAVAILABLE`。Anthropic Messages 在流中按 `afterChunks` 注入 `overloaded_error`。 |

`afterChunks` 默认为 0，此时只发出流的响应头。断流与空闲故障跳过结束原因、用量及协议的结束帧。Gemini 的 HTTP 故障使用包含数字 `code`、状态名 `status` 和 `message` 的 `error` 对象。

## Anthropic Messages

将模型服务协议设为 Anthropic Messages，服务地址填假模型进程给出的来源地址。模型列表使用 `GET /v1/models`，流式对话使用 `POST /v1/messages`，与 Chat Completions 共用剧本进度和控制接口。

```json
{
  "models": ["claude-haiku-5-5"],
  "responses": [
    {
      "chunks": [
        { "reasoning": "核对上下文" },
        { "signature": "demo-" },
        { "signature": "signature", "text": "你好" },
        { "text": "，世界", "beforeGate": "answer-tail" }
      ],
      "usage": { "inputTokens": 10, "outputTokens": 4 },
      "finishReason": "end_turn"
    },
    {
      "chunks": [{ "text": "部分回答" }],
      "fault": { "kind": "overloaded", "afterChunks": 1 }
    }
  ]
}
```

`reasoning`、`signature` 和 `text` 按顺序编码成思考、签名和文本增量。相邻的同类增量共用一个内容块。用量的输入部分写在 `message_start`，输出部分写在 `message_delta`。正常流以 `message_stop` 结束。结束原因可以直接填 Messages 的值，也能使用通用的 `stop`、`length`、`content_filter` 和 `tool_calls`。

`fault.kind: "overloaded"` 在发送指定数量的剧本块后发出 SSE `overloaded_error`，`{"kind":"http","status":529}` 在建立流前返回同一错误类型。上下文超长用 HTTP 400 和 `prompt is too long` 模拟，`quotaExceeded` 返回 HTTP 402 和 `billing_error`。断流、空闲及流内过载在发出 `message_start` 后按 `afterChunks` 执行。
