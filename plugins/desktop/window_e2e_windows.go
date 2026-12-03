//go:build e2e

package desktop

import "context"

func init() {
	runWindow = runWindowProbe
}

// 测试构建沿用桌面插件的启动与关停流程，通过日志观察无窗口探针收到的激活请求。
func runWindowProbe(ctx context.Context, options windowOptions) error {
	close(options.ready)
	select {
	case <-ctx.Done():
		return nil
	case <-options.activate:
		options.logger.Info("桌面测试窗口已收到激活请求")
		if err := options.stop(ctx); err != nil {
			return err
		}
		<-ctx.Done()
		return nil
	}
}
