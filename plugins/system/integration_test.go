package system_test

import (
	"bufio"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/system"
	"github.com/Mr-zj388/qisheng/sdk"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	systemv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/system/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"system": func(json.RawMessage) (sdk.Plugin, error) { return system.New("test"), nil },
	})
}

type routeCaller struct{ host sdk.Host }

func (*routeCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "systemprobe", Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
	}}
}

func (p *routeCaller) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	return nil
}

const pluginsPath = "/api/system/plugins"

func TestSystemListsAndStreamsPluginStates(t *testing.T) {
	t.Parallel()
	caller := &routeCaller{}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"system", "systemprobe"}},
		plugintest.WithHelper("system", nil), caller); err != nil {
		t.Fatal(err)
	}
	providers, err := caller.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 || providers[0].PluginID != "system" {
		t.Fatalf("获取系统 HTTP 隧道：%v，%v", providers, err)
	}
	handler := httpx.RouteHandler(serverv1.NewRouteProviderClient(providers[0].Conn), slog.New(slog.DiscardHandler))
	assertSystemSnapshot(t, handler)
	assertSystemEvents(t, handler)
}

func assertSystemSnapshot(t *testing.T, handler http.Handler) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, pluginsPath, nil))
	var envelope struct{ Data json.RawMessage }
	var snapshot systemv1.ListPluginsResponse
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != http.StatusOK {
		t.Fatalf("插件列表返回 HTTP %d：%s，%v", response.Code, response.Body, err)
	}
	if err := protojson.Unmarshal(envelope.Data, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.GetKernelStartedAt() == nil || snapshot.GetLastSequence() == 0 {
		t.Fatalf("插件列表缺少内核启动时间或事件游标：%v", &snapshot)
	}
	for _, plugin := range snapshot.GetPlugins() {
		if plugin.GetId() != "system" {
			continue
		}
		if plugin.GetState() != kernelv1.PluginState_PLUGIN_STATE_RUNNING || !plugin.GetProtected() {
			t.Fatalf("系统插件应显示为运行中且受保护：%v", plugin)
		}
		if os.Getenv("QISHENG_PLUGIN_MODE") == "out_of_process" {
			if plugin.GetExecutionMode() != kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS || plugin.GetPid() == 0 || plugin.GetPid() == uint32(os.Getpid()) {
				t.Fatalf("运行中的系统插件应显示子进程 PID：%v", plugin)
			}
		} else if plugin.GetExecutionMode() != kernelv1.ExecutionMode_EXECUTION_MODE_IN_PROCESS || plugin.GetPid() != 0 {
			t.Fatalf("进程内系统插件应显示进程内运行且无子进程 PID：%v", plugin)
		}
		return
	}
	t.Fatal("插件列表缺少 system")
}

func assertSystemEvents(t *testing.T, handler http.Handler) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+pluginsPath+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("状态流返回 HTTP %d，类型 %q", res.StatusCode, res.Header.Get("Content-Type"))
	}
	var eventType string
	scanner := bufio.NewScanner(res.Body)
	for scanner.Scan() {
		line := scanner.Text()
		if name, ok := strings.CutPrefix(line, "event: "); ok {
			eventType = name
		}
		if data, ok := strings.CutPrefix(line, "data: "); ok && eventType == "plugin_state_changed" {
			var event systemv1.WatchPluginStatesResponse
			if err := protojson.Unmarshal([]byte(data), &event); err != nil {
				t.Fatal(err)
			}
			change := event.GetChange()
			if change.GetPluginId() == "system" && change.GetState() == kernelv1.PluginState_PLUGIN_STATE_RUNNING && change.GetSequence() != 0 {
				return
			}
		}
	}
	t.Fatalf("状态流未收到 system 进入运行中的事件：%v", scanner.Err())
}
