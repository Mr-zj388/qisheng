//go:build !dev

package egress

func frontendEntry(embedded string) string { return embedded }
