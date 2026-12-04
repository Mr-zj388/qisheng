//go:build !windows

package egress

import (
	"context"
	"net/url"
)

func readSystemProxyConfig() (SystemProxyConfig, error) {
	return SystemProxyConfig{}, nil
}

func resolveAutomaticProxy(context.Context, *url.URL, string) (*url.URL, error) {
	return nil, errNoSystemProxy
}
