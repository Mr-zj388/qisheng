package egress

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
)

type settings struct {
	mode       egressv1.ProxyMode
	proxy      *url.URL
	username   string
	exceptions string
}

func parseTarget(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return nil, errInvalidTarget
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, errInvalidTarget
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.FormatUint(port, 10))
	}
	return u, nil
}

func parseProxy(raw string, manual bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		(u.Path != "" && (manual || u.Path != "/")) {
		return nil, errInvalidProxy
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	case "socks5h":
		if manual {
			return nil, errInvalidProxy
		}
	default:
		return nil, errInvalidProxy
	}
	if manual || u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, errInvalidProxy
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.FormatUint(port, 10))
	}
	if manual && u.User != nil {
		return nil, errInvalidProxy
	}
	u.Path, u.RawPath = "", ""
	return u, nil
}

func parseSettings(req *egressv1.UpdateSettingsRequest) (settings, error) {
	s := settings{mode: req.GetMode(), username: strings.TrimSpace(req.GetProxyUsername()), exceptions: strings.TrimSpace(req.GetExceptions())}
	switch s.mode {
	case egressv1.ProxyMode_PROXY_MODE_SYSTEM, egressv1.ProxyMode_PROXY_MODE_MANUAL, egressv1.ProxyMode_PROXY_MODE_DIRECT:
	default:
		return settings{}, errInvalidMode
	}
	raw := strings.TrimSpace(req.GetProxyAddress())
	if raw != "" {
		proxy, err := parseProxy(raw, true)
		if err != nil {
			return settings{}, err
		}
		s.proxy = proxy
	} else if s.mode == egressv1.ProxyMode_PROXY_MODE_MANUAL {
		return settings{}, errInvalidProxy
	}
	if req.GetProxyPassword() != "" && s.username == "" ||
		s.proxy != nil && s.proxy.Scheme == "socks5" && len(s.username) > 255 {
		return settings{}, errInvalidCredentials
	}
	return s, nil
}

func isLoopback(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && (ip.Unmap().IsLoopback() || ip.Unmap().IsUnspecified())
}

func bypassesProxy(list string, target *url.URL) bool {
	host := normalizedHost(target.Hostname())
	port := targetPort(target)
	for entry := range strings.FieldsFuncSeq(list, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		if entry == "*" {
			return true
		}
		if strings.Contains(entry, "/") {
			continue
		}
		candidate, entryPort := splitException(entry)
		if entryPort != "" && entryPort != port {
			continue
		}
		candidate = normalizedHost(strings.TrimPrefix(strings.TrimPrefix(candidate, "*."), "."))
		if candidate != "" && (host == candidate || strings.HasSuffix(host, "."+candidate)) {
			return true
		}
	}
	return false
}

func targetPort(target *url.URL) string {
	if port := target.Port(); port != "" {
		return port
	}
	if target.Scheme == "https" {
		return "443"
	}
	return "80"
}

func splitException(entry string) (host, port string) {
	if host, port, err := net.SplitHostPort(entry); err == nil && port != "" {
		return host, port
	}
	if strings.HasPrefix(entry, "[") && strings.HasSuffix(entry, "]") {
		return entry[1 : len(entry)-1], ""
	}
	return entry, ""
}

func normalizedHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(host, "."))
}
