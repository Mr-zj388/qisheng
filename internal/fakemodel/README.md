# 假模型服务

Go 测试可将 `fakemodel.New(script, nil)` 返回的 `http.Handler` 传给 `httptest.NewServer`。需要控制慢响应时，可传入响应上下文取消的等待函数。`Requests()` 返回请求快照，包含方法、请求目标（含查询串）、请求头（含 `Host`）和原始请求体。用测试凭据和测试数据发请求，请求记录保存在进程内存中。

`task e2e` 构建 `bin/fakemodel-e2e.exe`。端到端测试先把剧本写成 UTF-8 JSON，再启动 `bin/fakemodel-e2e.exe --script <文件>`。进程校验完整剧本后，监听 `127.0.0.1` 的随机端口，并在标准输出写一行 `127.0.0.1:<端口>`。测试结束时应终止进程并等待退出。

## 可控时序

在需要暂停的数据块里设置 `"beforeGate": "answer-tail"`。模型在写出该块前等待，之前的块照常发送。关闭请求会取消等待。相同名字共用同一个闸门，放行后无需再次放行。名称只使用英文字母、数字、短横线或下划线。

- 进程内用 `server.ReleaseGate("answer-tail")` 放行，可以先通过 `server.Requests()` 检查收到的请求。
- 独立进程用 `--script <文件> --control` 启动。向假模型回环地址发出 `POST /__fakemodel/gates/answer-tail/release` 放行，成功返回 204，未知名称返回 404。
- 带 `--control` 时，`GET /__fakemodel/requests` 返回已收到的有效聊天请求体，按接收顺序排列，省略请求头。要在首块输出前检查请求，可以把闸门设在首块，通过请求快照确认请求已到达，再放行。

例如，首块发送 `"第一块"`，第二块设为 `{"text":"第二块","beforeGate":"answer-tail"}`。测试等首块到达后，可以关闭订阅，再放行并检查最终结果。

## 捕获请求到达时的文件

要断言模型收到请求前会话日志已经写入，在剧本顶层设置 `snapshotFile`，指向测试数据目录中的日志文件。假模型在聊天请求进入处理器时读取该文件，早于读取请求体和发送响应。文件使用 UTF-8 文本，可提供绝对路径或相对于假模型进程工作目录的路径。

- 进程内设置 `Script.SnapshotFile`，从 `server.Requests()[i].Snapshot` 读取 `Content`。读取失败时查看 `Error`。
- 独立进程设置 JSON 字段 `snapshotFile`，并使用 `--control`。请求 `GET /__fakemodel/requests?snapshot=1` 返回记录数组，每条记录含 `body` 和可选的 `snapshot`，快照含 `content` 和可选的 `error`。省略查询参数时仍只返回请求体数组。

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

`GET /models` 返回 `models` 中的 ID，可供两种 OpenAI 协议的模型列表和连接测试使用。包含 `model` 的有效 `POST /chat/completions` 或 `POST /responses` 按接收顺序领取同一剧本中的一个 `responses` 条目。模型列表查询和无效请求保留剧本进度，剧本耗尽后新的聊天请求收到 500 `script_exhausted`。

Chat Completions 将每个 `chunks` 条目编码为一个 SSE 数据块并立即刷新。`text` 映射到 `content`，`reasoning` 映射到 `reasoning_content`，`fields` 中的 JSON 值写入 `delta`。首块的 `role` 固定为 `assistant`，填写了 `text` 或 `reasoning` 时由对应字段决定输出。`finishReason` 和 `usage` 各占一个末尾数据块，省略时跳过相应数据块。正常流以 `[DONE]` 结束。

Responses 以 `response.output_item.added` 和 `response.output_item.done` 标记回答与思考条目。每个数据块的 `text` 和 `reasoning` 分别发出文本和思考摘要增量，`fields` 用于 Chat Completions。要模拟密文，设置响应的 `encryptedReasoningContent`，它会出现在思考条目的完成事件中，也可以单独生成没有摘要的思考条目。用量写在终态事件的 `response.usage` 中，`cachedInputTokens` 和 `thinkingTokens` 分别填写输入缓存和推理用量。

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

| 剧本字段 | 行为 |
| --- | --- |
| `delayMs` | 相邻内容块之间等待指定毫秒数，首块立即发送。 |
| `fault.kind: "disconnect"` | 发送 `afterChunks` 个内容块后中止 HTTP 响应。 |
| `fault.kind: "idle"` | 发送 `afterChunks` 个内容块后停止输出，保持连接直到客户端断开。 |
| `fault.kind: "http"` | 返回 `status` 指定的 400、401、403、404、429 或任一 5xx。`retryAfter` 接受秒数和 HTTP 日期，429 默认 `"1"`。 |
| `fault.kind: "contextOverflow"` | 返回 HTTP 400 和 `context_length_exceeded` 错误，参数名随协议使用 `messages` 或 `input`。 |
| `fault.kind: "quotaExceeded"` | 返回 HTTP 429，并以 `insufficient_quota` 作为错误类型和原因码。 |

`afterChunks` 默认为 0，此时只发出流的响应头。断流与空闲故障跳过结束事件和用量。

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
