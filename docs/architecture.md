# 架构说明

奇胜（qisheng）是以 Agent 为核心、一切皆插件的个人工作台，以 Windows 桌面应用的形式给开发者本人使用。本文记录插件（业务模块）的职责、目录与分层、公开入口、依赖规则和数据归属，不维护逐文件清单。

> **状态** M0、M1、M2 已完成。当前提供八个框架层插件和九个业务层插件，支持日常会话及项目分组。后续里程碑见[开发计划](roadmap.md)，需求见[需求说明](requirements.md)，关键决策见 [ADR](adr/)，业务术语见 [CONTEXT.md](../CONTEXT.md)。

## 技术选择

| 选择 | 理由 |
|---|---|
| Go 1.27 | 用户指定；编译成单个可执行文件，并发模型和标准库适合本地常驻服务 |
| 模块化单体 + 插件内核 | 插件在进程内和进程外共用同一套 SDK 与 gRPC 契约（[ADR-0004](adr/0004-everything-is-a-plugin.md)、[ADR-0008](adr/0008-grpc-contracts-between-plugins.md)） |
| gRPC + Protobuf（buf 管理）+ grpchan | buf 负责编码契约的生成和 lint，同一份 proto 生成 Go 代码和 TypeScript 类型（protobuf-es v2，[ADR-0015](adr/0015-frontend-types-from-proto.md)）。进程内使用实现 `grpc.ClientConnInterface` 的 `inprocgrpc`。进程外使用 HashiCorp go-plugin。`buf breaking` 检查公开契约的文件级兼容性 |
| SQLite（modernc.org/sqlite） | 使用数据库的插件各有独立数据库文件（[ADR-0005](adr/0005-per-plugin-sqlite-database.md)）。纯 Go 实现，构建无需 CGO |
| Wails v3（2026-11 已发布 v3.1.0 稳定版） | 桌面窗口和托盘，在 `desktop` 插件自己的 goroutine 中运行；窗口只加载本机 HTTP 服务（[ADR-0007](adr/0007-desktop-shell-over-local-http.md)）；单实例由内核的实例锁保证（[ADR-0014](adr/0014-single-kernel-local-socket.md)），不用 Wails 自带的单实例功能 |
| LangChainGo（计划） | 用于 `llamacpp` 提供方的向量化和知识库的向量存储。对话调用由提供方插件直接实现（[ADR-0013](adr/0013-direct-chat-protocols.md)） |
| llama.cpp 的 llama-server（Vulkan 构建） | 开发脚本可安装和验证运行时，应用接入后用于本地向量化与重排（[ADR-0003](adr/0003-local-bge-m3-via-llama-cpp.md)） |
| `go-trafilatura/v2` 和 `html-to-markdown/v2` | 前者抽取 HTML 正文与标题，后者将正文节点转换为 Markdown，保留标题层级和链接。两者均为纯 Go 库 |
| Exa 的免密钥 MCP 接口与官方 `modelcontextprotocol/go-sdk` | 默认网页搜索提供方。通过 SDK 管理 Streamable HTTP 会话、发现工具参数并解析协议消息，免密钥访问受服务端额度和网络策略限制 |
| github.com/modelcontextprotocol/go-sdk v1.9.1 | 复用官方 MCP 客户端的协议协商、工具发现、变更通知和调用。标准输入输出通过 `IOTransport` 接管受控管道，HTTP 传输使用工作台的出网客户端 |
| React + TypeScript + Vite，pnpm workspace | 用户指定前端；每个插件的前端包单独构建，运行时通过 import map 加载；路由用 React Router v7（插件页面在第一次进入时经 `patchRoutesOnNavigation` 补进路由表），服务端状态用 TanStack Query v5 |
| Ant Design | 通过主题变量接入设计变量。会话包使用 Ant Design X 的会话组件和 X Markdown 渲染，随会话前端包构建 |
| log/slog | 结构化日志使用 Go 标准库。链路追踪和指标计划采用 OpenTelemetry 与 Prometheus |
| google/jsonschema-go | 由 Go 结构体生成插件的配置结构（JSON Schema）并校验；官方 MCP Go SDK 也使用它 |
| santhosh-tekuri/jsonschema/v6 | 工具调用参数保留 JSON 数字原文，以有理数校验边界、整数和倍数。工具输入结构仅解析内部引用，不读取本地文件或网络资源 |
| cobra、Playwright | 命令行子命令；浏览器端到端测试 |

已接入的依赖版本由 Go 模块和 pnpm 锁文件固定。网页相关依赖的许可见[开发规范](conventions.md#网页搜索与抓取)。

## 运行形态

内置插件默认在主进程内运行。当前 17 个内置插件中，`server` 和 `desktop` 仅在进程内运行，其余 15 个可分别切换到独立子进程。桌面窗口加载本机 HTTP 来源。

```mermaid
flowchart LR
    subgraph Main["主进程 qishengw.exe（桌面版）或 qisheng.exe（headless）"]
        Kernel["内核"]
        FW["框架层插件<br/>storage · server · auth · secrets<br/>shell · system · egress · desktop"]
        Biz["业务层插件<br/>conversations · agents · models · llmapi<br/>tools · web · exa · mcp · projects"]
    end
    Host["进程外插件宿主"]
    Window["Wails 窗口<br/>加载 http://127.0.0.1:端口"]
    Upstream["模型服务、网页、搜索服务与远程 MCP 服务"]
    Window -- "HTTP / SSE" --> FW
    Kernel -- "加载" --> FW
    Kernel -- "加载" --> Biz
    Kernel <-->|双向 TLS 与宿主回调| Host
    FW -- "HTTP 隧道" --> Biz
    Biz -- "llmapi、web、exa 和 mcp 经出网 SDK 发出 HTTP 请求" --> Upstream
```

- `profiles/` 下的组合（profile）显式列出要加载的插件、插件配置和关停策略。`headless` 加载除 `desktop` 外的 16 个插件，提供本机 HTTP 接口和浏览器界面。`desktop` 组合额外加载 `desktop` 插件，启动窗口与托盘。两个组合均设置 `shell.homeRoute: /conversations`，M1 新增的六个插件均为非关键插件，失败后按内核退避规则恢复。
- 同一份代码构建两个可执行文件。控制台版 `qisheng.exe` 提供 `serve`、`status`、`open`、`version` 和帮助，`serve` 默认加载 `headless`。GUI 子系统的 `qishengw.exe` 加载 `desktop`（[ADR-0018](adr/0018-console-and-gui-executables.md)）。
- 组合文件可设置 `mode: out_of_process`，用户可在 `<数据目录>/config.yaml` 按插件 ID 覆盖，重启后生效。将 `server` 或 `desktop` 设为进程外会在启动前报错。发布版 `qishengw.exe` 从自身目录启动 `qisheng.exe plugin-host --plugin <id>`，控制台版及开发、端到端测试构建用自身执行同一隐藏命令。
- `storage` 的内部配置要求 `dataDir` 非空，由入口注入持有实例锁的数据目录。两种运行方式都用 `host.Config` 读取，公开的 `config.schema.json` 不暴露此字段。
- 后续由 `llamacpp` 按需启动 llama-server，并在空闲后退出。MinerU 由 `mineru` 按需启动。
- 每个数据目录只运行一个内核，启动时对 `<数据目录>/run/kernel.lock` 加排他锁。命令行子命令经 `<数据目录>/run/qisheng.sock` 连接正在运行的实例。`qisheng open` 在没有实例时提示如何启动并退出。后续的 `qisheng mcp` 可在后台启动默认组合（[ADR-0014](adr/0014-single-kernel-local-socket.md)）。
- `internal/datadir` 为程序入口提供统一的数据目录解析、实例锁和实例记录读取。入口在启动内核前持锁，`server` 持续运行 TCP 与通过对端校验的 AF_UNIX 监听，两者共用 HTTP 路由和中间件。命令行客户端通过 `internal/datadir.DialContext` 建立本机连接。连接前客户端在已校验的目录中读取实例提权状态，连接后双方通过对端令牌核对用户和提权状态是否相同。相同权限的桌面进程可经套接字激活已有窗口，`qisheng status` 可查询运行中的组合、版本、端口、插件状态（含已停用）、运行方式和进程外 PID。入口用 `internal/applog` 组装文件与控制台日志，再将同一个日志器传给内核。

## 目录与分层

```text
qisheng/
├── go.mod、go.work          # 应用模块（github.com/Mr-zj388/qisheng）与本地工作区（联合开发 . 与 ./sdk）
├── cmd/qisheng/              # 应用入口：解析参数，按组合启动内核；在这里登记全部内置插件
├── cmd/fakemodel-e2e/         # 端到端测试用的独立假模型服务入口
├── profiles/                # 组合配置：desktop.yaml、headless.yaml
├── sdk/                     # 独立的插件平台模块（sdk/go.mod：github.com/Mr-zj388/qisheng/sdk），不依赖应用与 Wails
│   ├── kernel/              # 内核：插件运行时与加载器，不含任何业务能力
│   ├── gen/go/<插件>/v1/     # buf 生成的 Go 契约代码，随源码提交
│   ├── plugintest/          # 启动真实内核与框架替身的插件测试工具
│   ├── tracecontext/、egresshttp/、devweb/  # 平台与框架层插件共用的底层辅助包
│   └── errs/、httpx/、sqlite/、egress/、frontend/  # 插件 API、错误、配置、事件、钩子、SQLite、HTTP 隧道、SSE 与出网客户端
├── examples/external-plugin/ # 仅依赖平台模块的外部插件示例测试（独立 go.mod）
├── internal/                # 应用内部机制（数据目录、本机套接字、日志等）、测试替身和辅助工具
│   ├── fakemodel/            # 按剧本响应的假模型服务
│   └── testpath/             # 测试临时目录辅助工具
├── proto/<插件>/v1/         # 插件的公开入口：Protobuf 契约（含 HTTP 接口的请求与响应）
├── proto/common/v1/         # 公共消息类型（请求者、登录令牌、会话条目、运行事件等），不含服务
├── gen/ts/proto/<插件>/v1/  # buf 生成的 TypeScript 类型，随源码提交
├── plugins/<插件>/          # 插件实现：一个 Go 包，按层分文件
│   ├── plugin.go            # 插件清单（结构见 proto/kernel/v1/manifest.proto）：提供和依赖的服务、权限、配置结构、钩子、前端包
│   ├── handler.go           # 入口层：gRPC 服务实现、HTTP 处理器、工具与事件处理
│   ├── service.go           # 管理层：编排、事务、调用其他插件的契约
│   ├── rules.go             # 执行层：纯业务规则
│   ├── repository.go        # 数据访问层：读写本插件的数据库
│   ├── types.go、errors.go  # 类型、常量与错误
│   ├── internal/            # 插件内部的独立机制（如会话的事件归约、知识库的向量索引），其他插件无法导入
│   ├── migrations/          # 本插件数据库的迁移脚本
│   └── web/                 # 前端包（可选）：Vite 库模式构建到 site/dist，经 //go:embed 嵌入插件包
├── web/
│   ├── shared-modules.ts    # import map 中的共享模块清单
│   ├── boundaries.test.ts   # 前端依赖边界规则的测试
│   └── packages/ui-sdk/     # 前端插件开发包与公共界面组件（@qisheng/ui-sdk）
├── scripts/                 # 开发与部署脚本
├── tools/                   # 开发工具：独立的 go.mod 固定 Go 工具版本；archlint 依赖规则检查器
├── e2e/                     # 控制台版、桌面版和 Chromium 端到端测试，由 task e2e 运行
└── docs/
```

- 插件平台模块（`sdk/`，含 `sdk/kernel/`、Go 契约和插件 SDK）和框架层插件属于框架层，`@qisheng/ui-sdk` 提供公共界面组件。业务插件各自构成业务模块，通用纯函数可以放在工具层 `pkg/`。平台模块独立于应用模块，不引入 Wails，外部插件只需依赖 `github.com/Mr-zj388/qisheng/sdk`（[ADR-0025](adr/0025-plugin-identity-and-modules.md)）。
- 进程外插件通过唯一的 Broker 回调通道调用宿主和其他插件。扩展点权限、钩子策略、事件队列和请求者句柄由内核统一管理，回调断开即回收该实例的句柄和订阅。插件日志和标准输出、错误汇入宿主日志器，内核统一写入 `plugin_id`。进程意外退出时，失败原因可附带清洗后的 stderr 尾部摘要。缓冲区最多保留 16 KiB，已识别的结构化调试日志只转发给宿主日志器（[ADR-0026](adr/0026-out-of-process-plugin-runtime.md)）。
- **插件内的调用方向**：入口层 → 管理层 → 执行层与数据访问层。没有编排职责（权限、事务、多步流程）的简单操作，入口层可以直接调用执行层或数据访问层。执行层不读取时间、随机数和配置，由管理层取得后作为参数传入。
- **前端包内部**同样分层：页面组件、`use<Entities>` Hook（管理层）、`<module>.rules.ts`（执行层）、`<module>.api.ts`（数据访问层）。
- 前端工程是仓库根目录的 pnpm workspace，成员为 `web/packages/ui-sdk`、`plugins/*/web` 和 `gen/ts`。`task build` 按目录构建全部插件前端包，Vite 产物各自生成到 `site/dist` 并嵌入所属插件。外壳还包含未构建提示页。插件使用 `sdk/frontend.Entry` 为清单选择发布或开发入口。`task dev` 从 Go 来源转发 Vite 资源和热更新连接，按当前运行的插件清单和登录会话校验插件源码请求。接入步骤和开发模式的 CSP 例外见[开发规范](conventions.md#前端开发)。
- 文件命名见 [docs/conventions.md](conventions.md)。

## 内核

`profiles` 包嵌入 `headless.yaml` 和 `desktop.yaml`，应用入口按所选组合中的插件 ID 从内置登记中取得插件。内核在调用任何插件的 `Start` 前检查清单、普通服务冲突和依赖环。环检查和卸载排序都包含声明了提供方的普通服务依赖，扩展点始终按可选处理，不形成排序约束。

插件在清单的 `provides` 和 `dependencies` 条目中填写 `service_name`，普通服务依赖可设置 `optional`。扩展点在契约中设置 `option (kernel.v1.extension_point) = true`。只有必需服务全部就绪的插件才开始加载，满足条件的插件并行启动。插件在 `Start` 中把 `sdk.Host` 传给生成的 `Register…Server` 函数，内核在启动成功且注册与清单一致后发布服务，并启动已满足依赖的插件。所选组合缺少必需服务的提供方时，使用方停在等待依赖。可选服务调用在提供方就绪前返回 `UNAVAILABLE`。

清单的 `startup_timeout_ms` 为零时使用默认的 30 秒，显式设置可放宽到 5 分钟。启动错误、注册错误、启动超时和受管 goroutine 失败都进入同一套失败处理。运行中失败时，沿必需依赖链逆序卸载依赖方并让它们回到等待依赖。提供方重新运行后，内核按依赖关系启动新的实例。可选依赖和扩展点的使用方继续运行。

卸载时撤下服务、取消实例上下文，再等 `Start` 和已接收的 RPC 退出，按登记的逆序执行清理。每个插件最多等待 10 秒，超时记录警告并继续卸载。退避从记录失败时计时，旧实例清理完成且必需依赖已就绪后才能重启。退避间隔从 1 秒起逐次翻倍，最长 1 分钟。每次失败时，内核清除距本次失败已满 10 分钟的记录，并计入本次失败。滚动窗口内累计第 5 次失败后，插件停在失败状态，停止自动重启。如果窗口内只剩本次失败，退避从 1 秒开始。

内核通过 `sdk/proctree.Start(cmd)` 启动进程外插件，插件也可用它启动受控子进程。启动成功后调用方负责执行 `cmd.Wait()` 和返回的停止函数，即使直系子进程退出也要回收后代。非 Windows 平台使用进程组。

Windows 为每次启动创建独立的 Job Object，设置 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`，禁止 breakaway。子进程无窗口、挂起创建，绑定 Job 后再恢复执行。绑定失败时回收挂起进程并返回错误，由调用方记录告警。卸载超时或插件崩溃时终止该 Job 的进程树，宿主异常退出时由系统关闭句柄并清理。Go 1.27.4 下若宿主在子进程创建后、绑定 Job 前被强杀，可能留下尚未执行的挂起进程，见 [ADR-0026](adr/0026-out-of-process-plugin-runtime.md) 和 [#132](https://github.com/Mr-zj388/qisheng/issues/132)。

组合通过插件条目的 `critical: true` 标记关键插件。关键插件任一次启动失败都会触发整个内核关停，内核向入口返回带插件 ID 和原因的 `CriticalPluginStartError`。组合可另设 `stopOnRuntimeFailure: true`，在插件运行中失败或因必需依赖故障需要卸载时，保留故障原因并整体关停。其余运行中故障继续按退避恢复。

内核以保留 ID `kernel` 提供服务。插件须在清单中分别声明对它们的依赖。`PluginService.ListPlugins` 返回内核启动时间，以及组合中每个插件的清单、当前状态、运行方式、PID、关键和受保护标记、重启次数、声明的提供方和状态历史。`GetPluginManifest` 按插件 ID 读取当前组合中的单份清单。`WatchPluginStates` 以列表返回的序号接续状态变化，也能从本次内核运行的第一条记录回放。`PluginService.GetReadiness` 返回关键插件是否全部运行。`server` 通过该契约提供免登录的 `GET /readyz`，就绪返回 200，其余情况返回 503，响应体为空。`KernelService.StopKernel` 确认请求后触发关停，控制台版完成卸载后以状态码 0 退出。

内置插件中只有 `system` 声明依赖 `PluginControlService`。插件页用 `ListPlugins` 取得快照，再由 `system` 将 `WatchPluginStates` 的变化转为 `plugin_state_changed` SSE 事件。停用预检、停用、启用和失败重试这四种 TCP 请求都需要登录 Cookie 和登录会话绑定的 `X-Qisheng-Control-Token`，`server` 校验后移除该头。通过对端校验的本机套接字无需控制令牌。内核在执行后三种写操作前还会核验由 `server` 登记的有效用户请求者句柄。

内核将启停状态原子写入 `<数据目录>/state/plugins.json`，优先于用户配置和组合默认值。关键插件和 `system` 受保护，不能直接停用，也不能停用其必需依赖。停用其他插件前，页面先预检并在有必需下游时请求确认。内核逆序卸载受影响的下游，重新启用后按依赖恢复，保留单独停用的状态。手动重试会清空失败记录和退避，配置无效时须修正配置并重启。

`host.Dependency` 按服务名取得普通服务连接。`host.Providers` 按插件 ID 返回扩展点的当前提供方及其专用连接。每条连接都限定服务并在每次调用时查找提供方。内核在服务端上下文写入该次调用的插件 ID，处理函数通过 `sdk.CallerID(ctx)` 读取。一元请求和响应及流中的每条消息均按 Protobuf 编码大小执行 4 MiB 上限。

插件分别在清单 `publishes` 和 `subscribes` 中声明主题，经 `host.Publish` 和 `host.Subscribe` 广播和订阅。每个订阅从创建时起接收新事件，按先入先出保留最近 64 条。满队列丢弃最旧的一条，订阅方用 `Dropped` 查询累计数。消息采用 Protobuf 快照和 4 MiB 上限，订阅方收到独立副本。主动关闭或实例卸载时清空队列，阻塞的 `Recv` 返回 `io.EOF`。

钩子契约同时设置 `extension_point` 和 `hook` 服务选项。拥有方声明依赖，调用 `sdk.RunHooks`，用生成的客户端调用每个处理方，并按自己的契约应用补充上下文和允许改写的字段。SDK 经 `host.Providers` 取得处理方与已校验的顺序、超时和失败策略，逐一调用直到结束或拦截。失败日志记录钩子服务、处理方和状态码。

Go 测试通过 `sdk/plugintest.Start` 启动指定插件并在测试结束时卸载，用测试插件取得的宿主与连接观察结果。单个插件的测试放在插件自己的包内，依赖由测试插件提供。`sdk/plugintest` 提供可直接传给 `Start` 的框架服务替身。`NewStorage(t.TempDir())` 分配与真实存储服务相同的目录，调用方沿用 `sdk/sqlite.Open`。`NewSecrets()` 按调用方及其清单声明提供内存密钥服务。`NewEgress()` 始终返回直连。多个真实插件的集成测试放在 `cmd/qisheng` 及其 `integration` 子包。

双运行方式的测试在 `TestMain` 调用 `plugintest.RunHelperMain` 登记工厂，并将 `plugintest.WithHelper(name, fixture)` 的返回值传给 `Start` 或 `Launch`。两种模式的父进程都通过工厂和 JSON 夹具构造插件以读取清单，工厂应避免不可逆的副作用。设置 `QISHENG_PLUGIN_MODE=out_of_process` 时，辅助进程复用当前测试二进制，由同一工厂和夹具重建插件，内核沿用进程外运行时及进程树清理机制。直接传入的插件留在测试进程内，可取得连接供断言使用。框架替身的工厂名为 `plugintest/storage`、`plugintest/secrets` 和 `plugintest/egress`，其中存储替身的夹具传入数据目录字符串，其余传 `nil`。

`task test:plugin-modes` 对独立平台模块、示例外部插件和 15 个支持双运行方式的内置插件分别运行进程内和进程外测试。`cmd/qisheng/integration` 经 HTTP 隧道、gRPC 和 SSE 验证模型协议扩展点发现、流式回答、后台重试在原提问结束后仍以用户身份绕过模型熔断、网页搜索、抓取与重定向审批，以及外部 MCP 工具发现、审批与结果回传。

`task test` 和 `task check` 均包含上述任务。CI 的 Linux `verify` 运行可移植双模式测试。Windows `e2e-go` 还覆盖 `server` 和 `desktop` 的同进程单测及与进程外插件的协同测试，这两个插件自身始终在进程内运行。Linux `race` 单独执行 `task test:race`，只设置进程内模式。

`testing/synctest.Test` 可以为测试内核和插件中的标准库计时操作提供假时钟。依赖假时钟、局部 channel 或包内钩子的白盒用例在两遍测试中始终留在测试进程内。`proto/testplugin/v1` 下的契约只供测试使用，对应的测试插件实现在 `_test.go` 中。

内核只提供插件运行所需的机制（参照 DeepSeek Harness，见 [ADR-0004](adr/0004-everything-is-a-plugin.md)）：

- **生命周期**：插件实现 `Manifest()` 和 `Start(ctx, host)`：在 `Start` 中注册服务、取得依赖、启动后台任务，返回即进入运行中。实例的状态依次为等待依赖、加载中、运行中、卸载中、已卸载，出错时为失败。每个实例持有一个 `context.Context`，卸载时取消；没有单独的停止方法，实例经 `host.Defer` 登记的清理和经 `host.Go` 启动的 goroutine 在卸载时按登记的逆序处理，受管 goroutine panic 或返回错误即视为失败。启动超时、卸载和失败后的自动重启见[内核](#内核)。内核记录每次状态变化的时间和原因，供插件页和启动过程追踪使用。
- **服务与依赖**：插件在清单中按服务全名（如 `secrets.v1.SecretService`）声明自己提供和依赖的 gRPC 服务，只拿得到声明依赖的服务。服务分两种，由契约在 proto 中用自定义选项标明：**普通服务**同一时间只能有一个提供方，加载的插件中出现两个就拒绝启动；**扩展点**可以有零到多个提供方（如工具、搜索提供方）。对普通服务的依赖分必需和可选：必需依赖全部就绪后才启动，提供方停止或被替换时依赖方先停下；可选依赖不影响启动，调用时没有提供方返回 `UNAVAILABLE`。扩展点的使用方经 `host.Providers` 取得当前的提供方，提供方增减不会让使用方重新加载。版本只看包名中的 `v1`。
- **进程内传输**由 grpchan 的 `inprocgrpc` 提供，每个提供方插件拥有一个内存通道。**进程外传输**使用 go-plugin 的 gRPC 协议，强制启用 `AutoMTLS` 和 `GRPCBrokerMultiplex`。主通道和唯一的 Broker 回调通道分别进行双向 TLS 认证。主通道承载 `PluginRuntimeService` 和插件注册的业务服务，回调通道承载 `HostBridgeService` 和跨插件调用的透明代理。内核按清单校验依赖并解析提供方，逐跳重写身份 metadata，传递 `qisheng-request-id` 并执行 4 MiB 的消息上限（[ADR-0008](adr/0008-grpc-contracts-between-plugins.md)、[ADR-0026](adr/0026-out-of-process-plugin-runtime.md)）。
- **事件与钩子**：`host.Publish` 在内存中广播进度刷新等允许丢失的通知。进程外的 `host.Subscribe` 通过 `HostBridgeService.SubscribeEvents` 建立订阅，用 `RecvEvent` 逐条取出事件。每个订阅方有独立的有界队列，满时丢弃最旧的通知并计数。M5 实现领域事件的持久投递，经事务性发件箱保证至少送达一次，接收方按事件 ID 去重，并按实体版本号丢弃过期事件（[ADR-0005](adr/0005-per-plugin-sqlite-database.md)）。钩子是标为钩子的扩展点，按清单中的顺序依次调用，可以拦下或改写拥有方允许改写的字段，默认出错即放行，结果模型对齐 Codex（[ADR-0021](adr/0021-hooks-as-ordered-extension-points.md)）；审批不经过钩子，由 `tools` 判断（ADR-0011）。
- **配置**：入口从组合文件和数据目录的 `config.yaml` 读取本次运行的配置。内核只为组合选中的插件合并配置，并按清单中的 JSON Schema 校验。插件在 `Start` 中用 `host.Config` 将已校验的快照解码到自己的结构体。配置校验失败时记录字段路径，插件停在失败状态，必需依赖它的插件继续等待。配置错误不触发退避重启，关键插件的配置错误沿用启动失败退出规则。修正文件后重启程序会重新读取并校验。
- **加载器**接收 `cmd/qisheng` 登记的内置插件。应用入口合并组合和用户配置中的运行方式，通过 `kernel.Options.OutOfProcess` 按插件 ID 指定启动命令，清单随原插件列表传入。子进程入口用 `kernel.ServePlugin` 托管插件，提供启动配置、依赖调用及上文的宿主桥接能力。外部插件发现由后续工单接入（[ADR-0026](adr/0026-out-of-process-plugin-runtime.md)）。
- **内核服务**和插件契约共用 gRPC 传输。插件在清单中声明对应依赖后，可使用 `kernel.v1.PluginService` 读取插件清单、状态和依赖或订阅状态变化，经 `kernel.v1.PluginControlService` 管理启停和失败重试，以及调用 `kernel.v1.KernelService` 的 `StopKernel` 关停整个内核。
- **清单与权限**：权限就是依赖，敏感能力拆成单独的服务。清单的 `permissions` 声明密钥名 `secret_names`、密钥名前缀 `secret_name_prefixes` 及是否可设定请求者（[ADR-0020](adr/0020-manifest-permissions-are-dependencies.md)）。内核加载清单时要求每个密钥名前缀非空、以 `/` 结尾、只含小写字母、数字、`-`、`_` 和 `/`，且在同一清单内不重复。权限判断看调用方，审批判断看请求者（[ADR-0019](adr/0019-caller-and-requester.md)）。
- **身份传递与请求者保留**：进程内和进程外调用共用标准 gRPC metadata（保留前缀 `qisheng-identity-`）传递调用方、请求者只读副本与绑定到当前插件实例的请求者句柄（[ADR-0025](adr/0025-plugin-identity-and-modules.md)）。内核在每一跳先清除保留前缀下的所有元数据，校验当前实例的有效句柄后重写权威身份与下游短期句柄；伪造、跨实例或过期句柄均记录警告并按系统请求者处理。插件用 `sdk.CallerID(ctx)` 和 `sdk.Requester(ctx)` 读取身份，声明 `permissions.set_requester` 后可用 `host.WithRequester` 登记入口请求者（目前只有 `server` 声明该权限），入口请求结束或取消时即回收。超出单次调用生命周期的任务（如后台会话运行和设置写入补偿）须通过 `host.RetainRequester(ctx, ttl)` 显式保留请求者，下游再次保留不能延长原任务期限，释放、到期或插件实例停止时均自动回收并记录日志。

## 插件之间的通信

| 方式 | 用途 | 说明 |
|---|---|---|
| gRPC 服务 | 插件之间的调用 | 契约在 `proto/<插件>/v1/`，是插件间的公开入口 |
| 扩展点 | 一种能力有多个提供方 | `server.v1.RouteProvider` 接入各插件的 HTTP 处理器，`models.v1.Provider` 接入模型协议 |
| 事件 | 事后通知 | M0 在内存中广播可丢失的通知，发布方不等待订阅方。M5 接入领域事件的持久投递 |
| 钩子 | 事前介入 | 按顺序执行，可以改写或拦截 |
| HTTP | 前端调用 | 每个插件提供自己的 HTTP 处理器，经 `server.v1.RouteProvider` 的双向流隧道接入 `server`（[ADR-0016](adr/0016-plugin-http-over-grpc-tunnel.md)），由 `server` 按 `/api/<插件>/` 转发，统一鉴权和错误响应；SSE 同样经此转发。路由和前端包在清单中静态声明（[ADR-0017](adr/0017-static-ui-and-routes-in-manifest.md)）。请求和响应的类型在 proto 中定义并生成前端类型（ADR-0015）；本机命令行经套接字访问同一套接口（ADR-0014） |

`sdk/httpx` 为 SSE 设置响应头，按事件 ID 写入 protojson 数据并逐条 flush，提供空闲心跳和 `Last-Event-ID` 读取。订阅结束时退出 HTTP 流，会话运行的寿命由 `conversations` 管理。

## 插件（业务模块）

### M0 框架层插件

| 插件 | 职责 | 公开入口 |
|---|---|---|
| 存储（storage） | 两个组合中的关键插件。按内核标记的调用方身份创建 `files/` 并返回调用方专属的数据库和文件目录绝对路径。数据库由 SDK 在插件所在的进程中打开并迁移（ADR-0005）。M3 扩展纯内存管理的短期只读文件句柄，支持经 `DelegateBlobHandle` 逐跳转授、级联失效与分块流式读取（[ADR-0005](adr/0005-per-plugin-sqlite-database.md)）。备份协调在 M8 实现 | `storage.v1.StorageService` 提供 `GetPaths`、`IssueBlobHandle`、`DelegateBlobHandle`、`RevokeBlobHandle` 与 `ReadBlob`。拥有方、当前读方和直接转授方可吊销对应句柄及其子树 |
| HTTP 服务（server） | 两个组合中的关键插件。监听 127.0.0.1 的随机端口和 `<数据目录>/run/qisheng.sock`。按当前清单和提供方转发插件 API 与静态资源。负责 Host 校验、跨站请求拦截、鉴权、设定请求者、安全响应头、统一错误响应和访问日志（ADR-0007、ADR-0014、ADR-0016、ADR-0017、ADR-0019） | `server.v1.HTTPService.GetOrigin` 返回监听地址。扩展点 `server.v1.RouteProvider` 承载 HTTP 隧道。直接提供 `GET /healthz`、`GET /readyz`、`POST /login` 和仅限本机套接字的 `GET /api/server/status` |
| 登录鉴权（auth） | 两个组合中的关键插件。签发 30 秒内可用一次的登录令牌并记下客户端，在 SQLite 中原子消费令牌，创建登录会话及绑定的控制令牌。凭据在数据库中仅保存 SHA-256 哈希，会话及控制令牌按最近活动时间在 30 天后失效。TCP 写请求的控制令牌校验范围由插件清单声明，经 `server` 统一执行。访问令牌在 M6 实现，密码登录在开放其他设备访问时实现 | `auth.v1.LoginTokenService` 签发，`auth.v1.LoginSessionService` 兑换与校验，经本机套接字提供 `POST /api/auth/login-token` |
| 密钥（secrets） | 两个组合中的非关键插件，使用 SDK 打开自己的数据库。依内核标记的调用方确定命名空间，经 `GetPluginManifest` 取得声明。密钥名须精确匹配 `permissions.secret_names` 中的名称，或以 `permissions.secret_name_prefixes` 中的前缀开头，匹配区分大小写。列表只返回本命名空间内已保存且仍在声明范围内的密钥名。值用当前用户范围的 Windows DPAPI 加密，附加熵为 UTF-8 插件 ID、NUL 分隔符和密钥名，绑定到具体的插件与名称。DPAPI 加解密仅在 Windows 上可用，接口层授权与 Windows 用户信任范围见 ADR-0010、ADR-0020 | `secrets.v1.SecretService` |
| 前端外壳（shell） | 两个组合中的关键插件。读取插件清单中的前端声明，生成 import map 和导航，需要渲染插件页面或设置分区时才加载前端包。主题偏好保存在当前数据目录的 `shell` 数据库中，浏览器和桌面窗口通过同源接口读写 | `shell.v1.ShellService.GetEntryPath` 返回入口路径 `/`。外壳提供首页 `/`、设置页 `/settings` 和插件页面的 HTML 入口。插件页面支持参数段，外壳可用 `homeRoute` 指定登录后的首页跳转目标。`/settings` 渲染主题卡片和插件声明的设置分区，`GET` 和 `PUT /api/shell/theme-preference` 读写主题偏好（ADR-0017） |
| 系统（system） | `headless` 和 `desktop` 组合中的受保护插件，贡献 `/system/plugins` 页面。通过 `server` 的 HTTP 隧道提供插件快照、状态变化流、停用预检、启用、停用和失败重试。控制规则和启停状态由内核管理 | `GET /api/system/plugins`、`GET /api/system/plugins/events`、`POST /api/system/plugins/{id}/{action}`。依赖内核的 `kernel.v1.PluginService` 和 `kernel.v1.PluginControlService` |
| 桌面（desktop） | 只在 `desktop` 组合中作为关键插件加载，并设置运行中故障时整体关停。在本插件的 goroutine 中运行 Wails 窗口和托盘，使用桌面登录令牌打开外壳，关闭窗口时缩到托盘。托盘的“退出”调用 `kernel.v1.KernelService.StopKernel`。WebView2 用户数据放在 `<数据目录>/webview2/` | `POST /api/desktop/activate` 经本机套接字激活已有窗口；`POST /api/desktop/open-external` 为可信桌面请求在系统浏览器打开链接；`desktop.v1.DialogService` 提供目录选择能力查询与文件夹选择 |

### M1 框架层插件

| 插件 | 职责 | 公开入口 |
|---|---|---|
| 出网（egress） | 两个组合中的非关键插件。默认跟随系统，支持手动 HTTP、HTTPS、SOCKS5 代理和直连。回环地址与全局例外列表优先直连。Windows 上经 WinHTTP 查询 PAC、WPAD 和系统手动代理，系统无可用结果时读取环境变量。普通设置存于本插件数据库，代理密码经 `secrets` 保存在 `proxy/password` | `egress.v1.EgressService.ResolveRoute`；`sdk/egress.NewClient`；“网络”设置分区（[ADR-0023](adr/0023-egress-follows-system-proxy.md)） |

### 后续框架层插件

| 插件 | 职责 | 计划中的公开入口 |
|---|---|---|
| 调度（scheduler） | 持久化的定时触发（单次、周期、重复规则），到点通知登记的插件 | `scheduler.v1.SchedulerService`，扩展点 `scheduler.v1.TriggerHandler` |
| 通知（notifications） | 发送通知，按渠道分发，桌面插件将提供桌面通知渠道 | `notifications.v1.NotificationService`，扩展点 `notifications.v1.Channel` |

### 会话（conversations）

- 当前提供会话列表、创建和读取，以及提问、停止、继续和会话 SSE。提问与继续分别通过 `POST /api/conversations/{id}/ask` 和 `POST /api/conversations/{id}/continue` 受理，均返回新运行 ID 与 `GET /api/conversations/{id}/events` 的地址。停止通过 `POST /api/conversations/{id}/runs/{runId}/stop` 取消指定运行，未完成条目和终态刷盘后返回。日常会话的项目 ID 和目录均为空。页面以流式 Markdown 展示回答，支持 GFM、代码高亮与复制。消息区在提交后显示占位，停留于底部时跟随新内容。
- `POST /api/conversations/{id}/edit` 和 `POST /api/conversations/{id}/regenerate` 分别以当前分支上的提问、回答条目创建分支，返回新运行 ID。重新生成也接受当前分支已停止或中断的运行 ID，适用于尚未产出回答的运行。`PUT /api/conversations/{id}/branch` 切换当前查看的叶节点。详情返回选中分支的条目、相邻分支的叶节点和选中分支的运行终态。
- `GET /api/conversations/models` 经 `models.v1.ModelService.ListEnabledModels` 列出会话可选的模型。`PUT /api/conversations/{id}/model` 显式更新绑定并记录可信请求者。模型绑定是会话设置，列表继续按原最近活动时间排序。已删除的绑定保留标识，由用户改选后恢复对话。思考档位仍随单次运行提交，按当前绑定的能力校验。回答使用运行快照中的「模型名 · 服务名」，旧日志缺少名称时使用对应标识。
- 创建会话时把默认模型写入首行元信息。未绑定的会话从首次带模型的运行恢复选择。提问与继续都使用会话绑定的模型，先写入本次使用的模型、思考档位和系统提示，再向智能体提交从日志取得的上下文。首条带智能体的运行开始事件记录系统提示基线。后续系统提示变化时，在运行开始事件前追加 `system_prompt_changed`，清空也记为一次变化。会话根据这两种日志事件推导有效提示词并在重启时恢复基线。日志使用 UTC 日期目录、格式版本 `1` 和小驼峰字段，每个会话只有一个写入者。日志追加刷盘期间，会话详情和事件订阅可以读取最近一次提交的状态。每个会话在后台按日志顺序更新索引，列表在此期间可能短暂落后。正常关停会等已排队的索引更新结束。索引记录已处理的日志序号，启动时可按日志补齐会话和运行索引。
- `conversations` 按当前分支的 JSONL 驱动工具循环，直接依赖 `tools.v1.ToolService` 读取默认模式和工具全文，依赖 `tools.v1.ApprovalRuleService` 保存用户选择的放行规则。运行开始时按会话选择、智能体模板、全局默认的顺序取首个有效值，写入 `run_started`。运行期间更改设置从下次运行生效。
- 模型每次返回工具批次时，先保存完整调用条目，再写 `tool_step_started`。最终回答由成功的 `run_finished` 计入一步，恰好用完额度也直接完成。重试和压缩不计步。配置 `conversations.maxSteps` 默认为 25。用完额度仍有工具调用时，执行完该批后交互运行挂起等待追加同等额度，自动化运行以 `STOPPED` 和 `RUN_STEP_LIMIT` 结束。自动化重启后自动重做只读调用，对已派发却缺少结果的写入或危险调用一律生成跳过结果。审批或步数挂起会关闭步进流，释放请求者和运行计时器，保留当前会话的运行位置。用户恢复时沿用原运行、模型、提示词、思考档位与审批模式，从新的请求保留身份并重新计时。
- `tool_dispatched` 只表示对应的 `call_id` 已进入派发，按派发时的风险分级处理无结果调用。停止或进程中断后，用户恢复同一运行时，未派发和已派发的只读调用都重新评估。交互会话中的写入或危险调用已派发却没有结果时，先由用户选择重新执行或跳过。重做须重新评估，已消耗的一次性批准失效。跳过和拒绝均记为工具错误结果。审批和恢复记录跟随原分支，已挂起运行在重启后保持挂起。
- 条目开始与增量通过当前会话的 SSE 推送。最终条目和运行结果写入 JSONL 后推送。HTTP 断开只结束订阅。单次运行默认最多 30 分钟，为持续输出的长回答留出余量，超时后取消上游并持久化失败终态。写日志失败时通过 SSE 发出仅供界面显示的失败通知。运行每 1.5 秒保存已变化的未完成条目，启动时将执行中运行的检查点补写到 JSONL，再记录中断终态。
- `conversations` 在同一运行内编排重试，根据失败原因以及当前尝试是否已输出，应用绑定模型所属服务的重试策略。输出前默认最多 4 次，输出后默认最多 5 次。重试前先结束该次尝试的后台检查点写入，再写条目作废和重试计划。等待时间取 500 毫秒起步的指数退避加 ±10% 抖动与 `Retry-After` 中较长的一方，仍受运行总时限约束。每次尝试从日志推导上下文，并使用本次运行已落盘的系统提示词。设置修改在下一次运行生效。会话读取接口与 SSE 均提供重连进度。
- 会话页按模型能力显示思考档位。思考正文在生成时展开，回答开始或思考结束后默认折叠，用户可以再次展开查看。续传增量按条目 ID 追加，首次订阅或游标过期后用快照替换未落盘的思考和回答。会话详情、实时 SSE、补发事件和快照都省略专有数据。
- 会话页过滤原始 HTML，图片显示为链接。浏览器在新标签页打开外链，桌面会话页经同源接口请求系统浏览器打开外链（ADR-0007）。
- 满足上下文压力阈值、切换到更小的模型窗口，或收到上下文溢出时，`conversations` 调用 `agents` 制定压缩计划，在摘要请求前保存 `compaction_requested`。摘要成功后写入 `context_compacted`，后续模型回放使用该分支的最新快照。超过模型窗口的请求在压缩成功后补发一次。用户可经 `POST /api/conversations/{id}/compact` 另起一次手动压缩运行；页面中仍保留原文并展示可展开的摘要（ADR-0006）。
- 会话首次成功完成运行后，用会话绑定的模型和该运行所在分支的首个提问在后台生成标题。系统请求者先刷盘 `title_requested`，记录模型、用途、提示、提问事件和生成参数，再调用模型。输出上限取 256 token 与模型配置上限的较小值，优先关闭思考或选择较低的可用档位，请求时限为 30 秒。成功时最多保留 30 个字，失败、熔断或重启时发现首轮已完成但仍未命名，使用首问的前 20 个字。自动标题和改名均写入 `title_set`，来源分别为自动和用户。用户改名优先。标题事件不进入对话上下文，也不推进分支或最近活动时间。
- 侧栏按最近活动时间倒序展示会话，支持改名、删除、撤销与下载。文件移动提交删除或撤销，归档路径保存删除时间和原位置。索引尚未同步时最多尝试三次，耗尽后通过全局流提示列表可能滞后。启动时扫描正常及归档日志，补齐缺失或落后的索引，跳过并记录损坏行。
- `conversations` 必需依赖 `projects.v1.ProjectService`，可选依赖 `desktop.v1.DialogService`。创建项目会话时从项目服务读取登记，将 ID 和目录写入日志首行。侧栏以有效项目的顺序展示分组，组内沿用会话列表的最近活动顺序。无有效项目的会话显示在“未分组”，包括原项目已移除的会话。项目变更提交后通过会话列表 SSE 通知各窗口重新读取项目登记。
- 项目列表读取失败时沿用上次成功的分组。尚未读到项目列表时，只在“未分组”显示日常会话，并允许重试项目列表。

- `sessions/` 下的会话日志和 `archived_sessions/` 下的归档是日常会话与项目会话的事实来源（[ADR-0012](adr/0012-conversation-items-jsonl.md)）。SQLite 的 `conversations`、`runs` 是可重建的索引，`run_checkpoints` 暂存崩溃前尚未写入日志的内容。当前浏览的旧分支只记在索引中，重建索引后按日志选最新分支。
- 会话内事件序号递增，父事件串成分支树。模型看到的内容必须先记入日志，日志先刷盘再更新索引。同一会话同一时间最多有一个进行中的运行，多个会话可以同时生成（[ADR-0006](adr/0006-conversation-event-log.md)、[ADR-0011](adr/0011-runs-live-in-conversations.md)）。
- 公开入口：
  - HTTP `/api/conversations` 和 `/api/conversations/…` 通过 `server.v1.RouteProvider` 接入，`proto/conversations/v1/` 定义 HTTP 及 SSE 消息。插件页面为 `/conversations` 和 `/conversations/:conversationId`。
  - HTTP `/api/conversations/projects` 代理项目的登记、查询、改名、排序和移除。经认证的桌面窗口可通过该路径下的 `POST /pick-directory` 在本窗口选择目录。浏览器和未提供对话框服务的组合使用手动输入。
  - `PATCH /api/conversations/{id}` 改名，`DELETE /api/conversations/{id}` 软删除，`POST /api/conversations/{id}/restore` 撤销，`GET /api/conversations/{id}/export` 下载原始 JSONL，其中包含完整的 `ToolEvaluation`，恢复时用其指纹校验批准记录。会话详情和 SSE 均移除指纹。
  - `GET /api/conversations/{id}/events` 向打开会话的各窗口推送持久事件、增量和会话列表通知。补发以建立订阅时的已提交序号为边界，在会话锁外读取日志，读到边界后衔接实时流。当前运行的增量保留最近 4 MiB 或 8192 条。窗口首次连接以详情返回的事件序号衔接，断线后由浏览器凭 `Last-Event-ID` 续传。游标过期时，先用未落盘条目的当前内容更新界面，再接收实时增量。
  - 浏览器订阅携带详情返回的 `viewRevision`。切换分支、形成新分支或切换模型时，`conversation_view_changed` 沿用当前流游标，通知各窗口重新读取详情并从新的游标连接。重连时也校验视图修订号。提交运行或选择变更时提供旧修订号会返回 409。
  - 只打开列表的页面通过 `GET /api/conversations/events` 订阅列表变化。索引提交后通知订阅者新建、标题变化、删除状态变化和运行状态，前端在收到通知和每次连接建立时重新读取列表。

### 智能体（agents）

- `agents` 表保存默认智能体“通用助手”的定义。“智能体”设置分区经 `GET /api/agents/default` 读取，经 `PUT /api/agents/default` 保存系统提示词，空字符串表示清空。会话日志记录各次运行采用的系统提示词。
- `agents` 依赖 `tools.v1.ToolService`。模型步进用原运行开始时间生成独立的日期和时区消息，保持系统提示词不变。同一工具和规范化参数连续出现 3、5、8 次时提醒模型，等待和轮询类工具除外。新提问重新计数，并按工具目录下发定义。每次尝试按附件 ID 将图片只读句柄转授给 `models`，结束时吊销子句柄。`AdvanceTools` 双向流的首帧传入整批调用和运行审批上下文。整批评估后逐个报告待审批项，只在首个待审批项之前调度，连续且显式允许并行的只读调用可同时执行。每次发送 `dispatch` 后，必须收到会话侧对刷盘完成的同一调用发出的 `dispatch_ack` 才能通过 `CallToolScoped` 派发。该流与 `CallTool` 共用执行入口，复核时对比派发依据的工具来源、分级和并行声明，变化时交互调用重新审批，无人值守调用拒绝。复核或重定向可再次请求审批。工具图片经流逐跳转授给会话，会话使用图片或生成文字占位后回收叶句柄并确认接收。`agents` 回收中间句柄并关闭发送端，`tools` 随流结束回收入站授权。断流和取消同样触发回收。
- `agents.v1.AgentService.GetDefaultAgent` 读取默认智能体快照。`AdvanceRun` 使用调用方传入的快照和从日志推导的上下文，请求一次模型并按条目返回运行事件。`PlanCompaction` 按模型窗口和近期用量制定计划，`CompactContext` 根据已持久化的计划调用模型生成摘要（ADR-0006、ADR-0012）。

### 工具（tools，M3）

- `tools.v1.ToolService` 负责列出工具（`ListTools`）、整批评估（`EvaluateTools`）、逐次复核与执行（`CallTool`）、读取全局默认审批模式和按引用读取工具全文。每批 `call_id` 必须非空且唯一，恢复同一次调用时沿用原 ID。审批记录只存在会话日志，`tools` 的数据库仅保存全局设置和放行规则。管理规则须单独依赖 `tools.v1.ApprovalRuleService`，且请求者必须是已登录用户。
- 目录在查询、评估和执行时经 `host.Providers` 重新发现 `tools.v1.ToolProvider`，按内核提供的插件 ID 向 `PluginService.GetPluginManifest` 读取声明，再核对 `Describe` 的实际工具。时间工具 `current_time` 由 `tools` 自身提供，经过相同路径。声明和命名见[开发规范](conventions.md#契约protobuf)。
- 工具按只读、会改动数据、危险分级，仅显式声明 `concurrency_safe` 的只读工具可并行。请求批准询问会改动数据和危险的调用，帮我批准询问危险调用，完全访问免除风险审批。`ToolEvaluation.tool_source` 记录提供方、外部服务 ID 与原始工具名。创建工具级放行规则时须在 `CreateApprovalRuleRequest.tool_source` 原样传回审批时的来源。若注册名已指向不同来源，服务返回 `APPROVAL_RULE_SOURCE_CHANGED`，调用方须重新审批。MCP 服务规则按稳定服务 ID 识别。两者只免除风险审批。域名规则只对精确主机名生效，忽略端口，统一大小写、国际化域名与末尾的点。两类规则均适用于无人值守请求。M6 作为 MCP 服务对外提供工具时，调用将按访问令牌的范围判断，不受审批模式影响。
- 接入工具步进时，会话侧用 `pkg/knownurl.Extract` 从当前分支已完成、已落盘的用户输入与成功工具结果逐字提取 HTTP(S) URL，忽略片段。压缩沿用先前集合，不采信模型回答、思考过程、工具参数、错误或摘要。只向 `tools` 传 `known_urls`，由它按整串判断动态目的地。遇到未放行的未知 URL 时，请求批准和帮我批准两档在交互时询问、无人值守时拒绝。完全访问在交互和无人值守时均直接放行。调用方只在用户批准后按同一 `call_id` 恢复已批准指纹，不能从模型读取指纹。
- 提供方通过 `ExecuteTool` 双向流接收原始工具名和 JSON 参数，按需分块回传文本，图片句柄经 `storage` 逐跳转授。新提供方使用 `sdk/toolprovider.SendImage`。首帧 `supports_image_receipts` 表示支持图片回执。提供方在每张图片帧声明 `require_image_receipt`，`tools` 先登记句柄，再以 `image_received` 确认对应附件 ID。提供方收到匹配回执前负责吊销未交接的根句柄。旧提供方未请求回执时沿用原帧序。整批交付前若调用取消、结果流出错或部分转授失败，`tools` 会吊销本次收到的入站句柄，级联收回已转授的子句柄。声明了目的地参数的工具在跨主机跳转前发送目标，收到允许帧后才可继续。遇到审批则结束流，获批后以原调用重走并逐跳核对。拒绝结果只给出原因或目标来源。超过约 12,000 token 的文本由 `sdk/filestore` 按 SHA-256 存储，内联结果保留首尾、截断量与只读引用，`ReadSpill` 以不超过 256 KiB 的帧返回全文。
- 设置页「工具与审批」经 `GET /api/tools` 查看目录，经 `GET`、`PUT /api/tools/settings` 管理全局默认模式，经 `GET /api/tools/approval-rules` 和 `DELETE /api/tools/approval-rules/{id}` 查看与撤销规则。TCP 写入须同时提供登录会话和控制令牌。审批与恢复边界见 [ADR-0009](adr/0009-egress-by-destination.md)、[ADR-0011](adr/0011-runs-live-in-conversations.md)、[ADR-0020](adr/0020-manifest-permissions-are-dependencies.md) 和 [ADR-0027](adr/0027-agent-tool-runtime-and-rich-rendering.md)。

### 模型服务（models）

设置页的“模型服务”分区经 `/api/models/` 管理服务、模型与默认模型。可从内置厂商目录添加，也可手动配置并拉取远端列表。各服务卡片展示熔断状态，编辑服务时可设置输出前后的重试上限。API Key 写到 `secrets` 的 `providers/<服务 ID>/api-key`，响应只返回是否已设置。登记时保存目录能力，目录外的模型使用 32K 上下文、4K 输出、仅文本、关闭工具与思考的默认能力，设置页提示核对。

`GetDefaultModel` 返回默认模型，`GetModel` 读取单个模型的有效能力，两者都返回该模型所属服务的重试策略。`Chat` 校验有效能力，再按协议选取已就绪的 `Provider`，兼容开关按预设、服务、模型逐层覆盖。当前 `llmapi` 经出网 SDK 提供 Chat Completions、Responses、Anthropic Messages 和 Gemini 的流式调用、远端模型列表和连接诊断。OpenAI 与 Google Gemini 预设分别使用 Responses 和 Gemini。模型失败作为运行结束事件返回，保留原因码、可重试性、是否已输出以及适用的 `Retry-After` 毫秒值。

- 数据：
  - `providers`：服务的协议、地址、兼容开关和重试参数。
  - `models`：模型能力与用户覆盖。
  - `settings`：默认模型。
  - 内置厂商目录随版本发布，添加服务时提供预设。
- 规则：
  - `ChatRequest.new_user_item_id` 标识本次新输入。新提问和编辑由 `conversations` 将条目 ID 经 `agents.v1.AdvanceRun` 传给 `models`，继续、重新生成、工具后续步、标题与压缩传空串。无看图能力时拒绝新输入中的图片，历史图片仅在发给模型时换成 `[图片]`。无工具能力时省略 `tools` 和 `tool_choice`，用助手消息 `[工具调用：名称]` 和用户消息 `[工具结果]` 或 `[工具错误]` 加原内容代替调用及结果，图片是否保留仍由看图能力决定。
  - `image_handles` 按 `attachment_id` 关联看图副本，包含只读句柄、MIME 类型和原始字节数。`models` 仅转授实际发送的附件，选定 `Provider` 后通过 `sdk/storage` 的 `Scope.Delegate` 转授给对应插件并核对返回大小。调用结束时由 `RevokeAll` 回收本次转授的子句柄，包括取消或部分转授失败的情况。父句柄由上游管理，可跨次重试复用。句柄不进入会话日志。
  - 换模型或服务配置修订变化时，只回放兼容的会话内容；原模型的思考和专有数据留在会话日志中（ADR-0012）。`models.Chat` 每次最多请求模型服务一次，网络错误、限流、服务故障和超时交给 `conversations` 按策略重试。
  - 熔断在插件实例内按服务计数，连续 5 次可重试失败后打开，冷却 30 秒后允许一次试探。试探成功关闭熔断，失败重新冷却，取消释放试探机会。打开或试探期间，系统请求者直接收到 `MODEL_CIRCUIT_OPEN`，用户请求照常发出。用户绕过熔断时的结果不参与试探判断。
- `models.v1.ModelService` 提供 `GetDefaultModel`、`GetModel`、`ListEnabledModels` 和流式 `Chat`，经扩展点 `models.v1.Provider` 接入各协议。模型服务和默认模型的设置通过 HTTP 接口管理，服务兼容开关用 JSON 对象填写。

### 模型协议（llmapi）

- 实现 Chat Completions、Responses、Anthropic Messages 和 Gemini 的请求、流式解析、远端模型列表与连接诊断。各协议的字段适配与回放规则见 [ADR-0013](adr/0013-direct-chat-protocols.md)。
- `llmapi` 通过 `sdk/storage` 的 `Client.ReadBytes` 限量流式读取每个附件一次，正常结束且大小和 MIME 类型相符才发送。`models` 与 `llmapi` 都按图片引用次数累计原始字节，单张看图副本最多 4 MiB，单请求合计最多 20 MiB。支持 PNG、JPEG、WebP。Gemini 另检查整个内联请求体不超过 20 MB。所有 Anthropic Messages 入口均要求单张图片经 Base64 编码后不超过 5 MB（5,000,000 字节）。
- 工具定义由 `models.v1.ToolDefinition` 描述。流式工具条目按 `item_id` 接收 `tool_arguments_delta`，完成后 `raw_arguments` 保留原文，合法对象另填 `arguments`。正常调用批次以 `FINISH_REASON_TOOL_CALLS` 结束。工作台分配 `call_id`，上游标识与签名随专有数据按来源回放。历史畸形或非对象参数在 Chat Completions、Responses 中保留原文，在 Anthropic、Gemini 中回放为空对象。
- Responses 和 Anthropic 原生回传带图工具结果。Chat Completions 默认先发整批工具结果，再把图片作为用户消息发送。Gemini 3 及以上默认放在 `functionResponse.parts`，更早或未知版本使用后置用户消息。兼容开关见[开发规范](conventions.md#模型服务设置)。
- 每次调用使用 `models` 传入的配置与凭据，经出网 SDK 发出。TCP、TLS 和代理协商共用 30 秒建连预算。流在 300 秒内未收到有效 SSE 数据事件时返回超时，注释心跳和零散字节不重置时限。
- `models.v1.Provider.Describe` 声明支持的协议和选项结构，`ListRemoteModels`、`TestConnection`、`Chat` 执行对应请求。

### 知识库（knowledge，M4）

- 职责：知识库、文档与版本（保留每个版本的原始文件，可以回滚）、切块、向量化、混合检索与重排、出处与图片引用、评估，细节见[知识库问答技术设计](design/knowledge-base.md)。文档解析与图片抽取经独立业务插件 `parser` 完成（[ADR-0027](adr/0027-agent-tool-runtime-and-rich-rendering.md)）。
- 数据：`knowledge_bases`、`documents`、`document_versions`、`document_images`、`sections`、`chunks`、`chunk_vectors`、`chunk_fts`、`ingestion_jobs` 等，都在本插件的数据库里，增删改在同一事务内完成；原始文件和抽取的图片存在本插件的文件目录。
- 规则：切块、RRF 融合、拒答阈值、出处校验；向量索引放在 `internal/` 子包。
- 公开入口：`knowledge.v1.KnowledgeService`（导入文档、检索、查询出处）；工具 `knowledge_search`；搜索提供方。

### 文档解析（parser，M4）

- 职责：将多格式文档转为带结构、位置与图片节点的文档树，供知识库、网页剪藏与会话文档附件共用（沿用 `web`、`search` 单数服务名先例，见 [ADR-0027](adr/0027-agent-tool-runtime-and-rich-rendering.md)）。M3 仅有网页正文抽取单一使用方，先在工具层 `pkg/htmltext` 过渡落地；M4 随多格式解析需求一并定义 `parser.v1` 并抽出本插件。
- 解析提供方：扫描件和图片由 `mineru` 插件处理，它作为 `parser` 的解析提供方接入，第一次启用时自动下载自带的 Python 环境和 MinerU，用时启动、空闲退出。旧版 Office 文件由内置解析器调用本机安装的 LibreOffice 转换，未安装时提示用户。
- 公开入口：`parser.v1` 文档解析服务与解析器扩展点（M4 定型）。

### 笔记（notes，M5）

- 职责：Markdown 笔记的编辑与历史版本；保存后经知识库的公开入口增量入库。
- 数据：`notes`、`note_versions`。
- 公开入口：`notes.v1.NoteService`；读写笔记的工具；搜索提供方。

### 待办（todos，M5）

- 职责：待办、截止时间、重复规则与提醒；到点由 `scheduler` 触发、经 `notifications` 发送提醒。
- 数据：`todos`。
- 规则：重复规则展开和下次提醒时间的计算是纯函数，当前时间由调用方传入。
- 公开入口：`todos.v1.TodoService`；创建与查询待办的工具；搜索提供方。

### 自动化（automations，M6）

- 职责：自动化定义（触发条件、智能体、指令、审批模式、结果去向）；每次触发生成一个自动化会话，在其中运行智能体；运行失败或中断时按重试策略继续（[ADR-0011](adr/0011-runs-live-in-conversations.md)）。
- 数据：`automations`、`automation_triggers`（每次触发的时间、原因和生成的自动化会话）。
- 规则：无人值守，需要询问的工具调用一律拒绝（按自动化自己的审批模式和放行规则判断）。
- 公开入口：`automations.v1.AutomationService`。

### 全局搜索（search，M5）

- 职责：并行调用各插件的搜索提供方，合并排序后供命令面板使用。
- 数据：无，不复制其他插件的数据。
- 公开入口：`search.v1.SearchService`；扩展点 `search.v1.SearchProvider`。

### 网页（web，M3、M5）

- `web` 通过 `tools.v1.ToolProvider` 提供只读、可并行的 `web_search` 和 `web_fetch`，只接受 `tools` 派发的执行请求。搜索时按配置从 `host.Providers` 选择 `web.v1.WebSearchProvider`。每条结果的完整网址单独占一行，供会话从已落盘结果提取已知 URL。
- `web_fetch` 声明 `url` 为目的地参数。请求使用全局出网策略，允许本机与内网地址（[ADR-0023](adr/0023-egress-follows-system-proxy.md)）。请求与读取共用 30 秒，响应体最多 5 MiB，所有重定向合计最多 5 跳。每次协议、规范化主机名或有效端口变化时通过双向流送回目标，收到 `tools` 允许帧才访问，沿用其三档判定及获批后重入流程（[ADR-0009](adr/0009-egress-by-destination.md)）。失败结果不含原始网址或响应体。
- HTML 经 `pkg/htmltext.Extract` 提取标题与 Markdown，抽取输入最多 2 MiB。该包只依赖标准库和第三方库，M4 迁入独立 `parser` 插件（[ADR-0027](adr/0027-agent-tool-runtime-and-rich-rendering.md)）。纯文本、Markdown 和 JSON 原样返回，拒绝二进制。工具结果按 UTF-8 字符边界分帧，超长文本由 `tools` 保存。网页剪藏与 `web.v1.WebService` 留到 M5。
- 数据：`clips`（剪藏记录）。
### 网页搜索提供方（exa，M3）

- `exa` 实现 `web.v1.WebSearchProvider.Search`，首次搜索时经出网 SDK 连接 Exa MCP，发现 `web_search_exa` 的参数，后续搜索复用会话。只发送目录声明的字段。断线重连一次，限额与访问限制直接返回可操作的工具错误。
- `exa` 贡献设置页「网页搜索（Exa）」分区，通过 `GET`、`PUT /api/exa/settings` 管理可选密钥和端点。密钥仅存于 `secrets`，端点覆盖保存在本插件 SQLite 的 `settings` 表，修改后下次搜索重新建连。优先级与安全限制见[开发规范](conventions.md#网页搜索与抓取)。两个插件均在 `desktop` 和 `headless` 中默认启用。

### MCP（mcp，M3、M6）

- 职责：作为客户端连接外部 MCP 服务，把它们的工具按声明的标记分级后登记进工具注册表；作为服务端，只把工作台自己的工具开放给外部 AI 客户端：访问令牌限定可调用的工具（默认只读）和可检索的知识库，会改动数据的工具要在创建令牌时明确勾选，调用时不再审批（ADR-0009）。
- 数据：`mcp.db` 的 `mcp_servers` 表仅保存稳定 ID、非敏感配置和凭据存在标记。令牌、自定义请求头、URL 查询串和敏感环境变量由 `secrets` 按 `mcp/<服务 ID>/credentials` 整包保存。
- M3 客户端提供 `tools.v1.ToolProvider` 和设置页「MCP 服务」。每个已启用的服务独立维护连接和内存目录，`Describe` 只返回快照。收到工具变更通知后防抖 300 毫秒，刷新失败保留旧目录，冷却 5 秒后合并处理期间的通知。改配置、重连、停用或删除时收回旧连接。调用按稳定服务 ID 与原名路由，单次超时 60 秒。
- 本机程序经 `sdk/proctree.Start` 启动，使用独立管道，只继承平台基础变量和用户指定的环境变量。关闭输入后最多等一秒，再停止整棵进程树。远程 Streamable HTTP 经 `sdk/egress.NewClient`，仅跟随同源且保持方法的 307、308 跳转，最多 5 跳。
- `readOnlyHint=true` 且未声明破坏性时标为只读、可并行。其他工具中仅显式非破坏性归入会改动数据，其余归危险。注册名和审批由 `tools` 决定。文本按 UTF-8 边界拆帧，图片在本插件的 `files/` 临时保存，为 `tools` 签发只读句柄，按同一哈希的最后授权到期时间清理。
- M6 服务端规划保留 `qisheng mcp` 子命令（标准输入输出，经本机套接字转发到运行中的实例，ADR-0014），HTTP `/mcp` 留待开放远程访问。

### 运行状态与用量（usage，M6）

- 职责：汇总模型服务状态、显存、入库队列和 token 用量，估算费用。
- 数据：`usage_records`（按模型、按天汇总）。
- 公开入口：`usage.v1.UsageService`；订阅 `models` 发布的用量事件。

### 项目（projects）

- 会话按登记的项目 ID 归属并分组，项目目录不进入模型提示词（[ADR-0024](adr/0024-projects-group-conversations.md)）。
- `projects` 表保存 ID、名称、目录、顺序和移除时间。登记要求已存在的本地绝对目录。Windows 按清理后的绝对路径不区分大小写查重，新项目排在列表首位。移除保留登记历史、原目录和会话，再登记同一目录时生成新 ID。
- `projects.v1.ProjectService` 提供创建、列表、读取、改名、排序和移除。前端经 `conversations` 的项目接口调用。

## 依赖规则

插件清单中的依赖如下。必需依赖决定启动与卸载顺序，扩展点在调用时选择当前已就绪的提供方。

| 插件 | 必需依赖 | 可选依赖与扩展点 |
|---|---|---|
| `storage` | `kernel.v1.PluginService`（只读） | |
| `server` | `kernel.v1.PluginService`、`auth.v1.LoginSessionService` | `server.v1.RouteProvider` 扩展点 |
| `auth` | `storage.v1.StorageService` | |
| `secrets`、`shell` | `kernel.v1.PluginService`、`storage.v1.StorageService` | |
| `system` | `kernel.v1.PluginService`、`kernel.v1.PluginControlService` | |
| `desktop` | `server.v1.HTTPService`、`shell.v1.ShellService`、`auth.v1.LoginTokenService`、`kernel.v1.KernelService` | |
| `egress`、`models` | `storage.v1.StorageService`、`secrets.v1.SecretService` | `models` 另依赖 `models.v1.Provider` 扩展点 |
| `llmapi` | `egress.v1.EgressService`、`storage.v1.StorageService` | |
| `agents` | `storage.v1.StorageService`、`models.v1.ModelService`、`tools.v1.ToolService` | |
| `projects` | `storage.v1.StorageService` | |
| `tools` | `kernel.v1.PluginService`、`storage.v1.StorageService` | `tools.v1.ToolProvider` 扩展点 |
| `web` | `egress.v1.EgressService` | `web.v1.WebSearchProvider` 扩展点 |
| `exa` | `egress.v1.EgressService`、`secrets.v1.SecretService`、`storage.v1.StorageService` | |
| `mcp` | `storage.v1.StorageService`、`secrets.v1.SecretService`、`egress.v1.EgressService` | |
| `conversations` | `storage.v1.StorageService`、`agents.v1.AgentService`、`models.v1.ModelService`、`projects.v1.ProjectService`、`tools.v1.ToolService`、`tools.v1.ApprovalRuleService` | 可选的 `desktop.v1.DialogService` |

`server.v1.RouteProvider` 由 `auth`、`shell`、`system`、`desktop`、`egress`、`models`、`agents`、`tools`、`exa`、`mcp`、`conversations` 提供。`models.v1.Provider` 由 `llmapi` 提供。`tools.v1.ToolProvider` 由 `tools`、`web` 和 `mcp` 提供。`web.v1.WebSearchProvider` 由 `exa` 提供。

- `archlint` 禁止平台模块 `sdk/` 导入应用模块的包（含内置插件）。平台内只有 `sdk/kernel` 和 `sdk/plugintest` 及其子包可以导入内核包。平台模块独立构建，不依赖应用模块或 Wails。`pkg/` 只依赖标准库和第三方库，外部测试包还可以导入同目录的被测包。`cmd/qisheng` 可导入插件以登记内置实现。
- 插件之间只通过 `sdk/gen/go/<插件>/v1` 下的契约调用，不导入其他插件的包。（archlint 检查；`internal/` 子包由 Go 编译器保证）
- `proto/common/v1/` 只含消息类型，不引用任何插件的契约。
- 框架层插件不依赖业务插件的契约。它们可以导入框架层插件的契约，以及公共和内核契约（`sdk/gen/go/common/v1`、`sdk/gen/go/kernel/v1`）。业务插件通过清单声明和框架层的扩展点登记自己（路由、前端包、通知渠道等）。（archlint 检查）
- 业务插件（含提供方插件）禁止导入仓库根目录的 `internal/` 包和平台底层辅助包（`sdk/tracecontext`、`sdk/egresshttp`、`sdk/devweb`），仅 `_test.go` 文件可导入 archlint 明确允许的测试替身：`internal/fakemodel`、`internal/modeltest` 和 `internal/testpath`。框架层插件可按需导入根目录的 `internal/` 包与平台底层辅助包。上下文压缩共用的纯文本表示放在 `pkg/modelcontext`，供 `agents`、`models` 和假模型复用。（archlint 检查）
- 插件声明的服务依赖不能成环。（内核加载时检查，发现成环就拒绝启动）
- 前端插件包可以导入 `@qisheng/ui-sdk` 的公开入口、自己插件和公共的生成类型（`@qisheng/proto/<插件>/v1`、`@qisheng/proto/common/v1`）、自己的前端文件以及约定的前端框架依赖。跨插件的界面组合通过外壳的扩展位置完成。（ESLint 的 boundaries 规则检查）
- 外壳构建 [共享模块](../web/shared-modules.ts)，插件前端包通过 import map 使用同一份模块。仓库内的共享依赖及对应类型包由 [pnpm catalog](../pnpm-workspace.yaml) 统一版本，依赖声明见[前端开发规范](conventions.md#前端开发)。
- `plugins/` 下的每个一级目录都须在 [plugin_layers.go](../tools/archlint/plugin_layers.go) 的 `pluginLayers` 表中登记为框架层（`framework`）或业务层（`business`）。登记表与上面的已实现框架层插件表保持一致，`scheduler` 和 `notifications` 等规划项在创建目录时登记。`task lint` 核对目录与登记表，再分别按 `e2e`、`e2e,dev` 标签检查导入和出网用法。出现导入环时仍分析可解析的导入声明，出网豁免规则见[开发规范](conventions.md)。`task test` 运行检查器的诊断测试。
- 插件内的分层方向（入口层 → 管理层 → 执行层与数据访问层）由代码评审检查，这些文件属于同一个 Go 包。

## 数据归属

使用数据库的插件在清单中声明对 `storage.v1.StorageService` 的必需依赖，用 `//go:embed migrations` 嵌入脚本，并在 `Start` 中调用 `sqlite.Open(ctx, host, migrations)`（包路径为 `sdk/sqlite`）。成功后用 `db.Read` 查询，用 `db.Write` 写入或执行读写事务。SDK 使用一个写连接和最多四个只读连接，启用 WAL，每个连接启用外键约束并设置 5 秒的 `busy_timeout`。SDK 通过 `host.Defer` 登记关闭，启动时直接返回 `Open` 的错误即可报告失败的迁移。

| 存储 | 归属 | 其他插件的访问方式 |
|---|---|---|
| `<数据目录>/plugins/<插件>/<插件>.db` | 对应插件 | 只能调用该插件的契约 |
| `<数据目录>/plugins/conversations/files/` 下的 JSONL 会话日志 | conversations | 没有跨插件读取契约 |
| API Key 等密钥 | secrets | `SecretService`，只对声明了权限的插件开放 |
| 各插件的文件 `<数据目录>/plugins/<插件>/files/` | 对应插件 | 跨插件读取须经所属插件声明的 gRPC 契约，或由拥有方向 `storage` 申请短期只读文件句柄（支持 `DelegateBlobHandle` 逐跳转授）供下游流式读取（[ADR-0005](adr/0005-per-plugin-sqlite-database.md)） |
| 日志 `<数据目录>/logs/`（按天分文件，保留 14 天） | 内核 | 只用于排查问题 |
| 实例锁与本机套接字 `<数据目录>/run/` | 内核 | 没有跨插件读取契约 |
| 插件启停状态 `<数据目录>/state/plugins.json` | 内核 | 通过 `PluginService` 查看状态，通过 `PluginControlService` 管理启停 |
| WebView2 的用户数据 `<数据目录>/webview2/` | desktop | 不直接访问 |
| 项目目录（用户的本地目录） | 用户；`projects` 验证并登记路径 | 经 `projects.v1.ProjectService` 读取登记 |

会话 HTTP 处理器只接受 `server` 转发的可信用户请求。已登录用户可读取未归档会话的详情并导出其 JSONL 日志。软删除后，详情和导出均返回 HTTP 404，恢复后才可访问（[ADR-0008](adr/0008-grpc-contracts-between-plugins.md)、[ADR-0012](adr/0012-conversation-items-jsonl.md)）。

M5 的 SDK 将在插件数据库中管理 `outbox`（事务性发件箱，由投递器读取）和 `inbox`（在处理事件的同一事务中写入已处理的事件 ID，用于去重）。接入持久投递时，`conversations` 将从会话日志发布领域事件（ADR-0012）。同一实体的领域事件将带递增的版本号，接收方丢弃比已处理版本更旧的事件（ADR-0005）。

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
| 内置插件 | Built-in Plugin | 编译进主程序并在 `cmd/qisheng` 中登记，默认在进程内运行，支持双运行方式的插件可单独配置为进程外运行 |
| 外部插件 | External Plugin | 从插件目录安装、不编译进主程序的插件，只能作为独立进程运行，安装即信任 |
| 安全模式 | Safe Mode | 不加载任何外部插件的启动方式，用于排查插件引起的问题 |
| 契约 | Contract | 插件公开入口的 gRPC 服务定义 |
| 扩展点 | ExtensionPoint | 允许多个插件提供实现的服务 |
| 事件 | Event | 事后广播的通知 |
| 钩子 | Hook | 按顺序执行、可以改写或拦截的事前介入点 |
| 组合 | Profile | 决定加载哪些插件及其配置的配置文件 |

## 未实现

后续能力按[开发计划](roadmap.md)的里程碑推进。

- M3 Agent 能力
- M4 知识库
- M5 笔记、待办与搜索
- M6 扩展与自动化
- M7 代码 Agent
- M8 发布与增强
