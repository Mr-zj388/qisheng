package profiles

import (
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v4"
)

//go:embed *.yaml
var files embed.FS

// Mode 指定插件的运行方式。
type Mode string

const (
	InProcess    Mode = "in_process"
	OutOfProcess Mode = "out_of_process"
)

// SupportsOutOfProcess 报告内置插件能否由独立宿主启动。
func SupportsOutOfProcess(id string) bool {
	return id != "server" && id != "desktop"
}

// Plugin 指定组合中的插件、运行方式及其故障关停策略。
type Plugin struct {
	ID                   string    `yaml:"id"`
	Mode                 Mode      `yaml:"-"`
	Enabled              *bool     `yaml:"enabled"`
	Critical             bool      `yaml:"critical"`
	StopOnRuntimeFailure bool      `yaml:"stopOnRuntimeFailure"`
	Config               yaml.Node `yaml:"config"`
}

// Load 读取内置组合，按文件中的顺序返回插件。
func Load(name string) ([]Plugin, error) {
	data, err := files.ReadFile(name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("读取组合 %q: %w", name, err)
	}
	var profile struct {
		Plugins []struct {
			Plugin `yaml:",inline"`
			Mode   yaml.Node `yaml:"mode"`
		} `yaml:"plugins"`
	}
	if err := yaml.Load(data, &profile, yaml.WithKnownFields()); err != nil {
		return nil, fmt.Errorf("解析组合 %q: %w", name, err)
	}
	if len(profile.Plugins) == 0 {
		return nil, fmt.Errorf("组合 %q 必须列出要加载的插件", name)
	}
	seen := make(map[string]bool, len(profile.Plugins))
	selection := make([]Plugin, 0, len(profile.Plugins))
	for _, entry := range profile.Plugins {
		plugin := entry.Plugin
		if seen[plugin.ID] {
			return nil, fmt.Errorf("组合 %q 重复列出插件 %q", name, plugin.ID)
		}
		seen[plugin.ID] = true
		plugin.Mode = InProcess
		if entry.Mode.Kind != 0 {
			var raw any
			if err := entry.Mode.Decode(&raw); err != nil {
				return nil, fmt.Errorf("解析组合 %q 的 plugins.%s.mode: %w", name, plugin.ID, err)
			}
			mode, err := parseMode(plugin.ID, raw)
			if err != nil {
				return nil, fmt.Errorf("解析组合 %q: %w", name, err)
			}
			plugin.Mode = mode
		}
		selection = append(selection, plugin)
	}
	return selection, nil
}

// UserConfig 保存按插件 ID 索引的配置、启停和运行方式覆盖。
type UserConfig struct {
	Values  map[string]yaml.Node
	Enabled map[string]bool
	Modes   map[string]Mode
}

// LoadUserConfig 读取数据目录中可选的插件配置覆盖。
func LoadUserConfig(dataDir string, selection []Plugin) (UserConfig, error) {
	path := filepath.Join(dataDir, "config.yaml")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return UserConfig{}, nil
	}
	if err != nil {
		return UserConfig{}, fmt.Errorf("读取用户配置 %q: %w", path, err)
	}
	var config struct {
		Plugins map[string]yaml.Node `yaml:"plugins"`
	}
	if err := yaml.Load(data, &config, yaml.WithKnownFields()); err != nil {
		return UserConfig{}, fmt.Errorf("解析用户配置 %q: %w", path, err)
	}
	result := UserConfig{
		Values: config.Plugins, Enabled: make(map[string]bool), Modes: make(map[string]Mode),
	}
	for _, plugin := range selection {
		id := plugin.ID
		node := config.Plugins[id]
		if node.Kind == 0 {
			continue
		}
		var fields map[string]any
		if err := node.Decode(&fields); err != nil {
			// 保留原始配置，由内核按现有插件配置失败策略报告。
			continue
		}
		rawEnabled, hasEnabled := fields["enabled"]
		rawMode, hasMode := fields["mode"]
		if !hasEnabled && !hasMode {
			continue
		}
		if hasEnabled {
			enabled, ok := rawEnabled.(bool)
			if !ok {
				return UserConfig{}, fmt.Errorf("配置 plugins.%s.enabled 必须是布尔值", id)
			}
			result.Enabled[id] = enabled
			delete(fields, "enabled")
		}
		if hasMode {
			mode, err := parseMode(id, rawMode)
			if err != nil {
				return UserConfig{}, err
			}
			result.Modes[id] = mode
			delete(fields, "mode")
		}
		if err := node.Encode(fields); err != nil {
			return UserConfig{}, fmt.Errorf("读取插件 %q 的用户配置: %w", id, err)
		}
		result.Values[id] = node
	}
	return result, nil
}

func parseMode(id string, raw any) (Mode, error) {
	value, _ := raw.(string)
	mode := Mode(value)
	switch mode {
	case InProcess:
	case OutOfProcess:
		if !SupportsOutOfProcess(id) {
			return "", fmt.Errorf("配置 plugins.%s.mode: 插件仅支持进程内运行", id)
		}
	default:
		return "", fmt.Errorf("配置 plugins.%s.mode 必须是 %q 或 %q", id, InProcess, OutOfProcess)
	}
	return mode, nil
}
