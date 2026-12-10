package desktop

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"dialog-caller": func(json.RawMessage) (sdk.Plugin, error) { return remoteDialogCaller{}, nil },
	})
}

type remoteDialogCaller struct{}

const (
	dialogCapabilitiesPath = "/api/conversations/dialog-capabilities"
	pickDirectoryPath      = "/api/conversations/pick-directory"
)

func (remoteDialogCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:           "conversations",
		Provides:     []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: desktopv1.DialogService_ServiceDesc.ServiceName}},
	}
}

func (remoteDialogCaller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(desktopv1.DialogService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	dialog := desktopv1.NewDialogServiceClient(conn)
	mux := http.NewServeMux()
	mux.HandleFunc(dialogCapabilitiesPath, func(w http.ResponseWriter, r *http.Request) {
		capabilities, err := dialog.GetDialogCapabilities(r.Context(), &desktopv1.GetDialogCapabilitiesRequest{})
		if err != nil {
			_ = httpx.WriteError(w, r, err)
			return
		}
		if !capabilities.GetCanPickDirectory() {
			http.Error(w, "桌面窗口应支持选择文件夹", http.StatusBadGateway)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc(pickDirectoryPath, func(w http.ResponseWriter, r *http.Request) {
		picked, err := dialog.PickDirectory(r.Context(), &desktopv1.PickDirectoryRequest{})
		if err != nil {
			_ = httpx.WriteError(w, r, err)
			return
		}
		w.Header().Set("X-Test-Helper-Pid", strconv.Itoa(os.Getpid()))
		_, _ = w.Write([]byte(picked.GetDirectory()))
	})
	httpx.RegisterRouteProvider(host, mux)
	return nil
}

type dialogTestEntry struct{ host sdk.Host }

func (*dialogTestEntry) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id:           "server",
		Permissions:  &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
	}
}

func (p *dialogTestEntry) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	return nil
}

func TestOutOfProcessPluginPicksDesktopDirectory(t *testing.T) {
	t.Setenv("QISHENG_PLUGIN_MODE", "out_of_process")
	directory := t.TempDir()
	original := runWindow
	runWindow = func(ctx context.Context, options windowOptions) error {
		close(options.ready)
		for {
			select {
			case request := <-options.directories:
				request.complete(directoryResult{path: directory})
			case <-ctx.Done():
				return nil
			}
		}
	}
	t.Cleanup(func() { runWindow = original })
	desktop := &plugin{version: "test", webView2Version: func() (string, error) { return "120.0.0.0", nil }}
	entry := &dialogTestEntry{}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"desktop", "conversations", "server"}},
		&loginDependencies{}, desktop, plugintest.WithHelper("dialog-caller", nil), entry); err != nil {
		t.Fatal(err)
	}
	providers, err := entry.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range providers {
		if provider.PluginID == "conversations" {
			assertRemoteDialog(t, httpx.RouteHandler(serverv1.NewRouteProviderClient(provider.Conn), slog.New(slog.DiscardHandler)), entry.host, directory)
			return
		}
	}
	t.Fatal("找不到辅助进程提供的目录选择入口")
}

func assertRemoteDialog(t *testing.T, handler http.Handler, host sdk.Host, directory string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request := func(path string, kind commonv1.ClientKind) *httptest.ResponseRecorder {
		requester := host.WithRequester(ctx, &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: kind})
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(requester, http.MethodPost, path, nil))
		return response
	}
	for _, path := range []string{dialogCapabilitiesPath, pickDirectoryPath} {
		response := request(path, commonv1.ClientKind_CLIENT_KIND_BROWSER)
		var failure struct{ ErrorCode string }
		if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil || response.Code != http.StatusForbidden || failure.ErrorCode != "DESKTOP_CLIENT_REQUIRED" {
			t.Errorf("%s 应拒绝浏览器请求者：HTTP %d，%s，%v", path, response.Code, response.Body, err)
		}
	}
	response := request(dialogCapabilitiesPath, commonv1.ClientKind_CLIENT_KIND_DESKTOP)
	if response.Code != http.StatusNoContent {
		t.Fatalf("桌面请求者应能查询目录选择能力：HTTP %d，%s", response.Code, response.Body)
	}
	response = request(pickDirectoryPath, commonv1.ClientKind_CLIENT_KIND_DESKTOP)
	if response.Code != http.StatusOK || response.Body.String() != directory {
		t.Fatalf("辅助进程应收到桌面窗口返回的目录：HTTP %d，%s", response.Code, response.Body)
	}
	if pid, err := strconv.Atoi(response.Header().Get("X-Test-Helper-Pid")); err != nil || pid <= 0 || pid == os.Getpid() {
		t.Fatalf("对话框调用方应在辅助进程运行：PID %d，%v", pid, err)
	}
}
