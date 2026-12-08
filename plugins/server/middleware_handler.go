package server

import (
	"crypto/rand"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/google/uuid"
)

// 499 仅用于访问日志，表示客户端在收到响应头前取消了请求。
const clientClosedRequest = 499

func accessLog(logger *slog.Logger, expectedHost string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		response := &statusWriter{ResponseWriter: w, cspNonce: rand.Text(), expectedHost: expectedHost}
		id, err := uuid.NewV7()
		if err != nil {
			writeError(logger, response, r, err)
			return
		}
		started := time.Now()
		requestID := id.String()
		r = r.WithContext(tracecontext.WithRequestID(r.Context(), requestID))
		w.Header().Set(httpx.RequestIDHeader, requestID)
		defer func() {
			code := response.code
			if code == 0 && r.Context().Err() != nil {
				code = clientClosedRequest
			}
			logger.InfoContext(r.Context(), "HTTP 请求已结束", "request_id", requestID, "method", r.Method,
				"path", r.URL.EscapedPath(), "http_status", code, "duration", time.Since(started))
		}()
		for name := range r.Header {
			// 控制令牌由登录鉴权消费，其余内部请求头不接受客户端提供的值。
			if strings.EqualFold(name, controlTokenHeader) {
				continue
			}
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(httpx.InternalHeaderPrefix)) || strings.EqualFold(name, httpx.RequestIDHeader) {
				delete(r.Header, name)
			}
		}
		r.Header.Set(httpx.CSPNonceHeader, response.cspNonce)
		next.ServeHTTP(response, r)
		if response.code == 0 && r.Context().Err() == nil {
			response.WriteHeader(http.StatusOK)
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	code         int
	cspNonce     string
	expectedHost string
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	if w.code != 0 {
		return
	}
	if code >= 200 {
		w.code = code
	}
	// 路由提供方可能设置响应头，在发出响应时统一应用 server 的策略。
	setSecurityHeaders(w.Header(), w.cspNonce)
	applyDevelopmentCSP(w.Header(), w.expectedHost)
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(body []byte) (int, error) {
	if w.code == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(body)
}

func (w *statusWriter) FlushError() error {
	if w.code == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}
