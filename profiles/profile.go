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

// LoadUserConfig 读取数据目录中可选的插件配置覆盖。
func LoadUserConfig(dataDir string) (map[string]yaml.Node, error) {
	path := filepath.Join(dataDir, "config.yaml")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取用户配置 %q: %w", path, err)
	}
	var config struct {
		Plugins map[string]yaml.Node `yaml:"plugins"`
	}
	if err := yaml.Load(data, &config, yaml.WithKnownFields()); err != nil {
		return nil, fmt.Errorf("解析用户配置 %q: %w", path, err)
	}
	return config.Plugins, nil
}
