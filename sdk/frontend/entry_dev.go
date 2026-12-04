//go:build dev

package frontend

import "github.com/Mr-zj388/qisheng/internal/devweb"

func developmentEntry(id string) string {
	if origin, _ := devweb.Origin(); origin != "" {
		return devweb.PluginEntry(id)
	}
	return ""
}
