package egress

import (
	"errors"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
)

var errUnusableWindowsProxy = errors.New("系统未返回可用的代理路由")

func parseWindowsProxyList(list, targetScheme string) (*url.URL, error) {
	for segment := range strings.SplitSeq(list, ";") {
		tokens := strings.Fields(segment)
		scheme := "http"
		if len(tokens) == 2 {
			switch strings.ToLower(tokens[0]) {
			case "proxy", "http":
				tokens = tokens[1:]
			case "https":
				scheme, tokens = "https", tokens[1:]
			case "socks", "socks4", "socks5":
				// 与 Codex 一致，跳过 WinHTTP 列表里的 SOCKS 指令。
				continue
			}
		}
		for _, token := range tokens {
			if strings.EqualFold(token, "DIRECT") {
				return nil, nil
			}
			if key, value, found := strings.Cut(token, "="); found && !strings.Contains(key, "://") {
				if !strings.EqualFold(key, targetScheme) || value == "" {
					continue
				}
				token = value
			}
			if !strings.Contains(token, "://") {
				token = scheme + "://" + token
			}
			if proxy, err := parseProxy(token, false); err == nil {
				return proxy, nil
			}
		}
	}
	return nil, errUnusableWindowsProxy
}

func windowsProxyBypass(list string, target *url.URL) bool {
	host := normalizedHost(target.Hostname())
	port := targetPort(target)
	for entry := range strings.FieldsFuncSeq(list, func(r rune) bool { return r == ';' || r == ',' || unicode.IsSpace(r) }) {
		entry = strings.ToLower(entry)
		if entry == "<local>" {
			if !strings.ContainsAny(target.Hostname(), ".:") {
				return true
			}
			continue
		}
		if scheme, rest, found := strings.Cut(entry, "://"); found {
			if scheme != target.Scheme {
				continue
			}
			entry = rest
		}
		pattern, entryPort := splitException(entry)
		if entryPort != "" {
			number, err := strconv.ParseUint(entryPort, 10, 16)
			if err != nil || strconv.FormatUint(number, 10) != port {
				continue
			}
		}
		if suffix, ok := strings.CutPrefix(pattern, "."); ok {
			if host == suffix || strings.HasSuffix(host, pattern) {
				return true
			}
		} else if matchesWindowsHost(pattern, host) {
			return true
		}
	}
	return false
}

func matchesWindowsHost(pattern, host string) bool {
	prefix, rest, wildcard := strings.Cut(pattern, "*")
	if !wildcard {
		return host == prefix
	}
	host, ok := strings.CutPrefix(host, prefix)
	if !ok {
		return false
	}
	last := strings.LastIndexByte(rest, '*') + 1
	host, ok = strings.CutSuffix(host, rest[last:])
	if !ok {
		return false
	}
	for part := range strings.SplitSeq(rest[:last], "*") {
		_, host, ok = strings.Cut(host, part)
		if !ok {
			return false
		}
	}
	return true
}

func systemProxySettings(config SystemProxyConfig) *egressv1.SystemProxySettings {
	result := &egressv1.SystemProxySettings{}
	// PAC 地址的用户信息、查询参数和片段可能包含凭据。
	if pac, err := url.Parse(config.PACURL); err == nil && pac.Hostname() != "" && (pac.Scheme == "http" || pac.Scheme == "https") {
		result.PacUrl = (&url.URL{Scheme: pac.Scheme, Host: pac.Host, Path: pac.Path, RawPath: pac.RawPath}).String()
	}
	for _, scheme := range []string{"http", "https"} {
		if proxy, err := parseWindowsProxyList(config.Proxy, scheme); err == nil && proxy != nil {
			address := (&url.URL{Scheme: proxy.Scheme, Host: proxy.Host}).String()
			if scheme == "http" {
				result.HttpProxyAddress = address
			} else {
				result.HttpsProxyAddress = address
			}
		}
	}
	return result
}
