// Package frontend 提供插件前端包的入口约定。
package frontend

import (
	"io/fs"
	"strings"
)

// Entry 从插件嵌入的 site 文件系统确定清单中的前端入口。
// 启用 Vite 时返回开发入口。其余情况下，仅在有唯一的带哈希入口时返回对应 URL。
func Entry(pluginID string, site fs.FS) string {
	if entry := developmentEntry(pluginID); entry != "" {
		return entry
	}
	entries, _ := fs.Glob(site, "site/dist/assets/index-*.js")
	if len(entries) != 1 {
		return ""
	}
	return "/plugins/" + pluginID + "/" + strings.TrimPrefix(entries[0], "site/dist/")
}
