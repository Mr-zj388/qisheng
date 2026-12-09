package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/plugins/auth"
	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/plugins/system"
	"github.com/Mr-zj388/qisheng/sdk"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	systemv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/system/v1"
	testpluginv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
)

const systemPluginsPath = "/api/system/plugins"

func TestSystemPluginSnapshots(t *testing.T) {
	target := &systemProcessProbe{}
	client, origin, _ := startSystemHTTP(t, target)
	snapshot := systemSnapshot(t, client, origin)
	if snapshot.GetLastSequence() == 0 || snapshot.GetKernelStartedAt() == nil {
		t.Fatalf("列表缺少内核启动时刻或快照序号：%v", snapshot)
	}
	critical := snapshotPlugin(t, snapshot, "server")
	if critical.GetExecutionMode() != kernelv1.ExecutionMode_EXECUTION_MODE_IN_PROCESS || !critical.GetProtected() ||
		!critical.GetCritical() || critical.GetPid() != 0 {
		t.Fatalf("关键进程内插件属性不符：%+v", critical)
	}
	systemStatus := snapshotPlugin(t, snapshot, "system")
	if !systemStatus.GetProtected() || systemStatus.GetCritical() {
		t.Fatalf("插件管理入口应受保护且可以是非关键插件：%+v", systemStatus)
	}
	process := snapshotPlugin(t, snapshot, "processprobe")
	if process.GetState() != kernelv1.PluginState_PLUGIN_STATE_RUNNING || process.GetExecutionMode() != kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS ||
		process.GetPid() != 9123 || process.GetProtected() || process.GetCritical() || process.GetRestartCount() != 0 {
		t.Fatalf("进程外插件属性不符：%+v", process)
	}
}

func TestSystemPluginEventsFollowRuntimeFailure(t *testing.T) {
	target := &systemProcessProbe{failures: make(chan error, 1)}
	client, origin, _ := startSystemHTTP(t, target)
	sequence := systemSnapshot(t, client, origin).GetLastSequence()
	events := origin + systemPluginsPath + "/events?after=" + strconv.FormatUint(sequence, 10)
	reader, disconnect := openSystemEvents(t, client, events, 0)
	defer disconnect()
	target.failures <- fmt.Errorf("测试运行故障")
	failed := readSystemEvent(t, reader)
	if failed.GetSequence() != sequence+1 || failed.GetPluginId() != "processprobe" ||
		failed.GetState() != kernelv1.PluginState_PLUGIN_STATE_FAILED || !strings.Contains(failed.GetReason(), "测试运行故障") {
		t.Fatalf("应在快照序号后收到测试插件失败事件：%v", failed)
	}
	disconnect()
	reconnected, closeReconnect := openSystemEvents(t, client, events, failed.GetSequence())
	defer closeReconnect()
	loading := readSystemEvent(t, reconnected)
	running := readSystemEvent(t, reconnected)
	if loading.GetSequence() != failed.GetSequence()+1 || loading.GetPluginId() != "processprobe" ||
		loading.GetState() != kernelv1.PluginState_PLUGIN_STATE_LOADING || !strings.Contains(loading.GetReason(), "自动重启") ||
		running.GetSequence() != loading.GetSequence()+1 || running.GetPluginId() != "processprobe" ||
		running.GetState() != kernelv1.PluginState_PLUGIN_STATE_RUNNING {
		t.Fatalf("续传应跳过已收到的失败事件，接着收到自动重启过程：%v、%v", loading, running)
	}
	status := snapshotPlugin(t, systemSnapshot(t, client, origin), "processprobe")
	if status.GetPid() != 9123 || status.GetRestartCount() != 1 {
		t.Fatalf("自动重启后快照应记录 PID 和重启次数：%v", status)
	}
}

func TestSystemPluginControlRetriesExhaustedPlugin(t *testing.T) {
	target := &systemProcessProbe{failures: make(chan error, 1)}
	client, origin, probe := startSystemHTTP(t, target)
	sequence := systemSnapshot(t, client, origin).GetLastSequence()
	events := origin + systemPluginsPath + "/events?after=" + strconv.FormatUint(sequence, 10)
	// 四轮自动重启共等待 15 秒。单独放宽测试订阅的期限，控制请求沿用原超时。
	streamClient := *client
	streamClient.Timeout = 45 * time.Second
	reader, disconnect := openSystemEvents(t, &streamClient, events, 0)
	defer disconnect()
	for {
		target.failures <- fmt.Errorf("测试运行故障")
		failed := waitForSystemState(t, reader, "processprobe", kernelv1.PluginState_PLUGIN_STATE_FAILED)
		if strings.Contains(failed.GetReason(), "停止自动重启") {
			break
		}
		waitForSystemState(t, reader, "processprobe", kernelv1.PluginState_PLUGIN_STATE_RUNNING)
	}
	retry := systemHTTPRequest(t, client, http.MethodPost, origin+systemPluginsPath+"/processprobe/retry", probe.controlToken)
	assertSystemResponse(t, retry, http.StatusOK, "")
	waiting := waitForSystemState(t, reader, "processprobe", kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES)
	if !strings.Contains(waiting.GetReason(), "手动重启") {
		t.Fatalf("应收到手动重启事件：%v", waiting)
	}
	waitForSystemState(t, reader, "processprobe", kernelv1.PluginState_PLUGIN_STATE_RUNNING)
}

func TestSystemPluginControlThroughServer(t *testing.T) {
	target := &systemProcessProbe{}
	client, origin, probe := startSystemHTTP(t, target, systemDownstreamProbe{})
	path := origin + systemPluginsPath
	preview := systemHTTPRequest(t, client, http.MethodPost, path+"/processprobe/preview-disable", probe.controlToken)
	assertSystemResponse(t, preview, http.StatusOK, "")
	var result struct{ AffectedPluginIds []string }
	if err := json.Unmarshal(preview.Data, &result); err != nil || !slices.Equal(result.AffectedPluginIds, []string{"downstreamprobe"}) {
		t.Fatalf("停用预检应列出必需下游：%s，%v", preview.Data, err)
	}

	sequence := systemSnapshot(t, client, origin).GetLastSequence()
	reader, disconnect := openSystemEvents(t, client, path+"/events?after="+strconv.FormatUint(sequence, 10), 0)
	defer disconnect()
	assertSystemResponse(t, systemHTTPRequest(t, client, http.MethodPost, path+"/processprobe/disable", probe.controlToken), http.StatusOK, "")
	waitForSystemState(t, reader, "downstreamprobe", kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES)
	waitForSystemState(t, reader, "processprobe", kernelv1.PluginState_PLUGIN_STATE_DISABLED)
	disabled := snapshotPlugin(t, systemSnapshot(t, client, origin), "processprobe")
	if disabled.GetPid() != 0 || disabled.GetState() != kernelv1.PluginState_PLUGIN_STATE_DISABLED {
		t.Fatalf("停用后的状态和 PID 不符：%v", disabled)
	}
	assertSystemResponse(t, systemHTTPRequest(t, client, http.MethodPost, path+"/processprobe/enable", probe.controlToken), http.StatusOK, "")
	waitForSystemState(t, reader, "processprobe", kernelv1.PluginState_PLUGIN_STATE_RUNNING)
	waitForSystemState(t, reader, "downstreamprobe", kernelv1.PluginState_PLUGIN_STATE_RUNNING)

	for _, tc := range []struct {
		action string
		status int
		code   string
	}{
		{"/system/preview-disable", http.StatusConflict, "PLUGIN_PROTECTED"},
		{"/server/disable", http.StatusConflict, "PLUGIN_PROTECTED"},
		{"/processprobe/retry", http.StatusConflict, "PLUGIN_NOT_FAILED"},
		{"/missing/enable", http.StatusNotFound, "PLUGIN_NOT_FOUND"},
	} {
		assertSystemResponse(t, systemHTTPRequest(t, client, http.MethodPost, path+tc.action, probe.controlToken), tc.status, tc.code)
	}
}

func TestSystemPluginRoutesRejectUnauthorizedRequests(t *testing.T) {
	client, origin, probe := startSystemHTTP(t, &systemProcessProbe{})
	anonymous := &http.Client{Transport: client.Transport, Timeout: client.Timeout}
	path := origin + systemPluginsPath
	assertSystemResponse(t, systemHTTPRequest(t, anonymous, http.MethodGet, path, ""), http.StatusUnauthorized, "UNAUTHORIZED")
	assertSystemResponse(t, systemHTTPRequest(t, anonymous, http.MethodGet, path+"/events", ""), http.StatusUnauthorized, "UNAUTHORIZED")
	for _, action := range []string{"preview-disable", "disable", "enable", "retry"} {
		assertSystemResponse(t, systemHTTPRequest(t, anonymous, http.MethodPost, path+"/processprobe/"+action, ""), http.StatusUnauthorized, "UNAUTHORIZED")
	}
	for _, cursor := range []string{"invalid", "%zz", "18446744073709551615"} {
		assertSystemResponse(t, systemHTTPRequest(t, client, http.MethodGet, path+"/events?after="+cursor, ""),
			http.StatusUnprocessableEntity, "PLUGIN_EVENT_CURSOR_INVALID")
	}
	head, err := http.NewRequestWithContext(t.Context(), http.MethodHead, path+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(head)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if data, err := io.ReadAll(response.Body); err != nil || len(data) != 0 || response.StatusCode != http.StatusOK ||
		response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("HEAD 应返回 SSE 响应头及空响应体：%d %v %q，%v", response.StatusCode, response.Header, data, err)
	}

	providers, err := probe.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range providers {
		if provider.PluginID != "system" {
			continue
		}
		ctx := probe.host.WithRequester(t.Context(), &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
		})
		handler := httpx.RouteHandler(serverv1.NewRouteProviderClient(provider.Conn), probe.host.Logger())
		for _, action := range []string{"preview-disable", "disable", "enable", "retry"} {
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, systemPluginsPath+"/processprobe/"+action, nil)
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, req)
			var body systemHTTPResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil || recorder.Code != http.StatusForbidden {
				t.Fatalf("非 server 调用方应被拒绝：%d %s，%v", recorder.Code, recorder.Body, err)
			}
			assertSystemResponse(t, body, http.StatusForbidden, "PLUGIN_CONTROL_USER_REQUIRED")
		}
		return
	}
	t.Fatal("没有找到 system 的 HTTP 路由提供方")
}

func TestSystemPluginMethodNotAllowedPreservesAllow(t *testing.T) {
	client, origin, probe := startSystemHTTP(t, &systemProcessProbe{})
	for _, tc := range []struct {
		method, path, allow, controlToken string
	}{
		{http.MethodPost, "", "GET, HEAD", ""},
		{http.MethodPost, "/events", "GET, HEAD", probe.controlToken},
		{http.MethodGet, "/processprobe/disable", "POST", ""},
	} {
		response := systemHTTPRequest(t, client, tc.method, origin+systemPluginsPath+tc.path, tc.controlToken)
		assertSystemResponse(t, response, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED")
		if response.Allow != tc.allow {
			t.Errorf("%s %s 的 Allow 为 %q，期望 %q", tc.method, systemPluginsPath+tc.path, response.Allow, tc.allow)
		}
	}
}

func assertSystemResponse(t *testing.T, response systemHTTPResponse, status int, code string) {
	t.Helper()
	if response.Code != status || response.ErrorCode != code {
		t.Fatalf("预期 HTTP %d %s，实际为 %+v", status, code, response)
	}
}

func waitForSystemState(t *testing.T, reader *bufio.Reader, pluginID string, state kernelv1.PluginState) *kernelv1.PluginStateChange {
	t.Helper()
	for {
		change := readSystemEvent(t, reader)
		if change.GetPluginId() == pluginID && change.GetState() == state {
			return change
		}
	}
}

func systemSnapshot(t *testing.T, client *http.Client, origin string) *systemv1.ListPluginsResponse {
	t.Helper()
	response := systemHTTPRequest(t, client, http.MethodGet, origin+systemPluginsPath, "")
	result := &systemv1.ListPluginsResponse{}
	if err := protojson.Unmarshal(response.Data, result); response.Code != http.StatusOK || err != nil {
		t.Fatalf("读取插件快照失败：%+v，%v", response, err)
	}
	return result
}

func snapshotPlugin(t *testing.T, snapshot *systemv1.ListPluginsResponse, id string) *systemv1.PluginStatus {
	t.Helper()
	for _, item := range snapshot.GetPlugins() {
		if item.GetId() == id {
			return item
		}
	}
	t.Fatalf("快照缺少插件 %s", id)
	return nil
}

func openSystemEvents(t *testing.T, client *http.Client, url string, lastID uint64) (*bufio.Reader, func()) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if lastID != 0 {
		req.Header.Set("Last-Event-ID", strconv.FormatUint(lastID, 10))
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	closeStream := func() { _ = response.Body.Close() }
	t.Cleanup(closeStream)
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" ||
		response.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("SSE 响应头不符：%d %v", response.StatusCode, response.Header)
	}
	return bufio.NewReader(response.Body), closeStream
}

func readSystemEvent(t *testing.T, reader *bufio.Reader) *kernelv1.PluginStateChange {
	t.Helper()
	var id, event, data string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		line = strings.TrimSuffix(line, "\n")
		if line == "" && data != "" {
			break
		}
		field, value, _ := strings.Cut(line, ": ")
		switch field {
		case "id":
			id = value
		case "event":
			event = value
		case "data":
			data = value
		}
	}
	message := &systemv1.WatchPluginStatesResponse{}
	if err := protojson.Unmarshal([]byte(data), message); err != nil {
		t.Fatal(err)
	}
	change := message.GetChange()
	if event != "plugin_state_changed" || id != strconv.FormatUint(change.GetSequence(), 10) {
		t.Fatalf("状态事件名称或 ID 不符：event=%q id=%q data=%s", event, id, data)
	}
	return change
}

// 进程适配器的 PID 由测试探针提供，测试通过真实内核和 HTTP 隧道读取状态。
type systemProcessProbe struct {
	testpluginv1.UnimplementedTargetServiceServer
	failures chan error
}

func (*systemProcessProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "processprobe", Provides: []*kernelv1.ServiceProvision{
		{ServiceName: testpluginv1.TargetService_ServiceDesc.ServiceName},
	}}
}

func (p *systemProcessProbe) Start(_ context.Context, host sdk.Host) error {
	testpluginv1.RegisterTargetServiceServer(host, p)
	host.Go(func(ctx context.Context) error {
		select {
		case failure := <-p.failures:
			return failure
		case <-ctx.Done():
			return nil
		}
	})
	return nil
}

func (*systemProcessProbe) PID() uint32 { return 9123 }

type systemDownstreamProbe struct{}

func (systemDownstreamProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "downstreamprobe", Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: testpluginv1.TargetService_ServiceDesc.ServiceName},
	}}
}

func (systemDownstreamProbe) Start(context.Context, sdk.Host) error { return nil }

type systemHTTPProbe struct {
	serverv1.HTTPServiceClient
	authv1.LoginTokenServiceClient
	host         sdk.Host
	controlToken string
}

func (*systemHTTPProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "systemprobe", Permissions: &kernelv1.Permissions{SetRequester: true}, Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: serverv1.HTTPService_ServiceDesc.ServiceName},
		{ServiceName: authv1.LoginTokenService_ServiceDesc.ServiceName},
		{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName, Optional: true},
	}}
}

func (p *systemHTTPProbe) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	httpConn, err := host.Dependency(serverv1.HTTPService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	loginConn, err := host.Dependency(authv1.LoginTokenService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.HTTPServiceClient = serverv1.NewHTTPServiceClient(httpConn)
	p.LoginTokenServiceClient = authv1.NewLoginTokenServiceClient(loginConn)
	return nil
}

func startSystemHTTP(t *testing.T, plugins ...sdk.Plugin) (*http.Client, string, *systemHTTPProbe) {
	t.Helper()
	dataDir := t.TempDir()
	probe := &systemHTTPProbe{}
	builtins := []sdk.Plugin{
		plugintest.NewStorage(dataDir), auth.New("test", time.Now), server.New("test", dataDir, nil), system.New("test"), probe,
	}
	if err := plugintest.Start(t, plugintest.Options{DataDir: dataDir, CriticalPluginIDs: []string{"server", "systemprobe"}},
		append(builtins, plugins...)...); err != nil {
		t.Fatal(err)
	}
	info, err := probe.GetOrigin(t.Context(), &serverv1.GetOriginRequest{})
	if err != nil {
		t.Fatal(err)
	}
	token, err := probe.IssueLoginToken(t.Context(), &authv1.IssueLoginTokenRequest{Client: commonv1.ClientKind_CLIENT_KIND_BROWSER})
	if err != nil {
		t.Fatal(err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	origin := info.GetOrigin()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, origin+"/login", strings.NewReader(`{"token":"`+token.GetToken()+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	res := readSystemHTTP(t, client, req)
	var login commonv1.LoginResponse
	if err := protojson.Unmarshal(res.Data, &login); res.Code != http.StatusOK || err != nil || login.GetControlToken() == "" {
		t.Fatalf("登录兑换未返回控制令牌：HTTP %d，解码错误 %v", res.Code, err)
	}
	probe.controlToken = login.GetControlToken()
	return client, origin, probe
}

type systemHTTPResponse struct {
	Code      int             `json:"code"`
	Data      json.RawMessage `json:"data"`
	ErrorCode string          `json:"errorCode"`
	TraceID   string          `json:"traceId"`
	Allow     string          `json:"-"`
}

func systemHTTPRequest(t *testing.T, client *http.Client, method, url, controlToken string) systemHTTPResponse {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if controlToken != "" {
		req.Header.Set("X-Qisheng-Control-Token", controlToken)
	}
	return readSystemHTTP(t, client, req)
}

func readSystemHTTP(t *testing.T, client *http.Client, req *http.Request) systemHTTPResponse {
	t.Helper()
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body systemHTTPResponse
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("%s %s 返回 HTTP %d，无法解析统一响应体：%v", req.Method, req.URL.RequestURI(), response.StatusCode, err)
	}
	if body.Code != response.StatusCode || (body.ErrorCode != "" && body.TraceID != response.Header.Get("X-Request-Id")) {
		t.Fatalf("HTTP 状态或追踪 ID 与统一响应体不符：%d %+v", response.StatusCode, body)
	}
	body.Allow = response.Header.Get("Allow")
	return body
}
