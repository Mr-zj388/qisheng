package kernel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
)

// Run 依次启动选定的插件，直到上下文取消或有插件启动失败。
func Run(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin) error {
	stop, err := Start(ctx, logger, plugins)
	if err != nil {
		return err
	}
	<-ctx.Done()
	return stop()
}

// Start 等待选定的插件启动，返回可重复调用的逆序卸载函数。
// 启动失败时先卸载已进入 Start 的实例，再返回错误。
// 调用方负责调用卸载函数，包括启动期间发生取消的情况。
func Start(ctx context.Context, logger *slog.Logger, plugins []sdk.Plugin) (shutdown func() error, startErr error) {
	services := &serviceRegistry{providers: make(map[string]map[string]serviceProvider)}
	seen := make(map[string]struct{}, len(plugins))
	var stops []func() error
	stop := sync.OnceValue(func() error {
		var stopErr error
		for _, stopPlugin := range slices.Backward(stops) {
			if err := stopPlugin(); err != nil {
				stopErr = errors.Join(stopErr, err)
			}
		}
		return stopErr
	})
	defer func() {
		if shutdown == nil {
			startErr = errors.Join(startErr, stop())
		}
	}()

	for _, plugin := range plugins {
		if ctx.Err() != nil {
			break
		}
		manifest := plugin.Manifest()
		id := manifest.GetId()
		if _, exists := seen[id]; exists {
			return nil, fmt.Errorf("插件 ID %q 重复", id)
		}
		seen[id] = struct{}{}

		// 运行中的实例在轮到自己卸载时取消，保持插件之间的停止顺序。
		instanceCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		host, err := newPluginHost(instanceCtx, logger, services, manifest)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("插件 %q 的清单无效: %w", id, err)
		}
		stops = append(stops, func() error {
			services.remove(host)
			cancel()
			if err := host.stop(); err != nil {
				return fmt.Errorf("清理插件 %s: %w", id, err)
			}
			return nil
		})

		// 启动中的实例也能响应 Ctrl+C。
		stopStartCancellation := context.AfterFunc(ctx, cancel)
		err = plugin.Start(instanceCtx, host)
		stopStartCancellation()
		if err == nil {
			err = host.publish()
		}
		if err != nil {
			if ctx.Err() != nil && errors.Is(err, instanceCtx.Err()) {
				break
			}
			return nil, fmt.Errorf("启动插件 %s: %w", id, err)
		}
		host.logger.Info("插件已启动")
	}
	return stop, nil
}
