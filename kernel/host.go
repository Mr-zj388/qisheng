package kernel

import (
	"context"
	"errors"
	"log/slog"
	"slices"
)

type pluginHost struct {
	ctx      context.Context
	logger   *slog.Logger
	cleanups []func() error
}

func (h *pluginHost) Logger() *slog.Logger {
	return h.logger
}

func (h *pluginHost) Go(task func(context.Context) error) {
	done := make(chan struct{})
	h.Defer(func() error {
		<-done
		return nil
	})
	go func() {
		defer close(done)
		if err := task(h.ctx); err != nil {
			h.logger.Error("插件后台任务失败", "error", err)
		}
	}()
}

func (h *pluginHost) Defer(cleanup func() error) {
	h.cleanups = append(h.cleanups, cleanup)
}

func (h *pluginHost) stop() error {
	var cleanupErr error
	for _, cleanup := range slices.Backward(h.cleanups) {
		if err := cleanup(); err != nil {
			cleanupErr = errors.Join(cleanupErr, err)
		}
	}
	if cleanupErr != nil {
		return cleanupErr
	}
	h.logger.Info("插件已停止")
	return nil
}
