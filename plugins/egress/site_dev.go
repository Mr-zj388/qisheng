//go:build dev

package egress

import "github.com/Mr-zj388/qisheng/internal/devweb"

func frontendEntry(embedded string) string {
	if origin, _ := devweb.Origin(); origin != "" {
		return devweb.EgressEntry
	}
	return embedded
}
