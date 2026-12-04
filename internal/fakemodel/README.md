# 假模型服务

Go 测试可将 `fakemodel.New(script, nil)` 返回的 `http.Handler` 传给 `httptest.NewServer`。需要控制慢响应时，可传入响应上下文取消的等待函数。`Requests()` 返回请求快照，包含方法、请求目标（含查询串）、请求头（含 `Host`）和原始请求体。用测试凭据和测试数据发请求，请求记录保存在进程内存中。

`task e2e` 构建 `bin/fakemodel-e2e.exe`。端到端测试先把剧本写成 UTF-8 JSON，再启动 `bin/fakemodel-e2e.exe --script <文件>`。进程校验完整剧本后，监听 `127.0.0.1` 的随机端口，并在标准输出写一行 `127.0.0.1:<端口>`。测试结束时应终止进程并等待退出。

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

`GET /models` 返回 `models` 中的 ID。每个包含 `model` 的有效 `POST /chat/completions` 按接收顺序领取一个 `responses` 条目。模型列表查询和无效请求保留剧本进度，剧本耗尽后新的聊天请求收到 500 `script_exhausted`。

Chat Completions 将每个 `chunks` 条目编码为一个 SSE 数据块并立即刷新。`text` 映射到 `content`，`reasoning` 映射到 `reasoning_content`，`fields` 中的 JSON 值写入 `delta`。首块的 `role` 固定为 `assistant`，填写了 `text` 或 `reasoning` 时由对应字段决定输出。`finishReason` 和 `usage` 各占一个末尾数据块，省略时跳过相应数据块。正常流以 `[DONE]` 结束。

| 剧本字段 | 行为 |
| --- | --- |
| `delayMs` | 相邻内容块之间等待指定毫秒数，首块立即发送。 |
| `fault.kind: "disconnect"` | 发送 `afterChunks` 个内容块后中止 HTTP 响应。 |
| `fault.kind: "idle"` | 发送 `afterChunks` 个内容块后停止输出，保持连接直到客户端断开。 |
| `fault.kind: "http"` | 返回 `status` 指定的 401、403、404、429 或任一 5xx。429 的 `retryAfter` 接受秒数和 HTTP 日期，默认 `"1"`。 |
| `fault.kind: "contextOverflow"` | 返回 HTTP 400 和 Chat Completions 的 `context_length_exceeded` 错误。 |

`afterChunks` 默认为 0，此时只发出流的响应头。断流与空闲故障跳过结束原因、用量和 `[DONE]`。
