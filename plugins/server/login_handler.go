package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	loginCookiePrefix    = "qisheng_session_"
	loginTokenPath       = "/api/auth/login-token"
	controlTokenHeader   = "X-Qisheng-Control-Token"
	maxLoginRequestBytes = 1024
)

type loginHandler struct {
	host       sdk.Host
	sessions   authv1.LoginSessionServiceClient
	cookieName string
	origin     string
}

type routeAuthPolicy struct {
	public, localOnly, unavailable, requireControlToken bool
}

func loginCookieName(dataDir string) string {
	digest := sha256.Sum256([]byte(dataDir))
	return loginCookiePrefix + hex.EncodeToString(digest[:8])
}

func (h loginHandler) authenticate(w http.ResponseWriter, r *http.Request, policy routeAuthPolicy) (*http.Request, error) {
	ctx := r.Context()
	fromSocket := ctx.Value(localSocketKey{}) == true
	isLocalUser := fromSocket && len(r.Header.Values("Authorization")) == 0
	issue := r.URL.EscapedPath() == loginTokenPath
	public := policy.public && !policy.requireControlToken
	controlToken := r.Header.Get(controlTokenHeader)
	r.Header.Del(controlTokenHeader)
	if policy.localOnly && !isLocalUser {
		return r, loginRequired
	}
	cookie, _ := r.Cookie(h.cookieName)
	if policy.unavailable {
		if !public && !isLocalUser && (fromSocket || cookie == nil) {
			return r, loginRequired
		}
		// 无法转发时直接拒绝请求，无需等待登录会话校验或续期。
		return r, routeUnavailable
	}
	var client commonv1.ClientKind
	if isLocalUser {
		client = commonv1.ClientKind_CLIENT_KIND_CLI
		if issue {
			w.Header().Set(datadir.HTTPOriginHeader, h.origin)
		}
	} else if !fromSocket && cookie != nil {
		request := &authv1.ValidateLoginSessionRequest{SessionToken: cookie.Value}
		if policy.requireControlToken {
			request.RequireControlToken = true
			request.ControlToken = controlToken
		}
		session, err := h.sessions.ValidateLoginSession(ctx, request)
		if err == nil {
			client = session.GetClient()
			if !public && client == commonv1.ClientKind_CLIENT_KIND_BROWSER {
				h.setLoginCookie(w, cookie.Value, client, session.GetIdleTimeoutSeconds())
			}
		} else if !public && status.Code(err) != codes.Unauthenticated {
			return r, err
		}
	}
	if client == commonv1.ClientKind_CLIENT_KIND_UNSPECIFIED && !public {
		return r, loginRequired
	}
	// 认证凭据由 server 消费。浏览器可能同时带上其他数据目录的登录 Cookie。
	if len(r.Header.Values("Cookie")) != 0 {
		cookies := r.Cookies()
		r.Header.Del("Cookie")
		for _, cookie := range cookies {
			if !strings.HasPrefix(cookie.Name, loginCookiePrefix) {
				r.AddCookie(cookie)
			}
		}
	}
	if client != commonv1.ClientKind_CLIENT_KIND_UNSPECIFIED {
		r = r.WithContext(h.host.WithRequester(ctx, &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: client}))
	}
	return r, nil
}

func (h loginHandler) exchangeLoginToken(w http.ResponseWriter, r *http.Request) {
	logger := h.host.Logger()
	w.Header().Set("Cache-Control", "no-store")
	var token commonv1.LoginToken
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxLoginRequestBytes), &token); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(logger, w, r, errs.New("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, codes.ResourceExhausted, "登录请求过大"))
		} else {
			writeError(logger, w, r, errs.New("INVALID_JSON", http.StatusBadRequest, codes.InvalidArgument, "无法解析登录请求"))
		}
		return
	}
	session, err := h.sessions.ExchangeLoginToken(r.Context(), &authv1.ExchangeLoginTokenRequest{LoginToken: &token})
	if err != nil {
		writeError(logger, w, r, err)
		return
	}
	h.setLoginCookie(w, session.GetSessionToken(), session.GetClient(), session.GetIdleTimeoutSeconds())
	if err := httpx.WriteJSON(w, http.StatusOK, &commonv1.LoginResponse{ControlToken: session.GetControlToken()}); err != nil {
		logger.DebugContext(r.Context(), "写入登录响应失败", "error", err)
	}
}

func (h loginHandler) setLoginCookie(w http.ResponseWriter, token string, client commonv1.ClientKind, idleSeconds int32) {
	cookie := &http.Cookie{
		Name: h.cookieName, Value: token, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/",
	}
	if client == commonv1.ClientKind_CLIENT_KIND_BROWSER {
		cookie.MaxAge = int(idleSeconds)
	}
	http.SetCookie(w, cookie)
}
