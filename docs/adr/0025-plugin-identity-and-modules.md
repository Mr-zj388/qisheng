---
status: accepted
---

# 统一插件调用身份，拆出插件平台模块

[Issue #78](https://github.com/Mr-zj388/qisheng/issues/78) 要在 M2 前确定进程外插件如何传递身份，以及外部插件依赖哪些 Go 包。当前 `sdk.CallerID` 和 `sdk.Requester` 经 `kernel/rpccontext` 读取内核写入的 Go 上下文值，这些值无法跨进程。`sdk/plugintest` 已经启动真实内核，但 SDK、生成的 Go 契约和应用共用根 `go.mod`，外部插件因此需要依赖整个应用模块，SDK 也只能随应用发版。

### 两种运行方式共用身份传递规则

每次调用转入插件时，内核连接层先删除保留前缀下的所有身份 metadata，再写入当前调用方插件 ID、请求者的只读副本和内核签发的请求者句柄。内核按发起调用的一侧所绑定的连接确定调用方 ID。每个随调用下发的句柄只在该次调用期间有效，流式调用覆盖整个流。句柄绑定到内核发出这次调用所用的插件连接，只有同一连接的回调才能使用。内核向下一个插件转发时，为该次调用签发绑定到目标连接的句柄。

`sdk.CallerID(ctx)` 和 `sdk.Requester(ctx)` 签名保持不变，统一从内核写入的入站 gRPC metadata 读取身份。插件拿到的请求者副本供读取和审计，修改副本不会改变内核保存的请求者。插件向外调用时，SDK 的一元和流式客户端拦截器从当前上下文自动带上句柄。内核丢弃插件自报的调用方和请求者，只使用与连接匹配的有效句柄找回请求者。过期或不属于该连接的句柄按系统请求者处理并记录警告，不能带来权限提升。插件自己启动的后台任务没有句柄，按系统请求者处理（ADR-0019）。

`host.WithRequester` 改为向内核登记请求者并取得句柄，供派生上下文发起后续调用。内核在登记时检查连接对应插件的“设定请求者”权限（ADR-0020）并校验请求者。迁移时需明确入口登记句柄的有效期，例如 `server` 从 HTTP 请求进入时，以该请求的生命周期为界。这套规则让两种运行方式共用 SDK 的身份读取和传递逻辑，`sdk` 因此可以移除对 `kernel/rpccontext` 的导入。建议用 `qisheng-identity-` 作为保留前缀，例如 `qisheng-identity-caller-id`、`qisheng-identity-requester-bin` 和 `qisheng-identity-requester-handle`。键名与编码由迁移确定。

### 超出入站调用的任务显式保留请求者

插件代表请求者继续执行会超出入站调用生命周期的工作时，须在原句柄有效期间向内核显式保留请求者。内核从当前连接的有效句柄取回原请求者，签发绑定同一连接的长期句柄，供该任务的后续调用使用。任务结束时释放句柄，插件实例停止时由内核一并作废。内核记录保留与释放，包括实例停止时的回收。具体接口名由迁移任务确定。

会话运行在 HTTP 请求返回后仍代表原请求者工作。请求者决定模型熔断的处理，也用于后续的审批判断。迁移要把依赖 `context.WithoutCancel` 或后台 goroutine 继承请求上下文来延续请求者的路径改为显式保留，验证调用结束后仍能识别原请求者。插件为自身维护启动的后台任务（如自动标题和索引维护）以系统请求者运行。是否保留取决于任务替谁执行，goroutine 和取消策略只决定任务何时执行或停止。

### 进程外使用 go-plugin 和双向 TLS

M2 使用 HashiCorp go-plugin，每次启动插件进程都强制启用 `ClientConfig.AutoMTLS`。内核和插件各生成本次启动使用的临时证书，互相验证对方。插件的 gRPC 服务只接受启动它的内核的证书。内核启动进程时即绑定插件 ID，回调沿用这次启动所绑定的身份（ADR-0010）。插件通过同一底层连接上的 `GRPCBroker` 通道回调内核。

go-plugin 的 `GRPCBroker` 默认通过主 gRPC 连接协商回连地址，再建立另一条连接。M2 应启用 `ClientConfig.GRPCBrokerMultiplex`，使回连使用同一底层连接上的独立 gRPC 通道，沿用双向 TLS。Windows 上，`serverListener` 监听 `127.0.0.1` 的 TCP 端口。同一机器上的其他程序也能尝试连接这个端口，握手 cookie 只在插件启动时用于防止误启动。源码见 [`hashicorp/go-plugin/client.go`](https://github.com/hashicorp/go-plugin/blob/415e29b9562b51ba63782ecbd719927b022c43eb/client.go)、[`server.go`](https://github.com/hashicorp/go-plugin/blob/415e29b9562b51ba63782ecbd719927b022c43eb/server.go)、[`grpc_broker.go`](https://github.com/hashicorp/go-plugin/blob/415e29b9562b51ba63782ecbd719927b022c43eb/grpc_broker.go) 和 [`internal/grpcmux/`](https://github.com/hashicorp/go-plugin/tree/415e29b9562b51ba63782ecbd719927b022c43eb/internal/grpcmux)。

### 插件平台模块独立发版

插件平台模块包含 `sdk/`、生成的 Go 契约、内核，以及它们实际依赖的少量内部包。当前涉及 `internal/tracecontext`、`internal/egresshttp`，另有 `sdk/frontend` 在 `dev` 构建下用到 `internal/devweb`，最终清单以迁移时的实际依赖为准。内核只依赖 SDK、契约代码和几个小库，Wails 由应用引入，SQLite 由使用它的包引入，包括 SDK 中的 `sdk/sqlite`。内置插件、`cmd`、桌面外壳和端到端测试由应用侧的模块承载。应用依赖平台模块，本地用 `go.work` 联合开发。平台独立打版本号，外部插件只依赖平台模块。

模块边界参考 Mattermost 和 Vault。Mattermost 的 `server/public` 有独立 `go.mod`，发布的模块包含插件 API、宿主端的插件环境和进程监督，以及 `plugin/plugintest`。Vault 的 `sdk/` 也有独立 `go.mod`。源码见 [`mattermost/mattermost/server/public/go.mod`](https://github.com/mattermost/mattermost/blob/d7e67e84748096bc20c5d47dd0e1ea70aea286fe/server/public/go.mod)、[`plugin/api.go`](https://github.com/mattermost/mattermost/blob/d7e67e84748096bc20c5d47dd0e1ea70aea286fe/server/public/plugin/api.go)、[`plugin/environment.go`](https://github.com/mattermost/mattermost/blob/d7e67e84748096bc20c5d47dd0e1ea70aea286fe/server/public/plugin/environment.go)、[`plugin/supervisor.go`](https://github.com/mattermost/mattermost/blob/d7e67e84748096bc20c5d47dd0e1ea70aea286fe/server/public/plugin/supervisor.go)、[`plugin/plugintest/`](https://github.com/mattermost/mattermost/tree/d7e67e84748096bc20c5d47dd0e1ea70aea286fe/server/public/plugin/plugintest) 和 [`hashicorp/vault/sdk/go.mod`](https://github.com/hashicorp/vault/blob/1dbd3f21bceca24be1b451bdc071e2d8711686a3/sdk/go.mod)。

### 候选目录布局

1. **平台留在根目录，应用移到 `app/`**。根模块 `github.com/Mr-zj388/qisheng` 保留 SDK 和 Go 契约的导入路径。`cmd/`、`plugins/`、`profiles/`、`e2e/` 等随应用整体搬入 `app/`，应用包的导入路径增加 `app/`。共享内部包留在根 `internal/`，应用专用内部包移到 `app/internal/`。这一方案需要同步调整 Taskfile、CI、pnpm workspace 及补丁路径、archlint 和文档中的目录引用。
2. **平台作为 `sdk/` 子目录模块**。类似 Vault 的模块布局，`sdk/go.mod` 声明 `github.com/Mr-zj388/qisheng/sdk`，保留现有 SDK 包及其子包的导入路径，应用留在仓库根目录。内核和 Go 契约代码移入 `sdk/`，相应导入路径增加 `sdk/`，要更新 proto 的 `go_package`、Buf 的 Go 输出路径及引用方。平台和应用共用的内部包改为平台的公开包，供根模块导入。这一方案保留应用和前端目录，需要调整契约生成、archlint、Taskfile 与 CI 的模块覆盖。
3. **平台留在根目录，应用在现有目录建嵌套模块**。例如分别在 `cmd/`、`plugins/`、`profiles/`、`e2e/` 建立模块。保留目录和导入路径，应用模块仍从根 `internal/` 引用共享包，应用专用的内部包也继续随根模块发布。需要维护更多 `go.mod`、`go.sum` 和模块间依赖，Taskfile、archlint 与 CI 要覆盖各模块的构建、检查和测试。

迁移任务按外部插件依赖的 SDK 和 Go 契约导入路径、目录迁移量、`internal` 包的共享方式，以及生成、构建、测试工具和 CI 的改动量比较这三种布局，与用户确认后选定。优先保留 `github.com/Mr-zj388/qisheng/sdk`。Go 在模块模式按导入路径检查 `internal` 可见性，跨模块同样生效。因此根目录下的 `internal/` 可供上述应用模块使用，放到 `sdk/internal/` 的包则只供 `github.com/Mr-zj388/qisheng/sdk/...` 使用。源码见 [`golang/go/src/cmd/go/internal/load/pkg.go`](https://github.com/golang/go/blob/78b766c92fc97802f8e2d62adf213c8a0baa6092/src/cmd/go/internal/load/pkg.go) 和 [`src/cmd/go/testdata/script/mod_internal.txt`](https://github.com/golang/go/blob/78b766c92fc97802f8e2d62adf213c8a0baa6092/src/cmd/go/testdata/script/mod_internal.txt)。

本地用 `go.work` 的 `use` 加入选定的模块目录。应用的 `go.mod` 声明平台版本供独立构建使用。根目录平台可用 `v0.1.0` 发版，`sdk/` 子目录平台对应 `sdk/v0.1.0`。规则见 [Go 模块参考的工作区](https://go.dev/ref/mod#workspaces)和[版本标签](https://go.dev/ref/mod#vcs-version)。

### 同一份插件测试覆盖两种运行方式

`sdk/plugintest` 留在平台模块并启动真实内核，[#74](https://github.com/Mr-zj388/qisheng/issues/74) 的框架服务测试替身也放在这里。运行方式由环境变量选择，切换时使用同一份测试代码。进程外方式下，`plugintest` 用 helper process 写法把当前测试二进制再启动一次，由子进程运行插件，省去额外构建；CI 和 `task` 都按两种方式各跑一遍。M2 的进程外传输实现前，只能运行进程内方式。

## Considered Options

- **进程内沿用 Go 上下文、进程外另用 metadata**。SDK 要维护两套读取逻辑，两种方式容易产生差异，SDK 也继续依赖内核。
- **只靠 go-plugin 的握手 cookie**。cookie 只防误启动。Windows 上的本机 TCP 端口可以被其他本机程序连接，缺少对端认证时可能冒充内核。
- **自建带访问控制的命名管道**。需要自行实现 go-plugin 提供的进程启动、握手、重连和崩溃检测。
- **保持单模块**。外部插件仍需依赖整个应用模块，SDK 只能随应用发版，推迟拆分会增加迁移工作。
- **只拆 SDK 和契约，内核留在应用模块**。平台中的 `plugintest` 无法启动真实内核，内置插件和外部插件需要维护两套测试工具。
- **在每个测试里显式循环两种运行方式**。每个测试都要改，本地每次运行都要承担两遍测试的时间。

## Consequences

- 修订 [ADR-0010](0010-external-plugins-trusted-on-install.md)，明确进程外连接在启动时绑定插件 ID，经 go-plugin 双向 TLS 认证。内核继续依据连接确定调用方并执行接口权限。
- 修订 [ADR-0019](0019-caller-and-requester.md)，两种运行方式都由内核写入身份 metadata，SDK 用句柄接续请求者。替请求者执行的长任务显式保留请求者。接口权限以调用方为准，审批看请求者，审计同时记录两者。
- 待 #74–#79 合并后、M2 开始新增进程外功能前，另开迁移任务，在现有进程内传输上统一身份 metadata 和句柄，为超出入站调用的请求者工作迁移显式保留与释放，选定目录布局并拆出插件平台模块，调整 `plugintest` 和相关构建、测试入口，再更新架构说明。
- M2 实现 go-plugin 进程外传输、强制 AutoMTLS、Broker 回连及进程外宿主接口，接通 `plugintest` 的 helper process 路径，启用 CI 和 `task` 的双运行方式测试。
