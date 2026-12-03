package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Mr-zj388/qisheng/sdk"
)

// Run 依次启动选定的插件，直到上下文取消或有插件启动失败。
// 已进入 Start 的实例都会逆序卸载，包括只完成部分启动的实例。
func Run(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin) (runErr error) {
	for _, plugin := range plugins {
		if ctx.Err() != nil {
			return nil
		}

		id := plugin.Manifest().GetId()
		// 运行中的实例在轮到自己卸载时取消，保持插件之间的停止顺序。
		instanceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		host := &pluginHost{ctx: instanceCtx, logger: logger.With("plugin_id", id)}
		defer func() {
			cancel()
			if err := host.stop(); err != nil {
				runErr = errors.Join(runErr, fmt.Errorf("清理插件 %s: %w", id, err))
			}
		}()

		// 启动中的实例也能响应 Ctrl+C。
		stopStartCancellation := context.AfterFunc(ctx, cancel)
		err := plugin.Start(instanceCtx, host)
		stopStartCancellation()
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, instanceCtx.Err()) {
				return nil
			}
			return fmt.Errorf("启动插件 %s: %w", id, err)
		}
		host.logger.Info("插件已启动")
	}

	<-ctx.Done()
	return nil
}
