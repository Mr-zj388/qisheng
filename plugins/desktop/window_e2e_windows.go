//go:build e2e

package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

func init() {
	runWindow = runWindowProbe
}

func detectWebView2Version() (string, error) {
	if os.Getenv("QISHENG_E2E_WEBVIEW2_MISSING") == "1" {
		return "", nil
	}
	return "120.0.0.0", nil
}

// 测试构建沿用桌面插件的启动与关停流程，通过日志观察无窗口探针收到的激活请求。
func runWindowProbe(ctx context.Context, options windowOptions) error {
	if _, err := options.loginURL(ctx); err != nil {
		return err
	}
	close(options.ready)
	stopFile := os.Getenv("QISHENG_E2E_DESKTOP_STOP_FILE")
	var checkStop <-chan time.Time
	if stopFile != "" {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		checkStop = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-options.activate:
			options.logger.Info("桌面测试窗口已收到激活请求")
		case request := <-options.externalLinks:
			options.logger.Info("桌面测试窗口已收到外链请求", "url", request.url)
			request.result <- nil
		case request := <-options.externalLinks:
			options.logger.Info("桌面测试窗口已收到外链请求", "url", request.url)
			request.result <- nil
		case <-checkStop:
			if _, err := os.Stat(stopFile); err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return fmt.Errorf("读取桌面测试关停信号: %w", err)
			}
			if err := options.stop(ctx); err != nil {
				return err
			}
			checkStop = nil
		}
	}
}
