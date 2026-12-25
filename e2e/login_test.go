//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"os/exec"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/testpath"
)

func TestConsoleOpenRequiresRunningInstance(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), *consolePath, "open", "--data-dir", testpath.TempDir(t))
	_, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(exit.Stderr), "请先运行 qisheng serve") {
		t.Fatalf("没有实例时 open 应提示如何启动并以状态码 1 退出：%v", err)
	}
}

func loginWithProbe(t *testing.T, ctx context.Context, client *http.Client, origin string) {
	t.Helper()
	loginClientWithProbe(t, ctx, client, origin, "browser")
}

func loginClientWithProbe(t *testing.T, ctx context.Context, client *http.Client, origin, kind string) string {
	t.Helper()
	tokenRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/api/server/e2e-login-token?client="+kind, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(tokenRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != http.StatusOK || body.Data.Token == "" {
		t.Fatalf("签发测试登录令牌返回 HTTP %d，解码错误 %v", response.StatusCode, err)
	}
	return exchangeLoginToken(t, ctx, client, origin, body.Data.Token)
}

func exchangeLoginToken(t *testing.T, ctx context.Context, client *http.Client, origin, token string) string {
	t.Helper()
	payload := fmt.Sprintf(`{"token":%q}`, token)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/login", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if client.Jar == nil {
		client.Jar, err = cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var result struct{ Data struct{ ControlToken string } }
	if err := json.NewDecoder(response.Body).Decode(&result); err != nil || response.StatusCode != http.StatusOK || len(response.Cookies()) != 1 || result.Data.ControlToken == "" {
		t.Fatalf("登录兑换返回 HTTP %d，错误 %v", response.StatusCode, err)
	}
	return result.Data.ControlToken
}
