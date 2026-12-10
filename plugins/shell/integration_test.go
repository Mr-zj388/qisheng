package shell_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/shell"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"shell": func(json.RawMessage) (sdk.Plugin, error) { return shell.New("test"), nil },
	})
}

type shellClient struct{ host sdk.Host }

func (*shellClient) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "shellprobe", Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: shellv1.ShellService_ServiceDesc.ServiceName},
		{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
	}}
}

func (p *shellClient) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	return nil
}

func startShell(t *testing.T, dataDir string) (*shellClient, http.Handler) {
	t.Helper()
	client := &shellClient{}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"shell", "shellprobe"}},
		plugintest.NewStorage(dataDir), plugintest.WithHelper("shell", nil), client); err != nil {
		t.Fatal(err)
	}
	providers, err := client.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 || providers[0].PluginID != "shell" {
		t.Fatalf("获取外壳 HTTP 隧道：%v，%v", providers, err)
	}
	return client, httpx.RouteHandler(serverv1.NewRouteProviderClient(providers[0].Conn), slog.New(slog.DiscardHandler))
}

func TestShellEntryAndThemePreference(t *testing.T) {
	t.Parallel()
	dataDir := t.TempDir()
	const path = "/api/shell/theme-preference"
	if !t.Run("保存主题偏好", func(t *testing.T) {
		caller, handler := startShell(t, dataDir)
		conn, err := caller.host.Dependency(shellv1.ShellService_ServiceDesc.ServiceName)
		if err != nil {
			t.Fatal(err)
		}
		entry, err := shellv1.NewShellServiceClient(conn).GetEntryPath(t.Context(), &shellv1.GetEntryPathRequest{})
		if err != nil || entry.GetPath() != "/" {
			t.Fatalf("外壳入口应为根路径：%v，%v", entry, err)
		}
		for _, tc := range []struct {
			body string
			want int
		}{
			{`{"preference":"dark"}`, http.StatusOK},
			{`{"preference":"unknown"}`, http.StatusUnprocessableEntity},
		} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPut, path, strings.NewReader(tc.body)))
			if response.Code != tc.want {
				t.Fatalf("保存主题 %s 得到 HTTP %d，期望 %d：%s", tc.body, response.Code, tc.want, response.Body)
			}
		}
	}) {
		return
	}
	_, handler := startShell(t, dataDir)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil))
	var body struct {
		Data struct{ Preference string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusOK || body.Data.Preference != "dark" {
		t.Fatalf("重启后应读回已保存的深色主题：HTTP %d，%s，%v", response.Code, response.Body, err)
	}
}
