package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
)

type pluginLayer string

const (
	framework pluginLayer = "framework"
	business  pluginLayer = "business"
)

// pluginLayers 登记已经有目录的插件。框架层与 docs/architecture.md 的已实现插件表同步。
var pluginLayers = map[string]pluginLayer{
	"agents":        business,
	"auth":          framework,
	"conversations": business,
	"desktop":       framework,
	"egress":        framework,
	"llmapi":        business,
	"models":        business,
	"projects":      business,
	"secrets":       framework,
	"server":        framework,
	"shell":         framework,
	"storage":       framework,
	"system":        framework,
}

// checkPluginLayers 直接检查一级目录，以覆盖 Go 包加载器看不到的目录。
func checkPluginLayers() error {
	entries, err := os.ReadDir("plugins")
	if err != nil {
		return fmt.Errorf("读取 plugins/ 目录: %w", err)
	}
	found := make(map[string]bool, len(entries))
	var violations []error
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		found[id] = true
		if _, registered := pluginLayers[id]; !registered {
			violations = append(violations, fmt.Errorf("plugins/%s 未登记，请在 tools/archlint/plugin_layers.go 的 pluginLayers 表中登记为 framework 或 business", id))
		}
	}
	for _, id := range slices.Sorted(maps.Keys(pluginLayers)) {
		if !found[id] {
			violations = append(violations, fmt.Errorf("plugins/%s 不存在，请删除 tools/archlint/plugin_layers.go 的 pluginLayers 表中的相应登记", id))
		}
	}
	return errors.Join(violations...)
}
