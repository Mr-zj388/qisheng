package exa

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	exav1 "github.com/Mr-zj388/qisheng/sdk/gen/go/exa/v1"
	secretsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/secrets/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"golang.org/x/net/http/httpguts"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxSettingsBytes = 4096

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := h.settings(w, r); err != nil {
		if err := httpx.WriteError(w, r, err); err != nil {
			h.host.Logger().DebugContext(r.Context(), "写入 Exa 设置错误响应失败", "error", err)
		}
	}
}

func (h *handler) settings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	if sdk.CallerID(ctx) != "server" || sdk.Requester(ctx).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return errForbidden
	}
	if r.URL.Path != "/api/exa/settings" {
		return errNotFound
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		keys, err := h.secrets.ListSecrets(ctx, &secretsv1.ListSecretsRequest{})
		if err != nil {
			return fmt.Errorf("读取 Exa 密钥状态: %w", err)
		}
		return httpx.WriteJSON(w, http.StatusOK, &exav1.GetSettingsResponse{Endpoint: h.endpoint, HasApiKey: len(keys.GetNames()) != 0})
	case http.MethodPut:
		var req exav1.UpdateSettingsRequest
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxSettingsBytes), &req); err != nil {
			return errInvalidJSON
		}
		if req.ApiKey != nil {
			if err := h.updateKey(ctx, req.GetApiKey()); err != nil {
				return err
			}
		}
		return httpx.WriteJSON(w, http.StatusOK, nil)
	default:
		return errNotFound
	}
}

func (h *handler) readKey(ctx context.Context) (string, error) {
	key, err := h.secrets.GetSecret(ctx, &secretsv1.GetSecretRequest{Name: apiKeyName})
	if status.Code(err) == codes.NotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取 Exa 密钥: %w", err)
	}
	return string(key.GetValue()), nil
}

func (h *handler) updateKey(ctx context.Context, key string) error {
	if !httpguts.ValidHeaderFieldValue(key) || strings.TrimSpace(key) != key {
		return errInvalidKey
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	old, err := h.readKey(ctx)
	if err != nil {
		return err
	}
	switch {
	case key == old:
		return nil
	case key == "":
		_, err = h.secrets.DeleteSecret(ctx, &secretsv1.DeleteSecretRequest{Name: apiKeyName})
	case old == "":
		_, err = h.secrets.CreateSecret(ctx, &secretsv1.CreateSecretRequest{Name: apiKeyName, Value: []byte(key)})
	default:
		_, err = h.secrets.UpdateSecret(ctx, &secretsv1.UpdateSecretRequest{Name: apiKeyName, Value: []byte(key)})
	}
	if err != nil {
		return fmt.Errorf("保存 Exa 密钥: %w", err)
	}
	if h.session != nil {
		if err := h.session.Close(); err != nil {
			h.host.Logger().WarnContext(ctx, "关闭旧 Exa 会话失败")
		}
		h.session = nil
	}
	return nil
}
