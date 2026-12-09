package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/spf13/cobra"
)

const pluginHostCommand = "plugin-host"

func newPluginHostCommand(builtins func(string, *datadir.Instance) []sdk.Plugin) *cobra.Command {
	var id string
	cmd := &cobra.Command{
		Use:    pluginHostCommand + " --plugin <id>",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			for _, plugin := range builtins("", nil) {
				if plugin.Manifest().GetId() != id {
					continue
				}
				if !profiles.SupportsOutOfProcess(id) {
					return fmt.Errorf("插件 %q 仅支持进程内运行", id)
				}
				if err := kernel.ServePlugin(plugin, nil); err != nil {
					return fmt.Errorf("承载进程外插件 %q: %w", id, err)
				}
				return nil
			}
			return fmt.Errorf("未登记内置插件 %q", id)
		},
	}
	cmd.Flags().StringVar(&id, "plugin", "", "内置插件 ID")
	if err := cmd.MarkFlagRequired("plugin"); err != nil {
		panic(err)
	}
	return cmd
}

func pluginHostExecutable(gui bool) (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("定位内置插件宿主: %w", err)
	}
	if gui && !selfHostGUIBuild {
		// 安装包的控制台版与桌面版位于同一目录。
		path = filepath.Join(filepath.Dir(path), "qisheng.exe")
	}
	return path, nil
}
