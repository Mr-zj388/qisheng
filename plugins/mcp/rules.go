package mcp

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	"golang.org/x/net/http/httpguts"
	"golang.org/x/net/idna"
	"google.golang.org/protobuf/proto"
)

// 规范化配置并返回写入密钥服务的凭据。nil 表示保留已有凭据，空对象表示清除。
func validateSettings(c *mcpv1.ServerConfig, auth *mcpv1.Credentials) (*mcpv1.Credentials, error) {
	if c == nil || strings.TrimSpace(c.GetName()) == "" {
		return nil, errConfig
	}
	c.Name = strings.TrimSpace(c.Name)
	c.Url = strings.TrimSpace(c.Url)
	c.Command = strings.TrimSpace(c.Command)
	if c.Enabled == nil {
		c.Enabled = proto.Bool(true)
	}
	if auth.GetQuery() != "" {
		return nil, errCredentials
	}
	if c.Url == "" {
		if c.Command == "" || strings.ContainsRune(c.Command, 0) || strings.ContainsRune(c.Cwd, 0) {
			return nil, errConfig
		}
		for _, arg := range c.Args {
			if strings.ContainsRune(arg, 0) {
				return nil, errConfig
			}
		}
		if auth.GetToken() != "" || len(auth.GetHeaders()) > 0 {
			return nil, errCredentials
		}
		for _, env := range []map[string]string{c.Env, auth.GetSecretEnv()} {
			for k, v := range env {
				if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
					return nil, errConfig
				}
			}
		}
		return auth, nil
	}
	u, err := url.Parse(c.Url)
	if err != nil || canonicalOrigin(u) == "" || strings.Contains(c.Url, "#") ||
		c.Command != "" || len(c.Args) != 0 || c.Cwd != "" || len(c.Env) != 0 || len(auth.GetSecretEnv()) != 0 {
		return nil, errConfig
	}
	if u.RawQuery != "" {
		if auth == nil {
			auth = &mcpv1.Credentials{}
		}
		auth.Query = u.RawQuery
	}
	u.RawQuery = ""
	u.ForceQuery = false
	c.Url = u.String()
	if strings.ContainsAny(auth.GetToken(), " \t") || !httpguts.ValidHeaderFieldValue(auth.GetToken()) {
		return nil, errCredentials
	}
	seen := map[string]bool{"Authorization": auth.GetToken() != ""}
	for k, v := range auth.GetHeaders() {
		name := http.CanonicalHeaderKey(k)
		if !httpguts.ValidHeaderFieldName(k) || !httpguts.ValidHeaderFieldValue(v) || seen[name] || strings.HasPrefix(name, "Mcp-") {
			return nil, errCredentials
		}
		switch name {
		case "Host", "Accept", "Content-Type", "Content-Length", "Transfer-Encoding", "Connection", "Proxy-Authorization", "Upgrade", "Trailer":
			return nil, errCredentials
		}
		seen[name] = true
	}
	return auth, nil
}

// 与 HTTP 出网一致，域名先按 IDNA 转码，再比较 ASCII。空串表示无效地址。
func canonicalOrigin(u *url.URL) string {
	if u == nil || u.User != nil || u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String()
	} else {
		ascii, err := idna.Lookup.ToASCII(host)
		host = strings.TrimSuffix(strings.ToLower(ascii), ".")
		if err != nil || host == "" {
			return ""
		}
	}
	port := "80"
	if u.Scheme == "https" {
		port = "443"
	}
	if u.Port() != "" {
		n, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || n == 0 {
			return ""
		}
		port = strconv.FormatUint(n, 10)
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}
