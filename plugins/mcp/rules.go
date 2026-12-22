package mcp

import (
	"net/http"
	"net/url"
	"strings"

	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	"golang.org/x/net/http/httpguts"
	"google.golang.org/protobuf/proto"
)

func validateSettings(req *mcpv1.SaveServerRequest) error {
	c := req.GetConfig()
	if c == nil || strings.TrimSpace(c.GetName()) == "" {
		return errConfig
	}
	c.Name = strings.TrimSpace(c.Name)
	c.Url = strings.TrimSpace(c.Url)
	c.Command = strings.TrimSpace(c.Command)
	if c.Enabled == nil {
		c.Enabled = proto.Bool(true)
	}
	auth := req.GetCredentials()
	if auth.GetQuery() != "" {
		return errCredentials
	}
	if c.Url == "" {
		if c.Command == "" || strings.ContainsRune(c.Command, 0) || strings.ContainsRune(c.Cwd, 0) {
			return errConfig
		}
		for _, arg := range c.Args {
			if strings.ContainsRune(arg, 0) {
				return errConfig
			}
		}
		if auth.GetToken() != "" || len(auth.GetHeaders()) > 0 {
			return errCredentials
		}
		for _, env := range []map[string]string{c.Env, auth.GetSecretEnv()} {
			for k, v := range env {
				if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
					return errConfig
				}
			}
		}
		return nil
	}
	u, err := url.Parse(c.Url)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" || strings.Contains(c.Url, "#") || c.Command != "" || len(c.Args) != 0 || c.Cwd != "" || len(c.Env) != 0 || len(auth.GetSecretEnv()) != 0 {
		return errConfig
	}
	if u.RawQuery != "" {
		if auth == nil {
			auth = &mcpv1.Credentials{}
			req.Credentials = auth
		}
		auth.Query = u.RawQuery
	}
	u.RawQuery = ""
	u.ForceQuery = false
	c.Url = u.String()
	if strings.ContainsAny(auth.GetToken(), " \t") || !httpguts.ValidHeaderFieldValue(auth.GetToken()) {
		return errCredentials
	}
	seen := map[string]bool{"Authorization": auth.GetToken() != ""}
	for k, v := range auth.GetHeaders() {
		name := http.CanonicalHeaderKey(k)
		if !httpguts.ValidHeaderFieldName(k) || !httpguts.ValidHeaderFieldValue(v) || seen[name] || strings.HasPrefix(name, "Mcp-") {
			return errCredentials
		}
		switch name {
		case "Host", "Accept", "Content-Type", "Content-Length", "Transfer-Encoding", "Connection", "Proxy-Authorization", "Upgrade", "Trailer":
			return errCredentials
		}
		seen[name] = true
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	port := func(u *url.URL) string {
		if p := u.Port(); p != "" {
			return p
		}
		if u.Scheme == "https" {
			return "443"
		}
		return "80"
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && port(a) == port(b)
}
