package sdk

import (
	"context"
	"log/slog"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
)

// Plugin 提供内置插件的清单与实例启动入口。
type Plugin interface {
	Manifest() *kernelv1.Manifest
	// Start 返回 nil 表示启动成功。ctx 在实例卸载时取消。
	Start(ctx context.Context, host Host) error
}

// Host 提供插件实例可用的宿主能力。
type Host interface {
	// Logger 返回带插件 ID 的日志器，可在后台任务中使用。
	Logger() *slog.Logger
	// Go 由 Start 顺序调用，启动使用实例上下文的任务并登记等待。
	// 任务应在实例上下文取消后退出，正常退出时返回 nil。
	Go(task func(context.Context) error)
	// Defer 由 Start 顺序调用。实例上下文取消后，清理与等待按登记的逆序执行。
	Defer(cleanup func() error)
}
