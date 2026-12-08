package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"github.com/Mr-zj388/qisheng/internal/applog"
	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

func newRootCommand(loadProfile func(string) ([]profiles.Plugin, error), builtins func(string, *datadir.Instance) []sdk.Plugin) *cobra.Command {
	root := &cobra.Command{
		Use:           "qisheng",
		Short:         "奇胜个人工作台",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	schemaCommand := newConfigSchemaCommand(func(dataDir string) []sdk.Plugin {
		return builtins(dataDir, nil)
	})
	root.AddCommand(newServeCommand(loadProfile, builtins, false), newOpenCommand(), newStatusCommand(), schemaCommand, &cobra.Command{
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

func newServeCommand(loadProfile func(string) ([]profiles.Plugin, error), builtins func(string, *datadir.Instance) []sdk.Plugin, gui bool) *cobra.Command {
	var dataDir string
	profileName := "desktop"
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "在前台运行奇胜",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt)
			defer stop()
			ctx, err := watchDevelopmentShutdown(ctx)
			if err != nil {
				return err
			}
			selection, err := loadProfile(profileName)
			if err != nil {
				return err
			}
			var stderr io.Writer
			if !gui {
				stderr = cmd.ErrOrStderr()
			}
			if err := serve(ctx, stderr, dataDir, profileName, selection, builtins, gui); err != nil {
				return fmt.Errorf("运行组合 %q: %w", profileName, err)
			}
			return nil
		},
	}
	if gui {
		cmd.Use = "qishengw"
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
	} else {
		cmd.Flags().StringVar(&profileName, "profile", cmp.Or(os.Getenv("QISHENG_PROFILE"), "headless"), "要加载的组合")
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "", "数据目录（其次用 QISHENG_DATA_DIR，默认 %LOCALAPPDATA%\\Qisheng）")
	return cmd
}

func serve(ctx context.Context, stderr io.Writer, dataDir, profile string, selection []profiles.Plugin, builtins func(string, *datadir.Instance) []sdk.Plugin, gui bool) (err error) {
	dataDir, err = datadir.Resolve(dataDir)
	if err != nil {
		return err
	}
	instance, err := datadir.Acquire(ctx, dataDir, profile, version)
	if err != nil {
		if existing, ok := errors.AsType[*datadir.InstanceRunningError](err); gui && ok &&
			existing.Info.Profile == profile && existing.CallerElevated == existing.Info.Elevated {
			if activateErr := activateDesktop(ctx, dataDir, existing.Info.PID); activateErr != nil {
				return errors.Join(err, activateErr)
			}
			return nil
		}
		return err
	}
	defer func() { err = errors.Join(err, instance.Close()) }()
	logger, logs, err := applog.Open(dataDir, stderr, time.Now)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, logs.Close()) }()
	available := builtins(dataDir, instance)
	registered := make(map[string]sdk.Plugin, len(available))
	for _, plugin := range available {
		registered[plugin.Manifest().GetId()] = plugin
	}
	plugins := make([]sdk.Plugin, 0, len(selection))
	options := kernel.Options{DataDir: dataDir, ProfileConfig: make(map[string]yaml.Node), ProfileEnabled: make(map[string]bool)}
	for _, entry := range selection {
		plugin, ok := registered[entry.ID]
		if !ok {
			return fmt.Errorf("引用了未登记的插件 %q", entry.ID)
		}
		plugins = append(plugins, plugin)
		options.ProfileConfig[entry.ID] = entry.Config
		if entry.Enabled != nil {
			options.ProfileEnabled[entry.ID] = *entry.Enabled
		}
		if entry.Critical {
			options.CriticalPluginIDs = append(options.CriticalPluginIDs, entry.ID)
		}
		if entry.StopOnRuntimeFailure {
			options.StopOnRuntimeFailurePluginIDs = append(options.StopOnRuntimeFailurePluginIDs, entry.ID)
		}
	}
	userConfig, err := profiles.LoadUserConfig(dataDir, selection)
	if err != nil {
		return err
	}
	options.UserConfig = userConfig.Values
	options.UserEnabled = userConfig.Enabled
	return kernel.Run(ctx, logger, plugins, options)
}
