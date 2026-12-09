package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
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
	root.AddCommand(newServeCommand(loadProfile, builtins, false), newOpenCommand(), newStatusCommand(), schemaCommand, newPluginHostCommand(builtins), &cobra.Command{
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
	userConfig, err := profiles.LoadUserConfig(dataDir, selection)
	if err != nil {
		return err
	}
	plugins := make([]sdk.Plugin, 0, len(selection))
	options := kernel.Options{
		DataDir: dataDir, ProfileConfig: make(map[string]yaml.Node), ProfileEnabled: make(map[string]bool),
		UserConfig: userConfig.Values, UserEnabled: userConfig.Enabled,
		OutOfProcess: make(map[string]kernel.ProcessCommand),
	}
	var hostPath string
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
		if mode := cmp.Or(userConfig.Modes[entry.ID], entry.Mode); mode == profiles.OutOfProcess {
			if hostPath == "" {
				hostPath, err = pluginHostExecutable(gui)
				if err != nil {
					return err
				}
			}
			options.OutOfProcess[entry.ID] = kernel.ProcessCommand{
				Path: hostPath,
				Args: []string{pluginHostCommand, "--plugin", entry.ID},
			}
		}
	}
	if _, selected := options.ProfileConfig["storage"]; selected {
		if err := injectStorageDataDir(profile, &options); err != nil {
			return err
		}
	}
	return kernel.Run(ctx, logger, plugins, options)
}

func injectStorageDataDir(profileName string, options *kernel.Options) error {
	profile := options.ProfileConfig["storage"]
	user := options.UserConfig["storage"]
	// 存储根目录必须和实例锁使用同一个数据目录。
	var override map[string]yaml.Node
	if user.Decode(&override) == nil {
		if _, exists := override["dataDir"]; exists {
			return fmt.Errorf("配置文件 %q 的 plugins.storage.dataDir 由应用入口传入，必须使用当前实例的数据目录", filepath.Join(options.DataDir, "config.yaml"))
		}
	}
	fields := make(map[string]any)
	if profile.Kind != 0 {
		if err := profile.Decode(&fields); err != nil {
			return fmt.Errorf("解析组合的 storage 配置: %w", err)
		}
		if fields == nil {
			return fmt.Errorf("组合配置 plugins.storage.config 必须是对象")
		}
		if _, exists := fields["dataDir"]; exists {
			return fmt.Errorf("组合文件 %q 的 plugins.storage.config.dataDir 由应用入口传入，必须使用当前实例的数据目录", "profiles/"+profileName+".yaml")
		}
	}
	fields["dataDir"] = options.DataDir
	if err := profile.Encode(fields); err != nil {
		return fmt.Errorf("注入 storage 的数据目录: %w", err)
	}
	options.ProfileConfig["storage"] = profile
	return nil
}
