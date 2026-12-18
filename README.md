# 奇胜（qisheng）

> 凡战者，以正合，以奇胜。——《孙子兵法·势篇》

[![Go](https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white)](go.mod)
[![Protobuf / gRPC](https://img.shields.io/badge/Contract-Protobuf%20%2F%20gRPC-244c5a)](#30-秒架构速览)
[![HashiCorp go-plugin](https://img.shields.io/badge/Isolation-inprocgrpc%20%E2%86%94%20go--plugin%20mTLS-7B42BC)](sdk/kernel/)
[![Frontend](https://img.shields.io/badge/Frontend-React%20%2B%20TS%20%2B%20Wails%20v3-3178C6)](web/)
[![ADR](https://img.shields.io/badge/Architecture-27%20ADRs-orange)](docs/adr/)

以 Agent 为核心、**一切皆插件**的个人工作台：Go 插件微内核与后端、React + TypeScript 微插件前端、Wails v3 桌面外壳（Windows）。

---

## 30 秒架构速览

```mermaid
flowchart LR
    subgraph Entry["双入口（同源构建）"]
        CLI["qisheng.exe (CLI / headless)"]
        Desk["qishengw.exe (Wails v3 + WebView2)"]
    end

    subgraph Kernel["独立平台模块 sdk/（无应用与 Wails 依赖）"]
        K["微内核：生命周期 / 依赖解析 / 服务路由 / 事件 / 钩子 / 身份透传"]
        T1["inprocgrpc（默认进程内零拷贝）"]
        T2["HashiCorp go-plugin（独立子进程 + 双向 TLS）"]
        K --> T1
        K --> T2
    end

    subgraph Plugins["13 个内置插件（11 个支持进程外隔离）"]
        FW["8 框架插件：storage / server / auth / secrets / shell / system / egress / desktop"]
        BIZ["5 业务插件：conversations / agents / models / llmapi / projects"]
    end

    subgraph LLM["四协议流式 & 故障容错"]
        P["Chat Completions · Responses · Anthropic · Gemini"]
        Log["JSONL 事件日志 + SSE 游标续传 + 分支 / 压缩"]
    end

    Entry --> Kernel
    T1 --> Plugins
    T2 --> Plugins
    BIZ --> LLM
```

### 给技术审阅者：最值得直接看的 4 处源码

| 考察维度 | 直接看哪里 | 工程看点 |
|---|---|---|
| **微内核与双模 gRPC 隔离** | [`sdk/kernel/`](sdk/kernel/) · [`examples/external-plugin/`](examples/external-plugin/) | 独立 `sdk/` Go Module，基于 Protobuf/gRPC（`buf breaking` 门禁）实现 `inprocgrpc` 与 HashiCorp `go-plugin`（双向 TLS 子进程）同契约无缝切换；13 个插件中 11 个可按配置切到进程外运行 |
| **四协议原生流式与断流恢复** | [`plugins/llmapi/`](plugins/llmapi/) · [`plugins/conversations/`](plugins/conversations/) | 原生适配 Chat Completions / Responses / Anthropic Messages / Gemini；JSONL 事件日志真相源、分支对话、自动上下文压缩、SSE 游标续传与 Windows DPAPI 密钥加密 |
| **微插件前端与单二进制分发** | [`web/`](web/) · [`plugins/shell/`](plugins/shell/) | 每个插件前端 Vite 独立构建并经 `//go:embed` 嵌入，外壳按插件清单 + Import Map + React Router v7 动态加载，无需重新编译主壳即可扩展页面 |
| **架构门禁与故障注入 E2E** | [`tools/archlint/`](tools/archlint/) · [`e2e/`](e2e/) · [`docs/adr/`](docs/adr/) | 自研 `archlint` 架构依赖检查器 + `protocheck` + 50+ 项 Go / Playwright E2E 测试（含自建假模型服务注入断流、重试、压缩与恢复校验）+ 27 篇架构决策记录（ADR） |

---

## 核心特性

- **一切皆插件**：内核只提供插件生命周期、依赖解析、服务/扩展点路由、事件广播、钩子调用、配置校验与可信身份传递；所有框架能力与业务功能均以插件实现，并通过 Protobuf / gRPC 契约通信。
- **独立插件平台模块**：插件平台独立封装在 `sdk/`（`github.com/Mr-zj388/qisheng/sdk`），包含插件 SDK、内核、生成 Go 契约与 `sdk/plugintest` 测试工具，不依赖应用模块与 Wails，便于外部插件独立开发与测试（示例见 `examples/external-plugin/`）。
- **双运行入口**：同一份代码构建控制台版 `qisheng.exe`（默认 `headless` 组合，提供 `serve`、`status`、`open`、`version` 等子命令）与桌面版 `qishengw.exe`（`desktop` 组合，基于 Wails v3 + WebView2，支持托盘常驻与单实例激活）。
- **日常会话与项目分组（M0 / M1 / M2 已完成）**：
  - 内置 8 个框架层插件（`storage`、`server`、`auth`、`secrets`、`shell`、`system`、`egress`、`desktop`）与 5 个业务层插件（`conversations`、`agents`、`models`、`llmapi`、`projects`）。
  - 直接支持 Chat Completions、Responses、Anthropic Messages 与 Gemini 四种模型流式协议，内置厂商预设、兼容开关、重试策略、后台调用熔断与 Windows DPAPI 密钥加密。
  - 会话以 JSONL 事件日志作为事实来源，支持 SSE 断点续传、思考过程折叠、分支（编辑提问 / 重新生成）、中途停止与继续、自动/手动上下文压缩、自动生成标题、项目分组以及出网代理策略（跟随系统代理 / 手动代理 / 直连与例外列表）。
  - 每个插件前端包由 Vite 独立构建并通过 `//go:embed` 嵌入，外壳按插件清单与 import map 动态加载。

## 开发进度

| 里程碑 | 内容 | 状态 |
|---|---|---|
| **M0** | 工程骨架、插件内核、框架层插件、外壳与 CI 流水线 | 已完成 |
| **M1** | 日常会话、四种模型协议、出网策略、默认智能体与项目分组 | 已完成 |
| **M2** | 统一插件身份与平台模块拆分、go-plugin 进程外传输与双运行方式测试 | 已完成 |
| **M3–M8** | Agent 工具与审批、本地知识库问答（BGE-M3 + llama.cpp）、笔记/待办/全局搜索、自动化与 MCP、代码 Agent、安装包与备份 | 规划中（详见 [docs/roadmap.md](docs/roadmap.md)） |

## 仓库结构

```text
qisheng/
├── go.mod / go.work          # 根应用模块（github.com/Mr-zj388/qisheng）与本地多模块工作区
├── cmd/qisheng/              # 主程序入口（qisheng.exe / qishengw.exe）与内置插件登记
├── profiles/                 # 组合配置：headless.yaml、desktop.yaml
├── sdk/                      # 独立插件平台模块（sdk/go.mod：github.com/Mr-zj388/qisheng/sdk）
│   ├── kernel/               # 插件运行时、生命周期监督、gRPC 传输与实例句柄
│   ├── gen/go/               # buf 生成的 Go 契约代码
│   ├── plugintest/           # 启动真实内核与框架服务替身的测试工具
│   └── errs/、httpx/、sqlite/、egress/、frontend/ 等
├── examples/external-plugin/ # 仅依赖平台模块的外部插件示例测试
├── proto/                    # Protobuf 契约源文件
├── gen/ts/proto/             # buf 生成的 TypeScript 类型（protobuf-es v2）
├── plugins/<插件>/           # 各内置插件（Go 分层文件 + 可选 migrations/ 与 web/ 前端包）
├── web/                      # 前端共享模块清单与公共 UI SDK（@qisheng/ui-sdk）
├── internal/                 # 应用内部机制（数据目录、本机套接字、日志、假模型测试替身等）
├── tools/                    # 独立工具模块（tools/go.mod）与 archlint / protocheck 检查器
├── e2e/                      # 控制台版、桌面版与 Playwright Chromium 端到端测试
├── scripts/                  # 开发脚本与本地模型安装/验证脚本
└── docs/                     # 架构、开发规范、需求、开发计划与 ADR 文档
```

## 快速开始

### 环境要求

- Windows 10/11（完整桌面外壳、DPAPI 密钥加密、WinHTTP 系统代理与端到端测试需要 Windows；静态检查与大部分单元测试也可在 Linux 运行）
- Go `1.27.4`
- Node.js `22`（通过 Corepack 自动使用 `package.json` 锁定的 pnpm 版本）

### 安装依赖与构建运行

仓库使用 `go.work` 联合开发应用模块（`.`）与平台模块（`./sdk`）。由于 Go 工作区模式不接受 `-modfile`，调用 `tools/go.mod` 中的 `task` 等工具时需设置 `GOWORK=off`（`Taskfile.yml` 会在任务内部自动恢复工作区配置）。

在仓库根目录的 PowerShell 中执行：

```powershell
# 1. 安装前端与测试依赖
corepack pnpm install --frozen-lockfile
corepack pnpm exec playwright install chromium --only-shell

# 2. 生成契约代码与配置 Schema（修改 proto 或插件配置结构后运行）
$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task gen; Remove-Item Env:GOWORK

# 3. 构建前端包与可执行文件（bin/qisheng.exe、bin/qishengw.exe）
$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task build; Remove-Item Env:GOWORK

# 4. 启动控制台版并打开浏览器界面
.\bin\qisheng.exe serve
# 在另一个终端打开工作台页面或查看实例状态
.\bin\qisheng.exe open
.\bin\qisheng.exe status
```

运行桌面版可直接启动 `.\bin\qishengw.exe`。

### 开发模式（带 Vite 热更新）

```powershell
# 启动 Go 后端（数据目录为仓库下 data/）与 Vite 开发服务器
$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task dev; Remove-Item Env:GOWORK

# 看到「HTTP 服务已监听」后，在另一终端经本机套接字登录并打开浏览器
.\bin\qisheng-dev.exe open --data-dir data
```

### 常用检查命令

| 命令 | 说明 |
|---|---|
| `task fmt` | 格式化 Go（goimports）、Protobuf（buf format）与前端文件（Prettier） |
| `task lint` | 运行 `archlint`、`golangci-lint`（覆盖 `.` 与独立 `./sdk`）、`buf lint`、`eslint` |
| `task typecheck` | 运行应用模块、独立平台模块与示例插件的 `go build` / `go vet`，以及 `tsc --noEmit` |
| `task test` | 运行应用模块、`sdk/`、`examples/external-plugin`、`tools/archlint` 单元测试及 Vitest |
| `task test:race` | 在支持 cgo 的环境（如 Linux CI）下运行 Go `-race` 竞态检测 |
| `task verify` | 依次执行格式检查、lint、类型检查与单元测试 |
| `task e2e` | 构建测试程序并运行 Go 端到端测试与 Playwright Chromium 测试 |
| `task check` | 提交前全量检查（`verify` + `e2e`） |

> 在 PowerShell 中通过工具模块调用方式为：`$env:GOWORK='off'; go tool '-modfile=tools/go.mod' task <任务名>; Remove-Item Env:GOWORK`。

### 配置与本地模型脚本

- **用户配置**：复制 [config.example.yaml](config.example.yaml) 到数据目录（默认 `%LOCALAPPDATA%\Qisheng\config.yaml`），配合 [config.schema.json](config.schema.json) 获得字段补全与校验；开发环境变量参考 [.env.example](.env.example)。
- **本地模型与运行时（供后续知识库向量化/重排使用）**：`models/` 和 `runtime/` 不纳入 Git，可运行 `scripts/models/install.ps1` 下载校验本地模型与 `llama.cpp`，再用 `scripts/models/smoke-test.ps1` 验证。

## 文档索引

- [CONTEXT.md](CONTEXT.md)：业务领域术语表（单一事实来源）
- [docs/architecture.md](docs/architecture.md)：整体架构、目录分层、内核机制、插件清单与依赖规则
- [docs/conventions.md](docs/conventions.md)：开发命令、编码与命名约定、HTTP/SSE/gRPC 接口规范与 Git 流程
- [docs/requirements.md](docs/requirements.md)：项目定位与完整功能/非功能需求
- [docs/roadmap.md](docs/roadmap.md)：M0–M8 里程碑规划与验收标准
- [docs/design/knowledge-base.md](docs/design/knowledge-base.md)：知识库问答技术设计
- [docs/adr/](docs/adr/)：架构决策记录（ADR-0001 至 ADR-0027）
