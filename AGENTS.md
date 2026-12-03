# 奇胜（qisheng）

以 Agent 为核心、一切皆插件的个人工作台：Go 插件内核与后端，React 前端，Wails 桌面外壳。用中文沟通。

## 按需读取

- **模块与依赖**：划分插件、设计插件契约（`proto/`）或调整插件之间的依赖前，先读 `docs/architecture.md`；有 modular-development skill 时加载它。
- **编码约定**：写代码、命名、设计 HTTP 接口、提交和发起合并请求时，按 `docs/conventions.md` 执行。
- **业务名词**：以 `CONTEXT.md` 为准；引入新名词或改变含义时先更新它。
- **已有决定**：改动涉及存储、插件通信、桌面外壳、本地模型等已定方案时，先读 `docs/adr/` 中对应的记录；新的、难以回头的决定写成新的 ADR。
- **进度**：`docs/roadmap.md` 记录里程碑和验收标准；完成一个里程碑后，同步更新它和 `docs/architecture.md`。
- **需求**：`docs/requirements.md`；知识库的技术细节见 `docs/design/knowledge-base.md`。

## 本地环境

- `models/` 和 `runtime/` 不纳入 git：运行 `scripts/models/install.ps1` 下载并校验本地模型与 llama.cpp，再用 `scripts/models/smoke-test.ps1` 验证。

## Agent skills

### 任务跟踪

任务和规格放在本仓库的 GitHub Issues，用 `gh` 命令操作。详见 `docs/agents/issue-tracker.md`。

### 分诊标签

使用中文标签：待分诊、待补充信息、待 Agent 处理、待人工处理、不处理。详见 `docs/agents/triage-labels.md`。

### 领域文档

单一领域：根目录的 `CONTEXT.md` 和 `docs/adr/`。详见 `docs/agents/domain.md`。
