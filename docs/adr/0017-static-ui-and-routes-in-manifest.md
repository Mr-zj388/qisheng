---
status: accepted
---

# 前端包、HTTP 路由和界面贡献在插件清单中静态声明

架构原本把 `shell.v1.UIContribution` 和 `server.v1.RouteProvider` 都列为扩展点，没有说清插件是在运行时通过调用返回自己的界面贡献和路由，还是在清单里声明。我们选择静态声明：清单的 `web` 部分写前端包入口和界面贡献（导航项、页面路由与对应的导出名、设置分区），`http` 部分写是否提供接口、哪些路径不需要登录。外壳经内核的 `kernel.v1.PluginService` 读取全部清单，生成 import map 和导航；插件的前端包在它的页面第一次打开时才加载。`server` 按清单建路由表。

## Considered Options

- **运行时由扩展点返回贡献**：可以动态增减导航，但外部插件要先运行代码才能知道它会贡献什么，导航也要等所有插件响应后才能渲染。

## Consequences

- 外部插件不执行代码就能展示它声明的路由和界面扩展，供用户确认（ADR-0010 把它们算作权限）；外部插件的 `plugin.json` 包含同样的内容。
- `shell.v1.UIContribution` 不再是 RPC 扩展点。运行时才知道的状态（如未读数）由插件的前端包自己调接口获取。
- `server.v1.RouteProvider` 仍是扩展点，只承担 HTTP 隧道（ADR-0016）。
- `http.enabled` 启用 `/api/<插件>/`，声明提供 `RouteProvider` 的插件可经 `/plugins/<插件>/` 提供静态文件和缓存响应头。插件处理器收到包含命名空间和插件 ID 的完整路径。`http.publicPaths` 声明免登录规则，按所属路由下的完整转义路径精确匹配，查询串不参与匹配。
- `/healthz`、`/readyz` 和登录兑换 `POST /login` 由 `server` 直接提供，`/api` 和 `/plugins` 保留给插件路由，其他页面路径经隧道交给 `shell`。`shell` 在清单声明首页、设置页、插件包入口和嵌入的哈希资源为免登录路径。外壳入口随请求渲染 CSP nonce，使用 `Cache-Control: no-store`。带内容哈希的外壳资源使用一年不可变缓存。
- `server` 在请求到达时读取最新清单，并从宿主取得当前提供方。路由已声明但提供方暂不可用时返回 `503` 和 `SERVICE_UNAVAILABLE`。
- 新增一种界面贡献（如回复渲染器）要先扩展清单结构。
