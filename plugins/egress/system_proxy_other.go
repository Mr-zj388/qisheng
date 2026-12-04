//go:build !windows

package egress

import "net/url"

func readSystemProxyConfig() (SystemProxyConfig, error) {
	return SystemProxyConfig{}, nil
}

func resolveAutomaticProxy(*url.URL, string) (*url.URL, error) {
	return nil, errNoSystemProxy
}
