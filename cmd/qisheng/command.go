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
)

func newRootCommand(builtins ...sdk.Plugin) *cobra.Command {
	root := &cobra.Command{
		Use:           "qisheng",
		Short:         "奇胜个人工作台",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(newServeCommand(builtins), &cobra.Command{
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

func newServeCommand(builtins []sdk.Plugin) *cobra.Command {
	var profileName, dataDir string
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "在前台运行奇胜",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			return serve(ctx, slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), nil)), profileName, dataDir, builtins)
		},
	}
	cmd.Flags().StringVar(&profileName, "profile", cmp.Or(os.Getenv("QISHENG_PROFILE"), "headless"), "要加载的组合")
	cmd.Flags().StringVar(&dataDir, "data-dir", os.Getenv("QISHENG_DATA_DIR"), "数据目录（默认 %LOCALAPPDATA%\\Qisheng）")
	return cmd
}

func serve(ctx context.Context, logger *slog.Logger, profileName, dataDir string, builtins []sdk.Plugin) error {
	ids, err := profiles.Load(profileName)
	if err != nil {
		return err
	}
	registered := make(map[string]sdk.Plugin, len(builtins))
	for _, plugin := range builtins {
		registered[plugin.Manifest().GetId()] = plugin
	}
	plugins := make([]sdk.Plugin, 0, len(ids))
	for _, id := range ids {
		plugin, ok := registered[id]
		if !ok {
			return fmt.Errorf("组合 %q 引用了未登记的插件 %q", profileName, id)
		}
		plugins = append(plugins, plugin)
	}
	if dataDir == "" {
		localAppData := os.Getenv("LOCALAPPDATA")
		if localAppData == "" {
			return fmt.Errorf("缺少 LOCALAPPDATA，无法确定默认数据目录，请使用 --data-dir")
		}
		dataDir = filepath.Join(localAppData, "Qisheng")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("创建数据目录 %q: %w", dataDir, err)
	}
	return kernel.Run(ctx, logger, plugins)
}
