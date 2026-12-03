---
status: accepted
---

# 桌面外壳只负责窗口，界面和接口统一走本机 HTTP 服务

桌面应用使用 Wails v3：主进程在 127.0.0.1 上启动 HTTP 服务（`server` 插件），Wails 窗口直接加载这个地址。前端只通过 HTTP 和 SSE 调用接口，不使用 Wails 的绑定。这样桌面、浏览器和无界面三种形态共用同一套前端和接口；SSE 断点续传和 Playwright 端到端测试可以直接使用；业务插件也不依赖 Wails。

## Considered Options

- **把 HTTP 处理器挂到 Wails 的资源服务器上，在进程内处理请求**：不开端口，本是最理想的做法。但 Wails v3.1.0 在 Windows 上会把整个响应缓存后一次性返回，源码注释明确写着流式响应目前在 Windows 上无法工作，SSE 用不了。
- **使用 Wails 绑定和 Wails 事件**：不占用端口，但业务接口与 Wails 耦合，浏览器和手机访问要另做一套，流式输出也要自己实现。

## Consequences

- 本机端口需要防护：
  - 只监听 127.0.0.1，端口随机选取；
  - 只接受 Host 为 `127.0.0.1:<端口>` 的请求，防止 DNS 重绑定；
  - 校验 Origin，拒绝一切跨站请求，不开放 CORS；
  - GET 请求不产生副作用，改动数据的操作只用 POST、PUT、PATCH、DELETE；
  - 所有接口都要求登录或访问令牌。
- 桌面窗口启动时，由 `desktop` 插件向 `auth` 申请一次性令牌（只能用一次，几秒内过期），换成 `HttpOnly`、`SameSite=Strict` 的会话 Cookie，用户不必每次输入密码。
- 以后开放手机访问时，再单独配置监听地址和访问控制。
- 本机命令行和 MCP 客户端不经过这个端口，而是经数据目录中的套接字连接（ADR-0014）。
- Wails 在 Windows 上依赖 WebView2，Windows 11 已自带。
- 如果 Wails 以后在 Windows 上支持流式响应，可以重新评估进程内的方案。
