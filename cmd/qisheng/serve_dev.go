//go:build dev

package main

import (
	"context"
	"os"

	"github.com/Mr-zj388/qisheng/internal/devweb"
)

func watchDevelopmentShutdown(ctx context.Context) (context.Context, error) {
	origin, err := devweb.Origin()
	if err != nil || origin == "" {
		return ctx, err
	}
	ctx, cancel := context.WithCancel(ctx)
	// 启动器关闭管道后走和 Ctrl+C 相同的内核退出流程。
	go func() {
		var stop [1]byte
		_, _ = os.Stdin.Read(stop[:])
		cancel()
	}()
	return ctx, nil
}
