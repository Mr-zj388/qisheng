# 架构说明

奇胜（qisheng）是以 Agent 为核心、一切皆插件的个人工作台，以 Windows 桌面应用的形式给开发者本人使用。本文记录插件（业务模块）的职责、目录与分层、公开入口、依赖规则和数据归属，不维护逐文件清单。

> **状态**：M0 已建立可运行的控制台骨架。下面同时记录现有实现和计划中的架构，进度见[开发计划](roadmap.md)。需求见[需求说明](requirements.md)，关键决策见 [ADR](adr/)，业务术语见 [CONTEXT.md](../CONTEXT.md)。

## 技术选择

| 选择 | 理由 |
|---|---|
| Go 1.27 | 用户指定；编译成单个可执行文件，并发模型和标准库适合本地常驻服务 |
| 模块化单体 + 插件内核 | 默认所有插件在同一进程内运行，部署和调试简单；插件之间只通过 gRPC 契约通信，任何插件都可以移到独立进程（[ADR-0004](adr/0004-everything-is-a-plugin.md)、[ADR-0008](adr/0008-grpc-contracts-between-plugins.md)） |
| gRPC + Protobuf（buf 管理）+ HashiCorp go-plugin + grpchan | 插件契约与进程外运行；buf 负责代码生成、契约 lint 和兼容性检查；同一份 proto 同时生成 Go 代码和前端的 TypeScript 类型（protobuf-es v2，[ADR-0015](adr/0015-frontend-types-from-proto.md)）；进程内传输用 grpchan 的 `inprocgrpc`：它实现 `grpc.ClientConnInterface`，生成的客户端直接可用，每次调用复制一次消息 |
| SQLite（modernc.org/sqlite） | 每个插件一个数据库文件（[ADR-0005](adr/0005-per-plugin-sqlite-database.md)）；纯 Go 实现，构建不需要 CGO |
| Wails v3（2026-11 已发布 v3.1.0 稳定版） | 桌面窗口和托盘，在 `desktop` 插件自己的 goroutine 中运行；窗口只加载本机 HTTP 服务（[ADR-0007](adr/0007-desktop-shell-over-local-http.md)）；单实例由内核的实例锁保证（[ADR-0014](adr/0014-single-kernel-local-socket.md)），不用 Wails 自带的单实例功能 |
| LangChainGo | 用户指定；用在向量化（`llamacpp` 提供方）和知识库的向量存储实现中；对话调用由提供方插件直接实现（[ADR-0013](adr/0013-direct-chat-protocols.md)） |
| llama.cpp 的 llama-server（Vulkan 构建） | 本地向量化与重排（[ADR-0003](adr/0003-local-bge-m3-via-llama-cpp.md)） |
| Exa 的免密钥 MCP 接口 | 网页搜索的默认提供方，不需要配置 API Key，已在本机实测可用；搜索提供方可以替换 |
| React + TypeScript + Vite，pnpm workspace | 用户指定前端；每个插件的前端包单独构建，运行时通过 import map 加载；路由用 React Router v7（插件页面在第一次进入时经 `patchRoutesOnNavigation` 补进路由表），服务端状态用 TanStack Query v5 |
| Ant Design + Ant Design X | 成熟的中文组件库；Ant Design X 提供会话列表、消息气泡、思考过程、发送框等 AI 交互组件；通过主题变量接入设计变量 |
| log/slog、OpenTelemetry、Prometheus | 结构化日志用标准库；链路追踪和指标用业界标准 |
| google/jsonschema-go | 由 Go 结构体生成插件的配置结构（JSON Schema）并校验；官方 MCP Go SDK 也使用它 |
| cobra、Playwright | 命令行子命令；浏览器端到端测试 |

具体版本在 M0 搭建骨架时按官方资料核对后锁定。

## 运行形态

```mermaid
flowchart LR
    subgraph Main["主进程 qishengw.exe（桌面版）或 qisheng.exe（headless）"]
        Kernel["内核"]
        FW["框架层插件<br/>storage · server · auth · secrets · system<br/>scheduler · notifications · shell · desktop"]
        Biz["业务插件<br/>conversations · agents · tools · models<br/>knowledge · notes · todos …"]
    end
    Window["Wails 窗口<br/>加载 http://127.0.0.1:端口"]
    Llama["llama-server ×2<br/>按需启动"]
    Ext["进程外插件<br/>go-plugin"]
    MCP["外部 MCP 服务"]
    Window -- "HTTP / SSE" --> FW
    Biz -- "HTTP" --> Llama
    Kernel -- "gRPC" --> Ext
    Biz -- "stdio / HTTP" --> MCP
```

- **组合**（profile）决定加载哪些插件：`desktop`（默认，带窗口和托盘）和 `headless`（无界面，只提供接口，用于自动化和测试）。组合是 `profiles/` 下的配置文件，显式列出要加载的插件和各插件的配置。
- 同一份代码构建两个可执行文件：控制台版 `qisheng.exe`（命令行子命令、`headless` 组合、`mcp`）和桌面版 `qishengw.exe`（`desktop` 组合，GUI 子系统）（[ADR-0018](adr/0018-console-and-gui-executables.md)）。
- 主进程之外的进程都由插件托管：llama-server 由 `llamacpp` 插件按需启动、空闲退出；进程外插件由内核经 go-plugin 启动；MinerU 由 `mineru` 插件按需启动。
- 每个数据目录只运行一个内核，启动时对 `<数据目录>/run/kernel.lock` 加排他锁。命令行子命令经 `<数据目录>/run/qisheng.sock` 连接正在运行的实例。`qisheng open` 在没有实例时提示如何启动并退出。后续的 `qisheng mcp` 可在后台启动默认组合（[ADR-0014](adr/0014-single-kernel-local-socket.md)）。
- `internal/datadir` 为程序入口提供统一的数据目录解析、实例锁和实例记录读取。入口在启动内核前持锁，`server` 持续运行 TCP 与通过对端校验的 AF_UNIX 监听，两者共用 HTTP 路由和中间件。命令行客户端通过 `internal/datadir.DialContext` 建立本机连接。连接前客户端在已校验的目录中读取实例提权状态，连接后双方通过对端令牌核对用户和提权状态是否相同。相同权限的桌面进程可经套接字激活已有窗口，`qisheng status` 可查询运行中的组合、版本、端口和插件状态。入口用 `internal/applog` 组装文件与控制台日志，再将同一个日志器传给内核。

## 目录与分层

```text
qisheng/
├── cmd/qisheng/              # 应用入口：解析参数，按组合启动内核；在这里登记全部内置插件
├── profiles/                # 组合配置：desktop.yaml、headless.yaml
├── kernel/                  # 内核：插件运行时与加载器，不含任何业务能力
├── sdk/                     # 插件开发包：插件 API、两种传输，以及框架层公共机制（错误、日志、配置、SQLite、文件存储、任务队列、事务性发件箱、SSE）
├── pkg/                     # 工具层：与业务无关的纯函数（如向量运算、RRF 融合）
├── proto/<插件>/v1/         # 插件的公开入口：Protobuf 契约（含 HTTP 接口的请求与响应）
├── proto/common/v1/         # 公共消息类型（条目、内容片段），不含服务
├── gen/go/<插件>/v1/        # buf 生成的 Go 代码，随源码提交
├── gen/ts/<插件>/v1/        # buf 生成的 TypeScript 类型，随源码提交
├── plugins/<插件>/          # 插件实现：一个 Go 包，按层分文件
│   ├── plugin.go            # 插件清单（结构见 proto/kernel/v1/manifest.proto）：提供和依赖的服务、权限、配置结构、钩子、前端包
│   ├── handler.go           # 入口层：gRPC 服务实现、HTTP 处理器、工具与事件处理
│   ├── service.go           # 管理层：编排、事务、调用其他插件的契约
│   ├── rules.go             # 执行层：纯业务规则
│   ├── repository.go        # 数据访问层：读写本插件的数据库
│   ├── types.go、errors.go  # 类型、常量与错误
│   ├── internal/            # 插件内部的独立机制（如知识库的解析器、向量索引），其他插件无法导入
│   ├── migrations/          # 本插件数据库的迁移脚本
│   └── web/                 # 前端包（可选）：Vite 库模式构建到 site/dist，经 //go:embed 嵌入插件包
├── web/packages/ui-sdk/     # 前端插件开发包与公共界面组件（@qisheng/ui-sdk）
├── scripts/                 # 开发与部署脚本
├── tools/                   # 开发工具：独立的 go.mod 固定 Go 工具版本；archlint 依赖规则检查器
├── e2e/                     # 控制台版、桌面版和 Chromium 端到端测试，由 task e2e 运行
└── docs/
```

- **层的对应**：内核、框架层插件和 `sdk/` 是框架层；`pkg/` 是工具层；`@qisheng/ui-sdk` 的组件是公共界面组件；每个业务插件是一个业务模块。
- **插件内的调用方向**：入口层 → 管理层 → 执行层与数据访问层。没有编排职责（权限、事务、多步流程）的简单操作，入口层可以直接调用执行层或数据访问层。执行层不读取时间、随机数和配置，由管理层取得后作为参数传入。
- **前端包内部**同样分层：页面组件、`use<Entities>` Hook（管理层）、`<module>.rules.ts`（执行层）、`<module>.api.ts`（数据访问层）。
- **前端工程**是仓库根目录的一个 pnpm workspace，成员为 `web/packages/ui-sdk`、`plugins/*/web` 和 `gen/ts`。外壳位于 `plugins/shell/web`，Vite 产物放在 `plugins/shell/site/dist`，与未构建提示页一起嵌入 `shell` 插件。
- 文件命名见 [docs/conventions.md](conventions.md)。

## 内核

当前入口将 `profiles/headless.yaml` 嵌入可执行文件，并按文件中的插件 ID 从内置登记中取得插件。内核在调用任何插件的 `Start` 前检查清单、普通服务冲突和依赖环。环检查和卸载排序都包含声明了提供方的普通服务依赖，扩展点始终按可选处理，不形成排序约束。

插件在清单的 `provides` 和 `dependencies` 条目中填写 `service_name`，普通服务依赖可设置 `optional`。扩展点在契约中设置 `option (kernel.v1.extension_point) = true`。只有必需服务全部就绪的插件才开始加载，满足条件的插件并行启动。插件在 `Start` 中把 `sdk.Host` 传给生成的 `Register…Server` 函数，内核在启动成功且注册与清单一致后发布服务，并启动已满足依赖的插件。所选组合缺少必需服务的提供方时，使用方停在等待依赖。可选服务调用在提供方就绪前返回 `UNAVAILABLE`。

清单的 `startup_timeout_ms` 为零时使用默认的 30 秒，显式设置可放宽到 5 分钟。启动错误、注册错误、启动超时和受管 goroutine 失败都进入同一套失败处理。运行中失败时，沿必需依赖链逆序卸载依赖方并让它们回到等待依赖。提供方重新运行后，内核按依赖关系启动新的实例。可选依赖和扩展点的使用方继续运行。

卸载时撤下服务、取消实例上下文，再等 `Start` 和已接收的 RPC 退出，按登记的逆序执行清理。每个插件最多等待 10 秒，超时记录警告并继续卸载。退避从记录失败时计时，旧实例清理完成且必需依赖已就绪后才能重启。退避间隔从 1 秒起逐次翻倍，最长 1 分钟。滚动 10 分钟内累计第 5 次失败后停止自动重启。连续 10 分钟没有失败时，下次退避从 1 秒开始。

组合通过插件条目的 `critical: true` 标记关键插件。关键插件任一次启动失败都会触发整个内核关停，内核向入口返回带插件 ID 和原因的 `CriticalPluginStartError`。组合可另设 `stopOnRuntimeFailure: true`，在插件运行中失败或因必需依赖故障需要卸载时，保留故障原因并整体关停。其余运行中故障继续按退避恢复。

内核以保留 ID `kernel` 提供两个服务。插件须在清单中分别声明对它们的依赖。`PluginService.ListPlugins` 返回组合中每个插件的清单、当前状态、声明的提供方和带时间、原因的状态历史。`GetPluginManifest` 按插件 ID 读取当前组合中的单份清单。`WatchPluginStates` 以列表返回的序号接续状态变化，也能从本次内核运行的第一条记录回放。`PluginService.GetReadiness` 只返回关键插件是否全部运行。`server` 通过该契约提供免登录的 `GET /readyz`，就绪返回 200，其余情况返回 503，响应体为空。`KernelService.StopKernel` 确认请求后触发关停，控制台版完成卸载后以状态码 0 退出。

`host.Dependency` 按服务名取得普通服务连接。`host.Providers` 按插件 ID 返回扩展点的当前提供方及其专用连接。每条连接都限定服务并在每次调用时查找提供方。内核在服务端上下文写入该次调用的插件 ID，处理函数通过 `sdk.CallerID(ctx)` 读取。一元请求和响应及流中的每条消息均按 Protobuf 编码大小执行 4 MiB 上限。

插件分别在清单 `publishes` 和 `subscribes` 中声明主题，经 `host.Publish` 和 `host.Subscribe` 广播和订阅。每个订阅从创建时起接收新事件，按先入先出保留最近 64 条。满队列丢弃最旧的一条，订阅方用 `Dropped` 查询累计数。消息采用 Protobuf 快照和 4 MiB 上限，订阅方收到独立副本。主动关闭或实例卸载时清空队列，阻塞的 `Recv` 返回 `io.EOF`。

钩子契约同时设置 `extension_point` 和 `hook` 服务选项。拥有方声明依赖，调用 `sdk.RunHooks`，用生成的客户端调用每个处理方，并按自己的契约应用补充上下文和允许改写的字段。SDK 经 `host.Providers` 取得处理方与已校验的顺序、超时和失败策略，逐一调用直到结束或拦截。失败日志记录钩子服务、处理方和状态码。

Go 测试通过 `sdk/plugintest.Start` 启动指定插件并在测试结束时卸载，用测试插件取得的宿主与连接观察结果。`testing/synctest.Test` 可以为测试内核和插件中的标准库计时操作提供假时钟。`proto/testplugin/v1` 下的契约只供测试使用，测试插件实现在 `_test.go` 中。

内核只提供插件运行所需的机制（参照 DeepSeek Harness，见 [ADR-0004](adr/0004-everything-is-a-plugin.md)）：

- **生命周期**：插件实现 `Manifest()` 和 `Start(ctx, host)`：在 `Start` 中注册服务、取得依赖、启动后台任务，返回即进入运行中。实例的状态依次为等待依赖、加载中、运行中、卸载中、已卸载，出错时为失败。每个实例持有一个 `context.Context`，卸载时取消；没有单独的停止方法，实例经 `host.Defer` 登记的清理和经 `host.Go` 启动的 goroutine 在卸载时按登记的逆序处理，受管 goroutine panic 或返回错误即视为失败。运行中失败时，依赖它的插件先停下、回到等待依赖，提供方恢复后自动再启动。`Start` 默认 30 秒超时（清单可放宽到 5 分钟），卸载时每个插件最多等 10 秒。失败的插件按 1、2、4……秒退避自动重启（间隔最长 1 分钟），10 分钟内连续失败 5 次就停在失败状态；进程外插件崩溃也用这套规则（参照 Erlang/OTP 监督树的重启强度）。组合中标为关键的插件（如 `storage`、`server`、`auth`、`shell`）启动失败时，整个程序退出并说明原因。内核记录每次状态变化的时间和原因，供插件页和启动过程追踪使用。
- **服务与依赖**：插件在清单中按服务全名（如 `secrets.v1.SecretService`）声明自己提供和依赖的 gRPC 服务，只拿得到声明依赖的服务。服务分两种，由契约在 proto 中用自定义选项标明：**普通服务**同一时间只能有一个提供方，加载的插件中出现两个就拒绝启动；**扩展点**可以有零到多个提供方（如工具、搜索提供方）。对普通服务的依赖分必需和可选：必需依赖全部就绪后才启动，提供方停止或被替换时依赖方先停下；可选依赖不影响启动，调用时没有提供方返回 `UNAVAILABLE`。扩展点的使用方经 `host.Providers` 取得当前的提供方，提供方增减不会让使用方重新加载。版本只看包名中的 `v1`。
- **传输**：进程内插件之间走内存通道，进程外插件走 go-plugin 建立的 gRPC 连接，插件拿到的客户端接口相同（[ADR-0008](adr/0008-grpc-contracts-between-plugins.md)）。日志、链路追踪、超时等拦截器对两种传输一视同仁。调用方的插件身份由传输层标记，插件不能自报（[ADR-0010](adr/0010-external-plugins-trusted-on-install.md)）。进程内用 grpchan 的 `inprocgrpc`，每个提供方插件一个通道（扩展点的多个提供方注册的是同名服务）；插件拿到的连接由内核包装：只放行清单声明的服务，调用时才解析提供方，写入调用方身份，并按进程外的上限（4 MiB）检查消息大小，避免插件换到进程外才出错。
- **事件与钩子**：事件分两类：会改变其他插件状态的领域事件经发件箱投递，保证至少送达一次，接收方按事件 ID 去重，并按实体版本号丢弃过期事件；纯通知（如进度刷新）只在内存中广播，丢失无妨（[ADR-0005](adr/0005-per-plugin-sqlite-database.md)）。钩子是标为钩子的扩展点，按清单中的顺序依次调用，可以拦下或改写拥有方允许改写的字段，默认出错即放行，结果模型对齐 Codex（[ADR-0021](adr/0021-hooks-as-ordered-extension-points.md)）；审批不经过钩子，由 `tools` 判断（ADR-0011）。
- **配置**：入口从组合文件和数据目录的 `config.yaml` 读取本次运行的配置。内核只为组合选中的插件合并配置，并按清单中的 JSON Schema 校验。插件在 `Start` 中用 `host.Config` 将已校验的快照解码到自己的结构体。配置校验失败时记录字段路径，插件停在失败状态，必需依赖它的插件继续等待。配置错误不触发退避重启，关键插件的配置错误沿用启动失败退出规则。修正文件后重启程序会重新读取并校验。
- **加载器**：内置插件在 `cmd/qisheng` 中登记；外部插件从插件目录按静态清单（`plugin.json`）发现，只能作为独立进程运行，启用前和权限增加时请用户确认清单声明的权限；安全模式下不加载外部插件（ADR-0010）。
- **内核服务**：内核以 gRPC 向插件提供 `kernel.v1.PluginService`（插件、清单、状态和依赖，以及状态变化的订阅）和 `kernel.v1.KernelService`（`StopKernel` 整体关闭），与插件契约走同一套传输，在清单中声明依赖后才能使用。
- **清单与权限**：权限就是依赖，敏感能力拆成单独的服务；清单的 `permissions` 只放要用的密钥名和设定请求者（[ADR-0020](adr/0020-manifest-permissions-are-dependencies.md)）。权限判断只看调用方；请求者（用户、访问令牌或系统）随上下文沿调用链传递，要不要审批看请求者（[ADR-0019](adr/0019-caller-and-requester.md)）。插件用 `sdk.Requester(ctx)` 读取请求者及客户端，声明 `permissions.set_requester` 后可用 `host.WithRequester` 设定请求者。内核在一元和流式 RPC 中传递可信身份，新上下文的调用按系统处理。

## 插件之间的通信

| 方式 | 用途 | 说明 |
|---|---|---|
| gRPC 服务 | 插件之间的调用 | 契约在 `proto/<插件>/v1/`，是插件唯一的公开入口 |
| 扩展点 | 一种能力有多个提供方 | 如 `tools.v1.ToolProvider`、`search.v1.SearchProvider` |
| 事件 | 事后通知 | 发布方不等待订阅方；领域事件经发件箱投递，纯通知只在内存中广播 |
| 钩子 | 事前介入 | 按顺序执行，可以改写或拦截 |
| HTTP | 前端调用 | 每个插件提供自己的 HTTP 处理器，经 `server.v1.RouteProvider` 的双向流隧道接入 `server`（[ADR-0016](adr/0016-plugin-http-over-grpc-tunnel.md)），由 `server` 按 `/api/<插件>/` 转发，统一鉴权和错误响应；SSE 同样经此转发。路由和前端包在清单中静态声明（[ADR-0017](adr/0017-static-ui-and-routes-in-manifest.md)）。请求和响应的类型在 proto 中定义并生成前端类型（ADR-0015）；本机命令行经套接字访问同一套接口（ADR-0014） |

## 插件（业务模块）

### 框架层插件

| 插件 | 职责 | 公开入口 |
|---|---|---|
| 存储（storage） | 在 `headless` 组合中与 `server` 同为关键插件。按内核标记的调用方身份创建 `files/` 并返回调用方专属的数据库和文件目录绝对路径。数据库由 SDK 在插件所在的进程中打开并迁移（ADR-0005）。备份协调在 M8 实现 | `storage.v1.StorageService.GetPaths` |
| HTTP 服务（server） | 监听 127.0.0.1 的随机端口，并在 `<数据目录>/run/qisheng.sock` 为本机命令行提供同一套接口（ADR-0014）；按清单建路由表，把 `/api/<插件>/` 和 `/plugins/<插件>/` 经 HTTP 隧道转发到对应插件（ADR-0016、ADR-0017）；Host 白名单、跨站请求拦截（`http.CrossOriginProtection`）、鉴权并设定请求者（ADR-0019）、统一错误响应、访问日志、`/healthz` 与 `/readyz`（[ADR-0007](adr/0007-desktop-shell-over-local-http.md)）；统一下发 CSP，只放行本机来源（[ADR-0009](adr/0009-egress-by-destination.md)） | `server.v1.HTTPService.GetOrigin` 返回监听地址；扩展点 `server.v1.RouteProvider` 承载 HTTP 隧道 |
| 登录鉴权（auth） | `headless` 关键插件。签发 30 秒内可用一次的登录令牌并记下客户端，在 SQLite 中原子消费令牌并创建登录会话。两种凭据均按 SHA-256 哈希标识，会话按最近活动时间在 30 天后失效。访问令牌在 M6 实现，密码登录在开放其他设备访问时实现 | `auth.v1.LoginTokenService` 签发、`auth.v1.LoginSessionService` 兑换与校验；经本机套接字提供 `POST /api/auth/login-token` |
| 密钥（secrets） | 由 `headless` 作为非关键插件加载，使用 SDK 打开自己的数据库。依内核标记的调用方确定命名空间，经 `GetPluginManifest` 核对 `permissions.secret_names`。列表只返回已保存且仍获声明的密钥名。值用当前用户范围的 Windows DPAPI 加密，附加熵为 UTF-8 插件 ID、NUL 分隔符和密钥名，绑定到具体的插件与名称。DPAPI 加解密仅在 Windows 上可用，接口层授权与 Windows 用户信任范围见 ADR-0010、ADR-0020 | `secrets.v1.SecretService` |
| 调度（scheduler） | 持久化的定时触发（单次、周期、重复规则），到点通知登记的插件 | `scheduler.v1.SchedulerService`；扩展点 `scheduler.v1.TriggerHandler` |
| 通知（notifications） | 发送通知，按渠道分发 | `notifications.v1.NotificationService`；扩展点 `notifications.v1.Channel` |
| 前端外壳（shell） | 前端外壳应用；经内核读取各插件清单中声明的前端包和界面贡献，生成 import map 和导航；命令面板、设置页。主题偏好保存在当前数据目录的 shell 数据库中，浏览器和桌面窗口通过同源接口读写 | `shell.v1.ShellService.GetEntryPath` 返回入口路径；前端包和界面贡献在清单中声明（ADR-0017）；`GET /api/shell/theme-preference` 读取主题偏好，`PUT` 更换偏好 |
| 系统（system） | `headless` 和 `desktop` 组合中的非关键插件，贡献 `/system/plugins` 页面。列出组合中的插件、状态、依赖、失败原因和状态变化时间。M2 起负责启用、停用和依赖关系图 | `GET /api/system/plugins`，依赖内核的 `kernel.v1.PluginService` |
| 桌面（desktop） | 在本插件的 goroutine 中运行 Wails 窗口与托盘，使用桌面登录令牌打开外壳，关闭窗口时缩到托盘，托盘的“退出”经 `kernel.v1.KernelService.StopKernel` 整体关闭。WebView2 用户数据放在 `<数据目录>/webview2/`。只在 `desktop` 组合中加载 | `POST /api/desktop/activate` 经本机套接字激活已有窗口；M5 实现 `notifications.v1.Channel` |

### 会话（conversations）

- 职责：会话的创建、继续与历史；四类会话（日常会话、知识库会话、工作区会话、自动化会话）；运行的生命周期：从日志推导上下文交给智能体推进、记录全过程、审批时挂起并从日志恢复（[ADR-0011](adr/0011-runs-live-in-conversations.md)）；SSE 推送与断点续传；把会话内容总结成文档存入知识库。
- 数据：`conversations`（类型、绑定的知识库或工作区、所属自动化、当前智能体与模型、审批模式）、会话日志（每个会话一个只追加的 JSONL 文件，按日期分目录存在本插件的文件目录，每个事件记录父事件，构成分支树；它是唯一的事实来源，本插件数据库中的表都是可以从它重建的索引，[ADR-0012](adr/0012-conversation-items-jsonl.md)）、`run_checkpoints`（进行中回答的检查点）、`attachments`（会话附件：用户上传的图片和工具生成的图片，文件存在本插件的文件目录）。模型输出的增量只放在内存环形缓冲区里，供断线续传；消息列表、模型上下文和回放都从事件日志推导（[ADR-0006](adr/0006-conversation-event-log.md)）。
- 规则：事件序号在会话内连续、写入后不改；模型看到的内容必须先记入日志，日志先追加并刷盘再更新索引，读取时跳过无法解析的行；编辑提问和重新生成形成新分支；运行的状态为排队中、运行中、等待审批、已完成、已失败、已停止、已中断，同一会话同一时间最多一个进行中的运行；进程重启后，执行中的运行标记为已中断、可以继续，等待审批的运行保持等待；后台运行（自动化会话、工作区会话）共用并发上限，默认 3 个；知识库会话的每次提问先检索。
- 公开入口：`conversations.v1.ConversationService`；HTTP `/api/conversations/`（含 SSE）；搜索提供方。

### 智能体（agents）

- 职责：智能体定义（模型、可用工具、知识库范围、系统提示、技能、默认审批模式）与运行：Agent 主循环（请求模型、执行工具、继续）、上下文压缩、运行钩子。
- 数据：`agents`（智能体定义）、`skills`（声明式技能与提示词）。运行过程不在本插件落库：每次推进由 `conversations` 传入从日志推导的上下文，以事件流返回；遇到需要审批的调用就结束本次推进（[ADR-0011](adr/0011-runs-live-in-conversations.md)）。
- 规则：单次运行的步数和时长上限；知识库会话只开放知识库检索工具；上下文超过模型窗口时的压缩策略。
- 公开入口：`agents.v1.AgentService`（`AdvanceRun` 推进一次运行，以服务端流返回运行事件：运行开始、条目开始、条目增量、条目完成、运行结束，[ADR-0012](adr/0012-conversation-items-jsonl.md)）；钩子：运行前、请求模型前、工具调用前后。

### 工具（tools）

- 职责：工具注册表；工具调用的参数校验与执行；审批的唯一判断点：依据工具分级、目的地、放行规则和审批模式，判断一次调用是允许、需要审批还是拒绝，Agent 运行和 MCP 服务的调用都经过这里（[ADR-0009](adr/0009-egress-by-destination.md)、[ADR-0011](adr/0011-runs-live-in-conversations.md)）。
- 数据：`approval_rules`（放行规则）。审批本身是会话事件日志里的事件，不在本插件另存。
- 规则：工具按“只读 / 会改动数据 / 危险”分级；外部 MCP 工具的分级取自它声明的标记，未声明的视为可能有破坏性。工具定义声明哪个参数是目的地，本次运行上下文中逐字出现过的 URL 是已知目的地。审批模式决定哪些调用要询问：请求批准询问会改动数据、危险和未知目的地的调用；帮我批准只询问危险和未知目的地的调用；完全访问都不询问。被放行规则覆盖的调用不再询问；无人值守时需要询问的调用一律拒绝。经 MCP 服务的调用按访问令牌的范围判断，不受审批模式影响。
- 公开入口：`tools.v1.ToolService`（列出、判断、调用）；扩展点 `tools.v1.ToolProvider`（各插件通过它登记工具）。

### 模型服务（models）

- 职责：模型服务与模型目录（能力：工具调用、看图、思考过程、上下文长度）；对话、向量化、重排的统一调用入口；发布用量事件。具体接入由提供方插件实现：`openai`（兼容 OpenAI 接口的服务，直接实现流式协议，按服务配置使用 Chat Completions 或 Responses 接口）和 `llamacpp`（托管本地 llama-server，按需启动、空闲卸载，向量化经 LangChainGo 的 openai 客户端调用）（[ADR-0013](adr/0013-direct-chat-protocols.md)）。
- 数据：`providers`、`models`；API Key 存在 `secrets`，不进本插件的数据库。
- 规则：按模型能力校验请求，例如不支持看图的模型拒绝图片输入。
- 公开入口：`models.v1.ModelService`（`Chat` 以条目流返回、`Embed`、`Rerank`、模型列表）；扩展点 `models.v1.Provider`。

### 知识库（knowledge）

- 职责：知识库、文档与版本（保留每个版本的原始文件，可以回滚）、解析与图片抽取、切块、向量化、混合检索与重排、出处与图片引用、评估，细节见[知识库问答技术设计](design/knowledge-base.md)。
- 数据：`knowledge_bases`、`documents`、`document_versions`、`document_images`、`sections`、`chunks`、`chunk_vectors`、`chunk_fts`、`ingestion_jobs` 等，都在本插件的数据库里，增删改在同一事务内完成；原始文件和抽取的图片存在本插件的文件目录。
- 规则：切块、RRF 融合、拒答阈值、出处校验；解析器和向量索引放在 `internal/` 子包。
- 公开入口：`knowledge.v1.KnowledgeService`（导入文档、检索、查询出处）；工具 `knowledge_search`；扩展点 `knowledge.v1.Parser`（文档解析器）；搜索提供方。
- 解析器插件：扫描件和图片由 `mineru` 插件处理，它实现 `knowledge.v1.Parser`，第一次启用时自动下载自带的 Python 环境和 MinerU，用时启动、空闲退出。旧版 Office 文件由知识库内置的解析器调用本机安装的 LibreOffice 转换，未安装时提示用户。

### 笔记（notes）

- 职责：Markdown 笔记的编辑与历史版本；保存后经知识库的公开入口增量入库。
- 数据：`notes`、`note_versions`。
- 公开入口：`notes.v1.NoteService`；读写笔记的工具；搜索提供方。

### 待办（todos）

- 职责：待办、截止时间、重复规则与提醒；到点由 `scheduler` 触发、经 `notifications` 发送提醒。
- 数据：`todos`。
- 规则：重复规则展开和下次提醒时间的计算是纯函数，当前时间由调用方传入。
- 公开入口：`todos.v1.TodoService`；创建与查询待办的工具；搜索提供方。

### 自动化（automations）

- 职责：自动化定义（触发条件、智能体、指令、审批模式、结果去向）；每次触发生成一个自动化会话，在其中运行智能体；运行失败或中断时按重试策略继续（[ADR-0011](adr/0011-runs-live-in-conversations.md)）。
- 数据：`automations`、`automation_triggers`（每次触发的时间、原因和生成的自动化会话）。
- 规则：无人值守，需要询问的工具调用一律拒绝（按自动化自己的审批模式和放行规则判断）。
- 公开入口：`automations.v1.AutomationService`。

### 全局搜索（search）

- 职责：并行调用各插件的搜索提供方，合并排序后供命令面板使用。
- 数据：无，不复制其他插件的数据。
- 公开入口：`search.v1.SearchService`；扩展点 `search.v1.SearchProvider`。

### 网页（web）

- 职责：网页搜索与抓取工具；正文抽取（readability 算法，转成 Markdown）；网页剪藏（经知识库的公开入口入库）。网页搜索经搜索提供方接入，默认提供方插件 `exa` 调用 Exa 的免密钥 MCP 接口，不需要配置 API Key（已在本机实测可用）。网页抓取只允许访问公网地址，防止被网页内容诱导访问本机服务或内网；`web_fetch` 的 `url` 声明为目的地参数，只自动访问上下文中出现过的 URL（ADR-0009）。
- 数据：`clips`（剪藏记录）。
- 公开入口：`web.v1.WebService`；工具 `web_search`、`web_fetch`；扩展点 `web.v1.SearchProvider`。

### MCP（mcp）

- 职责：作为客户端连接外部 MCP 服务，把它们的工具按声明的标记分级后登记进工具注册表；作为服务端，只把工作台自己的工具开放给外部 AI 客户端：访问令牌限定可调用的工具（默认只读）和可检索的知识库，会改动数据的工具要在创建令牌时明确勾选，调用时不再审批（ADR-0009）。
- 数据：`mcp_servers`（外部服务的配置）。
- 公开入口：`qisheng mcp` 子命令（标准输入输出，经本机套接字转发到运行中的实例，ADR-0014）；HTTP 的 `/mcp` 端点留给以后开放远程访问；工具提供方。

### 运行状态与用量（usage）

- 职责：汇总模型服务状态、显存、入库队列和 token 用量，估算费用。
- 数据：`usage_records`（按模型、按天汇总）。
- 公开入口：`usage.v1.UsageService`；订阅 `models` 发布的用量事件。

### 代码 Agent（workspaces）

- 职责：工作区（本地代码目录）；为工作区会话提供执行环境：在沙箱中执行命令（方案见需求第 6 节 #16），文件改动以 diff 展示，确认后写入；多个工作区会话可以在后台并行。
- 数据：`workspaces`、`workspace_environments`（每个工作区会话的执行环境信息）。
- 规则：读写和执行范围限定在工作区内；命令按工具分级和审批模式审批。
- 公开入口：`workspaces.v1.WorkspaceService`；读写文件、执行命令、运行测试的工具。

## 依赖规则

- `kernel/`、`sdk/` 和 `pkg/` 不导入 `plugins/` 下的包。内核和 SDK 可以导入生成的契约。`pkg/` 只依赖标准库和第三方库，外部测试包还可以导入同目录的被测包。`cmd/qisheng` 可导入插件以登记内置实现。（`tools/archlint` 检查）
- 插件之间只通过 `gen/go/<插件>/v1` 下的契约调用，不导入其他插件的包。（archlint 检查；`internal/` 子包由 Go 编译器保证）
- `proto/common/v1/` 只含消息类型，不引用任何插件的契约。（buf lint 检查）
- 框架层插件不依赖业务插件的契约。它们可以导入框架层插件的契约，以及公共和内核契约（`gen/go/common/v1`、`gen/go/kernel/v1`）。业务插件通过清单声明和框架层的扩展点登记自己（路由、前端包、通知渠道等）。（archlint 检查）
- 插件声明的服务依赖不能成环。（内核加载时检查，发现成环就拒绝启动）
- 前端插件包可以导入 `@qisheng/ui-sdk` 的公开入口、自己插件和公共的生成类型（`@qisheng/proto/<插件>/v1`、`@qisheng/proto/common/v1`）、自己的前端文件以及约定的前端框架依赖。跨插件的界面组合通过外壳的扩展位置完成。（ESLint 的 boundaries 规则检查）
- `tools/archlint` 是自写的 `go/analysis` 检查器，从目录结构推导规则（框架层插件的名单写在检查器里）。`task lint` 用工具模块构建检查器，从仓库根目录独立检查 `./...`，启用与 golangci-lint 一致的 `e2e` 标签。出现导入环时，检查器仍会分析可解析的导入声明并报告违规。新增插件不用改配置。`task test` 运行检查器的诊断测试。
- 已知缺口：插件内的分层方向（入口层 → 管理层 → 执行层与数据访问层）都在同一个 Go 包里，编译器和 depguard 都检查不到，依靠代码评审。

## 数据归属

使用数据库的插件在清单中声明对 `storage.v1.StorageService` 的必需依赖，用 `//go:embed migrations` 嵌入脚本，并在 `Start` 中调用 `sqlite.Open(ctx, host, migrations)`（包路径为 `sdk/sqlite`）。成功后用 `db.Read` 查询，用 `db.Write` 写入或执行读写事务。SDK 使用一个写连接和最多四个只读连接，启用 WAL，每个连接启用外键约束并设置 5 秒的 `busy_timeout`。SDK 通过 `host.Defer` 登记关闭，启动时直接返回 `Open` 的错误即可报告失败的迁移。

| 存储 | 归属 | 其他插件的访问方式 |
|---|---|---|
| `<数据目录>/plugins/<插件>/<插件>.db` | 对应插件 | 只能调用该插件的契约 |
| 会话日志：`<数据目录>/plugins/conversations/files/sessions/` 下的 JSONL 文件 | conversations | `ConversationService`；导出就是复制文件 |
| 知识库的全部数据 | knowledge | `KnowledgeService`、`knowledge_search` 工具 |
| API Key 等密钥 | secrets | `SecretService`，只对声明了权限的插件开放 |
| 定时触发 | scheduler | `SchedulerService` |
| 模型权重与 llama.cpp 运行时：开发时在仓库的 `models/`、`runtime/`，安装后在 `<数据目录>/models/`、`<数据目录>/runtime/`，第一次使用时按清单下载 | llamacpp | 不直接访问，通过 `models` 调用 |
| MinerU 的 Python 环境 `<数据目录>/runtime/mineru/` | mineru | 不直接访问，通过 `knowledge.v1.Parser` 调用 |
| 各插件的文件 `<数据目录>/plugins/<插件>/files/` | 对应插件 | 经该插件的 HTTP 接口读取，需要登录 |
| 日志 `<数据目录>/logs/`（按天分文件，保留 14 天） | 内核 | 只用于排查问题 |
| 实例锁与本机套接字 `<数据目录>/run/` | 内核 | 命令行子命令经套接字连接运行中的实例 |
| WebView2 的用户数据 `<数据目录>/webview2/` | desktop | 不直接访问 |
| 用户的代码目录 | 用户；workspaces 只在授权的工作区内操作 | `WorkspaceService` 与相关工具 |

SDK 在插件的数据库里管理两张表：`outbox`（事务性发件箱，只由投递器读取；`conversations` 改为从会话日志发布，见 ADR-0012）和 `inbox`（已处理的事件 ID，在处理事件的同一个事务里写入，用于去重）。同一实体的领域事件带递增的版本号，接收方丢弃比已处理版本更旧的事件（ADR-0005）。

数据目录：开发时为仓库下的 `data/`，安装后为 `%LOCALAPPDATA%\Qisheng\`。

## 术语表

业务术语（会话、知识库、文档、块、出处、请求者、登录会话等）及其英文名以 [CONTEXT.md](../CONTEXT.md) 为准。下表只列架构术语：

| 中文 | 英文名词 | 说明 |
|---|---|---|
| 内核 | Kernel | 插件运行时与加载器 |
| 插件实例 | Instance | 运行中的一个插件，拥有自己的上下文和资源 |
| 插件清单 | Manifest | 插件声明的身份、提供与依赖的服务、权限、配置结构、钩子和前端包 |
| 调用方 | Caller | 发起一次插件间调用的插件，由内核的传输层标记，插件不能自报 |
| 关键插件 | Critical Plugin | 组合中标为关键的插件，启动失败时整个程序退出 |
| 前端包 | UI Package | 插件附带的前端代码，由外壳按清单动态加载 |
| 内置插件 | Built-in Plugin | 编译进主程序、在 `cmd/qisheng` 中登记的插件，可以在进程内或进程外运行 |
| 外部插件 | External Plugin | 从插件目录安装、不编译进主程序的插件，只能作为独立进程运行，安装即信任 |
| 安全模式 | Safe Mode | 不加载任何外部插件的启动方式，用于排查插件引起的问题 |
| 条目 | Item | 运行中产生的一个完整单元：消息、思考、工具调用、工具结果或上下文压缩；会话日志和模型调用共用同一结构 |
| 会话日志 | Conversation Log | 每个会话一个只追加的 JSONL 文件，是会话唯一的事实来源 |
| 契约 | Contract | 插件公开入口的 gRPC 服务定义 |
| 扩展点 | ExtensionPoint | 允许多个插件提供实现的服务 |
| 事件 | Event | 事后广播的通知 |
| 钩子 | Hook | 按顺序执行、可以改写或拦截的事前介入点 |
| 组合 | Profile | 决定加载哪些插件及其配置的配置文件 |

## 未实现

已实现控制台版 `serve`、`open`、`version`、帮助、`headless` 组合、健康与就绪探针、按依赖并行启动与逆序卸载、插件失败隔离和退避重启、内核状态查询与关停服务、进程内服务注册与调用、调用方身份、请求者的设定与传递、插件配置的声明与校验、统一 RPC 错误、插件测试工具和 Go 工程检查。`server` 已通过清单与双向流隧道转发插件 API 和静态文件，并提供统一 HTTP 错误、请求 ID 和访问日志。TCP 入口校验 Host、跨源写请求及登录会话。TCP 与 AF_UNIX 的应用响应统一下发安全响应头，CSP nonce 经隧道传给路由提供方。其余能力按[开发计划](roadmap.md)的里程碑推进：

- M0 工程骨架与插件内核的其余能力
- M1 首个功能：日常会话
- M2 插件双运行方式
- M3 Agent 能力
- M4 知识库
- M5 笔记、待办与搜索
- M6 扩展与自动化
- M7 代码 Agent
- M8 发布与增强
