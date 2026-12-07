package egress

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/egresshttp"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	egressv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/egress/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/proto"
)

// 跳过带引号的字段值，避免把 details 里的描述当成 RFC 9209 的 error 参数。
var proxyStatusParameter = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|;[ \t]*error=[a-zA-Z*][a-zA-Z0-9_.*:/-]*`)

const (
	settingsPath          = "/api/egress/settings"
	testConnectionPath    = settingsPath + "/test"
	maxRequestBytes       = 64 << 10
	connectionTestTimeout = 10 * time.Second
)

type handler struct {
	egressv1.UnimplementedEgressServiceServer
	service *service
	logger  *slog.Logger
}

func (h *handler) ResolveRoute(ctx context.Context, request *egressv1.ResolveRouteRequest) (*egressv1.ResolveRouteResponse, error) {
	target, err := parseTarget(request.GetUrl())
	if err != nil {
		return nil, err
	}
	proxy, err := h.service.resolveRoute(ctx, target)
	if err != nil {
		return nil, err
	}
	result := &egressv1.ResolveRouteResponse{}
	if proxy != nil {
		result.ProxyUrl = proxy.String()
	}
	return result, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var data proto.Message
	var err error
	switch {
	case sdk.CallerID(r.Context()) != "server" || sdk.Requester(r.Context()).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER:
		err = errUserRequired
	case r.URL.Path == settingsPath:
		switch r.Method {
		case http.MethodGet, http.MethodHead:
			data, err = h.service.getSettings(r.Context())
		case http.MethodPut:
			err = h.updateSettings(w, r)
		default:
			w.Header().Set("Allow", "GET, HEAD, PUT")
			err = errMethodNotAllowed
		}
	case r.URL.Path == testConnectionPath:
		if r.Method == http.MethodPost {
			data, err = h.testConnection(w, r)
		} else {
			w.Header().Set("Allow", "POST")
			err = errMethodNotAllowed
		}
	case strings.HasPrefix(r.URL.Path, assetPrefix):
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			err = serveAsset(w, r)
			if err == nil {
				return
			}
		} else {
			w.Header().Set("Allow", "GET, HEAD")
			err = errMethodNotAllowed
		}
	default:
		err = errRouteNotFound
	}
	if err == nil {
		w.Header().Set("Cache-Control", "no-store")
		err = httpx.WriteJSON(w, http.StatusOK, data)
	}
	if err != nil {
		if _, ok := errs.FromGRPC(err); !ok {
			h.logger.ErrorContext(r.Context(), "处理网络请求失败", "request_id", httpx.RequestID(r.Context()), "error", err)
		}
		if err := httpx.WriteError(w, r, err); err != nil {
			h.logger.DebugContext(r.Context(), "写入网络错误响应失败", "request_id", httpx.RequestID(r.Context()), "error", err)
		}
	}
}

func (h *handler) updateSettings(w http.ResponseWriter, r *http.Request) error {
	var request egressv1.UpdateSettingsRequest
	if err := decodeRequest(w, r, &request); err != nil {
		return err
	}
	current, err := parseSettings(&request)
	if err != nil {
		return err
	}
	return h.service.updateSettings(r.Context(), current, request.ProxyPassword)
}

func (h *handler) testConnection(w http.ResponseWriter, r *http.Request) (*egressv1.TestConnectionResponse, error) {
	var request egressv1.TestConnectionRequest
	if err := decodeRequest(w, r, &request); err != nil {
		return nil, err
	}
	target, err := parseTarget(request.GetUrl())
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), connectionTestTimeout)
	defer cancel()
	proxy, err := h.service.resolveRoute(ctx, target)
	if err != nil {
		return nil, err
	}
	result := &egressv1.TestConnectionResponse{}
	if proxy != nil {
		result.ProxyAddress = (&url.URL{Scheme: proxy.Scheme, Host: proxy.Host}).String()
	}
	// 只探测首跳的响应头，显示的路由与实际连接一致。
	transport := egresshttp.NewTransport(proxy)
	defer transport.CloseIdleConnections()
	probe := &http.Request{
		Method: http.MethodGet, URL: target,
		Header: make(http.Header),
	}
	response, err := transport.RoundTrip(probe.WithContext(ctx))
	if err != nil {
		// 上游错误可能含凭据、URL 或代理返回的任意文本。
		h.logger.DebugContext(ctx, "网络连通测试未收到响应", "request_id", httpx.RequestID(ctx))
		return result, nil
	}
	defer func() { _ = response.Body.Close() }()
	result.StatusCode = int32(response.StatusCode)
	if proxy != nil && target.Scheme == "http" && (proxy.Scheme == "http" || proxy.Scheme == "https") {
		if response.StatusCode == http.StatusProxyAuthRequired {
			return result, nil
		}
		for _, value := range response.Header.Values("Proxy-Status") {
			for _, field := range proxyStatusParameter.FindAllString(value, -1) {
				if strings.HasPrefix(field, ";") {
					return result, nil
				}
			}
		}
		switch response.StatusCode {
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			result.ProxyResponseUnconfirmed = true
			return result, nil
		}
	}
	result.Reachable = true
	return result, nil
}

func decodeRequest(w http.ResponseWriter, r *http.Request, message proto.Message) error {
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxRequestBytes), message); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			return errRequestTooLarge
		}
		return errInvalidJSON
	}
	return nil
}

func serveAsset(w http.ResponseWriter, r *http.Request) error {
	name, ok := strings.CutPrefix(r.URL.Path, assetPrefix+"assets/")
	if !ok || !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
		return errRouteNotFound
	}
	data, err := site.ReadFile("site/dist/assets/" + name)
	if errors.Is(err, fs.ErrNotExist) {
		return errRouteNotFound
	}
	if err != nil {
		return err
	}
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	return nil
}
