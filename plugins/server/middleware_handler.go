package server

import (
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/internal/tracecontext"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/google/uuid"
)

func accessLog(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := uuid.NewV7()
		if err != nil {
			writeError(logger, w, r, err)
			return
		}
		started := time.Now()
		requestID := id.String()
		r = r.WithContext(tracecontext.WithRequestID(r.Context(), requestID))
		response := &statusWriter{ResponseWriter: w}
		w.Header().Set(httpx.RequestIDHeader, requestID)
		defer func() {
			logger.InfoContext(r.Context(), "HTTP 请求已结束", "request_id", requestID, "method", r.Method,
				"path", r.URL.EscapedPath(), "http_status", response.code, "duration", time.Since(started))
		}()
		for name := range r.Header {
			if strings.HasPrefix(strings.ToLower(name), strings.ToLower(httpx.InternalHeaderPrefix)) || strings.EqualFold(name, httpx.RequestIDHeader) {
				delete(r.Header, name)
			}
		}
		for _, line := range r.Header.Values("Upgrade") {
			for protocol := range strings.SplitSeq(line, ",") {
				if strings.EqualFold(strings.TrimSpace(protocol), "websocket") {
					writeError(logger, response, r, upgradeNotAllowed)
					return
				}
			}
		}
		next.ServeHTTP(response, r)
		if response.code == 0 {
			response.code = http.StatusOK
		}
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	if w.code != 0 {
		return
	}
	if code >= 200 {
		w.code = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(body []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.ResponseWriter.Write(body)
}
