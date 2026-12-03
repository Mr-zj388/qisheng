package profiles

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io"

	"go.yaml.in/yaml/v4"
)

//go:embed *.yaml
var files embed.FS

// Plugin 指定组合中启用的插件及其启动失败是否触发内核关停。
type Plugin struct {
	ID       string `yaml:"id"`
	Critical bool   `yaml:"critical"`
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
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&profile); err != nil {
		return nil, fmt.Errorf("解析组合 %q: %w", name, err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("解析组合 %q: %w", name, err)
		}
		return nil, fmt.Errorf("组合 %q 只能包含一份 YAML 文档", name)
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
