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

// Plugin 指定组合中启用的插件及其故障关停策略。
type Plugin struct {
	ID                   string    `yaml:"id"`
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
		Plugins []Plugin `yaml:"plugins"`
	}
	if err := yaml.Load(data, &profile, yaml.WithKnownFields()); err != nil {
		return nil, fmt.Errorf("解析组合 %q: %w", name, err)
	}
	if len(profile.Plugins) == 0 {
		return nil, fmt.Errorf("组合 %q 必须列出要加载的插件", name)
	}
	seen := make(map[string]bool, len(profile.Plugins))
	for _, plugin := range profile.Plugins {
		if seen[plugin.ID] {
			return nil, fmt.Errorf("组合 %q 重复列出插件 %q", name, plugin.ID)
		}
		seen[plugin.ID] = true
	}
	return profile.Plugins, nil
}

// UserConfig 保存选定插件的启停覆盖和按插件 ID 索引的配置。
type UserConfig struct {
	Values  map[string]yaml.Node
	Enabled map[string]bool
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
	result := UserConfig{Values: config.Plugins, Enabled: make(map[string]bool)}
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
		if raw, exists := fields["enabled"]; exists {
			enabled, ok := raw.(bool)
			if !ok {
				return UserConfig{}, fmt.Errorf("配置 plugins.%s.enabled 必须是布尔值", id)
			}
			result.Enabled[id] = enabled
			delete(fields, "enabled")
			if err := node.Encode(fields); err != nil {
				return UserConfig{}, fmt.Errorf("读取插件 %q 的用户配置: %w", id, err)
			}
			result.Values[id] = node
		}
	}
	return result, nil
}
