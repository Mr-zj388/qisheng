package kernel

import (
	"context"
	"log/slog"
	"os"

	"github.com/Mr-zj388/qisheng/sdk"
)

// StartWithChildProcessStateForTest 暴露单插件关停时的 OS 退出状态，仅用于集成测试。
func StartWithChildProcessStateForTest(ctx context.Context, logger *slog.Logger, plugin sdk.Plugin, options Options) (func() (*os.ProcessState, error), error) {
	k, err := launch(ctx, logger, []sdk.Plugin{plugin}, options)
	if err != nil {
		return nil, err
	}
	if err := <-k.started; err != nil {
		<-k.closed
		return nil, k.err
	}
	runtime := k.plugins[0].attempt.runtime.(*processRuntime)
	return func() (*os.ProcessState, error) {
		k.cancel(context.Canceled)
		<-k.closed
		// go-plugin 在启动命令的 Wait 返回并写入 ProcessState 后才设置 Exited。
		if !runtime.client.Exited() {
			return nil, k.err
		}
		return runtime.cmd.ProcessState, k.err
	}, nil
}
