---
status: accepted
---

# 插件的 HTTP 接口经 gRPC 隧道接入 `server`

每个插件提供自己的 HTTP 处理器，由 `server` 按 `/api/<插件>/` 和 `/plugins/<插件>/` 转发（ADR-0007、ADR-0008）。进程内的插件可以直接把 `http.Handler` 交给 `server`，进程外的插件做不到；如果走两条路径，同一个插件换了运行方式，行为就可能不同。我们参照 Grafana 的后端插件：它同样基于 go-plugin，用 `CallResource` RPC 承载插件自己的 HTTP 接口，内置插件和外部插件走同一条路。`server.v1.RouteProvider` 是扩展点，只有一个双向流方法 `ServeHTTP`：请求先发头（方法、路径、查询参数、请求头、请求者信息、请求 ID），再分块发请求体；响应先发状态码和响应头，再分块发正文，每块立即 flush。SDK 在两端各提供适配器，插件里写的仍是普通的 `http.Handler`，`server` 拿到的也是 `http.Handler`。

## Considered Options

- **进程内直接注册 `http.Handler`，进程外另走隧道**：进程内少一次消息复制，但两条路径要分别测试，行为容易不一致。
- **每个插件监听自己的本机端口或套接字，`server` 做真正的反向代理**：要管理更多监听，本机的暴露面也更大。

## Consequences

- 请求体也分块传输，上传大文件不必整块读进内存；SSE 直接可用。不支持 WebSocket，前端推送一律用 SSE。
- `server` 先删除客户端带来的内部请求头，再写入请求者（ADR-0019）和请求 ID；插件不能自报请求者。
- 进程内也多一次消息复制，开销相对模型调用和磁盘读写可以忽略。
- 路由在清单中静态声明（ADR-0017），`server` 按清单建路由表，不在运行时向插件询问。
