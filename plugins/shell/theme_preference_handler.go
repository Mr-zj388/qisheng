package shell

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/proto"
)

const (
	themePreferencePath  = "/api/shell/theme-preference"
	maxThemeRequestBytes = 1024
)

type themePreferenceHandler struct {
	repo   repository
	logger *slog.Logger
}

func (h themePreferenceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != themePreferencePath {
		writeError(h.logger, w, r, errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的外壳接口"))
		return
	}

	var data proto.Message
	var err error
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		response := &shellv1.GetThemePreferenceResponse{Client: sdk.Requester(r.Context()).GetClient()}
		response.Preference, err = h.repo.findThemePreference(r.Context())
		data = response
	case http.MethodPut:
		err = h.updateThemePreference(w, r)
	default:
		w.Header().Set("Allow", "GET, HEAD, PUT")
		err = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "主题偏好接口不支持此请求方法")
	}
	if err == nil {
		w.Header().Set("Cache-Control", "no-store")
		err = httpx.WriteJSON(w, http.StatusOK, data)
	}
	if err != nil {
		writeError(h.logger, w, r, err)
	}
}

func (h themePreferenceHandler) updateThemePreference(w http.ResponseWriter, r *http.Request) error {
	var request shellv1.UpdateThemePreferenceRequest
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxThemeRequestBytes), &request); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return errs.New("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.ResourceExhausted, "主题偏好请求过大")
		}
		return errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析主题偏好请求")
	}
	switch request.GetPreference() {
	case "system", "light", "dark":
	default:
		return errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "主题偏好必须为 system、light 或 dark")
	}
	return h.repo.updateThemePreference(r.Context(), request.GetPreference())
}
