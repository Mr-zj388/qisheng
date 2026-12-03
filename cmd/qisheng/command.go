package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/Mr-zj388/qisheng/kernel"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

func newRootCommand(loadProfile func(string) ([]profiles.Plugin, error), builtins func(string) []sdk.Plugin) *cobra.Command {
	root := &cobra.Command{
		Use:           "qisheng",
		Short:         "奇胜个人工作台",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(newServeCommand(loadProfile, builtins), newConfigSchemaCommand(builtins), &cobra.Command{
		Use:   "version",
		Short: "显示版本号",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), version)
			return err
		},
	})
	return root
}

func newServeCommand(loadProfile func(string) ([]profiles.Plugin, error), builtins func(string) []sdk.Plugin) *cobra.Command {
	var profileName, dataDir string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "在前台运行奇胜",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			selection, err := loadProfile(profileName)
			if err != nil {
				return err
			}
			if err := serve(ctx, slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)), dataDir, selection, builtins); err != nil {
				return fmt.Errorf("运行组合 %q: %w", profileName, err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&profileName, "profile", cmp.Or(os.Getenv("QISHENG_PROFILE"), "headless"), "要加载的组合")
	cmd.Flags().StringVar(&dataDir, "data-dir", os.Getenv("QISHENG_DATA_DIR"), "数据目录（默认 %LOCALAPPDATA%\\Qisheng）")
	return cmd
}

func serve(ctx context.Context, logger *slog.Logger, dataDir string, selection []profiles.Plugin, builtins func(string) []sdk.Plugin) error {
	if dataDir == "" {
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" {
			return fmt.Errorf("缺少 LOCALAPPDATA，无法确定默认数据目录，请使用 --data-dir")
		}
		dataDir = filepath.Join(localAppData, "Qisheng")
	}
	available := builtins(dataDir)
	registered := make(map[string]sdk.Plugin, len(available))
	for _, plugin := range available {
		registered[plugin.Manifest().GetId()] = plugin
	}
	plugins := make([]sdk.Plugin, 0, len(selection))
	options := kernel.Options{ProfileConfig: make(map[string]yaml.Node)}
	for _, entry := range selection {
		plugin, ok := registered[entry.ID]
		if !ok {
			return fmt.Errorf("引用了未登记的插件 %q", entry.ID)
		}
		plugins = append(plugins, plugin)
		options.ProfileConfig[entry.ID] = entry.Config
		if entry.Critical {
			options.CriticalPluginIDs = append(options.CriticalPluginIDs, entry.ID)
		}
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("创建数据目录 %q: %w", dataDir, err)
	}
	userConfig, err := profiles.LoadUserConfig(dataDir)
	if err != nil {
		return err
	}
	options.UserConfig = userConfig
	return kernel.Run(ctx, logger, plugins, options)
}
