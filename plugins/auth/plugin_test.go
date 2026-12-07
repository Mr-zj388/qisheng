package auth_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/auth"
	"github.com/Mr-zj388/qisheng/sdk"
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

func startLoginClient(t *testing.T) (*loginClient, func(time.Duration)) {
	t.Helper()
	var clock atomic.Int64
	clock.Store(time.Now().UnixMilli())
	client := &loginClient{}
	now := func() time.Time { return time.UnixMilli(clock.Load()) }
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"loginprobe"}}, plugintest.NewStorage(t.TempDir()), auth.New("test", now), client); err != nil {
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
	client, advance := startLoginClient(t)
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
	client, _ := startLoginClient(t)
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
	client, advance := startLoginClient(t)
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
