package profiles

import (
	"embed"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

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
	ID                   string
	Mode                 Mode
	Enabled              *bool
	Critical             bool
	StopOnRuntimeFailure bool
	Config               yaml.Node
}

// Load 读取内置组合，按文件中的顺序返回插件。
func Load(name string) ([]Plugin, error) {
	data, err := files.ReadFile(name + ".yaml")
	if err != nil {
		return nil, fmt.Errorf("读取组合 %q: %w", name, err)
	}
	return Parse("profiles/"+name+".yaml", data)
}

// Parse 解析组合 YAML，并在错误中标明配置来源。
func Parse(path string, data []byte) ([]Plugin, error) {
	var profile struct {
		Plugins []yaml.Node `yaml:"plugins"`
	}
	if err := loadConfig(data, &profile); err != nil {
		return nil, fmt.Errorf("解析组合文件 %q: %w", path, err)
	}
	if len(profile.Plugins) == 0 {
		return nil, fmt.Errorf("组合文件 %q 必须列出要加载的插件", path)
	}
	seen := make(map[string]bool, len(profile.Plugins))
	selection := make([]Plugin, 0, len(profile.Plugins))
	for i, entry := range profile.Plugins {
		plugin, err := parseProfilePlugin(entry)
		if err != nil {
			return nil, fmt.Errorf("解析组合文件 %q 的第 %d 个插件: %w", path, i+1, err)
		}
		if seen[plugin.ID] {
			return nil, fmt.Errorf("组合文件 %q 重复列出插件 %q", path, plugin.ID)
		}
		seen[plugin.ID] = true
		selection = append(selection, plugin)
	}
	return selection, nil
}

func parseProfilePlugin(entry yaml.Node) (Plugin, error) {
	var fields map[string]any
	if err := entry.Decode(&fields); err != nil {
		// 解码失败时从原始条目取得 ID，便于定位重复键等结构错误。
		if entry.Kind == yaml.AliasNode {
			entry = *entry.Alias
		}
		if entry.Kind == yaml.MappingNode {
			for i := 0; i < len(entry.Content); i += 2 {
				if entry.Content[i].Value == "id" {
					return Plugin{}, fmt.Errorf("插件 %q: %w", entry.Content[i+1].Value, err)
				}
			}
		}
		return Plugin{}, err
	}
	if fields == nil {
		return Plugin{}, fmt.Errorf("插件条目必须是对象")
	}
	id, _ := fields["id"].(string)
	if id == "" {
		return Plugin{}, fmt.Errorf("插件条目的 id 必须是非空字符串")
	}
	plugin := Plugin{ID: id, Mode: InProcess}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		value := fields[key]
		switch key {
		case "id":
		case "mode":
			mode, err := parseMode(id, value)
			if err != nil {
				return Plugin{}, err
			}
			plugin.Mode = mode
		case "enabled", "critical", "stopOnRuntimeFailure":
			flag, ok := value.(bool)
			if !ok {
				return Plugin{}, fmt.Errorf("配置 plugins.%s.%s 必须是布尔值", id, key)
			}
			switch key {
			case "enabled":
				plugin.Enabled = &flag
			case "critical":
				plugin.Critical = flag
			case "stopOnRuntimeFailure":
				plugin.StopOnRuntimeFailure = flag
			}
		case "config":
			if _, ok := value.(map[string]any); !ok {
				return Plugin{}, fmt.Errorf("配置 plugins.%s.config 必须是对象", id)
			}
			if err := plugin.Config.Encode(value); err != nil {
				return Plugin{}, fmt.Errorf("解析插件 %q 的配置: %w", id, err)
			}
		default:
			return Plugin{}, fmt.Errorf("插件 %q 包含未知字段 %q", id, key)
		}
	}
	return plugin, nil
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
		Plugins yaml.Node `yaml:"plugins"`
	}
	if err := loadConfig(data, &config); err != nil {
		return UserConfig{}, fmt.Errorf("解析用户配置 %q: %w", path, err)
	}
	if config.Plugins.Kind == 0 {
		return UserConfig{}, nil
	}
	var plugins map[string]yaml.Node
	if err := config.Plugins.Decode(&plugins); err != nil {
		return UserConfig{}, fmt.Errorf("解析用户配置 %q 的 plugins: %w", path, err)
	}
	if plugins == nil {
		return UserConfig{}, fmt.Errorf("解析用户配置 %q: plugins 必须是对象", path)
	}
	result := UserConfig{
		Values: plugins, Enabled: make(map[string]bool), Modes: make(map[string]Mode),
	}
	selected := make(map[string]bool, len(selection))
	for _, plugin := range selection {
		selected[plugin.ID] = true
	}
	for _, id := range slices.Sorted(maps.Keys(plugins)) {
		node := plugins[id]
		var fields map[string]any
		if err := node.Decode(&fields); err != nil {
			return UserConfig{}, fmt.Errorf("解析用户配置 %q 的 plugins.%s: %w", path, id, err)
		}
		if fields == nil {
			return UserConfig{}, fmt.Errorf("解析用户配置 %q 的 plugins.%s: 插件条目必须是对象", path, id)
		}
		rawEnabled, hasEnabled := fields["enabled"]
		rawMode, hasMode := fields["mode"]
		enabled, ok := rawEnabled.(bool)
		if hasEnabled && !ok {
			return UserConfig{}, fmt.Errorf("解析用户配置 %q: 配置 plugins.%s.enabled 必须是布尔值", path, id)
		}
		var mode Mode
		if hasMode {
			mode, err = parseMode(id, rawMode)
			if err != nil {
				return UserConfig{}, fmt.Errorf("解析用户配置 %q: %w", path, err)
			}
		}
		if !selected[id] || (!hasEnabled && !hasMode) {
			continue
		}
		if hasEnabled {
			result.Enabled[id] = enabled
			delete(fields, "enabled")
		}
		if hasMode {
			result.Modes[id] = mode
			delete(fields, "mode")
		}
		if err := node.Encode(fields); err != nil {
			return UserConfig{}, fmt.Errorf("解析用户配置 %q 的 plugins.%s: %w", path, id, err)
		}
		result.Values[id] = node
	}
	return result, nil
}

func loadConfig(data []byte, config any) error {
	var document yaml.Node
	if err := yaml.Load(data, &document); err != nil {
		return err
	}
	if document.Kind == 0 {
		return nil
	}
	if err := checkMappingKeys(&document); err != nil {
		return err
	}
	return document.Load(config, yaml.WithKnownFields())
}

func checkMappingKeys(node *yaml.Node) error {
	if node.Kind == yaml.MappingNode {
		seen := make(map[string]bool, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			source := node.Content[i]
			key := source
			if key.Kind == yaml.AliasNode {
				key = key.Alias
			}
			if key.Kind != yaml.ScalarNode {
				continue
			}
			if seen[key.Value] {
				return fmt.Errorf("第 %d 行第 %d 列重复键 %q", source.Line, source.Column, key.Value)
			}
			seen[key.Value] = true
		}
	}
	// 只遍历文档中的声明。别名引用的映射会在锚点处检查。
	for _, child := range node.Content {
		if err := checkMappingKeys(child); err != nil {
			return err
		}
	}
	return nil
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
