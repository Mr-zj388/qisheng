package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/grpc/codes"
)

const (
	loginTokenTTL  = 30 * time.Second
	sessionIdleTTL = 30 * 24 * time.Hour
)

type handler struct {
	authv1.UnimplementedLoginTokenServiceServer
	authv1.UnimplementedLoginSessionServiceServer
	repo repository
	now  func() time.Time
}

func (h *handler) IssueLoginToken(ctx context.Context, req *authv1.IssueLoginTokenRequest) (*authv1.IssueLoginTokenResponse, error) {
	client := req.GetClient()
	switch client {
	case commonv1.ClientKind_CLIENT_KIND_DESKTOP, commonv1.ClientKind_CLIENT_KIND_BROWSER, commonv1.ClientKind_CLIENT_KIND_CLI:
	default:
		return nil, invalidClient
	}
	token := rand.Text()
	if err := h.repo.insertLoginToken(ctx, sha256.Sum256([]byte(token)), client, h.now()); err != nil {
		return nil, err
	}
	return &authv1.IssueLoginTokenResponse{Token: token}, nil
}

func (h *handler) ExchangeLoginToken(ctx context.Context, req *authv1.ExchangeLoginTokenRequest) (*authv1.ExchangeLoginTokenResponse, error) {
	token := req.GetLoginToken().GetToken()
	if token == "" {
		return nil, invalidToken
	}
	session := rand.Text()
	controlToken := rand.Text()
	client, err := h.repo.exchangeLoginToken(ctx, sha256.Sum256([]byte(token)), sha256.Sum256([]byte(session)),
		sha256.Sum256([]byte(controlToken)), h.now)
	if err != nil {
		return nil, err
	}
	return &authv1.ExchangeLoginTokenResponse{
		SessionToken: session, Client: client, IdleTimeoutSeconds: int32(sessionIdleTTL / time.Second), ControlToken: controlToken,
	}, nil
}

func (h *handler) ValidateLoginSession(ctx context.Context, req *authv1.ValidateLoginSessionRequest) (*authv1.ValidateLoginSessionResponse, error) {
	if req.GetSessionToken() == "" {
		return nil, invalidSession
	}
	now := h.now()
	sessionHash := sha256.Sum256([]byte(req.GetSessionToken()))
	if req.GetRequireControlToken() {
		storedHash, err := h.repo.loginSessionControlTokenHash(ctx, sessionHash, now)
		if err != nil {
			return nil, err
		}
		controlHash := sha256.Sum256([]byte(req.GetControlToken()))
		if subtle.ConstantTimeCompare(controlHash[:], storedHash) != 1 {
			return nil, controlTokenRequired
		}
	}
	client, err := h.repo.updateLoginSessionActivity(ctx, sessionHash, now)
	if err != nil {
		return nil, err
	}
	return &authv1.ValidateLoginSessionResponse{Client: client, IdleTimeoutSeconds: int32(sessionIdleTTL / time.Second)}, nil
}

type loginTokenHandler struct {
	issuer *handler
	logger *slog.Logger
}

func (h loginTokenHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// 命令行只能通过 server 的本机套接字入口为浏览器签发。
	ctx := r.Context()
	requester := sdk.Requester(ctx)
	var err error
	switch {
	case r.URL.EscapedPath() != "/api/auth/login-token":
		err = errs.New("NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到请求的登录接口")
	case r.Method != http.MethodPost:
		w.Header().Set("Allow", "POST")
		err = errs.New("METHOD_NOT_ALLOWED", http.StatusMethodNotAllowed, codes.Unimplemented, "签发登录令牌需要 POST")
	case sdk.CallerID(ctx) != "server" || requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER ||
		requester.GetClient() != commonv1.ClientKind_CLIENT_KIND_CLI:
		err = invalidSession
	default:
		var token *authv1.IssueLoginTokenResponse
		token, err = h.issuer.IssueLoginToken(ctx, &authv1.IssueLoginTokenRequest{Client: commonv1.ClientKind_CLIENT_KIND_BROWSER})
		if err == nil {
			w.Header().Set("Cache-Control", "no-store")
			err = httpx.WriteJSON(w, http.StatusOK, token)
		}
	}
	if err != nil {
		if err := httpx.WriteError(w, r, err); err != nil {
			h.logger.DebugContext(ctx, "写入签发令牌响应失败", "error", err)
		}
	}
}
