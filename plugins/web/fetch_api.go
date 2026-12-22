package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/pkg/htmltext"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"golang.org/x/net/idna"
)

const (
	maxResponseBytes = 5 << 20
	maxRedirects     = 5
	fetchTimeout     = 30 * time.Second
)

var errTooManyRedirects = fmt.Errorf("网页重定向超过 %d 跳", maxRedirects)

func (h *handler) fetch(stream toolsv1.ToolProvider_ExecuteToolServer, target string) (string, error) {
	ctx, cancel := context.WithTimeout(stream.Context(), fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return "", errors.New("网页地址无效")
	}
	// 片段不参与目的地审批，也不能进入出网路由或后续跳转。
	req.URL.Fragment, req.URL.RawFragment = "", ""
	// 每次调用独立等待本次流的批准帧，底层出网传输仍由插件复用。
	client := *h.client
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		next.URL.Fragment, next.URL.RawFragment = "", ""
		next.Header.Del("Referer")
		if len(via) > maxRedirects {
			return errTooManyRedirects
		}
		// URL.String 会转义路径中的非法字节，却原样保留查询串。两者都不能进入下一跳。
		destination := next.URL.String()
		if !utf8.ValidString(next.Response.Header.Get("Location")) || !utf8.ValidString(destination) ||
			next.URL.User != nil || (next.URL.Scheme != "http" && next.URL.Scheme != "https") {
			return errors.New("跳转地址无效")
		}
		if sameOrigin(next.URL, via[len(via)-1].URL) {
			return nil
		}
		if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Destination{Destination: destination}}); err != nil {
			return err
		}
		reply, err := stream.Recv()
		if err != nil {
			return err
		}
		if !reply.GetDestinationAllowed() {
			return errors.New("未批准网页跳转")
		}
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		// net/http 的错误包含 Location 或请求网址，只返回已知的安全提示。
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("网页请求超时")
		}
		if errors.Is(err, errTooManyRedirects) {
			return "", errTooManyRedirects
		}
		return "", errors.New("网页请求失败")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("网页返回 HTTP %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", errors.New("网页请求超时")
		}
		return "", errors.New("读取网页失败")
	}
	if len(body) > maxResponseBytes {
		return "", errors.New("网页响应超过 5 MiB")
	}
	if htmltext.IsBinary(body) {
		return "", errors.New("不支持二进制或压缩数据，请提供 HTML、纯文本、Markdown 或 JSON")
	}
	contentType := res.Header.Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	media, _, _ := mime.ParseMediaType(contentType)
	if media != "text/html" && media != "application/xhtml+xml" {
		if (media == "text/plain" || media == "text/markdown" || media == "application/json" || strings.HasSuffix(media, "+json")) && utf8.Valid(body) {
			return string(body), nil
		}
		return "", errors.New("不支持二进制或未知格式，请提供 HTML、纯文本、Markdown 或 JSON")
	}
	article, err := htmltext.Extract(bytes.NewReader(body), res.Request.URL)
	if errors.Is(err, htmltext.ErrTooLarge) {
		return "", htmltext.ErrTooLarge
	}
	if err != nil {
		return "", errors.New("无法抽取网页正文")
	}
	if article.Title != "" && !strings.HasPrefix(article.Markdown, "# "+article.Title) {
		return "# " + article.Title + "\n\n" + article.Markdown, nil
	}
	return article.Markdown, nil
}

func sameOrigin(a, b *url.URL) bool {
	if a.Scheme != b.Scheme {
		return false
	}
	port := func(u *url.URL) int {
		if raw := u.Port(); raw != "" {
			n, err := strconv.ParseUint(raw, 10, 16)
			if err != nil {
				return -1
			}
			return int(n)
		}
		if u.Scheme == "https" {
			return 443
		}
		return 80
	}
	hostname := func(u *url.URL) string {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil {
			return ip.String()
		}
		host, err := idna.Lookup.ToASCII(u.Hostname())
		if err != nil {
			return ""
		}
		return strings.TrimSuffix(strings.ToLower(host), ".")
	}
	host, effectivePort := hostname(a), port(a)
	return host != "" && host == hostname(b) && effectivePort >= 0 && effectivePort == port(b)
}
