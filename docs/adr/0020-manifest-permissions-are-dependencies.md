---
status: accepted
---

# 插件清单的结构：权限就是依赖

清单（`proto/kernel/v1/manifest.proto` 中的 `Manifest`）是插件的自我介绍，内核据此决定给插件什么。ADR-0010 规定插件只拿得到声明依赖的服务、只能读取声明的密钥、只能注册声明的钩子、路由、界面扩展和事件订阅。我们把它落成一条原则：**权限就是依赖**——插件能不能做某件事，看清单里有没有依赖对应的服务。敏感能力因此拆成单独的服务：签发一次性登录令牌是 `auth.v1.LoginTokenService`（`desktop` 依赖），校验登录会话是 `auth.v1.LoginSessionService`（`server` 依赖），整体关闭是 `kernel.v1.KernelService` 的 `StopKernel`，读取插件的清单和状态是 `kernel.v1.PluginService`，启用、停用和手动重试插件是独立的 `kernel.v1.PluginControlService`（[ADR-0026 修订](0026-out-of-process-plugin-runtime.md)）。清单的 `permissions` 只放无法用依赖表达的两项：要用的密钥名或密钥名前缀（仍限于自己的命名空间）和设定请求者（ADR-0019）。

清单的字段：`id`、`version`、`display_name`、`description`；`provides`（提供的服务全名；处理钩子时，在同一条目上附带顺序、失败策略和 `timeout_ms`，见 ADR-0021）；`dependencies`（服务全名和是否可选）；`publishes`、`subscribes`（事件主题）；`permissions`；`config_schema`（`google.protobuf.Struct`）；`http`（是否提供接口、免登录的路径）；`web`（前端包入口、导航项、页面、设置分区，见 ADR-0017）。插件 ID 以小写字母开头，只含小写字母和数字，2–32 位，与目录名和 Go 包名相同；保留 `api`、`plugins`、`settings`、`healthz`、`readyz`、`assets`、`login`、`kernel`。

清单可用 `startup_timeout_ms` 放宽启动超时。省略或置零时使用 30 秒，显式设置的范围为 30 秒到 5 分钟。普通服务依赖的 `optional` 默认是 `false`，扩展点依赖始终按可选处理。

## Considered Options

- **另列一份权限清单（类似 Android 的权限声明）**：权限和依赖两处都要写，容易不一致。
- **`config_schema` 用字符串**：`plugin.json` 里会出现一大段转义过的 JSON，不执行代码就难以阅读和校验。
- **清单写明属于框架层还是业务层**：archlint 里已有框架层名单，两处来源会不一致；M0 也用不上。以后需要时再加字段，proto 新增字段是兼容的。
- **钩子另列一节**：钩子的处理方本身就实现了钩子点的服务，会在 `provides` 和钩子两处各写一遍。

## Consequences

- `http.local_socket_paths` 列出只允许已认证的本机套接字访问的路由。按转义后的完整 URL 路径精确匹配，由 `server` 在进入插件处理器前执行（ADR-0016）。

- 权限确认页（M6）列出依赖的服务、密钥名和密钥名前缀、设定请求者、路由、界面扩展、钩子和事件订阅。
- 密钥名前缀（M1 开工前增加）用于数量由用户决定的同类密钥。例如 `models` 声明前缀 `providers/`，每个模型服务的 API Key 都存在这个前缀下（ADR-0013）；以后 MCP 服务的令牌也是同样的情况。前缀下的名称都可以使用，仍限于本插件的命名空间。
- 外部插件的 `plugin.json` 就是 `Manifest` 的 protojson 形式，配置结构在其中是普通的 JSON 对象（ADR-0010）。
- ADR-0010 还要求插件只能注册声明的工具。工具属于业务插件，内核不含业务能力，所以不在内核的清单里加工具专用的字段；M3 增加通用的扩展点声明，由扩展点的拥有方（`tools`）校验。
- 插件的命名规则相应调整：业务插件用复数名词，框架层插件和提供方插件用角色名或产品名（`docs/conventions.md`）。
- **2026-12-17 修订。** 在 `kernel.v1.ServiceProvision` 增加通用扩展点声明字段 `declaration`（`google.protobuf.Struct`，带大小上限），内核只透传不做业务解析；`tools` 定义 `ToolProvider` 的声明格式：静态工具插件列出精确工具名，`mcp__` 动态前缀由 `tools` 按插件 ID `mcp` 硬绑定独占（其他插件声明直接拒绝），运行时注册的外部工具名必须落在该前缀内并按外部工具分级；外部工具命名规范化、长度上限与冲突时的确定性短哈希后缀由 `tools`/`mcp` 统一执行。
