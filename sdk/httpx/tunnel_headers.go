package httpx

import (
	"net/http"
	"strings"

	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
)

// CSPNonceHeader 是 server 经隧道传递 CSP nonce 的内部请求头。
const CSPNonceHeader = InternalHeaderPrefix + "Csp-Nonce"

// CSPNonce 返回本次响应的 CSP nonce。未经过 server 的请求可能为空。
func CSPNonce(r *http.Request) string {
	return r.Header.Get(CSPNonceHeader)
}

func encodeHeaders(headers http.Header) map[string]*serverv1.HeaderValues {
	filtered := headers.Clone()
	stripHopHeaders(filtered)
	result := make(map[string]*serverv1.HeaderValues, len(filtered))
	for name, values := range filtered {
		result[name] = &serverv1.HeaderValues{Values: values}
	}
	return result
}

func decodeHeaders(headers map[string]*serverv1.HeaderValues) http.Header {
	result := make(http.Header, len(headers))
	for name, values := range headers {
		for _, value := range values.GetValues() {
			result.Add(name, value)
		}
	}
	stripHopHeaders(result)
	return result
}

func stripHopHeaders(headers http.Header) {
	for _, line := range headers.Values("Connection") {
		for name := range strings.SplitSeq(line, ",") {
			headers.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{
		"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
		"Te", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		headers.Del(name)
	}
}
