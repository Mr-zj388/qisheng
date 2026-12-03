---
status: accepted
---

# 同一份代码构建两个可执行文件：控制台版 `qisheng.exe` 和桌面版 `qishengw.exe`

Windows 的可执行文件只能选一种子系统。GUI 子系统双击时不弹控制台窗口，但在终端里运行时看不到输出，PowerShell 也不等它结束；控制台子系统适合 `headless` 组合和 `qisheng status`、`qisheng mcp` 这类命令，但双击启动桌面版时会闪出控制台窗口。我们参照 `python.exe` 和 `pythonw.exe`，`cmd/qisheng` 用两种链接参数各构建一次：`qisheng.exe`（控制台子系统）负责命令行子命令、`headless` 组合和 `mcp`；`qishengw.exe`（GUI 子系统，`-H windowsgui`）运行 `desktop` 组合，开始菜单、托盘和开机自启都用它。

## Considered Options

- **只构建 GUI 子系统，命令行借用父进程的控制台（`AttachConsole`）**：输出会和终端提示符交错，终端也不等待程序结束。
- **只构建控制台子系统，桌面版启动后释放控制台（`FreeConsole`）**：双击时会闪一下控制台窗口。

## Consequences

- 两个文件代码相同，只是多链接一次；安装包同时带上两者。
- 命令行需要桌面版时（如 ADR-0014 中没有实例时先在后台启动），由 `qisheng.exe` 拉起 `qishengw.exe`。
- 已有实例而组合不同时，控制台版把提示写到标准错误并以非零状态退出，桌面版弹出消息框。
