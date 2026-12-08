package auth_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/auth"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type loginClient struct {
	authv1.LoginTokenServiceClient
	authv1.LoginSessionServiceClient
}

func (*loginClient) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "loginprobe", Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: authv1.LoginTokenService_ServiceDesc.ServiceName},
		{ServiceName: authv1.LoginSessionService_ServiceDesc.ServiceName},
	}}
}

func (p *loginClient) Start(_ context.Context, host sdk.Host) error {
	tokenConn, err := host.Dependency(authv1.LoginTokenService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	sessionConn, err := host.Dependency(authv1.LoginSessionService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.LoginTokenServiceClient = authv1.NewLoginTokenServiceClient(tokenConn)
	p.LoginSessionServiceClient = authv1.NewLoginSessionServiceClient(sessionConn)
	return nil
}

func startLoginClient(t *testing.T, dataDir string) (*loginClient, func(time.Duration)) {
	t.Helper()
	var clock atomic.Int64
	clock.Store(time.Now().UnixMilli())
	client := &loginClient{}
	now := func() time.Time { return time.UnixMilli(clock.Load()) }
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"loginprobe"}}, plugintest.NewStorage(dataDir), auth.New("test", now), client); err != nil {
		t.Fatal(err)
	}
	return client, func(d time.Duration) { clock.Add(d.Milliseconds()) }
}

func issueToken(t *testing.T, client *loginClient, kind commonv1.ClientKind) string {
	t.Helper()
	response, err := client.IssueLoginToken(t.Context(), &authv1.IssueLoginTokenRequest{Client: kind})
	if err != nil || response.GetToken() == "" {
		t.Fatalf("签发登录令牌失败：%v", err)
	}
	return response.GetToken()
}

func TestLoginTokenClientAndExpiry(t *testing.T) {
	client, advance := startLoginClient(t, t.TempDir())
	for _, kind := range []commonv1.ClientKind{
		commonv1.ClientKind_CLIENT_KIND_DESKTOP, commonv1.ClientKind_CLIENT_KIND_BROWSER, commonv1.ClientKind_CLIENT_KIND_CLI,
	} {
		token := issueToken(t, client, kind)
		advance(30*time.Second - time.Millisecond)
		response, err := client.ExchangeLoginToken(t.Context(), &authv1.ExchangeLoginTokenRequest{LoginToken: &commonv1.LoginToken{Token: token}})
		if err != nil || response.GetClient() != kind || response.GetSessionToken() == "" || response.GetSessionToken() == token {
			t.Fatalf("兑换应创建独立凭据并保留客户端 %s，错误 %v", kind, err)
		}
		check, err := client.ValidateLoginSession(t.Context(), &authv1.ValidateLoginSessionRequest{SessionToken: response.GetSessionToken()})
		if err != nil || check.GetClient() != kind {
			t.Fatalf("校验登录会话应返回客户端 %s，错误 %v", kind, err)
		}
	}
	token := issueToken(t, client, commonv1.ClientKind_CLIENT_KIND_BROWSER)
	advance(30 * time.Second)
	for _, value := range []string{"", "unknown", token} {
		if _, err := client.ExchangeLoginToken(t.Context(), &authv1.ExchangeLoginTokenRequest{LoginToken: &commonv1.LoginToken{Token: value}}); status.Code(err) != codes.Unauthenticated {
			t.Fatalf("无效或过期令牌应被拒绝：%v", err)
		}
	}
	if _, err := client.IssueLoginToken(t.Context(), &authv1.IssueLoginTokenRequest{}); status.Code(err) != codes.InvalidArgument {
		t.Fatalf("签发必须传入有效客户端：%v", err)
	}
}

func TestLoginTokenConcurrentExchange(t *testing.T) {
	client, _ := startLoginClient(t, t.TempDir())
	token := issueToken(t, client, commonv1.ClientKind_CLIENT_KIND_BROWSER)
	const attempts = 8
	results := make(chan error, attempts)
	var ready sync.WaitGroup
	ready.Add(attempts)
	start := make(chan struct{})
	for range attempts {
		go func() {
			ready.Done()
			<-start
			_, err := client.ExchangeLoginToken(t.Context(), &authv1.ExchangeLoginTokenRequest{LoginToken: &commonv1.LoginToken{Token: token}})
			results <- err
		}()
	}
	ready.Wait()
	close(start)
	successes := 0
	for range attempts {
		switch err := <-results; status.Code(err) {
		case codes.OK:
			successes++
		case codes.Unauthenticated:
		default:
			t.Errorf("其余兑换应统一被拒绝：%v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("成功兑换 %d 次，期望 1 次", successes)
	}
}

func TestBrowserSessionExpiresAfterThirtyIdleDays(t *testing.T) {
	client, advance := startLoginClient(t, t.TempDir())
	token := issueToken(t, client, commonv1.ClientKind_CLIENT_KIND_BROWSER)
	session, err := client.ExchangeLoginToken(t.Context(), &authv1.ExchangeLoginTokenRequest{LoginToken: &commonv1.LoginToken{Token: token}})
	if err != nil {
		t.Fatal(err)
	}
	request := &authv1.ValidateLoginSessionRequest{SessionToken: session.GetSessionToken()}
	advance(29 * 24 * time.Hour)
	if _, err := client.ValidateLoginSession(t.Context(), request); err != nil {
		t.Fatalf("活动应续期：%v", err)
	}
	advance(29 * 24 * time.Hour)
	if _, err := client.ValidateLoginSession(t.Context(), request); err != nil {
		t.Fatalf("创建 58 天后仍应按最近活动判断：%v", err)
	}
	advance(30 * 24 * time.Hour)
	if _, err := client.ValidateLoginSession(t.Context(), request); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("闲置满 30 天后应失效：%v", err)
	}
}

func TestControlTokenIsBoundToLoginSession(t *testing.T) {
	client, advance := startLoginClient(t, t.TempDir())
	login := func() *authv1.ExchangeLoginTokenResponse {
		t.Helper()
		token := issueToken(t, client, commonv1.ClientKind_CLIENT_KIND_BROWSER)
		session, err := client.ExchangeLoginToken(t.Context(), &authv1.ExchangeLoginTokenRequest{
			LoginToken: &commonv1.LoginToken{Token: token},
		})
		if err != nil || session.GetControlToken() == "" || session.GetControlToken() == session.GetSessionToken() || session.GetControlToken() == token {
			t.Fatalf("兑换应返回独立控制令牌，错误 %v", err)
		}
		return session
	}
	session, other := login(), login()
	request := &authv1.ValidateLoginSessionRequest{
		SessionToken: session.GetSessionToken(), RequireControlToken: true, ControlToken: session.GetControlToken(),
	}
	if _, err := client.ValidateLoginSession(t.Context(), request); err != nil {
		t.Fatalf("控制令牌应通过所属会话的校验：%v", err)
	}
	advance(29 * 24 * time.Hour)
	for _, token := range []string{"", other.GetControlToken(), session.GetSessionToken()} {
		request.ControlToken = token
		_, err := client.ValidateLoginSession(t.Context(), request)
		if business, ok := errs.FromGRPC(err); !ok || business.Code != "CONTROL_TOKEN_REQUIRED" {
			t.Fatalf("缺失或错误的令牌应被拒绝：%v", err)
		}
	}
	advance(24 * time.Hour)
	request.ControlToken = session.GetControlToken()
	if _, err := client.ValidateLoginSession(t.Context(), request); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("被拒绝的请求不应续期，控制令牌应随会话失效：%v", err)
	}
}

func TestMigratedLoginSessionStillAuthenticatesReads(t *testing.T) {
	dir := t.TempDir()
	schema, err := os.ReadFile("migrations/0001_create_login_sessions.sql")
	if err != nil {
		t.Fatal(err)
	}
	authDir := filepath.Join(dir, "plugins", "auth")
	if err := os.MkdirAll(authDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(authDir, "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), string(schema)+"\nPRAGMA user_version = 1"); err != nil {
		t.Fatal(errors.Join(err, db.Close()))
	}
	const legacySession = "legacy-session"
	hash := sha256.Sum256([]byte(legacySession))
	clientKind := commonv1.ClientKind_CLIENT_KIND_BROWSER
	_, err = db.ExecContext(t.Context(), "INSERT INTO login_sessions (token_hash, client, last_active_at) VALUES (?, ?, ?)",
		hash[:], clientKind, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}

	client, _ := startLoginClient(t, dir)
	request := &authv1.ValidateLoginSessionRequest{SessionToken: legacySession}
	if response, err := client.ValidateLoginSession(t.Context(), request); err != nil || response.GetClient() != clientKind {
		t.Fatalf("迁移后的会话应能继续认证读取请求：%v", err)
	}
	request.RequireControlToken = true
	request.ControlToken = "provided-but-not-bound"
	_, err = client.ValidateLoginSession(t.Context(), request)
	if business, ok := errs.FromGRPC(err); !ok || business.Code != "CONTROL_TOKEN_REQUIRED" {
		t.Fatalf("迁移后的会话须重新登录才能执行受保护写操作：%v", err)
	}
}
