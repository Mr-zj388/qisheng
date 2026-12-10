package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"http-route": func(raw json.RawMessage) (sdk.Plugin, error) {
			var failStart bool
			if err := json.Unmarshal(raw, &failStart); err != nil {
				return nil, err
			}
			probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requester := sdk.Requester(r.Context())
				if sdk.CallerID(r.Context()) != "server" || requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER ||
					requester.GetClient() != commonv1.ClientKind_CLIENT_KIND_DESKTOP || len(r.Header.Values("X-Qisheng-Control-Token")) != 0 ||
					len(r.Header.Values("Cookie")) != 0 {
					http.Error(w, "隧道收到的请求者身份或认证头部不符合契约", http.StatusBadRequest)
					return
				}
				_, _ = fmt.Fprint(w, os.Getpid())
			}))
			probe.manifest.Http.ControlTokenPathPrefixes = []string{probeAPI + "/control/"}
			if failStart {
				probe.start = func(context.Context, sdk.Host) error { return errors.New("测试路由启动失败") }
			}
			return probe, nil
		},
	})
}

func TestHTTPRouteWithOutOfProcessProvider(t *testing.T) {
	t.Setenv("QISHENG_PLUGIN_MODE", "out_of_process")
	for _, tc := range []struct {
		name      string
		failStart bool
	}{
		{name: "转发认证请求"},
		{name: "提供方启动失败", failStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := newServerLog()
			startServer(t, logs, plugintest.WithHelper("http-route", tc.failStart))
			base := await(t, logs.address)
			client := testClient(t)
			send := func(cookie *http.Cookie, controlToken string) (*http.Response, error) {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+probeAPI+"/control/action", nil)
				if err != nil {
					t.Fatal(err)
				}
				if cookie != nil {
					req.AddCookie(cookie)
				}
				if controlToken != "" {
					req.Header.Set("X-Qisheng-Control-Token", controlToken)
				}
				return client.Do(req)
			}
			res, err := send(nil, "")
			assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")
			res, err = client.Post(base+"/login", "application/json", strings.NewReader(`{"token":"test"}`))
			body := readHTTP(t, res, err)
			var login struct{ Data struct{ ControlToken string } }
			if err := json.Unmarshal([]byte(body), &login); err != nil || res.StatusCode != http.StatusOK || len(res.Cookies()) != 1 || login.Data.ControlToken == "" {
				t.Fatalf("登录应返回会话 Cookie 和控制令牌：HTTP %d，%v", res.StatusCode, err)
			}
			cookie := res.Cookies()[0]
			if tc.failStart {
				res, err := send(cookie, login.Data.ControlToken)
				assertHTTPError(t, res, err, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "")
				return
			}
			for _, token := range []string{"", "wrong"} {
				res, err := send(cookie, token)
				assertHTTPError(t, res, err, http.StatusForbidden, "CONTROL_TOKEN_REQUIRED", "")
			}
			res, err = send(cookie, login.Data.ControlToken)
			body = readHTTP(t, res, err)
			if pid, parseErr := strconv.Atoi(body); res.StatusCode != http.StatusOK || parseErr != nil || pid <= 0 || pid == os.Getpid() {
				t.Fatalf("认证请求应由辅助进程处理：HTTP %d，响应 %q", res.StatusCode, body)
			}
		})
	}
}
