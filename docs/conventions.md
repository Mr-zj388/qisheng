# 开发规范

本文写明本项目实际采用的约定，没有安装 modular-development skill 的开发者和 agent 也能照做。规则来自 modular-development skill，与它不同的地方写明了原因。

> M0 已提供 Go、Protobuf 和前端的检查与构建。端到端测试覆盖控制台版、无窗口桌面版与 Chromium。

## 语言

文档、代码注释、提交说明和界面文案使用中文；代码标识符、契约、数据库和接口字段使用英文。

## 命令

| 命令 | 作用 |
|---|---|
| `task gen` | 由 `proto/` 生成契约代码（buf generate），由内置插件清单生成 `config.schema.json`，修改契约或配置结构后运行 |
| `task fmt` | 用 goimports、buf format 和 Prettier 格式化 Go、Protobuf 与前端文件 |
| `task lint` | 先用 `archlint check-plugin-layers` 核对插件目录和分层登记，再用 archlint 和 golangci-lint 分别检查应用模块与独立平台模块（`sdk/`）的 `e2e`、`e2e,dev` 构建；同时运行 buf lint、buf breaking 和 ESLint（含 boundaries 规则） |
| `task typecheck` | 面向 Windows 构建应用和独立平台模块（`sdk/`），并对两者的 `e2e`、`e2e,dev` 构建运行 `go vet`。示例外部插件运行默认标签的 `go vet`，前端运行 `tsc --noEmit` |
| `task test` | 运行 `test:plugin-modes`、`tools/archlint`、`tools/protocheck` 的 Go 测试和 Vitest |
| `task test:plugin-modes` | 依次设置 `QISHENG_PLUGIN_MODE=in_process` 和 `out_of_process`。每遍都运行独立平台模块、示例外部插件和业务插件集成测试（`./cmd/qisheng/integration`）。Windows 首遍运行整个应用模块，第二遍运行 `./plugins/...` 和业务插件集成测试。Linux 两遍都覆盖 15 个可移植内置插件 |
| `task test:race` | 在进程内模式运行一次 `go test -race`，检查独立平台模块（`sdk/`）、示例外部插件、可在 Linux 运行的内置插件和业务插件集成测试。需要 cgo 工具链（含 C 编译器），由 CI 的 Linux 作业运行 |
| `task verify` | 依次运行 `fmt:check`、`lint`、`typecheck` 和 `test` |
| `task build` | 构建各插件的前端包和两个可执行文件 `qisheng.exe`、`qishengw.exe` |
| `task e2e` | 构建测试程序，依次运行 `e2e:go`（Go 控制台版与桌面版端到端测试）和 `e2e:web`（Playwright Chromium 测试，可用 `PLAYWRIGHT_ARGS` 传参） |
| `task dev` | 开发：同时启动 Go 程序（数据目录为仓库下的 `data/`）和 Vite 开发服务器；页面仍经 Go 的地址访问，前端文件和热更新由 Go 转给 Vite，接口的安全检查与线上一致 |
| `task check` | 在 Windows 依次运行 `fmt:check`（只检查格式）、`lint`、`typecheck`、`test`（含插件双模式）、构建和端到端测试，提交前须全部通过 |
| `scripts/models/install.ps1` | 下载并校验本地模型与 llama.cpp（已可用） |
| `scripts/models/smoke-test.ps1` | 本地模型冒烟测试，同时实测显存和速度（已可用） |

仓库使用 Go 工作区（`go.work`）联合开发根目录应用模块和 `sdk/` 插件平台模块。Go 工作区模式拒绝 `-modfile`，因此通过独立的 `tools/go.mod` 调用 Go 工具（buf、protoc-gen-go、protoc-gen-go-grpc、golangci-lint、task）时须限定 `GOWORK=off`；`Taskfile.yml` 在任务内部自动恢复 `GOWORK=auto`，并在需要验证模块独立性时显式使用 `GOWORK=off` 运行 `sdk/`、`examples/external-plugin/` 与 `tools/`。前端工具（含 `protoc-gen-es`）由 pnpm 锁定；buf 只用本地插件，不依赖 BSR 的远程插件。

双运行方式集成测试通过 `plugintest.RunHelperMain` 登记工厂，用 `plugintest.WithHelper` 指定可在子进程重建的插件。M2 的 `server`、`desktop` 始终在进程内运行，Windows 测试覆盖它们与进程外插件的协同。依赖假时钟或进程内状态的单测也留在测试进程中。

当前可在仓库根目录的 PowerShell 中使用 Go 1.27.4 和 Node.js 22 运行以下命令。Corepack 从根目录的 `packageManager` 读取 pnpm 版本。

```powershell
corepack pnpm install --frozen-lockfile
corepack pnpm exec playwright install chromium --only-shell
$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task gen; Remove-Item Env:GOWORK
$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task check; Remove-Item Env:GOWORK
.\bin\qisheng.exe version
.\bin\qisheng.exe serve
```

- `task gen` 用 buf 生成 `sdk/gen/go/` 和 `gen/ts/proto/`，再用工具模块锁定的 goimports 统一 Go 导入格式，并生成汇总插件配置结构的 `config.schema.json`。提交生成结果，CI 会检查两个生成目录和 `config.schema.json` 的变更和新增文件。
- `task lint` 和 `task check` 用 `buf breaking` 按 `FILE` 级别检查公开 Protobuf 契约，忽略测试专用目录 `proto/testplugin`，并打印实际使用的基线。任务将 `git archive --format=zip` 输出的基线快照经管道传给 `buf breaking --against '-#format=zip'`。本地默认对比 `git merge-base HEAD origin/main`，可用 `QISHENG_BUF_BREAKING_BASELINE` 环境变量或 Task 参数覆盖。CI 的拉取请求默认对比检出合并提交的第一父提交，推送到 `main` 默认对比事件的 `before`。CI 可通过同名 GitHub Actions 仓库变量覆盖基线，值须为固定版本标签或提交 SHA，避免使用 `origin/main` 等浮动引用。
- 工具模块固定 Buf 1.74.0 和 `protoc-gen-go` 1.36.12。Buf 1.75.0 需要未发布稳定版的 Protobuf Go 模块，在同一工具模块中会一并升级生成器。
- `task build VERSION=v0.1.0` 按目录构建 `plugins/*/web` 的全部前端包，再将产物嵌入 `bin/qisheng.exe` 和 `bin/qishengw.exe`，并注入指定版本。省略 `VERSION` 时使用 `0.0.0-dev`，插件清单使用相同的版本。直接运行 `go build` 时，缺少前端产物会使用仓库内的提示页。
- `task e2e` 在临时数据目录中经 HTTP、命令行及 Chromium 验证控制台版行为，并检查桌面版的 PE 子系统。Go 端到端测试使用 `e2e` 构建标签。额外构建的 `bin/qishengw-e2e.exe` 用无窗口探针验收本机激活和内核关停。
- `task e2e` 同时构建 `bin/fakemodel-e2e.exe`。模型接入测试可用 [假模型剧本](../internal/fakemodel/README.md) 启动独立的本机服务。
- HTTP 隧道和 Chromium 的正式构建行为验收使用额外构建的 `bin/qisheng-e2e.exe`。`e2e` 构建标签注册测试路由，提供可推进的登录时钟，并允许测试捕获 `open` 交给浏览器的地址。常规构建的 `bin/qisheng.exe` 用于控制台基础行为验收。开发模式验收用 `e2e,dev` 标签构建 `bin/qisheng-dev-e2e.exe`，覆盖代理、热更新和进程收尾。
- `serve` 默认加载内置的 `headless` 组合。`qishengw.exe` 启动 `desktop` 组合。组合文件的 `plugins` 列表按条目填写 `id`，可用 `critical: true` 标记关键插件，省略时默认为非关键。数据目录依次从 `--data-dir`、`QISHENG_DATA_DIR`、`%LOCALAPPDATA%\Qisheng` 取值，启动时创建目录。

### 前端开发

安装依赖后，在仓库根目录用普通权限启动开发实例。

```powershell
$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task dev; Remove-Item Env:GOWORK
```

开发命令使用 `dev` 构建标签生成 `bin/qisheng-dev.exe`，启动使用仓库下 `data/` 的 `headless` 组合和仅监听 `127.0.0.1` 随机端口的 Vite。看到 Go 的「HTTP 服务已监听」后，在另一个普通权限终端运行以下命令。它经本机套接字申请一次性令牌，在系统浏览器中打开 Go 的地址。按 Ctrl+C 结束整个开发实例，任一服务退出时另一个也随之关闭。

```powershell
.\bin\qisheng-dev.exe open --data-dir data
```

- 修改 [ShellLayout.tsx](../plugins/shell/web/src/ShellLayout.tsx) 的「工作台」标题、插件页的「名称」列标题或网络设置中的「代理模式」标签。浏览器应自动显示新文本，登录会话应继续有效。[Chromium 端到端测试](../e2e/dev.spec.ts) 在临时前端工作区验证这三处热更新，结束后清理临时目录。
- 修改 Go 代码、Vite 开发配置或新增前端包后，重新运行 `task dev`。Vite 启动时自动扫描 `plugins/*/web/src/index.ts`，为相应前端包预构建依赖并允许读取 `src/`。外壳与插件共用同一个 Vite 实例和 React 运行时。
- Go 每次获取经 Vite 转换的外壳 HTML，再渲染插件 import map 和当次响应的 CSP nonce。插件入口 `/plugins/<id>/dev/index.js` 映射到 `plugins/<id>/web/src/index.ts`，模块和资源通过 `/plugins/shell/dev/plugins/<id>/web/src/` 加载。两类请求均需有效的登录会话，且当前组合中对应插件须在运行并在清单声明该开发入口。匿名页面可继续加载外壳源码、Vite 客户端和共享依赖。
- 开发模式下，仅在开发页面的 HTML 响应增加 `connect-src 'self' ws://127.0.0.1:<Go 端口>/plugins/shell/dev/hmr`。Vite 注入的脚本和样式沿用当次 nonce，其余 CSP 指令保持原样。仅在此路径接受带同源 `Origin` 与 `vite-hmr` 子协议的 WebSocket。接口继续走 HTTP 隧道，沿用 Host、跨源和登录检查。
- [HTTP 端到端测试](../e2e/dev_test.go) 对照两种构建的请求防护，检查开发 CSP 只出现在 HTML 上，并确认常规构建即使收到 Vite 端口也不会转发资源、接受 WebSocket 或调整 CSP。

在 `pnpm-workspace.yaml` 的默认 catalog 中统一维护 `web/shared-modules.ts` 所列模块的所属包及 `@types/react`、`@types/react-dom`。各工作区包在声明这些依赖时使用 `catalog:`，其中 `@qisheng/ui-sdk` 通过 catalog 中的 `workspace:*` 链接本地包。除外壳外，插件将用到的共享模块声明在 `peerDependencies`，并在 `devDependencies` 中提供本地构建和类型检查所需的依赖。外壳在 `dependencies` 声明它提供的共享模块，类型包仍作为开发依赖。`task test` 检查清单中的共享依赖是否使用默认 catalog。

新增带前端包的内置插件时：

1. 在与插件 ID 同名的目录下创建 `web/package.json`（包名为 `@qisheng/plugin-<id>`，提供 `build` 脚本）和 `web/src/index.ts`，从入口导出清单中声明的组件。安装 workspace 依赖并随依赖变更提交 `pnpm-lock.yaml`。
2. 参照 [system 的 Vite 配置](../plugins/system/web/vite.config.ts) 构建 ESM 库，沿用共享模块映射，输出到 `site/dist`，入口名为 `assets/index-<hash>.js`。保留占位文件以支持未构建时编译 Go。
3. 在插件 Go 包中用 `//go:embed all:site` 嵌入产物，用 `frontend.Entry(id, site)` 填写清单的 `web.entry`，由插件的 `RouteProvider` 提供发布静态资源。按常规在 `cmd/qisheng` 登记内置插件并加入所需组合。

### 插件页面路由

- 在插件清单的 `web.pages` 中填写 `route` 和 `export_name`。路径首段为插件 ID，后续段可用 `:<名称>` 声明必填参数，例如 `/conversations/:conversationId`。参数名以英文字母开头，只含英文字母和数字。整个路径段用于参数，组件从 `react-router` 导入 `useParams` 读取 `conversationId`。
- `web.navigation` 只能指向本插件已声明的固定页面。可以在组合的 `shell.config` 或用户配置的 `plugins.shell` 下填写 `homeRoute: /system/plugins`。值必须精确等于当前组合中已声明的固定页面路径。登录后打开 `/` 会跳转到该页面。省略此项会显示工作台首页。

### 插件设置分区

- 在插件清单的 `web.settings` 中填写 `id`、`label` 和 `export_name`。分区 ID 在插件内唯一，外壳用 `label` 显示卡片标题。`export_name` 指向 `web.entry` 中的 React 组件命名导出，支持函数组件、类组件和 `memo`、`forwardRef`、`lazy` 等包装后的组件类型。外壳以 `<ModelSettings />` 渲染组件，组件无需声明必填 props。组件负责卡片内的设置字段和交互。
- 分区直接继承外壳的主题、Ant Design 的 CSP nonce、动效变量和 TanStack Query 的 `QueryClient`。可以使用 `@qisheng/ui-sdk` 公开的 `request` 和 `ApiError` 读写本插件接口并处理错误，也可以使用 `AppPluginState` 等公开组件。分区内的请求和交互错误由插件处理，外壳负责组件加载和渲染失败时的重试。
- 分区随设置页挂载。离开设置页或重试分区会卸载原组件，插件通过自己的接口持久化设置。

### 插件出网

- 在清单中依赖 `egress.v1.EgressService`，通过 `sdk/egress.NewClient(host)` 创建可复用的 HTTP 客户端。每个请求先解析路由，再从该路由独立的 HTTP 传输借用连接。HTTP/2 流仍走原路由，无进行中请求的传输进入空闲回收。客户端沿用 Windows 证书库，TCP、TLS 和代理协商共用 30 秒的建连预算，其余请求时限由调用方控制。
- `archlint` 检查 `plugins/` 下的 `http.DefaultClient`、`http.DefaultTransport`、`http.Get`、`http.Head`、`http.Post`、`http.PostForm`、`http.Transport` 的构造和隐式沿用默认传输的 `http.Client`。确需自管传输时，在用法所在行或上一行写 `//egress:exempt <原因>`。
- “网络”通过 `GET`、`PUT /api/egress/settings` 读写设置，通过 `POST /api/egress/settings/test` 用已保存的策略探测首跳。接口只接受 `server` 转发的用户请求。设置读接口只返回密码是否存在，测试的代理地址去掉凭据。写入时省略密码保留原值，空字符串清除。正向代理返回网关错误且无法确定响应来源时，显示代理已响应、目标连通性未确认。
- 设置读接口的 `systemProxy` 提供当前用户的只读 PAC 地址和按 HTTP、HTTPS 区分的系统手动代理地址。展示时省略地址中的用户名和密码，以及 PAC 地址的查询参数和片段。无法读取系统配置时省略 `systemProxy`，插件日志只记录错误码。

### 网页搜索与抓取

- `web_search` 仅接收非空搜索词 `query`。通过 `plugins.web.searchProvider` 指定网页搜索提供方的插件 ID，默认 `exa`。未就绪时返回错误，不转发给其他提供方。搜索词会发往选定服务。提供方的 `Search` 返回标题、完整 URL 和摘要，无法结构化时返回 `raw_text`。
- `web_fetch` 仅接收 `url`。初始网址及跨源跳转均由 `tools` 判定。协议、主机名、有效端口任一变化都须复核。主机名统一大小写、国际化域名和末尾的点，HTTP 的默认端口为 80，HTTPS 为 443。
- `web_fetch` 的请求、重定向和响应体读取共用 30 秒超时。纯文本、Markdown 和 JSON 最多 5 MiB。HTML 正文抽取在读取完成后同步执行，不计入请求超时，输入最多 2 MiB。超过上限时返回工具错误。
- `plugins.exa.endpoint` 默认为 `https://mcp.exa.ai/mcp`。覆盖时填写无凭据、查询串及片段的 HTTPS 地址。显式端口须为 1 至 65535 的十进制整数。仅 `localhost`、标准四段十进制的 `127.0.0.0/8` 地址和 `[::1]` 允许使用 HTTP，不接受 `127.1` 等简写。只使用可信端点，已保存的密钥会以 [Exa 支持的 x-api-key 请求头](https://exa.ai/mcp) 发给该端点，客户端不跟随重定向。配置文件不接受密钥。
- 设置页「网页搜索（Exa）」的 `GET` 和 `PUT /api/exa/settings` 成功时均返回生效的 `endpoint` 和 `hasApiKey`，不回显密钥。页面读取失败时须重试成功后才能写入，保存后直接显示 PUT 确认的状态。PUT 的 `apiKey` 和 `endpoint` 均可省略以保留原值。空串分别表示清除密钥、恢复官方默认端点。端点覆盖保存在插件数据库中，优先于配置文件，显式恢复默认后重启仍使用官方端点。非法端点返回 422 和 `EXA_ENDPOINT_INVALID`，不修改密钥或端点。
- 接口仅接受 `server` 转发的已登录用户请求，TCP 写入还需控制令牌。密钥只存于 `secrets` 的 `exa` 命名空间，名称为 `api_key`。端点或密钥变更后下次搜索重新建连。
- MCP 工具 `web_search_exa` 必须声明 `query`。仅当 `tools/list` 声明对应字段时才传入 `numResults`（8）和 `objective`（同搜索词）。断线重连一次，403 和 429 不自动重试。
- 常规测试只访问本地假服务。设置 `QISHENG_EXA_LIVE=1` 后运行 `go test -count=1 -v -run '^TestExaLive$' ./cmd/qisheng/integration`，以独立临时数据目录和默认系统代理策略验证免密钥搜索。

本次网页能力采用 `go-trafilatura/v2` v2.2.6（Apache-2.0）抽取正文，`html-to-markdown/v2` v2.5.3（MIT）将正文节点转为 Markdown，官方 [MCP Go SDK v1.9.1](https://github.com/modelcontextprotocol/go-sdk/blob/v1.9.1/LICENSE) 负责会话和协议。SDK 代码在转许可期间同时包含 MIT 和 Apache-2.0 贡献。

按 #154 引入或升级的模块版本核对上游许可文件，含测试与构建依赖。下表省略 GitHub 路径的 `github.com/` 前缀。

| 许可 | 本次引入或升级的其他模块（含直接依赖与间接依赖） |
|---|---|
| [MIT](https://opensource.org/license/mit) | `JohannesKaufmann/dom`、`dlclark/regexp2`、`forPelevin/gomoji`、`go-shiori/dom`、`gogs/chardet`、`golang-jwt/jwt/v5`、`mattn/go-colorable`、`rivo/uniseg`、`rs/zerolog`、`sebdah/goldie/v2`、`segmentio/asm`、`segmentio/encoding`、`sergi/go-diff`、`stretchr/testify`、`wasilibs/go-re2`、`wasilibs/wazero-helpers`、`yosssi/gohtml`、`yuin/goldmark`、`yuin/goldmark/v2` |
| [BSD-2-Clause](https://opensource.org/license/bsd-2-clause) | `andybalholm/cascadia`、`beevik/etree` |
| [BSD-3-Clause](https://opensource.org/license/bsd-3-clause) | `markusmobius/go-dateparser`、`markusmobius/go-py3langid`、`pmezard/go-difflib`、`yosida95/uritemplate/v3`、`golang.org/x/` 下的 `mod`、`net`、`oauth2`、`sync`、`sys`、`term`、`text`、`time`、`tools` |
| [Apache-2.0](https://www.apache.org/licenses/LICENSE-2.0) | `markusmobius/go-htmldate`、`tetratelabs/wazero` |
| 多种许可 | `markusmobius/go-dateutil/v2`（BSD-3-Clause，部分代码另有 Apache-2.0）、`go.yaml.in/yaml/v3`（MIT、Apache-2.0） |

以上模块可在公开仓库引用。分发包含这些组件的源码或二进制时，按实际包含的组件保留版权、许可、免责声明及适用的 NOTICE，注意 `go-dateparser` 的附加许可、`go-re2` 的测试代码声明与 `wazero`、YAML 的 NOTICE。

### MCP 服务设置

- `GET /api/mcp/servers` 返回设置快照，包含非敏感配置、`hasCredentials`、连接状态、错误提示和已发现工具的原名与分级。设置页每 2 秒刷新。创建用 `POST /api/mcp/servers`（201），替换或删除用 `PUT`、`DELETE /api/mcp/servers/{id}`，手动重连用 `POST /api/mcp/servers/{id}/reconnect`。所有 TCP 写操作同时要求登录 Cookie 和本次登录会话的控制令牌。
- `config` 必填服务名称，`enabled` 省略时启用。本机填写 `command`，可附 `args`、`cwd` 和普通 `env`，密钥放在 `credentials.secretEnv`。远程填写 HTTP(S) `url`，禁止内嵌用户信息或片段，查询串整体作为凭据保存，读取只返回净地址。Bearer 令牌和自定义请求头分别用 `credentials.token` 与 `credentials.headers`。
- 写入时省略凭据且地址不带查询串会保留原凭据，传空对象清除。提供新凭据或带查询串的地址会替换整包。更换协议、主机或有效端口时须清除或重填凭据。删除服务同时删除对应密钥。
- 远程凭据绑定协议、按 IDNA 转为 ASCII 的主机名和数值化有效端口。目标不匹配或缺少绑定信息时须重填凭据。提交设置期间客户端断开，服务仍会在限时内完成提交或补偿。
- MCP 工具调用不自动重放。遇到 `HeaderMismatch` 时撤下旧目录，重连后按新定义重新评估审批。标准输入写入阻塞时，调用超时或取消会回收该服务的进程树。
- MCP 的一次批准指纹绑定随配置持久化的配置代次、原始工具定义（含标题、描述、输入结构和完整 `annotations`）及映射后的分级、并行声明和目的地参数。插件重启、同配置手动重连或同连接内刷新目录时，配置与定义未变的工具保留原版本，挂起批准继续有效；任何配置或凭据修改（包括换地址、换命令/参数/环境或仅换令牌）都会生成新的配置代次使旧批准失效。携带旧批准重入时先核验指纹，定义变化后即使降为只读也须重新批准。新发起的只读调用按正常规则评估。
- `tools` 将本次评估使用的 `ToolDefinition.mcp_definition_version` 原样写入 `Execution.mcp_definition_version`。MCP 选择会话时按服务 ID、原名和版本核对，版本缺失或不匹配时拒绝派发，`CallTool` 返回 `TOOL_DEFINITION_CHANGED`，调用方须重新评估。一次返回中只要含有文本、图片以外的内容，整批返回工具错误，避免交付不完整的结果。

### 模型服务设置

- `GET /api/models/presets` 读取内置预设。`GET`、`POST /api/models/providers` 分页读取或登记服务，服务详情用 `GET`、`PUT`、`DELETE /api/models/providers/{id}`。写入时省略 API Key 保留原值，空字符串清除。读接口仅返回 `hasApiKey`。附加请求头用于非认证字段。
- 登记和编辑模型服务可传入 `retryPolicy.maxAttemptsBeforeOutput`（0–4）和 `retryPolicy.maxAttemptsAfterOutput`（0–5），次数不含首次请求。策略中省略某项时采用默认上限，零表示禁用该类重试。编辑时省略整个 `retryPolicy` 保留原策略，传入空对象则恢复两项默认值。服务列表和详情返回 `circuitState`。
- `POST /api/models/providers/{id}/remote-models` 拉取模型并补齐目录能力，`POST /api/models/providers/{id}/models` 批量登记模型。服务详情包含已登记模型。单个模型经 `GET`、`PUT`、`DELETE /api/models/providers/{id}/models?modelId=...` 读写，模型 ID 作为查询参数编码。
- `POST /api/models/providers/{id}/test-connection` 使用已保存的设置探测连接。响应中的 `error` 表示诊断失败，`revision` 对应探测时使用的服务配置版本。Chat Completions 通常读取 `/models`，OpenRouter 的公开列表不检查密钥，连接探测改用其 `/key`。自建服务如果开放匿名模型列表，测试成功只验证列表可达。
- Anthropic Messages 的服务地址填写 `/v1` 之前的部分，例如 `https://api.anthropic.com`。模型列表经 `GET /v1/models` 按游标读取，连接测试读取第一页。Kimi 和 DeepSeek 的官方兼容地址分别使用同一主机的 `/v1/models` 和 `/models`，并使用 Bearer 认证。兼容服务如果只实现会话接口，可以使用预设模型或手动登记模型。
- 模型服务与模型的 `compatibility` 均可填写布尔开关，模型值优先。`supportsToolResultImages` 控制工具结果图片是否内联，Chat Completions 缺省为否，Gemini 按主版本是否至少为 3 判定。`supportsStrictMode` 控制是否支持工具定义的 `strict` 请求，Gemini 缺省同样按主版本判定，其他三种协议缺省支持。普通工具不会开启严格模式。
- `ChatRequest.tool_choice` 有工具时缺省为 `AUTO`，`NONE` 禁用调用，`REQUIRED` 要求调用工具，`NAMED` 必须指定已下发的工具名。`ChatResponse.event.run_finished.error.code` 中的 `MODEL_VISION_UNSUPPORTED`、`MODEL_IMAGE_TOO_LARGE`、`MODEL_IMAGES_TOTAL_TOO_LARGE`、`MODEL_ATTACHMENT_INVALID`、`MODEL_TOOL_CHOICE_INVALID` 分别代表不支持新图、单张超限、请求图片合计超限、附件无效或工具选择无效，均不可重试。
- `GET`、`PUT /api/models/default` 读取或设置新会话的默认模型。首次登记可用模型、删除或停用默认模型后，按服务 ID、模型顺序与模型 ID 选取第一个启用的模型。新会话把创建时的选择写入日志，之后每次请求按该模型的当前能力校验。`ask` 和 `continue` 接受可选的 `thinkingLevel`，档位不受支持时返回 422，无提问入日志。`continue` 也接受空请求体，使用模型的默认思考设置。

## 命名

业务名词以 [CONTEXT.md](../CONTEXT.md) 为准，一个概念全项目只用一个英文名词；新名词先写进 CONTEXT.md 再使用。

### Go

| 对象 | 写法 | 说明 |
|---|---|---|
| 插件目录与包名 | 与插件 ID 相同：小写字母开头，只含小写字母和数字，2–32 位。业务插件用复数名词，如 `notes`、`todos`、`conversations`，不可数名词保持原形，如 `knowledge`、`usage`；框架层插件和提供方插件用角色名或产品名，如 `server`、`shell`、`auth`、`openai`、`llamacpp` | Go 包名不能含短横线，因此不用 skill 的“短横线目录”；保留的 ID 见 ADR-0020 |
| 分层文件 | `handler.go`（入口层）、`service.go`（管理层）、`rules.go`（执行层）、`repository.go`（读写数据库）、`api.go`（调用外部 HTTP 接口）、`types.go`、`errors.go` | 按 skill 的 Go 写法 |
| 按功能点拆分 | `<功能点>_<层>.go`，如 `ingest_service.go` | Go 文件名习惯用下划线 |
| 机制文件 | 按机制命名，如 `dpapi_windows.go`、`window_windows.go` | 用于平台适配、运行时等没有业务层归属的实现 |
| 平台变体 | Windows 用 `_windows.go`；其他平台的共同实现用 `_other.go`，并加 `//go:build !windows` | 与构建变体组合时，平台后缀放在构建后缀之后，显式约束用 `&&` 合并 |
| 构建变体 | 开发用 `_dev.go` 和 `//go:build dev`，发布用 `_release.go` 和 `//go:build !dev`，端到端构建用 `_e2e.go` 和 `//go:build e2e` | 构建标签替换同一机制时，沿用相同的基础文件名。如 `webview2_windows.go` 加 `//go:build !e2e`，与 `webview2_e2e_windows.go` 配对 |
| 测试文件 | 按被测文件或行为命名，以 `_test.go` 结尾，如 `hook_test.go`、`supervision_test.go` | 平台后缀在 `_test.go` 之前；`e2e/` 中的测试直接用构建约束声明 `e2e` |
| 入口层与管理层函数 | `Get<Entity>`（查不到返回 NOT_FOUND 错误）、`List<Entities>`、`Count<Entities>`、`Create<Entity>`、`Update<Entity>`、`Delete<Entity>`，业务动作用动词加实体名，如 `Archive<Entity>` | 导出与否按 Go 规则决定首字母大小写 |
| 数据访问层函数 | `find<Entity>By<Field>`（查不到返回空）、`find<Entities>`、`count<Entities>`、`insert<Entity>`、`update<Entity>`、`delete<Entity>` | |
| 执行层函数 | 计算用 `calculate`，校验不通过就返回错误用 `assert`，判断用 `is`、`has`、`can`，返回变化后的新值用 `apply` | |
| 缩写 | `ID`、`URL`、`HTTP` 全大写，如 `noteID` | Go 惯例；JSON 字段仍是 `noteId` |

### 契约（Protobuf）

- 包名为 `<插件>.v1`；服务为 `<Entity>Service`；方法与 Go 函数同名，如 `GetNote`、`ListNotes`；请求与响应为 `<方法>Request`、`<方法>Response`。敏感能力拆成单独的服务，因为插件能做什么由它依赖哪些服务决定（ADR-0020）。
- 字段名用小写下划线（Protobuf 风格），JSON 映射后为小驼峰；数值字段带单位后缀，如 `timeout_ms`、`size_bytes`。
- 事件主题为 `<插件>.<实体>.<动作过去式>`，如 `knowledge.document.ingested`，对应的消息为 `DocumentIngested`。发布方使用本插件 ID 作前缀，后两段以小写字母开头，可含小写字母、数字和下划线。
- 扩展点提供方可在清单的 `provides` 条目中填写 `declaration`（`google.protobuf.Struct`）。单条声明的 Protobuf 编码最多 64 KiB。内核在加载插件前按清单、依赖和配置阶段的实际状态记录，预留正常首启的加载、运行记录及进程外 PID，若 `ListPlugins` 快照的编码上界超过 4 MiB 则拒绝启动。扩展点拥有方定义声明格式，声明依赖 `kernel.v1.PluginService` 后按提供方插件 ID 调用 `GetPluginManifest`，按 `service_name` 找到对应条目并自行校验。内核原样传递，保留未设置和空对象的区别。
- 钩子契约同时设置 `option (kernel.v1.extension_point) = true` 和 `option (kernel.v1.hook) = true`。处理方在对应的 `provides` 条目填写 `order`、`failure_policy` 和 `timeout_ms`。`order` 升序，相同时按插件 ID 排列。超时省略时为 5 秒，显式值的范围为 1–60000 毫秒。失败策略默认继续，可设为 `HOOK_FAILURE_POLICY_BLOCK`。
- `tools.v1.ToolProvider` 的 `declaration` 只接受一种声明。静态插件列出精确名称，如 `{"toolNames":["web_search","web_fetch"]}`。名称以插件 ID 和下划线开头，后续各段只含小写字母与数字，以单个下划线分隔，不允许空段。仅 `tools` 的内置时间工具例外，沿用 `current_time`。名称最多 64 个字符，静态重名或使用保留前缀会导致注册失败。
- 只有插件 ID `mcp` 可以声明 `{"prefix":"mcp__"}`。它在 `Describe` 中提供原始工具名、稳定的服务 ID、服务名、按标记映射的分级和并行声明。注册表生成 `mcp__<服务>__<工具>`，将 ASCII 字母、数字、下划线之外的字符替换为下划线，过长或规范化冲突时附上取自服务 ID 和原名的 12 位 SHA-256 十六进制后缀，总长不超过 64。重复、撞保留名或仍然冲突的项跳过并记录警告。提供方执行前应核对 `sdk.CallerID` 为 `tools`。

- 定义无效的外部工具（如输入结构无法编译）会逐项跳过并记录警告。无法取得 MCP 插件清单或目录时，其他提供方仍可用。单次工具文本输出累计不得超过 64 MiB，超限返回 `TOOL_OUTPUT_TOO_LARGE` 并放弃临时文件。

### 前端

| 对象 | 写法 |
|---|---|
| 页面组件 | `<Entity>ListPage.tsx`、`<Entity>DetailPage.tsx` |
| 界面组件 | 以单数实体名开头，如 `<Entity>Form.tsx`、`<Entity>Table.tsx` |
| 公共界面组件 | 以 `App` 开头，如 `AppEmptyState.tsx` |
| 管理层 Hook | `use<Entities>.ts` |
| 执行层、数据访问层、类型 | `<module>.rules.ts`、`<module>.api.ts`、`<module>.types.ts`（接口类型来自生成代码，这里只放界面自己的类型） |
| 目录 | 小写短横线 |
| CSS 类名 | BEM：`<block>__<element>--<modifier>` |
| 测试文件 | 被测文件名加 `.test`，如 `notes.rules.test.ts` |

管理层 Hook 基于 TanStack Query（外壳提供唯一的 `QueryClient`），页面路由用 React Router v7。

同一个业务操作从前端到后端用同一个函数名，如前端 `createNote` → 后端 `CreateNote` → 数据访问层 `insertNote`。

### 数据库与其他

- 表名为小写下划线复数，如 `notes`、`note_versions`；外键为单数表名加 `_id`；时间列以 `_at` 结尾，存 UTC 的 RFC 3339 字符串（毫秒精度，可按字典序排序）；布尔列以 `is_` 开头；主键为 UUIDv7 字符串。密钥由所属插件和密钥名标识，`secrets` 表使用 `(plugin_id, name)` 作为联合主键。
- 数据库列与 JSON 字段之间的命名转换只在数据访问层完成。
- SQLite 迁移在插件的 `migrations/` 下用四位版本号命名，如 `0001_create_notes.sql`。从 1 开始连续编号，发布后只追加新脚本。每个脚本可包含多条 SQL，事务边界和 `PRAGMA user_version` 由 SDK 管理，脚本中禁止自行提交、回滚或改写版本。脚本和版本号在同一个事务中提交，出错回滚该版本，已提交版本仍保留。数据库版本高于插件支持范围时，插件启动失败。
- 错误码为 `<ENTITY>_<原因>`，如 `NOTE_NOT_FOUND`。
- 环境变量为 `QISHENG_<NAME>`；前端为 `VITE_<NAME>`。

## 接口约定（本项目取值）

- **路径**：`/api/<插件>/...`，小写短横线。插件的主资源直接挂在前缀下（如 `/api/notes/{id}`），其他资源用子路径（如 `/api/knowledge/bases/{id}/documents`）；无法映射为增删改查的动作用 `POST` 子路径，如 `POST /api/conversations/{id}/runs/{runId}/stop`。
- **路径分配**：`/api/<插件>/…` 为插件接口；`/plugins/<插件>/…` 为插件前端包的静态文件（文件名带内容哈希，长期缓存）；`/healthz`（进程存活）和 `/readyz`（关键插件都已运行）免登录、不含细节；其余路径交给外壳的单页应用，插件页面按插件 ID 分区（如 `/system/plugins`），外壳使用 `/` 和 `/settings`。
- `POST /login` 接收公共消息 `common.v1.LoginToken`，成功时设置 `HttpOnly`、`SameSite=Strict` 登录 Cookie，响应的 `data` 为公共消息 `common.v1.LoginResponse`，包含本次登录会话的 `controlToken`，并设置 `Cache-Control: no-store`。再次取得控制令牌需要兑换新的登录令牌。受保护的 TCP 请求在登录会话缺失或失效时返回 `401 UNAUTHORIZED`。经本机套接字且未提供 `Authorization` 的请求，以用户本人和命令行客户端进入插件处理器。认证系统可在读取请求中刷新登录活动时间。
- 本机套接字要求两端属于同一 Windows 用户且提权状态一致。客户端校验运行目录后先比对实例记录中的 `elevated`，连接建立后双方用对端进程令牌核验实际身份与权限。出现权限差异时，以已有实例的运行权限重新执行 `qisheng status`、`qisheng open` 或启动桌面版（ADR-0014）。
- `qisheng status` 通过本机套接字调用 `GET /api/server/status?details=runtime`，接口返回插件的运行方式 `executionMode` 及进程外 PID，并以 `PLUGIN_STATE_DISABLED` 表示已停用。省略查询参数时沿用旧版响应字段，已停用以 `PLUGIN_STATE_UNLOADED` 表示。
- `GET /api/system/plugins` 返回每个插件的 `executionMode`、`pid`、`protected`、`critical`、`restartCount`，以及快照的 `kernelStartedAt` 和 `lastSequence`。`system` 通过内核的 `PluginService.WatchPluginStates` 订阅状态变化，前端用 `GET /api/system/plugins/events?after=<lastSequence>` 接续快照。流中的 `plugin_state_changed` 事件用变化序号作 ID，数据为 `system.v1.WatchPluginStatesResponse`。重连时 `Last-Event-ID` 优先于 `after`，游标仅适用于本次内核运行。无游标时从第一条记录开始，格式无效或超过本次最新序号时返回 `422 PLUGIN_EVENT_CURSOR_INVALID`。
- `POST /api/system/plugins/{id}/{action}` 仅接受由 `server` 转发的已认证用户。TCP 请求同时携带登录 Cookie 和 `X-Qisheng-Control-Token`。有有效登录会话但控制令牌缺失或无效时返回 `403 CONTROL_TOKEN_REQUIRED`，请重新运行 `qisheng open` 或重启桌面窗口。前端调用 UI SDK 的 `request` 时设置 `requireControlToken: true`，自动从当前来源的 `localStorage` 附加该请求头。经认证的本机套接字请求无需控制令牌。动作包括 `preview-disable`（返回按卸载顺序排列的 `affectedPluginIds`）、`disable`、`enable`、`retry`。后三者成功时返回 `data: null`，内核的 `PLUGIN_PROTECTED`、`PLUGIN_NOT_FAILED` 和 `PLUGIN_CONFIG_INVALID` 按原业务错误返回。插件不在组合中时返回 `404 PLUGIN_NOT_FOUND`。
- 插件可在清单的 `http.control_token_path_prefixes` 声明所属 `/api/<插件>/` 下的规范路径前缀。每项以斜杠结尾且不得重复。`server` 按解码后的路径为 TCP 的 POST、PUT、PATCH 和 DELETE 校验登录会话绑定的控制令牌，转发前统一移除该请求头。
- `GET /healthz` 用 HTTP 200 表示进程存活，响应体为空。
- **响应体**：`{ code, message, data }`，`code` 与 HTTP 状态码一致。无数据的成功响应返回 `data: null`，前端调用 `request(path, null, init)`。失败时加 `errorCode` 和 `traceId`，字段校验失败时再加 `errors`。
- **类型来源**：请求体、有数据的成功响应和 SSE 的 `data` 都是插件 proto 包中定义的消息，按 protojson 编码；前端类型由 `task gen` 用 protobuf-es v2 生成，不手写（ADR-0015）。protojson 会省略零值字段，`*.api.ts` 收到 JSON 后用 `fromJson` 转成带默认值的消息再交给界面；int64 在前端是 bigint，计数类字段尽量用 int32。
- **字段校验失败**：422。
- **分页**：游标分页 `{ items, nextCursor }`，`nextCursor` 为 `null` 表示没有更多；查询参数为 `cursor`、`limit`（默认 20，最大 100）。
- **通用错误码**：`VALIDATION_FAILED`、`UNAUTHORIZED`、`FORBIDDEN`、`NOT_FOUND`、`CONFLICT`、`RATE_LIMITED`、`INTERNAL_ERROR`、`UPSTREAM_UNAVAILABLE`。
- **耗时操作**：返回 202，`data` 给出任务的查询地址，如上传文档后的入库任务。
- **数据格式**：时间为 RFC 3339 UTC，毫秒精度；ID 为 UUIDv7 字符串；语言为 BCP 47 标签，如 `zh-CN`。
- **SSE**：`Content-Type` 为 `text/event-stream`；持久事件的 `id` 是会话内的事件序号，条目增量的 `id` 是“事件序号.增量序号”（如 `12.37`）；`event` 是事件类型（运行开始、条目开始、条目增量、条目完成、运行结束等，见 ADR-0012），`data` 是 JSON。断线后客户端带上 `Last-Event-ID` 重连续传；建立连接之前发生的错误仍返回统一响应体。
- 会话流的增量以前一条持久事件序号为前缀，流中的续传游标按发送顺序推进。浏览器首次连接用 `after` 传入详情响应的 `lastSequence`。浏览器若终止了自动重连，重新订阅时也可用 `after` 提交上次收到的游标。重连时 `Last-Event-ID` 优先于 `after`。需要恢复未落盘内容时，`items_snapshot` 的 ID 标记快照所覆盖的最后位置，`data` 中的 `itemsSnapshot` 替换客户端持有的未落盘条目和重试进度。
- 会话列表流和详情流都用 `conversation_list_changed` 通知会话的新建、改名、删除、运行状态变化与归档索引同步失败，`data` 为 `ConversationListEvent`。列表通知沿用所在流当前的 SSE ID。订阅者在连接建立和收到通知时读取列表。当前会话收到删除通知或详情返回 404 时，页面回到列表并连接全局流。
- 会话改名用 `PATCH /api/conversations/{id}`，请求体由 `RenameConversationRequest` 定义。标题去掉首尾空白后须为 1 到 30 个字的单行文本。软删除和撤销分别用 `DELETE /api/conversations/{id}` 和 `POST /api/conversations/{id}/restore`，已有目标状态时直接成功。运行中的会话需先停止再删除。
- `POST /api/conversations` 可传 `projectId` 创建项目会话，空请求体或省略此字段时创建日常会话。项目列表和登记使用 `GET`、`POST /api/conversations/projects`。项目详情、改名和移除使用 `GET`、`PATCH`、`DELETE /api/conversations/projects/{id}`。首次登记返回 201，重复登记返回 200 和原项目。排序用 `POST /api/conversations/projects/{id}/move`，在请求中指定 `beforeProjectId`，省略时移到最后。
- `POST /api/conversations/projects/pick-directory` 只接受经认证的桌面窗口请求。系统对话框取消时返回成功和空目录。项目列表通过 `canPickDirectory` 告知当前客户端是否可以打开系统对话框。
- `GET /api/conversations/{id}/export` 以 `application/x-ndjson` 和附件文件名 `<会话ID>.jsonl` 返回原始日志。导出包含用于恢复校验的完整 `ToolEvaluation` 和审批指纹。详情接口和 SSE 不返回指纹。
- 浏览器会话流在写出实时事件、日志补发和条目快照时省略条目的 `providerData`。会话日志和模型回放保留原始专有数据。
- 日志写入失败时，已受理的会话运行可发送 `run_storage_failed`，携带 `CONVERSATION_STORAGE_FAILED`。通知不分配持久事件序号，页面据此退出等待并显示存储问题。
- 会话重试使用持久事件 `item_invalidated` 和 `retry_scheduled`。后者记录重试序号、适用上限、等待毫秒数及失败原因。后续增量以最新持久事件的序号作为 SSE ID 的前缀。
- **SSE 辅助**：用 `httpx.LastEventID(r)` 读取续传位置。先完成鉴权和参数校验，再调用 `httpx.NewSSEWriter(w, r)` 写出流响应头。用 `errors.Is(err, httpx.ErrSSEHead)` 识别已处理的 `HEAD` 请求并直接返回。取得写入器后立即登记 `defer stream.Close()`。`stream.WriteEvent(id, event, message)` 原样写入符合 SSE 单行要求的 ID 和事件类型，用 protojson 编码消息并逐条刷新。写入器设置 `Cache-Control: no-store`，每空闲 15 秒刷新一条注释心跳。处理器用 `stream.Context()` 等待事件，客户端断开时结束处理。流建立后遇到事件源或写入错误时，先显式调用 `stream.Close()` 等待心跳退出，再调用 `httpx.WriteError(w, r, err)` 让隧道中止响应，随后返回。心跳失败的原因可从 `context.Cause(stream.Context())` 取得。
- 审批模式使用 `common.v1.ApprovalMode`。模板的 `PUT /api/agents/control/default/approval-mode` 接受 `mode`，会话的 `PUT /api/conversations/control/{id}/approval-mode` 接受 `mode` 和 `viewRevision`。显式传 `APPROVAL_MODE_UNSPECIFIED` 清除覆盖。两个 `control/` 前缀的 TCP 写入都需要登录 Cookie 和同一登录会话的控制令牌。
- 会话详情返回 `approvalMode`（下次运行）、`runApprovalMode`（快照）、`runStatus`、`steps`、`maxSteps`、`pendingApprovals`、`unknownCalls` 和按调用 ID 索引的 `toolActivities`。挂起时使用 `activeRunId`，停止或中断后使用 `lastRunId`。工具活动含运行 ID、派发和完成时间及可选的 `spill`。全文由 `GET /api/conversations/{id}/runs/{runId}/tools/{callId}/spill` 按当前分支引用返回 UTF-8 纯文本，沿用登录 Cookie。
- `POST /api/conversations/control/{id}/runs/{runId}/{action}` 使用详情的 `viewRevision`，成功返回 202 和原 `runId`、`eventsUrl`，过期视图或运行状态冲突返回 409。请求和响应在 `conversations.v1` 定义，通过既有 HTTP 隧道提供。

  | 动作 | 请求与效果 |
  | --- | --- |
  | `approvals` | 在 `WAITING_APPROVAL` 时提交 `decisions` 数组，每项含 `approvalId`、`approved`，始终允许时再传 `scope`（域名、工具或 MCP 服务）。可逐项或一次提交多项，最后一项决定后续跑。目标和来源只取日志中的评估。 |
  | `resume` | 恢复停止或中断的工具运行。每个结果未知项在 `choices` 中提交 `callId` 与 `action`，取值为 `RECOVERY_ACTION_RETRY` 或 `RECOVERY_ACTION_SKIP`。 |
  | `extend` | 在 `WAITING_CONTINUATION` 时追加步数。原 `POST /api/conversations/{id}/continue` 仍用于另起运行接着写。若有未闭环的调用，旧入口返回 409 和 `TOOL_RECOVERY_REQUIRED`。 |

- 工具循环持久事件通过会话 SSE 续传，包括 `tool_step_started`、`tool_dispatched`、`approval_requested`、`approval_decided`、`run_paused`、`run_resumed`、`tool_result_unknown`、`tool_recovery_decided`、`approval_mode_changed`。审批请求的 `run.approvalRequested` 关联审批 ID 和调用 ID，`evaluation` 提供风险、原因和目的地来源。详情与 SSE 均省略批准指纹。工具结果沿用 `item_completed`，截断时同一事件带 `spill`。

- **插件之间（gRPC）**：使用 gRPC 标准状态码。项目业务错误的 `google.rpc.ErrorInfo` 详情使用 `qisheng` 域，`reason` 保存业务错误码，`metadata.http_status` 保存 HTTP 状态。`errs.FromGRPC` 从详情还原业务错误，供调用方获取错误码和可展示消息，也供后续 `server` 转换统一响应体。
- **HTTP 辅助**：插件使用 `sdk/httpx` 的 `DecodeJSON` 和 `WriteJSON` 读写 protojson 数据。在处理器中调用 `WriteError` 并结束处理，隧道会把错误交给 `server` 转换。访问日志记录请求 ID、方法、路径、状态和耗时，省略请求头与查询串。客户端在响应头发出前取消时仅在访问日志记为 499，已经发出响应头时保留实际状态。
- **安全**：GET、HEAD、OPTIONS 请求不得改动数据。TCP 请求的 Host 必须与实际监听地址一致，采用绝对形式请求目标的请求也拒绝，统一返回 `400 INVALID_HOST`。跨源写请求返回 `403 CROSS_ORIGIN_REQUEST`。由 `net/http` 在进入 HTTP 处理器前拒绝的报文（如完全缺失 Host 头的 HTTP/1.1 请求）使用标准库的协议错误响应。AF_UNIX 不做 Host 和跨源检查。两种监听的应用响应都由 `server` 统一设置安全响应头和 CSP，且不开放 CORS。
- **前端资源**：CSP 只放行当前来源，插件前端包的字体、脚本和图片随包提供。渲染外壳时通过 `httpx.CSPNonce(r)` 取得本次响应的随机 nonce，为内联 import map 和 Ant Design 注入的样式设置同一个值。带 nonce 的入口 HTML 需按请求渲染。生产路由中，主页面严格 CSP 一字不放宽；M3 唯一登记的受控生产路由例外为 Mermaid 专用无状态沙箱页 `/plugins/conversations/mermaid-frame.html`（[ADR-0007](adr/0007-desktop-shell-over-local-http.md)、[ADR-0027](adr/0027-agent-tool-runtime-and-rich-rendering.md)），须同时满足五条硬约束：① 服务端响应头强制附带 CSP `sandbox allow-scripts`（不含 `allow-same-origin`），仅对该页设置 `frame-ancestors 'self'` 与 `style-src 'self' 'unsafe-inline'`；② 沙箱帧仅接受 `event.source === window.parent` 的消息；③ 一张图一个帧，父页面通过 `postMessage` 传入受长度限制的源码，帧被导航走或超时/异常时立即销毁重建；④ 沙箱帧仅回传渲染尺寸与状态，SVG 始终留在帧内不进入主页面 DOM；⑤ 帧页免登录且不含用户数据，在全局 `Cross-Origin-Resource-Policy: same-origin` 下脚本要么以带 nonce 的内联脚本输出，要么仅对该帧专用静态脚本放宽 CORP 并以普通 `<script>` 加载（不使用需要 CORS 的 ES module）。
- **请求 ID**：每个进入 HTTP 处理器的请求生成 UUIDv7 请求 ID，写入响应头 `X-Request-Id` 并带进日志。

## 体验原则

按 modular-development skill 的体验原则执行，本项目的重点：

- **流式反馈**：提交提问后 100 毫秒内出现回答占位和进行中状态；检索、工具调用、思考过程以可折叠的步骤展示进度。
- **审批就地进行**：审批请求出现在会话流中对应的工具调用处，按钮写清后果，如“允许删除 3 个文件”，并提供“仅本次允许”以及“始终允许该工具 / 该外部 MCP 服务”放行选项（工具/外部 MCP 服务级放行规则不豁免动态目的地校验，见 [ADR-0009](adr/0009-egress-by-destination.md)）；访问未知目的地网址时，另提供“始终允许这个域名”，生成域名放行规则。当前审批模式显示在输入框旁，可以随时切换，“完全访问”用醒目的颜色标出；后台会话等待审批时发桌面通知。
- **后台任务不打断**：入库和自动化的进度显示在对应列表的条目上，完成或失败用不抢焦点的轻提示；失败的条目直接提供重试。
- **按能力决定控件**：当前模型不支持看图时，上传图片的按钮禁用，悬停提示说明原因；能否操作以后端返回的结果为准。
- **可撤销**：删除会话、笔记、文档等先软删除，并在提示中提供撤销；清空知识库这类不可撤销的操作需要二次确认，确认按钮写清后果。
- **阅读不被打断**：回答流式输出时，只有停留在底部才自动滚动；新内容到达时给出提示，不把正在看的内容顶走。

## 设计变量与动效

- 颜色、间距、字号、圆角用 Ant Design 的主题变量统一定义，放在 `web/packages/ui-sdk/src/theme/`；各插件只引用主题变量。提供浅色和深色两套主题，默认跟随系统，设置页可以切换；主色用 Ant Design 默认的蓝色，中文字体用系统的“Microsoft YaHei UI”。
- 动效变量放在 `web/packages/ui-sdk/src/styles/motion.css`，取值采用 modular-development skill 的 `motion-tokens.css`：时长分四档，100 ms 用于按下、悬停等即时反馈，160 ms 用于小元素切换，240 ms 用于面板和弹层的进出，360 ms 用于页面切换；缓动分进入、退出、连续变化三条；系统开启“减少动态效果”时，较长的时长降为 160 ms。Ant Design 自带的动效通过主题变量对齐到这组取值。
- 组件库为 Ant Design + Ant Design X，通过 `ConfigProvider` 的主题变量接入设计变量。

## Git

- **分支**：`main` 加短期分支：`feat/<插件>-<简述>`、`fix/<插件>-<简述>`、`hotfix/<简述>`；文档和杂项用 `docs/<简述>`、`chore/<简述>`。`<简述>` 用小写英文和短横线，一个分支只做一件事。
- **提交信息**：Conventional Commits，格式为 `<类型>(<范围>): <说明>`。范围写插件名，说明用中文、以动词开头，正文说明为什么改。
- **合并**。`main` 只通过合并请求更新（仓库的首个初始化提交除外），由规则集保护：禁止直接推送、强推和删除，只允许压缩合并，合并后自动删除分支。Linux 并行执行 `build`（契约代码核对、前端构建与 Windows 交叉编译）、`verify`（执行 `task verify:linux`，含面向 Windows 的静态检查、`buf breaking` 和 `task test` 的可移植双模式测试）和 `race`（`task test:race` 进程内竞态检测）。`build` 完成后，Windows 并行执行 `e2e-go`（配置结构核对、`task test:plugin-modes` 与 Go 端到端测试）及 `e2e-web`（3 分片 Playwright Chromium 测试）。合并前必须通过汇总全部作业的 `check` 门禁，检查不按改动路径跳过。仓库公开（[ADR-0022](adr/0022-public-repository.md)），提交一律使用 GitHub 的 noreply 邮箱。
- **合并请求**：标题沿用提交信息的格式；描述写明改了什么、为什么改、如何验证、影响范围和未验证项；发起前 `task check` 全部通过。

## 错误、日志与配置

- **错误**：统一错误类型在 `sdk/errs`，包含 `errorCode`、HTTP 状态、gRPC 状态和可直接展示的 `message`。插件在 `errors.go` 中定义自己的错误，由 `server` 插件转换为统一响应体。未预期的错误返回 500 和 `INTERNAL_ERROR`，详细信息只写入日志。每处错误要么处理并记录日志，要么用 `fmt.Errorf("…: %w", err)` 补充上下文后返回。报错中的文件和目录路径统一用 `%s` 输出，避免 `%q` 把 Windows 路径中的反斜杠显示成双反斜杠。
- **跨插件写操作**。M0 的内存广播用于允许丢失的通知。M5 接入事务性发件箱后，会改变其他插件状态的领域事件与业务数据写入同一事务，由投递器送达。接收方通过 SDK 的 `inbox` 表按事件 ID 去重，并按实体版本号丢弃过期事件。
- **日志**。只用插件实例提供的 `*slog.Logger`，它会自动带上插件 ID 和追踪 ID。日志按本地日期以 JSON 行写入 `<数据目录>/logs/qisheng-YYYY-MM-DD.log`。启动及换日后的首次写入会清理归档，保留当天及之前 13 个自然日。控制台版同时向标准错误输出文本。日志不记录密钥和会话正文。
- 两种运行方式的 RPC 拦截器记录 `plugin_id`、`caller_id`、方法、UUIDv7 `request_id`、状态和耗时，不记录消息正文。未预期的处理错误与 panic 仅在日志中记录细节，调用方统一收到 `INTERNAL_ERROR`。进程外插件的结构化日志和标准输出、标准错误由宿主统一标记 `plugin_id`。崩溃诊断保留至多 16 KiB 的 stderr 尾部，排除已识别的结构化 DEBUG 和 TRACE 日志，清洗后标为不可信内容。
- HTTP 开始监听时记录 `plugin_id=server` 和 `addr=127.0.0.1:<端口>`，可用该地址请求健康检查。
- **配置**：组合文件 `profiles/<组合>.yaml` 用 `plugins` 列表选择插件，每个条目可填 `id`、`critical`、`stopOnRuntimeFailure`、`enabled`、`mode`、`config`。可选的用户文件 `<数据目录>/config.yaml` 用 `plugins` 映射按插件 ID 填写配置字段，并可在同一层覆盖 `enabled` 和 `mode`。对象深合并，数组和标量整体替换。组合中没有的插件 ID 会被忽略并记录警告。
- **运行方式**。`mode` 可填 `in_process` 或 `out_of_process`，缺省为 `in_process`，修改后重启生效。M2 仅 `server` 和 `desktop` 不支持进程外运行，指定 `out_of_process` 时启动报错。发布版桌面程序须和 `qisheng.exe` 放在同一目录，供 `qishengw.exe` 启动 `plugin-host --plugin <id>`。
- **存储目录**。`storage.dataDir` 是内部必填字段，应用入口在校验插件配置前注入当前实例的数据目录。生成公开的 `config.schema.json` 时排除此字段。在组合或用户配置中设置该字段会导致启动报错。
- **启停**：`enabled` 缺省为 `true`。内核按组合、用户配置和 `<数据目录>/state/plugins.json` 的顺序应用启停状态，后者覆盖前者。状态文件按插件 ID 记录布尔值，启停操作只更新该文件。组合或用户文件将关键插件或 `system` 设为停用时，启动报错。历史状态文件中的受保护插件停用项会被忽略并记录警告。
- `plugins.conversations.runTimeoutMs` 设置单次会话运行的最长时间，单位为毫秒，范围为 1–2147483647，默认 1800000（30 分钟）。该时限与 HTTP 订阅独立，超时时取消上游并记录失败。
- `plugins.conversations.maxSteps` 设置单次会话运行最多推进的工具步数，范围为 1–2147483647，默认 25。交互会话达到上限后暂停并进入 `RUN_STATUS_WAITING_CONTINUATION`，可按原额度追加步数。
- `critical: true` 控制插件启动失败时的整体关停。`stopOnRuntimeFailure: true` 在插件运行中失败，或因直接或间接的必需依赖运行中失败而需要卸载时，立即按依赖逆序关停内核，并向入口返回原始故障。两个字段独立，缺省都是 `false`。可选依赖故障仍按原退避规则处理，正常退出仍沿用原关停流程。
- 插件用清单的 `config_schema` 声明 JSON Schema，可用 `jsonschema.For` 从 Go 结构体生成并用 `sdk.ConfigSchema` 转换。省略配置结构时插件只接受空对象。内核校验合并后的配置，插件只在 `Start` 中用 `host.Config` 读取。配置作为本次程序运行的快照，修改文件后重启程序生效。
- 从仓库根目录复制 [config.example.yaml](../config.example.yaml) 到数据目录并命名为 `config.yaml`。首行 `# yaml-language-server: $schema=…` 填写相对于该 YAML 的 schema 路径，也可以用绝对文件 URI。组合文件也用首行引用生成的 `config.schema.json`。编辑器可以补全内置插件及其配置字段，并校验已填写的值。Go 结构体生成的对象配置允许在两层分别只填部分字段，完整的校验在程序启动时执行。数组整体替换，数组内的对象仍须完整。
- 环境变量只用于开发时覆盖，包括 `QISHENG_PROFILE`、`QISHENG_DATA_DIR`、`QISHENG_LOG_LEVEL`，新增时同步更新 `.env.example`。密钥只存在 `secrets` 插件中。
