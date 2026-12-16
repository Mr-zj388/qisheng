---
status: accepted
---

# 插件的 HTTP 接口经 gRPC 隧道接入 `server`

每个插件提供自己的 HTTP 处理器，由 `server` 按 `/api/<插件>/` 和 `/plugins/<插件>/` 转发（ADR-0007、ADR-0008）。进程内的插件可以直接把 `http.Handler` 交给 `server`，进程外的插件做不到；如果走两条路径，同一个插件换了运行方式，行为就可能不同。我们参照 Grafana 的后端插件：它同样基于 go-plugin，用 `CallResource` RPC 承载插件自己的 HTTP 接口，内置插件和外部插件走同一条路。`server.v1.RouteProvider` 是扩展点，只有一个双向流方法 `ServeHTTP`。请求先发头（方法、完整转义路径、原始查询串、请求头、请求 ID 等），再分块发正文。响应先发最终状态码和响应头，再分块发正文，每块立即 flush。头部帧最多 64 KiB，正文每块最多 32 KiB。SDK 的 `httpx.RegisterRouteProvider` 和 `httpx.RouteHandler` 在隧道两端适配标准 `http.Handler`。

## Considered Options

- **进程内直接注册 `http.Handler`，进程外另走隧道**：进程内少一次消息复制，但两条路径要分别测试，行为容易不一致。
- **每个插件监听自己的本机端口或套接字，`server` 做真正的反向代理**：要管理更多监听，本机的暴露面也更大。

## Consequences

- 请求体也分块传输，上传大文件不必整块读进内存；SSE 直接可用。不支持 WebSocket，前端推送一律用 SSE。
- `server` 删除客户端提供的 `X-Qisheng-*` 和 `X-Request-Id`，再将生成的 UUIDv7 写入隧道请求头部和 `X-Qisheng-Request-Id`。插件通过 `httpx.RequestID(r.Context())` 读取同一个 ID。响应的 `X-Request-Id` 和访问日志沿用该 ID。请求者按 ADR-0019 由内核沿 RPC 上下文传递，插件侧 `http.Request` 派生自该上下文。
  - 2026-12-09 修订。初次过滤请求头时保留 `X-Qisheng-Control-Token`，由 `server` 自身的登录鉴权消费。插件清单的 `http.control_token_path_prefixes` 声明需要控制令牌的路径前缀。TCP 的 POST、PUT、PATCH、DELETE 请求按解码后的路径匹配这些前缀，命中时须同时校验登录 Cookie 和登录会话绑定的控制令牌。经认证的本机套接字请求无需控制令牌。所有请求在经隧道转发给插件前一律剥离此头。
- `server` 把 CSP nonce 写入隧道的内部请求头 `X-Qisheng-Csp-Nonce`，插件通过 `httpx.CSPNonce(r)` 读取。客户端提交的同名头会被清除，隧道过滤插件响应中的内部头。`server` 在发出响应时应用统一的安全策略。
- 响应发出前，插件可通过 `httpx.WriteError` 返回业务错误，由 `server` 根据 gRPC `ErrorInfo` 输出统一响应。错误响应通过 gRPC 元数据带回插件显式设置的响应头，沿用正常响应的头部过滤规则。错误正文重新生成，忽略插件设置的 `Content-Length` 和 `Content-Encoding`。响应发出后的错误会中止流，已发送的状态和正文无法更改。
- HTTP/1.1 的 `Expect: 100-continue` 上传收到提前返回的最终响应时，隧道先停止读取剩余上传，再写出响应头和正文。停止本地读取产生的取消信号与客户端断开分别处理。
- 进程内也多一次消息复制，开销相对模型调用和磁盘读写可以忽略。
- 路由归属由清单静态声明（ADR-0017）。`server` 按插件 ID 读取清单并查询已发布的提供方。已声明的路由缺少就绪提供方时，先检查免登录、凭据是否存在和本机套接字限制，再直接返回 `503 SERVICE_UNAVAILABLE`，跳过会话校验和续期。实际转发仍须通过完整鉴权。
- `http.local_socket_paths` 声明只允许已通过对端校验的本机套接字访问的完整路径。`server` 在转发前检查传输来源，并设定命令行请求者。登录令牌签发和桌面窗口激活使用此约束。
