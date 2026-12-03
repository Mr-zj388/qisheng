package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/Mr-zj388/qisheng/internal/windialog"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
)

var allowSetForegroundWindow = windows.NewLazySystemDLL("user32.dll").NewProc("AllowSetForegroundWindow")

var reportDesktopError = func(err error) {
	if dialogErr := windialog.Show(err.Error(), windows.MB_ICONERROR); dialogErr != nil {
		_, _ = fmt.Fprintln(os.Stderr, errors.Join(err, dialogErr))
	}
}

func runDesktop(cmd *cobra.Command) int {
	if err := cmd.Execute(); err != nil {
		reportDesktopError(err)
		return 1
	}
	return 0
}

func activateDesktop(ctx context.Context, dataDir string, pid uint32) error {
	// 从资源管理器启动时，Windows 允许新进程把切换前台窗口的权限转交给已有进程。
	// 当前进程没有切换权限时，已有实例仍会恢复并显示窗口。
	_, _, _ = allowSetForegroundWindow.Call(uintptr(pid))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := newLocalHTTPClient(dataDir)
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://qisheng/api/desktop/activate", nil)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		response, err := client.Do(request)
		if err == nil {
			_, readErr := io.Copy(io.Discard, response.Body)
			if err := errors.Join(readErr, response.Body.Close()); err != nil {
				return fmt.Errorf("读取窗口激活响应: %w", err)
			}
			switch response.StatusCode {
			case http.StatusOK:
				return nil
			case http.StatusServiceUnavailable:
				// 已有实例的 HTTP 端口已就绪，桌面窗口还在初始化。
			default:
				return fmt.Errorf("激活已有窗口失败（HTTP %d）", response.StatusCode)
			}
		} else if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, windows.WSAECONNREFUSED) {
			return fmt.Errorf("连接已有桌面实例: %w", err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("等待已有桌面窗口就绪: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}
