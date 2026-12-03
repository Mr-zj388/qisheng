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

// Load 读取内置组合，按文件中的顺序返回插件 ID。
func Load(name string) ([]string, error) {
	data, err := files.ReadFile(name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("读取组合 %q: %w", name, err)
	}
	var profile struct {
		Plugins []string `yaml:"plugins"`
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
	for _, id := range profile.Plugins {
		if seen[id] {
			return nil, fmt.Errorf("组合 %q 重复列出插件 %q", name, id)
		}
		seen[id] = true
	}
	return profile.Plugins, nil
}
