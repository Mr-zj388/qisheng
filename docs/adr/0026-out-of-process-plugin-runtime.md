---
status: accepted
---

# 进程外插件运行时：固定两通道透明代理、独立 Windows Job Object 与受保护启停控制

[ADR-0025](0025-plugin-identity-and-modules.md) 定下了进程外插件采用 HashiCorp go-plugin、强制 AutoMTLS 和 GRPCBrokerMultiplex，并在进程内统一了身份 metadata、请求者句柄与独立插件平台模块。M2 落地进程外运行时与插件管理需要进一步定下三项难以回头的架构决定：跨进程线协议拓扑、内置插件进程外启动与 Windows 防孤儿机制，以及插件启停状态的归属与控制权限边界。

### 固定两通道与内核透明 gRPC 代理

每个进程外插件实例固定建立两条复用通道（均在 go-plugin 的 AutoMTLS 与 GRPCBrokerMultiplex 之上）：

1. **主通道（内核 → 插件）**：承载静态生命周期控制服务（下发已校验的配置快照、触发 `Start`、请求优雅停止）以及该插件在 `Start` 中注册的全部业务 gRPC 服务（含 `server.v1.RouteProvider` HTTP 隧道）。因 gRPC 服务端不能在 `Serve` 后注册新服务，插件侧主服务端预先挂载静态控制服务与 `UnknownServiceHandler`，将 `Start` 期间登记的服务存入本地动态路由表，在 `Start` 成功后开放转发，卸载时先拒绝新调用再等待在途 RPC 排空。
2. **唯一一条 Broker 回调通道（插件 → 内核）**：承载内核宿主桥接服务（查询扩展点提供方与钩子策略、内存事件发布与订阅流、请求者登记/保留/释放）以及跨插件透明 gRPC 代理。插件调用其他插件的普通服务或扩展点时，通过该通道附带目标服务与可选目标提供方插件 ID 的 metadata 发起调用；内核依据该回调通道在启动时绑定的调用方插件 ID 校验清单依赖权限、逐跳清除并重写 `qisheng-identity-*` metadata；`qisheng-request-id` 沿调用链传递，缺失时由内核生成；同时执行 gRPC 4 MiB 消息上限，再按目标所在运行方式透明转发到进程内或进程外提供方。

进程内原有经 `inprocgrpc.ClientContext` 读取 `RequestID` 的做法无法跨进程，两种运行方式统一改为经 gRPC metadata（`qisheng-request-id`）传递请求追踪标识。代理层通过局部 `ForceServerCodecV2`/`ForceCodecV2` 透明转发原始字节帧（不覆盖全局 proto codec），完整保留双向流半关闭、`google.rpc.ErrorInfo` 业务错误详情与响应头/尾；转发至进程内 `inprocgrpc` 目标时按方法类型将一元调用分流到 `Invoke`、流式调用走 `NewStream`。

### 内置插件复用主程序入口与按插件独立 Windows Job Object

内置插件切换为进程外运行时，复用主程序控制台可执行文件并增加内部隐藏子命令（如 `qisheng plugin-host --plugin <id>`；桌面版 `qishengw.exe` 拉起同目录的 `qisheng.exe`，开发版与端到端测试版拉起自身以保持构建标签一致），不单独编译每个插件的可执行文件。内核内部以统一的进程启动抽象和实例工厂接缝创建插件实例，M6 外部插件沿用同一通道。

运行方式通过组合文件 `profiles/*.yaml` 提供默认值（缺省进程内），并允许在用户 `<数据目录>/config.yaml` 中按插件 ID 覆盖，修改后重启生效；M2 暂不做运行时热切换，插件管理页只读展示运行方式与进程 PID。M2 将 `storage` 改为经配置注入数据目录以支持两种运行方式，共 11 个内置插件支持两种运行方式；`server`（持单实例锁与本机套接字入口，ADR-0014）与 `desktop`（运行 Wails 桌面窗口主循环，ADR-0007）在 M2 限定仅进程内运行，配置为进程外时内核在启动前直接报错拒绝。

进程外插件崩溃后复用内核现有指数退避监督状态机（1 秒起步至 1 分钟、10 分钟 5 次上限，并在管理页提供手动重试）。优雅卸载沿用内核 10 秒总预算：撤下服务、发优雅停止 RPC 排空在途调用并逆序执行 `host.Defer`、回收请求者句柄。Windows 防孤儿进程参照 Codex 的 `codex-rs/utils/pty/src/win/job.rs` 与 `codex-rs/plugin-host/src/process.rs`：通过 `go-plugin` 的 `ClientConfig.RunnerFunc` 为每个进程外插件创建独立 Windows Job Object（仅设 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`，禁止 breakaway），以 `CREATE_NO_WINDOW | CREATE_SUSPENDED` 创建进程、立即 `AssignProcessToJobObject`，再经 `NtResumeProcess` 恢复执行（并完整继承 `go-plugin` 注入的握手与 AutoMTLS 环境变量）。卸载超时、进程崩溃或主程序异常退出时，单插件 `TerminateJobObject` 或操作系统自动关闭 Job 句柄会清理已绑定的插件及其全部孙进程，且不误伤主进程拉起的独立程序（如系统浏览器）。

插件内 `host.Logger()` 输出结构化 JSON 日志，由宿主 `hclog`→`slog` 适配器强制补齐权威 `plugin_id` 后统一汇入主日志；宿主同时配置 `SyncStdout`/`SyncStderr` 捕获运行期标准输出/错误，并参照 Codex 保留有界 16 KiB 不可信 stderr 尾部缓冲供崩溃诊断摘要使用，不将未清洗的原始 stderr 直接混入公共结构化字段。

#### 已知限制

**2026-12-08 修订。** Go 1.27.4 下，内核经 `exec.Cmd` 和 `startProcessTree`（[#148](https://github.com/Mr-zj388/qisheng/issues/148) 将其移至 `sdk/proctree/start_windows.go`，由内核和插件通过 `proctree.Start` 共用）执行 `CREATE_NO_WINDOW | CREATE_SUSPENDED` → `AssignProcessToJobObject` → `NtResumeProcess`。若宿主恰在 `CreateProcess` 返回后、`AssignProcessToJobObject` 完成前的微秒级窗口被强杀（实际时长随调度变化），可能遗留一个从未执行过的挂起子进程。[微软关于创建时绑定 Job 的说明](https://devblogs.microsoft.com/oldnewthing/20230209-00/?p=107812)。

残留进程未进入本插件的 Job，会锁住 `qisheng.exe` 映像文件，导致升级或卸载时无法替换该文件，需要手动结束该进程或重启电脑。该进程不执行代码，也不阻塞下次启动。

工具链升至 Go 1.28 后，由 [#132](https://github.com/Mr-zj388/qisheng/issues/132) 在 `startProcessTree` 接缝改用 `SysProcAttr.Jobs`，在创建进程时绑定 Job，消除窗口后撤掉这条限制。

### 独立内核状态文件与读写分离的控制服务

插件启用与停用状态由内核独立持久化在数据目录的状态文件中（原子写回，加载任何插件前读取），不改写用户手写且带 `$schema` 校验的 `config.yaml`，也不依赖 `storage` 插件。生效优先级为：组合文件默认 < `config.yaml` 静态覆盖 < 内核状态文件。

按 [ADR-0020](0020-manifest-permissions-are-dependencies.md)「敏感能力拆成单独的服务」，`kernel.v1.PluginService` 保持只读，新增独立的控制服务 `kernel.v1.PluginControlService` 提供停用预检、停用、启用和失败重试，M2 仅 `system` 插件声明依赖。写方法（停用、启用、重试）除校验调用方依赖权限外，只接受经 `server` 认证的用户请求者；系统请求者，或句柄过期、无法证明原用户授权时一律拒绝（ADR-0019、ADR-0025）。组合中的关键插件（`critical: true`）与插件管理入口 `system` 为受保护插件，内核禁止停用并在启动配置校验时拒绝将其设为停用（参照 DSH 受保护插件机制：`packages/util/official-bundles/src/plugin-manager.ts` 与 `packages/boot/plugin-manager/src/index.ts`）。若后续版本将某个插件升级为受保护插件，而历史状态文件中仍记录其已停用，内核启动时忽略该状态文件条目并记录警告、正常启动该受保护插件（防止用户被锁死无法恢复）；仅组合文件或用户 `<数据目录>/config.yaml` 中显式停用受保护插件时在启动校验阶段报错拒绝。停用其他插件时先预检受影响的必需下游，确认后按依赖逆序卸载下游并置为等待依赖、目标置为已停用；重新启用时，未被单独停用的下游自动恢复，可选依赖和扩展点使用方不受影响。

## Considered Options

- **按依赖和扩展点提供方动态建立多条 Broker 通道**：在 `GRPCBrokerMultiplex` 要求严格顺序建连的约束下，扩展点提供方动态启停或重启会引入复杂的通道编排与竞态，非 Go 外部插件协议也更繁琐。
- **为每个内置插件单独编译独立可执行文件**：显著增加构建耗时、CI 产物和安装包体积，且重复嵌入运行时代码。
- **主进程加入单个嵌套 Job Object（`assign-self`）**：代码更短，但无法在单插件卸载或崩溃时单独清理该插件派生的孙进程树（如未来的 `llama-server`、`mineru`），且宿主拉起系统浏览器等外部程序时须处处显式 breakaway。
- **将启停状态回写 `config.yaml` 或存入 `system` 插件数据库**：回写 YAML 易破坏用户注释与编辑体验；存入 `system` 数据库则在 `system` 启动前内核无法得知停用状态。
- **在只读 `kernel.v1.PluginService` 上直接追加启停方法**：会让 `server`、`secrets`、`shell` 等只读依赖方隐式获得启停任意插件的权限，违背 ADR-0020。
- **M2 即支持运行方式热切换及 `server`/`desktop` 进程外运行**：热切换需整条依赖链重建，改造 `server`/`desktop` 需重构单实例锁与 Wails 窗口托管，眼下无收益；保留实例工厂接缝供后续按需扩展。

## Consequences

- 修订 [ADR-0004](0004-everything-is-a-plugin.md) 与 [ADR-0025](0025-plugin-identity-and-modules.md)：M2 中 `server` 与 `desktop` 限定仅进程内运行，不要求两者自身以进程外方式启动，改以与进程外插件协同的集成测试及既有同进程单测覆盖。
- 修订 [ADR-0020](0020-manifest-permissions-are-dependencies.md)，登记 `kernel.v1.PluginControlService` 为独立内核控制服务。
- 用户 `<数据目录>/config.yaml` 放开按插件 ID 覆盖运行方式与启停默认配置，M2 验收工单同步修订 `docs/conventions.md` 中“用户文件只能覆盖配置”的约定。
- `sdk/plugintest` 提供统一的 `RunHelperMain` 辅助进程入口，按环境变量切换进程内/进程外运行方式；M0/M1 的 11 个支持两种运行方式的插件均跑通两种运行方式的黑盒集成测试，`server`/`desktop` 通过与进程外插件的协同集成测试及既有同进程白盒单测覆盖。
- 未来 M6 接入外部插件时，外部插件只需实现固定两通道线协议并复用内核进程启动、Windows Job Object、日志汇流与状态文件基础设施。
