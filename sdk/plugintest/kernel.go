// Package plugintest 使用实际内核启动测试所需的插件。
package plugintest

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"go.yaml.in/yaml/v4"
)

type Options struct {
	// DataDir 指定测试内核使用的启停状态目录。
	DataDir string
	// Logger 留空时丢弃日志。需要检查日志的测试可传入自己的处理器。
	Logger *slog.Logger
	// CriticalPluginIDs 将指定测试插件标为关键。
	CriticalPluginIDs []string
	// StopOnRuntimeFailurePluginIDs 指定运行故障时触发整体关停的测试插件。
	StopOnRuntimeFailurePluginIDs []string
	// ProfileConfig 和 UserConfig 分别提供按插件 ID 索引的配置与覆盖。
	ProfileConfig map[string]yaml.Node
	UserConfig    map[string]yaml.Node
}

// Start 等待必需依赖已就绪的测试插件完成加载并登记自动卸载。
// 测试通过插件收到的 sdk.Host 及其连接调用服务，可在 synctest.Test 中使用假时钟。
func Start(t testing.TB, options Options, plugins ...sdk.Plugin) error {
	t.Helper()
	stop, err := Launch(t, options, plugins...)
	if err != nil {
		return err
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("清理测试内核: %v", err)
		}
	})
	return nil
}

// Launch 等待测试插件启动，返回关停函数，供测试读取内核的退出原因。
// 使用辅助进程时，测试结束也会等待内核完成关停。
func Launch(t testing.TB, options Options, plugins ...sdk.Plugin) (func() error, error) {
	t.Helper()
	plugins = slices.Clone(plugins)
	commands, err := helperCommands(t, plugins)
	if err != nil {
		return nil, err
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	stop, err := kernel.Start(t.Context(), logger, plugins, kernel.Options{
		DataDir:                       options.DataDir,
		CriticalPluginIDs:             options.CriticalPluginIDs,
		StopOnRuntimeFailurePluginIDs: options.StopOnRuntimeFailurePluginIDs,
		ProfileConfig:                 options.ProfileConfig,
		UserConfig:                    options.UserConfig,
		OutOfProcess:                  commands,
	})
	if err == nil && len(commands) != 0 {
		// 等待子进程退出后再运行先登记的竞态报告检查。退出原因由调用方读取。
		t.Cleanup(func() { _ = stop() })
	}
	return stop, err
}
