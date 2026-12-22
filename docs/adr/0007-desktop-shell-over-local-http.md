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
  - 会改动数据的请求用 Go 标准库的 `http.CrossOriginProtection` 检查。该检查优先采用 `Sec-Fetch-Site`，请求带 `Origin` 时也要求它与 TCP 监听的 HTTP 来源完全一致。同一台机器上其他端口的网页在浏览器看来与本服务“同站”，`SameSite` Cookie 挡不住这类请求；
  - HTTP 处理器生成的响应统一带 `Cross-Origin-Resource-Policy: same-origin`、`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer` 和 CSP，不开放 CORS。CSP 用 `'self'` 限定当前来源，每次响应为脚本和样式生成同一个随机 nonce；
    - **2026-12-17 修订。** M3 为专用无状态静态页 `/plugins/conversations/mermaid-frame.html` 对统一响应头（CSP 与 CORP）开放受控生产路由例外，详见 [ADR-0027](0027-agent-tool-runtime-and-rich-rendering.md)。
- 业务数据只能经 POST、PUT、PATCH、DELETE 改动。校验登录会话时可更新认证系统记录的最近活动时间。
- TCP 请求需要登录会话，健康与就绪探针、`POST /login` 和所属插件在清单中声明的免登录路径可匿名访问。`POST /api/auth/login-token` 只在通过对端校验的本机套接字上签发浏览器登录令牌。
- 桌面窗口启动时，由 `desktop` 插件向 `auth` 申请一次性令牌（只能用一次，30 秒内过期），换成 `HttpOnly`、`SameSite=Strict` 的登录会话 Cookie，用户不必每次输入密码。令牌放在 URL 片段里（`#login=<令牌>`）交给外壳，外壳用 POST 换取 Cookie 后把它从地址栏抹掉：片段不会发给服务器，令牌不会进访问日志和 Referer，也不违反“GET 不产生副作用”。开发时由 `qisheng open` 经本机套接字申请同样的令牌，用系统浏览器打开。
- 登录会话 Cookie 设置 `HttpOnly`、`SameSite=Strict` 和 `Path=/`。名字为 `qisheng_session_` 加上解析后绝对数据目录的 SHA-256 前 8 字节（16 位十六进制），使同一浏览器在不同端口访问不同数据目录的实例时能分别保存登录状态。浏览器 Cookie 随受保护请求续期，30 天不活动即失效。
- 已知限制：Cookie 按主机匹配、不区分端口，用 `qisheng open` 登录过的浏览器访问本机其他端口的服务时，也会把登录会话 Cookie 发给那个服务，持有它的本机进程可以冒充用户访问本服务。其他端口上的网页仍发不出被接受的写请求（跨源检查）；桌面窗口使用数据目录下独立的 WebView2 用户数据，不会访问其他端口；以用户身份运行的程序本就不在防护范围内（ADR-0010）。改为“Cookie 加页面持有的请求头”会让 `<img>`、下载和原生 SSE 这类无法附加请求头的加载全部受阻，M0 不采用；开放其他设备访问时，连同密码登录一起换成不依赖主机 Cookie 的凭据。
  - 2026-12-09 修订。插件启停、停用预检和手动重试的 TCP 请求在 M2 提前采用登录 Cookie 和登录会话绑定的控制令牌。一次性登录令牌兑换时才返回控制令牌，外壳把它存入当前来源的 `localStorage`，写请求用 `X-Qisheng-Control-Token` 发送。服务端仅保存令牌的 SHA-256 哈希，在转发前移除该请求头（ADR-0016）。已通过对端校验的本机套接字沿用 ADR-0014 的认证方式。读接口仍使用登录 Cookie，`<img>`、下载和原生 SSE 可以照常加载。
    - 控制令牌随登录会话持久化，采用相同的 30 天滑动有效期，奇胜重启后旧会话和令牌仍可能有效。重启会重新选取随机监听端口。若其他本机进程占用释放的旧端口，且浏览器再次加载旧来源（例如刷新旧标签页或恢复会话），该进程可能获得旧来源 `localStorage` 中的控制令牌及不区分端口的登录 Cookie，并在旧会话有效期内调用受保护写接口。当前阶段接受此残留风险。
  - 2026-12-22 修订。控制令牌同时覆盖 `/api/tools/` 下的设置和放行规则写入、`/api/agents/control/` 下的模板审批模式，以及 `/api/conversations/control/` 下的会话审批模式、审批决定、中断恢复与追加步数。上述 TCP 写入须同时携带登录 Cookie 和控制令牌。会话的事件订阅和工具全文读取沿用登录 Cookie。
- 以后开放手机访问时，再单独配置监听地址和访问控制，密码登录也到那时再做。
- 本机命令行和 MCP 客户端不经过这个端口，而是经数据目录中的套接字连接（ADR-0014）。
- `desktop` 依赖 `server.v1.HTTPService` 和 `shell.v1.ShellService`，在监听地址和外壳入口都可用后初始化 WebView2。初始化完成后，在导航到外壳前签发桌面令牌。内核关停时先释放桌面窗口，再停止它依赖的服务。
- 2026-12-04 修订外链处理。参照 DeepSeek Harness，页面接管回答链接的左键、中键和带修饰键点击，浏览器打开新标签页。桌面窗口通过 HTTP 请求 `desktop`，由它依据 ADR-0019 验证调用方、请求者和客户端，仅在窗口的 COM STA 线程打开 HTTP 或 HTTPS 链接。客户端类型来自已认证的登录会话。桌面回答链接屏蔽默认右键菜单，编辑区域和普通选中文字的菜单照常使用。
- 文件夹选择沿用外链使用的窗口 STA 调度，由 `desktop.v1.DialogService` 验证请求来源。在窗口线程创建 `IFileOpenDialog`，将窗口句柄交给 COM 的 `Show` 方法。投递前占用选择器，对话框返回后释放。同一窗口的重复请求返回忙碌错误。
- Wails v3.1.0 未公开新窗口与导航拦截回调。宿主层的兜底对应 DeepSeek Harness 的 `setWindowOpenHandler` 和 `will-navigate`，待 Wails 提供 `OnBeforeNavigate` 后接入。此之前，页面代码之外发起的新窗口仍由 WebView2 默认处理。 [Wails PR #6300](https://github.com/wailsapp/wails/pull/6300)
- `server` 根据监听器的网络类型启用 Host 和跨源检查。AF_UNIX 沿用同一套 HTTP 路由与响应头，连接权限由套接字监听器负责（ADR-0014）。
- Windows 构建固定使用 Wails v3.1.0 和 `CGO_ENABLED=0`。桌面插件锁定自己的 OS 线程并初始化 COM STA，以运行 WebView2 和 Windows 消息循环。收到内核取消信号时先销毁窗口，再调用 Wails 的 `Quit`，让 `Run` 返回给插件。Wails 的应用对象在进程内只能运行一次，因此桌面组合对 `desktop` 启用 `stopOnRuntimeFailure`。窗口循环意外退出或必需依赖故障导致桌面需要卸载时，内核直接按依赖逆序关停，入口在清理完成后用消息框显示故障并以非零状态退出。
- Wails 在 Windows 上依赖 WebView2，Windows 11 已自带。WebView2 的用户数据放在 `<数据目录>/webview2/`。
  - 2026-12-16 修订。关闭窗口时直接隐藏到系统托盘，取消首次关窗提示。托盘菜单可重新显示窗口或退出奇胜。
- `desktop.Start` 在创建 Wails 应用前调用 go-webview2 的 `GetAvailableCoreWebView2BrowserVersionString`。这是微软推荐的版本查询，Go 实现与 Wails v3.1.0 内置加载器使用相同的安装路径和 DLL 探测逻辑。查不到版本或查询失败时，内核按依赖逆序停止插件，入口清空实例记录，再用原生消息框提示安装 WebView2 Evergreen Runtime。安装包检测留到 M8。[微软 WebView2 部署文档](https://learn.microsoft.com/microsoft-edge/webview2/concepts/distribution#detect-if-a-webview2-runtime-is-already-installed)
- 版本查询确认加载器能找到对应架构的运行时 DLL。后续创建窗口、加载 DLL 或初始化控制器仍可能遇到 Wails 的致命错误。v3.1.0 的 `ErrorHandler` 在退出前收到通知，回调返回后 Wails 仍直接调用 `os.Exit(1)`，这些路径仍会绕过内核清理。Wails 内部用于控制器恢复的 `EmbedWithError` 尚未接入首次建窗。[Wails v3.1.0 的窗口实现](https://github.com/wailsapp/wails/blob/v3.1.0/v3/pkg/application/webview_window_windows.go)
- 如果 Wails 以后在 Windows 上支持流式响应，可以重新评估进程内的方案。
