# M2「插件双运行方式」代码调研与 Windows 原型验证报告

> 基于 `origin/main`（当前 worktree：`m2-research-proto`），未修改任何已跟踪文件，原型代码与实测程序位于未跟踪目录 `tmp-m2-proto/`。

---

## 任务 A：当前代码库与 M2 相关的精确事实

### 1. 内核与 SDK 接口（`sdk/` 与 `sdk/kernel/`）

#### 1.1 `sdk.Plugin` 与 `sdk.Host` 接口（`sdk/plugin.go`）
- **`sdk.Plugin`**：
  - `Manifest() *kernelv1.Manifest`
  - `Start(ctx context.Context, host Host) error`（返回 `nil` 表示启动成功；`ctx` 在启动超时或实例卸载时取消；重启时使用新 `ctx` 和新 `Host` 再次调用）
- **`sdk.Host`**：
  - 内嵌 `grpc.ServiceRegistrar`（`RegisterService(desc *grpc.ServiceDesc, impl any)`）：仅允许在 `Start` 期间登记清单已声明的服务，登记错误暂存在 `h.registerErr`，在 `Start` 返回后的 `host.publish()` 阶段统一报告；服务在 `publish()` 成功后对外可见。
  - `Dependency(serviceName string) (grpc.ClientConnInterface, error)`：绑定普通服务，返回 `*serviceConn`，每次 `Invoke`/`NewStream` 时动态解析当前就绪的提供方（扩展点调用此方法会报错并提示改用 `Providers`）。
  - `Providers(serviceName string) ([]sdk.Provider, error)`：返回已声明扩展点当前可用的提供方，按 `PluginID` 排序；`sdk.Provider` 包含 `PluginID string`、`Conn grpc.ClientConnInterface`、`Hook sdk.HookPolicy`（`Order`、`FailurePolicy`、`Timeout`）。
  - `Publish(topic string, message proto.Message) error`：广播已声明主题（`<plugin_id>.<entity>.<past_verb>`），校验 4 MiB 上限并克隆快照，写满 64 条环形队列时丢弃最旧消息并累加 `dropped`。
  - `Subscribe(topic string) (sdk.EventSubscription, error)`：返回 `EventSubscription`（`Recv(ctx) (proto.Message, error)`、`Dropped() uint64`、`Close()`）；实例卸载时自动关闭所有订阅（`Recv` 优先返回 `io.EOF`）。
  - `WithRequester(ctx context.Context, requester *commonv1.Requester) context.Context`：需清单声明 `permissions.set_requester = true`；向 `requesterStore` 登记并返回带入站身份 metadata（含新签发句柄）的派生上下文；`ctx` 结束或插件实例停止时回收。
  - `RetainRequester(ctx context.Context, ttl time.Duration) (context.Context, func())`：基于当前入站上下文中的句柄保留长期句柄（派生 `context.WithoutCancel(ctx)`）；多次保留不延长原任务截止时间；到期/手动释放/实例停止时回收。
  - `Config(dst any) error`：仅允许在 `Start` 期间（`!h.sealed && h.ctx.Err() == nil`）将已校验的 JSON 配置快照解码到 `dst`。
  - `Logger() *slog.Logger`：返回带 `plugin_id` 属性的日志器。
  - `Go(task func(context.Context) error)`：在 `Start` 中顺序调用，启动绑定实例 `ctx` 的受管 goroutine 并自动通过 `Defer` 注册等待；若任务在实例未取消前返回错误或 panic，调用 `h.fail(err)` 触发插件失败。
  - `Defer(cleanup func() error)`：实例 `ctx` 取消且所有进行中 RPC 结束（`h.activeRPCs.Wait()`）后，按登记逆序执行清理函数，最后回收实例的全部请求者句柄。

#### 1.2 内核生命周期、状态机、依赖与退避重启（`sdk/kernel/kernel.go`、`lifecycle_rules.go`、`supervision.go`、`kernel_handler.go`）
- **创建与准备（`lifecycle.prepare`）**：
  - 入口为 `kernel.Run(ctx, logger, plugins, options)` 和 `kernel.Start(ctx, logger, plugins, options)`，均只接收 `[]sdk.Plugin`（进程内 Go 接口）。
  - 校验插件 ID 格式（`^[a-z][a-z0-9]{1,31}$` 及保留名）、Web 清单、`secret_name_prefixes`、`startup_timeout_ms`（默认 `30s`，合法范围 `[30s, 5m]`）、服务声明（普通服务全局唯一提供方，扩展点允许多提供方）和钩子策略。
  - 预注册两个内核服务：`kernel.v1.KernelService` 与 `kernel.v1.PluginService`（提供方 ID 固定为 `"kernel"`）。
  - 依赖计算：普通服务的非可选依赖决定卸载顺序（`dependencyStopOrder` 做拓扑排序并检测成环；逆序作为 `k.stopOrder`）；扩展点依赖的 `Optional` 生效值始终为 `true`。
  - 配置校验（`k.configure`）：合并 `ProfileConfig` 与 `UserConfig` 后用插件清单的 `config_schema` 校验；校验失败直接转为 `FAILED`（若为 `critical` 则立即返回 `*CriticalPluginStartError` 中止启动）。
- **状态机（`kernelv1.PluginState`）与 `state_changes`**：
  - 6 个有效状态：`WAITING_DEPENDENCIES` → `LOADING` → `RUNNING` / `FAILED`、`UNLOADING` → `UNLOADED`（或依赖故障导致 `UNLOADING` → `WAITING_DEPENDENCIES`）。
  - 每次 `transition(p, state, reason)` 持有 `k.mu`，分配全局递增 `Sequence = uint64(len(k.changes)) + 1`，追加到 `p.history` 和全局 `k.changes`，并关闭/重建 `k.changed` 通道以广播唤醒 `WatchPluginStates` 订阅者。
- **必需/可选依赖就绪检查**：
  - `dependenciesReady(p)` 检查所有 `!dep.GetOptional()` 的服务在 `k.services.providers` 中至少有一个活跃提供方；可选依赖和扩展点不阻塞启动。
- **退避重启与故障策略（`sdk/kernel/supervision.go`）**：
  - 常量参数：
    - `initialRestartDelay = 1s`
    - `maximumRestartDelay = 1m`（每次失败 `min(2*backoff, 1m)`：1s, 2s, 4s, 8s...）
    - `failureWindow = 10m`（滚动窗口，剔除超过 10 分钟的旧失败时间戳）
    - `failureLimit = 5`（10 分钟内第 5 次失败后不再设置 `startReason`，停止自动重启，停留在 `FAILED`）
    - `shutdownTimeout = 10s`（卸载清理等待上限，超时记录警告并继续）
  - **`critical` 逻辑**：
    - 仅影响**启动阶段**（配置校验失败，或 `attemptStarted` 时 `Start`/`publish` 失败）：直接转为 `FAILED` 并返回 `*CriticalPluginStartError` 触发整体关停。
    - 同时决定 `GetReadiness()`：所有 `critical` 插件均处于 `RUNNING` 时返回 `ready = true`。
  - **`stopOnRuntimeFailure` 逻辑**：
    - 仅在已 `RUNNING` 插件失败后的 `stopDependents()` 中检查：
      1. 若故障插件自身 `stopOnRuntimeFailure == true`，直接返回错误触发整个内核按 `stopOrder` 关停。
      2. 否则沿普通服务必需依赖传递计算受影响集合 `affected`；若集合中任一处于 `RUNNING`/`LOADING` 的下游插件设置了 `stopOnRuntimeFailure == true`，同样先返回错误触发整体关停（避免局部卸载破坏统一卸载顺序）。
      3. 其余受影响的下游插件被依次 `UNLOADING` → `WAITING_DEPENDENCIES`，并设置 `startReason = "必需依赖已恢复，重新启动"`，待上游恢复后自动重启。

#### 1.3 `profiles/`、`config.yaml`、`cmd/qisheng/` 与 `config.schema.json`
- **内置插件登记（`cmd/qisheng/main.go`）**：
  - `builtinPlugins` 函数硬编码返回全部 13 个内置 `sdk.Plugin` 实例：`server`、`storage`、`secrets`、`auth`、`shell`、`system`、`egress`、`models`、`llmapi`、`agents`、`projects`、`conversations`、`desktop`。
  - 注意：`server`、`storage`、`desktop` 在构造时直接传入了 `dataDir`（`server` 还传入了 `*datadir.Instance`，`auth` 传入了 `time.Now`）。
- **组合配置（`profiles/`）**：
  - `profiles/profile.go` 通过 `//go:embed *.yaml` 内嵌 `desktop.yaml`（13 个插件）和 `headless.yaml`（12 个插件，不含 `desktop`）。
  - `profiles.Plugin` 结构：`id`、`critical`、`stopOnRuntimeFailure`、`config`（`yaml.Node`），使用 `yaml.WithKnownFields()` 严格解析（不允许未知字段）。
- **用户配置合并（`profiles.LoadUserConfig` + `sdk/kernel/config.go`）**：
  - 读取 `<dataDir>/config.yaml` 中的 `plugins: map[string]yaml.Node`（同样 `yaml.WithKnownFields()`）。
  - 在 `pluginInstance.validateConfig` 中对 `ProfileConfig[id]` 和 `UserConfig[id]` 做递归 map 深度合并（非 map 如数组/标量直接整段覆盖），序列化为 JSON 后用插件清单的 `config_schema`（缺省为不允许任何属性的空对象 schema）校验。
- **`config.schema.json` 生成（`cmd/qisheng/config_schema.go`）**：
  - 通过隐藏子命令 `qisheng config-schema` 遍历 `builtinPlugins("")` 的 `Manifest().GetConfigSchema()`，为每个插件在 `$defs/<id>` 中生成 schema（通过 `allowConfigOverlay` 去掉 `required`/`minProperties` 等约束以支持单层覆盖校验），同时支持 `plugins` 为数组（组合文件）或对象（用户 `config.yaml`）。
  - CI `e2e-go` job 会执行 `./bin/qisheng.exe config-schema > config.schema.json` 并检查 git diff 必须为空。

#### 1.4 身份 metadata 与请求者句柄实现及传输层耦合点（`sdk/identity.go`、`sdk/kernel/transport.go`、`interceptors.go`、`requester.go`）
- **身份 metadata 键（`sdk/identity.go`）**：
  - 保留前缀：`qisheng-identity-`
  - `qisheng-identity-caller-id`：调用方插件 ID（内核写入）
  - `qisheng-identity-requester-bin`：Protobuf 编码的 `*commonv1.Requester` 只读副本（内核写入，注意 `-bin` 后缀符合 gRPC 二进制 metadata 规范）
  - `qisheng-identity-requester-handle`：内核签发、绑定到当前目标插件实例 `instanceID` 的随机句柄（`crypto/rand.Text()`）
  - 客户端出站拦截器 `UnaryClientIdentityInterceptor` / `StreamClientIdentityInterceptor` 会把当前入站上下文中的句柄自动复制到出站 metadata。
- **核心存储与逐跳重写（`requester.go`、`transport.go`）**：
  - `requesterStore` 按句柄索引 `requesterEntry`（绑定 `instanceID`、`pluginID`、`requester`、`parent`、`deadline`、`ctx` 等）。
  - 每一跳在 `serviceConn.prepareOutboundIdentity()` 中：读取出站句柄 → 按调用方 `caller.instanceID` 校验并解析 → 清除所有 `qisheng-identity-*` 键 → 为目标提供方 `provider.host` 签发新的一跳句柄 `issueHop` → 写入新的 3 个 `qisheng-identity-*` 键 → RPC/流结束时 `revoke(hopHandle)`。
- **与进程内传输层（`inprocgrpc`）强耦合的位置**：
  1. `pluginHost.channel` 和 `serviceProvider.channel` 直接硬编码为 `*inprocgrpc.Channel`（`host.go:30`、`service_registry.go:33`）。
  2. `interceptors.go:49` 的 `handleRPC` 直接调用 `inprocgrpc.ClientContext(ctx)` 来读取调用方 `tracecontext.RequestID(clientCtx)`——**跨进程 gRPC 无法访问调用方的 Go `context.Context`，必须改为通过 gRPC metadata（如 `qisheng-request-id`）传递 RequestID**！
  3. `transport.go:90-95` 对 `inprocgrpc` 流的终结器做了 `runtime.KeepAlive(stream)` 适配，且 `invoke()` 中使用 `proto.Clone(req)` 防止进程内共享指针并发读写。
  4. `requester.go:40-71` 中 `WithRequester` 依赖本地 `context.AfterFunc(ctx, ...)` 监听调用方 `ctx` 取消以回收登记；进程外插件若调用 `WithRequester`/`RetainRequester`，必须通过 Host 回调 RPC 显式登记/续期/释放（或绑定到回调流生命周期）。
  5. `pluginHost.stop()` 依赖 `h.activeRPCs.Wait()` 排空服务端拦截器中的在途 RPC；对于进程外插件，服务端拦截器在子进程内，宿主侧需在代理/转发层或通过优雅停止 RPC 协调排空。

---

### 2. 插件管理页与 `system` 插件（`plugins/system/`、`proto/kernel/v1/plugin.proto`、`proto/system/v1/plugins.proto`）

- **`GET /api/system/plugins`（`plugins/system/handler.go`）**：
  - 调用 `kernel.v1.PluginService.ListPlugins`，将每个 `kernelv1.PluginStatus` 映射为 `systemv1.PluginStatus`：`id`、`display_name`、`description`、`version`、`state`、`dependencies`（含 `service_name`、`optional`、`extension_point`、`provider_plugin_ids`）、`state_changes`（含 `sequence`、`plugin_id`、`state`、`changed_at`、`reason`）。
  - 返回 `Cache-Control: no-store` 的 JSON（无运行方式/进程信息字段，M2 需在 proto 和接口中扩展）。
- **数据刷新方式**：
  - 后端**没有**暴露 SSE/Watch 端点（尽管内核 `PluginService` 已实现 `WatchPluginStates` 服务端流）。
  - 前端 `PluginListPage.tsx` 使用 `@tanstack/react-query` 的 `useQuery`，以 **`refetchInterval: 2000`（2 秒轮询）** 刷新。
- **前端展示与依赖库（`PluginListPage.tsx`、`pnpm-workspace.yaml`）**：
  - 页面路由 `/system/plugins`，表格展示 5 列：**名称**（displayName/id/description）、**版本**、**状态**（`AppPluginState`）、**依赖**（服务名、提供方 ID、可选/必需）、**状态变化**（最新时间+原因，以及可展开的 `<details>` 历史记录列表）。
  - 使用 **`antd` 6.7.2**（`Alert`、`Button`、`Card`、`Spin`、`Typography`、`theme`；注意注释指出因 CSP nonce 限制，未使用 Ant Design `<Table>`，而是原生 `<table>`）、`@ant-design/icons` 6.3.4、`@tanstack/react-query` 5.108.4。
  - **未引入任何图表库**（无 echarts / ant-design-charts / recharts 等）。

---

### 3. 测试与 `plugintest`（`sdk/plugintest/`、`plugins/*/`、`examples/external-plugin/`）

#### 3.1 `sdk/plugintest` 当前 API
- `plugintest.Options`：`Logger`、`CriticalPluginIDs`、`StopOnRuntimeFailurePluginIDs`、`ProfileConfig`、`UserConfig`。
- `plugintest.Start(t testing.TB, options Options, plugins ...sdk.Plugin) error`：调用 `Launch` 并在 `t.Cleanup` 自动卸载（支持在 `synctest.Test` 中使用假时钟）。
- `plugintest.Launch(t testing.TB, options Options, plugins ...sdk.Plugin) (func() error, error)`：包装 `kernel.Start`，返回关停函数。
- 三个内存/临时目录测试替身插件：`plugintest.NewStorage(dataDir)`、`plugintest.NewSecrets()`、`plugintest.NewEgress()`。
- `examples/external-plugin/plugin_test.go`：验证仅依赖 `sdk` 模块（不依赖主模块及 Wails/Cobra）即可通过 `plugintest.Start` 运行外部插件并传递身份。

#### 3.2 `plugins/` 下 13 个插件测试文件统计与进程外适配分析

| 插件 | Go 测试文件 | Web 测试 | 使用 `plugintest` | 使用 `synctest` / 假时钟 / 局部 chan / 进程内替身 | 进程外运行时的适配评估 |
|---|---|---|---|---|---|
| `agents` | 无 | 无 | - | - | 需补充进程外冒烟/集成测试 |
| `auth` | `plugin_test.go` | 无 | 是 | 注入 `now func() time.Time` 假时钟 + `atomic.Int64` | **需适配**：`auth.New(version, now)` 注入内存时钟函数，跨进程无法直接传递 Go 函数指针；测试需分离纯时间逻辑与跨进程集成测试 |
| `conversations` | `checkpoint_service_test.go`, `events_handler_test.go` | `conversation-startup.test.ts` | 否 | `synctest`、局部 `httptest`/channel/clock | 纯单元测试，不依赖 `plugintest`，无需为进程外修改 |
| `desktop` | `dialog_handler_test.go`, `external_links_windows_test.go`, `plugin_test.go` | 无 | 是（2 个） | **重度依赖**：`synctest.Test` + 替换包内全局变量 `runWindow` + 内存 `chan directoryRequest` + 自定义 `webView2Version` 闭包 | **不可直接进程外化**：直接拦截包内函数和内存 channel；进程外只适合测真实/桩 RPC 接口或保留在进程内单测 |
| `egress` | `plugin_test.go`, `system_proxy_windows_test.go` | 无 | 是（1 个） | `plugin_test.go` 用 `httptest` + 探针插件；`system_proxy` 用 `synctest` | `plugin_test.go` **易于双模式复用**（通过 gRPC/HTTP 交互，无 `synctest`） |
| `llmapi` | 5 个 `*_test.go` | 无 | 否 | `synctest`、`httptest`、假时钟 | 纯单测（直接测 HTTP/协议适配），不经内核 |
| `models` | `chat_service_test.go` | 无 | 是 | 通过 `plugintest` + `modelCaptureProvider` 扩展点替身 | **易于双模式复用**（标准 gRPC 调用 + 内存记录，若跨进程可将替身留在宿主侧） |
| `projects` | `directory_windows_test.go` | 无 | 否 | 无 | 纯 Windows 路径工具单测 |
| `secrets` | `plugin_windows_test.go` | 无 | 是 | 通过 `plugintest` + `consumer` 探针插件 + 检查 sqlite 文件 | **易于双模式复用**（纯 gRPC + DPAPI + 磁盘 DB，无 `synctest`） |
| `server` | `port_guard_handler_test.go`, `route_handler_test.go`, `sse_test.go` | 无 | 是（2 个） | `route_handler_test.go` 和 `sse_test.go` 使用 **`synctest`** + 内存 `gatedLoginSessions` channel + 解析内存 `serverLog` JSON 流 | **需适配**：`synctest` 气泡无法跨 OS 进程同步；拆出非 `synctest` 的端到端/黑盒路由测试可双模式运行 |
| `shell` | 无 | 无 | - | - | 需补充基础测试 |
| `storage` | `plugin_test.go` | 无 | 是 | 通过 `plugintest` + `consumer` 探针插件验证 `CallerID` 与磁盘目录 | **非常契合双模式验证**（无 `synctest`、无内存替身） |
| `system` | 无 | 无 | - | - | 需补充基础测试 |

> 关键发现：`synctest.Test` 仅监控当前 Go 进程内同一气泡的 goroutine 和假时钟，**不能**跨进程驱动进程外插件。因此 M2 若要让 `plugintest` 支持「同测一套用例覆盖进程内 + 进程外」，需区分：
> 1. 保留依赖 `synctest`/包内钩子的白盒测试在进程内运行（如 `desktop`、`server` 的超时/并发竞态单测、`auth` 的时钟单测）；
> 2. 为无 `synctest`/无内存函数注入的黑盒插件契约测试（如 `storage`、`secrets`、`egress`、`models`、以及新增双模式契约测试套件）提供进程内/进程外双跑能力。

---

### 4. 构建、检查与 CI（`Taskfile.yml`、`.github/workflows/check.yml`、`buf.yaml`、`go.work`、`go.mod`）

- **`go.work`**：
  - `go 1.27.4`，包含 `.` 和 `./sdk`（不含 `tools` 和 `examples/external-plugin`，二者均用 `GOWORK=off go -C ...` 独立构建测试）。
- **模块版本**：
  - `go.mod`：`go 1.27.4`，通过 `replace github.com/Mr-zj388/qisheng/sdk => ./sdk` 引用 `sdk v0.0.0`，`google.golang.org/grpc v1.85.0`、`google.golang.org/protobuf v1.36.12`、`golang.org/x/sys v0.50.0`、`github.com/fullstorydev/grpchan v1.1.2`。
  - `sdk/go.mod`：独立平台模块，无主模块/Wails/Cobra 依赖（有单测 `TestPlatformModuleHasNoAppOrWailsDependencies` 守护）。
  - `tools/go.mod`：使用 Go `tool` 指令管理 `buf`（`v1.74.0`）、`task`（`v3.55.0`）、`golangci-lint`（`v2.15.0`）、`goimports`、`protoc-gen-go`、`protoc-gen-go-grpc`。
- **`Taskfile.yml` 与 CI（`.github/workflows/check.yml`）**：
  - `buf`：`GOWORK=off go tool -modfile=tools/go.mod buf generate` / `buf format --diff --exit-code` / `buf lint`。
  - Go 测试：`verify:linux` 在 `ubuntu-24.04` 跑 `fmt:check`、`lint`、`typecheck`、`test:portable`；`race` 在 `ubuntu-24.04` 对 `sdk`、`examples/external-plugin` 及 11 个非 Windows 专属插件跑 `-race`；`e2e-go` 在 `windows-2025` 校验 `config.schema.json`、跑全部 Windows Go 单测和 `go test -tags=e2e ./e2e`；`e2e-web` 在 `windows-2025` 分 3 shard 跑 Playwright。
- **`buf.yaml`、git tag 与 CI `fetch-depth`**：
  - `buf.yaml` 当前仅有 `lint: use: [STANDARD]`，**没有 `breaking` 配置**。
  - `git tag -l` 为**空**，仓库目前**没有任何 git tag**（无 `v0.1.0` 或 `sdk/v0.1.0`）。
  - `.github/workflows/check.yml` 中全部 5 处 `actions/checkout@v7` **均未设置 `fetch-depth`**（即默认值 `1`，浅克隆）。若 M2 在 CI 引入 `buf breaking --against '.git#branch=main'` 或基于 git tag 的破坏性变更检查，必须显式配置 `fetch-depth: 0`（或显式 fetch 目标分支/tag）。

---

## 任务 B：Windows 实测原型结果（`tmp-m2-proto/`）

### 1. `hashicorp/go-plugin`（`AutoMTLS: true` + `GRPCBrokerMultiplex: true`）Windows 实测

- **实测环境与版本**：
  - OS / Go：`windows/amd64`，`go1.27.4`
  - `github.com/hashicorp/go-plugin`：`v1.8.0`
  - `github.com/hashicorp/yamux`：`v0.1.2`
  - `google.golang.org/grpc`：`v1.85.0`
  - `github.com/hashicorp/go-hclog`：`v1.6.3`
  - `golang.org/x/sys`：`v0.50.0`

- **实测结果汇总（全部 PASS）**：
  1. **主通道 + 多条 Broker 复用通道（`TestAutoMTLS_BrokerMultiplex_Metadata_BidiHalfClose_Logging`）**：
     - 启动单个进程外插件 + Host 侧启动 3 条复用通道（Broker ID 1/2/3 `AcceptAndServe`）+ Plugin 侧按顺序 `broker.Dial(1..3)`：耗时 **`106.3ms`**，全程无死锁、无 TLS/mTLS 证书校验错误。
     - 主通道 Unary RPC 触发 Plugin 通过 3 条 Broker 通道同时发起 Unary + Bidi 回调，全部稳定通过。
  2. **`qisheng-identity-*` metadata 透传（含 `-bin` 二进制键）**：
     - 通过主通道发送 `qisheng-identity-caller-id`、`qisheng-identity-requester-handle` 和含 `0x00`/`0xff`/`0xfe` 任意字节的 `qisheng-identity-requester-bin`，Plugin 转发至 3 条 Broker 回调通道，Host 回调服务端均完整无损读取（`req_bin_ok=true`）。
  3. **双向流半关闭（HTTP 隧道模拟）**：
     - 主通道 `BidiTunnel` 与 Broker 回调通道 `BidiCallback` 均实测客户端发送多条帧后调用 `CloseSend()` 半关闭写方向，服务端读到 `io.EOF` 后继续发送 3 条响应帧并正常结束，客户端完整收到全部 3 帧。在 `AutoMTLS: true` + `GRPCBrokerMultiplex: true`（yamux 复用）下完全正常。
  4. **并发启动 5 个进程外插件实例（`TestConcurrent5Plugins`）**：
     - 5 个插件进程并发拉起，每实例建立 3 条 Broker 通道并并发发起 5 组请求（每组含 1 次主通道 Unary + 3 次 Broker Unary + 3 次 Broker Bidi + 1 次主通道 Bidi，总计 25 组复合调用），总耗时 **`114.5ms`**，0 错误、无端口冲突、无 TLS/yamux 竞争或超时。
  5. **崩溃感知（`TestCrashDetection_Exit1_And_Taskkill`）**：
     - `os.Exit(1)`（插件延迟 20ms 退出）：在途 Unary RPC 与 Bidi Stream 在退出后 **`~5ms`**（总 `25.2ms`）立即返回 `codes.Unavailable`（`rpc error: code = Unavailable desc = error reading from server: EOF`）；`client.Exited()` 在 **`~10ms`**（总 `30.8ms`）变为 `true`。
     - `taskkill /F /PID`：在途 Unary RPC 与 Bidi Stream 在 `taskkill` 完成后立即返回 `codes.Unavailable`（总 `385.6ms`，主要为拉起 `taskkill.exe` 本身耗时），`client.Exited()` 在 `~5ms` 后（总 `391.2ms`）变为 `true`。
  6. **日志转发与 `stdout`/`stderr` 捕获行为（含 `TestLoggingWithoutSyncStreams` + 源码核实）**：
     - 通过 `SlogHCLogger` 实现 `hclog.Logger` 适配器接入 `*slog.Logger` 完全可行。
     - **实测发现的关键行为差异**：
       - 插件在 `plugin.Serve()` **之前**创建的 `hclog.Logger`（`JSONFormat: true, Output: os.Stderr`）持有原始进程 stderr fd（连接宿主 stderr 管道），其结构化 JSON 日志会被宿主 `Client.logStderr()` 解析并完整转发到 `SlogHCLogger` -> `*slog.Logger`（保留级别与结构化 KV 字段）；如果插件 panic/fatal 写原始 stderr fd，`logStderr()` 也会识别 `panic: ` / `fatal error: ` 并以 `Error` 级别转发给宿主 `Logger`。
       - `plugin.Serve()` 启动后会接管插件进程内的 `os.Stdout` 与 `os.Stderr`，将其重定向到内置的 `GRPCStdio` 服务流，发往宿主的 `ClientConfig.SyncStdout` / `SyncStderr`。**若宿主未配置 `SyncStdout`/`SyncStderr`，`go-plugin` 默认将其设为 `io.Discard`（`client.go:406-410`），插件运行期直接写 `os.Stderr`/`os.Stdout` 的文本会被静默丢弃**；配置了 `SyncStdout`/`SyncStderr` 后可完整捕获。

---

### 2. Windows Job Object 防孤儿进程实测（`tmp-m2-proto/job_test.go`）

- **测试条件**：本机关闭 UAC，父/子/孙进程均在提权上下文运行；父进程通过 `go-plugin` 启动插件子进程，插件子进程再通过 `exec.Command` 启动长期运行的孙进程，随后外部执行 `taskkill /F /PID <父进程PID>` 强杀父进程。
- **实测结果（两种方案均 PASS，零孤儿进程）**：
  - **方案 A（`assign-child`）**：父进程创建带 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 的 Job Object → `Client.Client()` 启动插件 → 读取 `client.ReattachConfig().Pid` → `AssignProcessToJobObject(job, pluginHandle)` → 插件再拉起孙进程（自动继承该 Job）。强杀父进程后 **`350.8ms`**（含 `taskkill.exe` 耗时）内检测到 `pluginAlive=false, grandchildAlive=false`。
  - **方案 B（`assign-self`）**：父进程创建带 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 的 Job Object → 立即 `AssignProcessToJobObject(job, CurrentProcess())` 将父进程自身加入嵌套 Job（Windows 8+ 原生支持嵌套 Job，不冲突）→ 正常通过 `go-plugin` 启动所有插件子进程与孙进程（在 `CreateProcess` 时由内核原子继承）。强杀父进程后 **`319.0ms`** 内检测到 `pluginAlive=false, grandchildAlive=false`。

- **竞态窗口与工程方案核查结论**：
  1. **`Client.Start()` 后再 `AssignProcessToJobObject`（方案 A）确实存在竞态窗口**：`go-plugin` 的 `Client.Start()` 内部执行 `cmd.Start()` 并完成握手后才返回；在此窗口内如果父进程崩溃，或者插件在 `Start` 返回前已经通过非继承方式创建子进程，可能逃逸 Job。
  2. **`Reattach` 方案不可行**：核查 `go-plugin v1.8.0` 源码（`client.go:610-612`），明确禁止同时启用 `GRPCBrokerMultiplex: true` 和 `Reattach`（返回错误 `"gRPC broker multiplexing is not supported with Reattach config"`）。
  3. **`CREATE_SUSPENDED` 无法直接通过 `ClientConfig.Cmd` 使用**：标准 `exec.Cmd` 的 `SysProcAttr.CreationFlags` 若强行加 `CREATE_SUSPENDED`，`cmd.Start()` 启动挂起进程后，`go-plugin` 会阻塞等待握手输出而死锁（因为没机会在 `cmd.Start()` 与握手之间调用 `ResumeThread`）。若一定要用 `CREATE_SUSPENDED`，需实现 `go-plugin v1.8.0` 的 `ClientConfig.RunnerFunc`（自定义进程启动器）在 `CreateProcess(..., CREATE_SUSPENDED)` → `AssignProcessToJobObject` → `ResumeThread` 之后再交给 `go-plugin`。
  4. **推荐工程做法（按简洁度排序）**：
     - **首选（推荐）：若允许所有插件子进程随宿主同生共死，采用「方案 B：`assign-self` 嵌套 Job Object」**——内核启动时创建一个 `KILL_ON_JOB_CLOSE` 的 Job 并将当前进程加入（若宿主未来需要启动独立长生命周期的非插件进程，可对那些特定进程传 `CREATE_BREAKAWAY_FROM_JOB` 并配合 `JOB_OBJECT_LIMIT_BREAKAWAY_OK`）。零竞态窗口、无需改动 `go-plugin` 启动流、代码量不足 30 行。
     - **备选（需按插件独立 Job 隔离/单独强杀整个插件进程树时）**：利用 `go-plugin v1.8.0` 的 `ClientConfig.RunnerFunc` 自定义 Windows `Runner`，在 `CREATE_SUSPENDED` → `AssignProcessToJobObject(perPluginJob)` → `ResumeThread` 间原子绑定每个插件的独立 Job；既零竞态窗口，又能在单个插件卸载超时或故障重启时直接 `TerminateJobObject` 清理整个插件进程树（含孙进程），而不影响其他插件。


---

## 第二轮原型验证（固定 2 通道透明代理 + 动态服务分发 + `RunnerFunc` 独立 Job Object）

> 原型代码位置：`tmp-m2-proto/v2proxy/`（`codec.go`、`proxy.go`、`contract.go`、`runner_windows.go`）、`tmp-m2-proto/cmd/proxyplugin/`、`tmp-m2-proto/cmd/jobparent/`、`tmp-m2-proto/v2_proxy_test.go`、`tmp-m2-proto/v2_job_runner_test.go`。仓库已跟踪文件保持完全干净。

### 验证 1：固定 2 通道 + 透明 gRPC 代理（`UnknownServiceHandler`）+ `Serve` 后动态注册服务

- **测试命令**：`GOWORK=off go test -v -count=1 -run TestV2_TwoChannel_TransparentProxy_DynamicRegister_GracefulStop .`
- **实测结果**：**全部 PASS（总测试耗时 2.38s）**
  1. **启动与动态注册（`157.2ms` 启动 2 个进程外插件 `plugina` + `pluginc`）**：
     - 插件主 `grpc.Server` 在 `Serve` 前仅注册静态控制服务 `PluginRuntimeService`（`Start`、`Stop`）并配置 `grpc.ForceServerCodecV2(RawOrProtoCodec{})` + `grpc.UnknownServiceHandler(...)`。
     - 宿主建立唯一 Broker 回调通道（ID=1）后经主通道调用 `Start`；插件在 `Start` 执行期间：
       - 成功通过 Broker 透明代理调用宿主侧 `inprocgrpc` 模拟 `StorageService.GetPaths`，且宿主侧正确识别重写后的 `qisheng-identity-caller-id`（`caller=plugina` / `caller=pluginc`）；
       - 将自身业务服务（含 Unary + Bidi）注册到本地 `InprocTarget`（封装 `inprocgrpc.Channel`），**未在 `Serve()` 后调用 `grpcServer.RegisterService`**，零竞态。
  2. **双向透明帧转发链路验证**：
     - `Host → 进程外插件 A`：Unary、Bidi 客户端半关闭 `CloseSend()`、含 `google.rpc.ErrorInfo`（`Reason="TEST_ERR"`, `Domain="qisheng.test"`, `http_status="422"`）详情的业务错误、`qisheng-identity-*`（含 `-bin` 二进制键 `080100abcd`）与 `qisheng-request-id` 全部无损通过。
     - `进程外插件 A → Broker 透明代理 → 宿主内插件 B（inprocgrpc）` 与 `进程外插件 A → Broker 透明代理 → 另一进程外插件 C（*grpc.ClientConn）`：
       - Unary RPC 往返通过；
       - Bidi Stream 客户端半关闭 `CloseSend()` 后服务端继续发帧并正常结束通过；
       - `google.rpc.ErrorInfo` 经跨进程透明代理后调用方通过 `status.FromError` + `Details()` 完整无损还原；
       - 宿主代理层逐跳清除并重写 `qisheng-identity-caller-id`、`qisheng-identity-requester-bin`（`080200feff`）、`qisheng-identity-requester-handle`（`hop-from-plugina:...`），同时透传 `qisheng-request-id`，全部验证通过。
  3. **优雅 `Stop` RPC**：
     - 在 180ms 在途业务 RPC 进行中调用 `Stop`，`Stop` 准确等待在途 RPC 排空（`141.2ms`）后返回 `stopped-cleanly`；随后新发起的业务 RPC 立即被拦截器拒绝返回 `codes.Canceled`。

- **实测发现的关键陷阱与工程注意事项**：
  1. **【关键陷阱】`inprocgrpc.Channel.NewStream` 无法调用 Unary Method**：
     - 实测中，通过 `UnknownServiceHandler` 直接对 `inprocgrpc.Channel` 调用 `NewStream(...)` 转发 `StorageService/GetPaths` 时，报错 `code = Unimplemented desc = method .../GetPaths not implemented`。
     - 原因：`inprocgrpc.Channel` 内部将 `Methods`（Unary）与 `Streams`（Stream）分表查找，`NewStream` 仅查 `Streams` 表。
     - **解决方案**：当代理目标为 `inprocgrpc`（包括宿主调进程内插件、以及插件侧 `LocalServiceDispatcher` 调本地动态服务表）时，在 `RegisterService(desc, impl)` 时记录 `desc.Methods` 为 Unary 集合，代理层对 Unary 方法走 `RecvMsg(raw)` → `inproc.Channel.Invoke(..., rawReq, rawResp, grpc.Header(&hdr), grpc.Trailer(&tr))` → `SendMsg(rawResp)`，对 Stream 方法走 `NewStream`；而当代理目标为远端 `*grpc.ClientConn` 时，HTTP/2 层天然统一 Unary/Stream，直接走 `NewStream` 即可。
  2. **raw codec 注册方式**：
     - **不要**用 `encoding.RegisterCodecV2` 覆盖全局 `"proto"` codec；改为在需要透明转发的 `grpc.Server` 上使用 `grpc.ForceServerCodecV2(RawOrProtoCodec{})`，在代理出站 `NewStream` 上使用 `grpc.ForceCodecV2(RawOrProtoCodec{})`。
     - `RawOrProtoCodec` 必须同时处理 `*RawFrame`（直接返回/拷贝字节）和 `proto.Message`（回退 `proto.Marshal`/`proto.Unmarshal`），这样同一条 gRPC 连接上的 `go-plugin` 内部控制服务（`GRPCController`/`GRPCBroker`/`GRPCStdio`）、静态 `PluginRuntimeService` 和 `UnknownServiceHandler` 才能无缝共存。
     - 与 `inprocgrpc` 衔接时，给 `inprocgrpc.Channel` 配置 `WithCloner(RawOrProtoCloner{})` 即可在 `*RawFrame` 与具体 `proto.Message` 之间自动转换，无需 `protoregistry` 或 `dynamicpb`，且进程内直连（`proto.Message` <-> `proto.Message`）仍走零序列化 `ProtoCloner`。
  3. **headers / trailers 与错误详情转发注意事项**：
     - 流式代理中，应在收到上游第一帧（或 EOF/错误）前检查 `clientStream.Header()` 并调用 `serverStream.SendHeader(hdr)`；在 `io.EOF` 或任意错误返回前必须读取 `clientStream.Trailer()` 并 `serverStream.SetTrailer(tr)`。
     - Unary 代理至 `inprocgrpc.Channel.Invoke` 时，通过 `grpc.Header(&hdr)` / `grpc.Trailer(&tr)` 捕获并转发。
     - 只要原样返回上游 gRPC `err`（不重新包装破坏 `GRPCStatus()`），`grpc-status-details-bin` 中的 `google.rpc.ErrorInfo` 会随状态自动无损透传。
     - `s2c`（客户端 → 上游）转发协程在遇到上游提前结束或出错时，需通过 `cancel()` 取消 `outCtx` 并等待 `<-s2cErrCh` 收敛，避免 goroutine 泄漏。

---

### 验证 2：`go-plugin v1.8.0` `ClientConfig.RunnerFunc` + 独立 Windows Job Object + `NtResumeProcess`

- **测试命令**：`GOWORK=off go test -v -count=1 -run TestV2_JobRunner_PerPluginIsolation_And_ParentTaskkill .`
- **实测结果**：**全部 PASS（总测试耗时 3.99s）**
  1. **`TerminateJobObject_IsolatesSinglePluginTree`（单插件进程树隔离强杀）**：
     - 通过 `RunnerFunc` + `CREATE_NO_WINDOW | CREATE_SUSPENDED` + 独立 Job Object（仅 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`，不含 `BREAKAWAY_OK`）+ `AssignProcessToJobObject` + `ntdll.dll!NtResumeProcess` 启动 2 个独立插件（`isoa`、`isob`）：总耗时 **`185.6ms`**。
     - `isoa` 拉起长期存活孙进程后，调用 `TerminateJobObject` 强杀 `isoa` 的独立 Job：**`10.4ms`** 内检测到 `pluginAAlive=false, grandchildAAlive=false, clientA.Exited()=true`；与此同时 `isob` 完全不受影响，正常响应 `CallUnary("echo")`。
  2. **`ParentTaskkill_KillsPluginAndGrandchildZeroOrphans`（父进程强杀防孤儿）**：
     - `jobparent.exe` 通过 `JobRunner` 启动 `proxyplugin.exe`（PID 40284），插件再拉起孙进程（PID 13816）；外部执行 `taskkill /F /PID <parentPID>` 强杀父进程后，**`586.5ms`**（含 `taskkill.exe` 自身开销）内检测到 `pluginAlive=false, grandchildAlive=false`，零孤儿进程。

- **`RunnerFunc` 接口签名与 Windows 实现要点**：
  1. **互斥约束**：`ClientConfig.Cmd`、`Reattach`、`RunnerFunc` 三者严格互斥（`client.go:602`）。启用 `RunnerFunc` 时不得设置 `Cmd`。
  2. **签名与环境变量继承**：
     ```go
     RunnerFunc func(l hclog.Logger, cmd *exec.Cmd, tmpDir string) (runner.Runner, error)
     ```
     `go-plugin` 会传入一个空的 `specCmd := exec.Command("")`，但已把 `AutoMTLS` 证书、MagicCookie、`PLUGIN_MULTIPLEX_GRPC=true`、`PLUGIN_UNIX_SOCKET_DIR` 等关键环境变量写入 `specCmd.Env`。自定义 `JobRunner` 构造真实 `exec.Command(binPath, args...)` 时**必须完整复制 `specCmd.Env`**，再追加插件自定义环境变量。
  3. **零竞态启动序列**：
     - `cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED}`；
     - `cmd.Start()` 后以 `PROCESS_SET_QUOTA | PROCESS_TERMINATE | 0x0800 (PROCESS_SUSPEND_RESUME)` 打开进程句柄；
     - `AssignProcessToJobObject(job, procHandle)` → `ntdll.dll!NtResumeProcess(procHandle)`（检查 `NTSTATUS == 0`）；
     - 任一步失败必须立即 `TerminateJobObject` + `cmd.Process.Kill()` + `CloseHandle(job)`，防止留下永久挂起的僵尸进程。
  4. **进程树清理**：`Runner.Kill(ctx)` 内先 `TerminateJobObject(job, 1)` 再 `CloseHandle(job)`，可保证无论是主动卸载超时强杀、单个插件崩溃重启，还是宿主进程异常崩溃（OS 自动关闭 Job 句柄），整个插件进程树（含孙进程）都能被彻底清理、且插件间完全隔离。
