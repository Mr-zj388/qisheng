package exa

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"strings"
	"time"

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
const assetPrefix = "/plugins/exa/assets/"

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
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(r.URL.Path, assetPrefix) {
		name := strings.TrimPrefix(r.URL.Path, assetPrefix)
		if !fs.ValidPath(name) || name == "." || strings.Contains(name, "/") {
			return errNotFound
		}
		data, err := site.ReadFile("site/dist/assets/" + name)
		if errors.Is(err, fs.ErrNotExist) {
			return errNotFound
		}
		if err != nil {
			return err
		}
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
		return nil
	}
	if r.URL.Path != "/api/exa/settings" {
		return errNotFound
	}
	var req exav1.UpdateSettingsRequest
	switch r.Method {
	case http.MethodGet, http.MethodHead:
	case http.MethodPut:
		if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxSettingsBytes), &req); err != nil {
			return errInvalidJSON
		}
	default:
		return errNotFound
	}

	var oldSession *searchSession
	var endpoint string
	hasKey := req.GetApiKey() != ""
	err := func() error {
		if r.Method == http.MethodPut {
			h.settingsMu.Lock()
			defer h.settingsMu.Unlock()
		} else {
			h.settingsMu.RLock()
			defer h.settingsMu.RUnlock()
		}
		// 未更换密钥时先读取状态，避免写入成功后再因读取失败丢失确认。
		if req.ApiKey == nil {
			keys, err := h.secrets.ListSecrets(ctx, &secretsv1.ListSecretsRequest{})
			if err != nil {
				return fmt.Errorf("读取 Exa 密钥状态: %w", err)
			}
			hasKey = len(keys.GetNames()) != 0
		}
		if r.Method == http.MethodPut {
			var err error
			oldSession, err = h.updateSettingsLocked(ctx, &req)
			if err != nil {
				return err
			}
		}
		h.mu.Lock()
		endpoint = h.endpoint
		h.mu.Unlock()
		return nil
	}()
	if err != nil {
		return err
	}
	if oldSession != nil {
		// 释放设置锁后异步关闭旧会话，避免远端 DELETE 挂起阻塞 PUT/GET/新搜索。
		go func(s *searchSession) {
			defer h.closing.Done()
			if err := s.Close(); err != nil && !errors.Is(err, context.Canceled) && status.Code(err) != codes.Canceled {
				h.host.Logger().Warn("关闭旧 Exa 会话失败")
			}
		}(oldSession)
	}
	return httpx.WriteJSON(w, http.StatusOK, &exav1.GetSettingsResponse{Endpoint: endpoint, HasApiKey: hasKey})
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

func (h *handler) updateSettingsLocked(ctx context.Context, req *exav1.UpdateSettingsRequest) (*searchSession, error) {
	key := req.GetApiKey()
	if !httpguts.ValidHeaderFieldValue(key) || strings.TrimSpace(key) != key {
		return nil, errInvalidKey
	}
	endpoint, err := resolveEndpoint(req.GetEndpoint())
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 同时修改端点与密钥时先暂存端点，密钥写入失败则回滚，避免发往错误的端点。
	const timeout = 10 * time.Second
	retained, release := h.host.RetainRequester(ctx, 2*timeout)
	defer release()
	writeCtx, cancel := context.WithTimeout(retained, timeout)
	defer cancel()
	var tx *sql.Tx
	if req.Endpoint != nil {
		tx, err = h.db.Write.BeginTx(writeCtx, nil)
		if err != nil {
			return nil, fmt.Errorf("开始写入 Exa 设置: %w", err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(writeCtx, "INSERT OR REPLACE INTO settings (id, endpoint) VALUES (1, ?)", endpoint); err != nil {
			return nil, fmt.Errorf("保存 Exa 端点: %w", err)
		}
	}
	var old string
	if req.ApiKey != nil {
		old, err = h.readKey(writeCtx)
		if err != nil {
			return nil, err
		}
		if err := h.writeKey(writeCtx, old, key); err != nil {
			return nil, err
		}
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			recovery, stop := context.WithTimeout(retained, timeout)
			defer stop()
			return nil, errors.Join(fmt.Errorf("提交 Exa 设置: %w", err), h.writeKey(recovery, key, old))
		}
	}
	var oldSession *searchSession
	h.mu.Lock()
	changed := old != key || (req.Endpoint != nil && h.endpoint != endpoint)
	if changed {
		if req.Endpoint != nil {
			h.endpoint = endpoint
		}
		h.generation++
		oldSession, h.session = h.session, nil
		if oldSession != nil && !h.closed {
			h.closing.Add(1)
		} else {
			oldSession = nil
		}
	}
	h.mu.Unlock()
	return oldSession, nil
}

func (h *handler) writeKey(ctx context.Context, old, key string) error {
	var err error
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
	return nil
}
