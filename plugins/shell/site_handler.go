package shell

import (
	"bytes"
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

const assetPrefix = "/plugins/shell/"

type siteHandler struct {
	page   *template.Template
	web    *siteContributions
	logger *slog.Logger
}

func (h siteHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		writeError(h.logger, w, r, errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "页面只支持读取"))
		return
	}

	if name, ok := strings.CutPrefix(r.URL.Path, assetPrefix); ok && name != "" && name != "index.html" {
		if strings.HasPrefix(name, "assets/") && fs.ValidPath(name) {
			data, err := site.ReadFile("site/dist/" + name)
			if err == nil {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(data))
				return
			}
			if !errors.Is(err, fs.ErrNotExist) {
				writeError(h.logger, w, r, err)
				return
			}
		}
		writeError(h.logger, w, r, errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到前端资源"))
		return
	}

	// 入口 HTML 带有本次请求的 nonce，每次都重新渲染。
	pageTemplate, err := frontendPage(r.Context(), h.page)
	if err != nil {
		writeError(h.logger, w, r, err)
		return
	}
	var page bytes.Buffer
	if err := pageTemplate.Execute(&page, struct {
		Nonce string
		Web   *siteContributions
	}{Nonce: httpx.CSPNonce(r), Web: h.web}); err != nil {
		writeError(h.logger, w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(page.Bytes()))
}

func writeError(logger *slog.Logger, w http.ResponseWriter, r *http.Request, err error) {
	if _, ok := errs.FromGRPC(err); !ok {
		logger.ErrorContext(r.Context(), "处理外壳 HTTP 请求失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
	if err := httpx.WriteError(w, r, err); err != nil {
		logger.DebugContext(r.Context(), "写入前端外壳错误响应失败", "request_id", httpx.RequestID(r.Context()), "error", err)
	}
}
