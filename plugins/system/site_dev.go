//go:build dev

package system

import "github.com/Mr-zj388/qisheng/internal/devweb"

func frontendEntry(embedded string) string {
	if origin, _ := devweb.Origin(); origin != "" {
		return devweb.SystemEntry
	}
	return embedded
}
