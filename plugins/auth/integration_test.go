package auth_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/auth"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"auth": func(json.RawMessage) (sdk.Plugin, error) { return auth.New("test", time.Now), nil },
	})
}

func TestLoginSessionAcrossPluginModes(t *testing.T) {
	t.Parallel()
	client := &loginClient{}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"loginprobe"}},
		plugintest.NewStorage(t.TempDir()), plugintest.WithHelper("auth", nil), client); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	kind := commonv1.ClientKind_CLIENT_KIND_DESKTOP
	token := issueToken(t, client, kind)
	exchange := &authv1.ExchangeLoginTokenRequest{LoginToken: &commonv1.LoginToken{Token: token}}
	session, err := client.ExchangeLoginToken(ctx, exchange)
	if err != nil || session.GetClient() != kind || session.GetSessionToken() == "" || session.GetControlToken() == "" {
		t.Fatalf("兑换令牌应返回桌面登录会话及控制令牌：%v", err)
	}
	if _, err := client.ExchangeLoginToken(ctx, exchange); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("登录令牌只能兑换一次：%v", err)
	}
	request := &authv1.ValidateLoginSessionRequest{SessionToken: session.GetSessionToken()}
	if result, err := client.ValidateLoginSession(ctx, request); err != nil || result.GetClient() != kind {
		t.Fatalf("登录会话应通过读取请求的校验：%v", err)
	}
	request.RequireControlToken = true
	_, err = client.ValidateLoginSession(ctx, request)
	if failure, ok := errs.FromGRPC(err); !ok || failure.Code != "CONTROL_TOKEN_REQUIRED" || failure.GRPCCode != codes.PermissionDenied {
		t.Fatalf("缺少控制令牌应返回业务错误：%v", err)
	}
	request.ControlToken = session.GetControlToken()
	if result, err := client.ValidateLoginSession(ctx, request); err != nil || result.GetClient() != kind {
		t.Fatalf("登录会话与对应的控制令牌应一起通过校验：%v", err)
	}
}
