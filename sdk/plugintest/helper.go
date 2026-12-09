package plugintest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk/internal/childrace"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
)

const helperArg = "--qisheng-plugin-test-helper"

// HelperFactory 用传入的 JSON 夹具构造插件。同一夹具在父进程和辅助进程中应得到相同清单。
type HelperFactory func(json.RawMessage) (sdk.Plugin, error)

var registeredHelpers map[string]HelperFactory

// RunHelperMain 由 TestMain 调用，登记命名工厂并运行测试或辅助进程，最后退出。
// 辅助进程启动错误会写入标准错误，供内核收集诊断。
// 内置工厂 plugintest/storage 接收数据目录字符串，plugintest/secrets 和
// plugintest/egress 不需要夹具。只使用内置工厂时可传 nil。
func RunHelperMain(m *testing.M, helpers map[string]HelperFactory) {
	factories := make(map[string]HelperFactory, len(helpers)+3)
	maps.Copy(factories, helpers)
	factories["plugintest/storage"] = func(raw json.RawMessage) (sdk.Plugin, error) {
		var dir string
		if err := json.Unmarshal(raw, &dir); err != nil {
			return nil, err
		}
		return NewStorage(dir), nil
	}
	factories["plugintest/secrets"] = func(json.RawMessage) (sdk.Plugin, error) { return NewSecrets(), nil }
	factories["plugintest/egress"] = func(json.RawMessage) (sdk.Plugin, error) { return NewEgress(), nil }
	if len(os.Args) > 3 && os.Args[2] == "--" && os.Args[3] == helperArg {
		if err := serveHelper(os.Args[4:], factories); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	registeredHelpers = factories
	os.Exit(m.Run())
}

func serveHelper(args []string, helpers map[string]HelperFactory) error {
	// 握手环境由内核注入，避免直接运行测试二进制时误执行工厂。
	if os.Getenv("QISHENG_PLUGIN_HANDSHAKE") == "" {
		return fmt.Errorf("辅助进程必须由测试内核启动")
	}
	if len(args) != 2 {
		return fmt.Errorf("辅助进程需要工厂名称与夹具文件路径")
	}
	name, path := args[0], args[1]
	factory := helpers[name]
	if factory == nil {
		return fmt.Errorf("未登记辅助进程工厂 %q", name)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取辅助进程 %q 的夹具: %w", name, err)
	}
	plugin, err := buildHelper(name, raw, factory)
	if err != nil {
		return err
	}
	return kernel.ServePlugin(plugin, slog.Default())
}

func buildHelper(name string, raw json.RawMessage, factory HelperFactory) (sdk.Plugin, error) {
	plugin, err := factory(raw)
	if err != nil {
		return nil, fmt.Errorf("构造工厂 %q 的插件: %w", name, err)
	}
	if plugin == nil {
		return nil, fmt.Errorf("辅助进程工厂 %q 没有返回插件", name)
	}
	return plugin, nil
}

type helperPlugin struct {
	name    string
	fixture any
}

func (helperPlugin) Manifest() *kernelv1.Manifest { return nil }

func (helperPlugin) Start(context.Context, sdk.Host) error {
	return fmt.Errorf("WithHelper 的返回值须传给 plugintest.Start 或 plugintest.Launch")
}

// WithHelper 选择 RunHelperMain 登记的工厂，返回供 Start 或 Launch 使用的插件占位值。
// 父进程用 JSON 夹具构造插件；选择进程外运行时，辅助进程用同一夹具重建插件。
func WithHelper(name string, fixture any) sdk.Plugin {
	return helperPlugin{name: name, fixture: fixture}
}

func helperCommands(t testing.TB, plugins []sdk.Plugin) (map[string]kernel.ProcessCommand, error) {
	t.Helper()
	mode := os.Getenv("QISHENG_PLUGIN_MODE")
	switch mode {
	case "", "in_process", "out_of_process":
	default:
		return nil, fmt.Errorf("QISHENG_PLUGIN_MODE %q 无效，应为 in_process 或 out_of_process", mode)
	}
	var exe string
	commands := make(map[string]kernel.ProcessCommand)
	for i, plugin := range plugins {
		helper, ok := plugin.(helperPlugin)
		if !ok {
			continue
		}
		factory := registeredHelpers[helper.name]
		if factory == nil {
			return nil, fmt.Errorf("工厂 %q 未通过 RunHelperMain 登记", helper.name)
		}
		raw, err := json.Marshal(helper.fixture)
		if err != nil {
			return nil, fmt.Errorf("编码工厂 %q 的辅助进程夹具: %w", helper.name, err)
		}
		instance, err := buildHelper(helper.name, bytes.Clone(raw), factory)
		if err != nil {
			return nil, err
		}
		plugins[i] = instance
		if mode != "out_of_process" {
			continue
		}
		if exe == "" {
			exe, err = os.Executable()
			if err != nil {
				return nil, fmt.Errorf("定位当前测试二进制: %w", err)
			}
		}
		path := filepath.Join(t.TempDir(), "fixture.json")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return nil, fmt.Errorf("写入工厂 %q 的辅助进程夹具: %w", helper.name, err)
		}
		commands[instance.Manifest().GetId()] = kernel.ProcessCommand{
			Path: exe, Args: []string{"-test.run=^$", "--", helperArg, helper.name, path},
			Env: childrace.Env(t),
		}
	}
	return commands, nil
}
