//go:build dev

package shell

import (
	"context"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"time"

	shellv1 "github.com/Mr-zj388/qisheng/gen/go/shell/v1"
	"github.com/Mr-zj388/qisheng/internal/devweb"
)

func loadFrontend(contributions *shellv1.WebContributions) ([]byte, *siteContributions, error) {
	origin, err := devweb.Origin()
	if err != nil {
		return nil, nil, err
	}
	if origin == "" {
		return loadEmbeddedFrontend(contributions)
	}
	web, err := encodeSiteContributions(contributions, siteImportMap{Imports: make(map[string]string)})
	return nil, web, err
}

var viteHTMLClient = &http.Client{
	Transport: &http.Transport{DisableKeepAlives: true}, //egress:exempt 只读取本机 Vite 渲染的外壳入口。
	Timeout:   5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func frontendPage(ctx context.Context, page *template.Template) (*template.Template, error) {
	if page != nil {
		return page, nil
	}
	origin, _ := devweb.Origin()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+devweb.IndexPath, nil)
	if err != nil {
		return nil, err
	}
	// Vite 注入热更新客户端和 React 运行时，Go 再渲染清单与响应 nonce。
	res, err := viteHTMLClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 Vite 外壳入口: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("外壳入口经 Vite 返回 HTTP %d", res.StatusCode)
	}
	index, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, fmt.Errorf("读取 Vite 外壳入口: %w", err)
	}
	return parseSitePage(index)
}
