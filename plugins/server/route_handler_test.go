package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

const probeAPI = "/api/routeprobe"

type testPlugin struct {
	manifest *kernelv1.Manifest
	start    func(context.Context, sdk.Host) error
}

func (p testPlugin) Manifest() *kernelv1.Manifest                   { return p.manifest }
func (p testPlugin) Start(ctx context.Context, host sdk.Host) error { return p.start(ctx, host) }

func routeProbe(handler http.Handler) testPlugin {
	return testPlugin{
		manifest: &kernelv1.Manifest{
			Id: "routeprobe", Http: &kernelv1.HTTPManifest{Enabled: true, PublicPaths: []string{probeAPI + "/public", "/api/other/public"}},
			Provides: []*kernelv1.ServiceProvision{{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName}},
		},
		start: func(_ context.Context, host sdk.Host) error {
			httpx.RegisterRouteProvider(host, handler)
			return nil
		},
	}
}

// 直接观察插件对外报告的监听地址和访问日志。
type serverLog struct {
	address chan string
	access  chan map[string]any
}

func newServerLog() *serverLog {
	return &serverLog{address: make(chan string, 1), access: make(chan map[string]any, 16)}
}

func (l *serverLog) Write(data []byte) (int, error) {
	var record map[string]any
	if err := json.Unmarshal(data, &record); err != nil {
		return 0, err
	}
	if address, ok := record["addr"].(string); ok && record["plugin_id"] == "server" {
		l.address <- "http://" + address
	}
	if record["msg"] == "HTTP 请求已结束" {
		l.access <- record
	}
	return len(data), nil
}

func startServer(t *testing.T, logs *serverLog, plugins ...sdk.Plugin) {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	if err := plugintest.Start(t, plugintest.Options{Logger: logger}, append([]sdk.Plugin{server.New("test")}, plugins...)...); err != nil {
		t.Fatal(err)
	}
}

func await[T any](t *testing.T, values <-chan T) T {
	t.Helper()
	select {
	case value := <-values:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("等待可观察结果超时")
		var zero T
		return zero
	}
}

func testClient(t *testing.T) *http.Client {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func readHTTP(t *testing.T, res *http.Response, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestHTTPRouteForwardsRequestAndReplacesInternalHeaders(t *testing.T) {
	logs := newServerLog()
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input wrapperspb.StringValue
		if err := httpx.DecodeJSON(r.Body, &input); err != nil {
			t.Error(err)
			return
		}
		data, err := structpb.NewStruct(map[string]any{
			"method": r.Method, "path": r.URL.Path, "target": r.RequestURI, "query": r.URL.Query().Get("token"), "input": input.GetValue(),
			"header": strings.Join(r.Header.Values("X-Probe"), ","), "forged": r.Header.Get("X-Qisheng-Requester"),
			"internalId": r.Header.Get("X-Qisheng-Request-Id"), "id": httpx.RequestID(r.Context()),
			"externalId": r.Header.Get("X-Request-Id"), "caller": sdk.CallerID(r.Context()),
		})
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Add("Set-Cookie", "left=1")
		w.Header().Add("Set-Cookie", "right=2")
		w.Header().Set("X-Request-Id", "plugin-supplied")
		if err := httpx.WriteJSON(w, http.StatusCreated, data); err != nil {
			t.Error(err)
		}
	}))
	startServer(t, logs, probe)
	const target = probeAPI + "/a%2Fb?token=query%2Bsecret&literal=left#right"
	base := await(t, logs.address)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPatch, base+target, strings.NewReader(`"probe"`))
	if err != nil {
		t.Fatal(err)
	}
	req.URL.RawQuery = "token=query%2Bsecret&literal=left#right"
	req.Header["X-Probe"] = []string{"first", "second"}
	req.Header.Set("x-qisheng-requester", "client-supplied")
	req.Header.Set("x-qisheng-request-id", "client-supplied")
	req.Header.Set("x-request-id", "client-supplied")
	req.Header.Set("Connection", "x-qisheng-request-id")
	res, err := testClient(t).Do(req)
	body := readHTTP(t, res, err)
	id := res.Header.Get("X-Request-Id")
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 || res.StatusCode != http.StatusCreated || len(res.Cookies()) != 2 {
		t.Fatalf("响应状态、请求 ID 或多值头错误：%d %v %s", res.StatusCode, res.Header, body)
	}
	var result struct {
		Code int               `json:"code"`
		Data map[string]string `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil || result.Code != http.StatusCreated {
		t.Fatalf("响应体错误：%s (%v)", body, err)
	}
	for key, want := range map[string]string{
		"method": "PATCH", "path": probeAPI + "/a/b", "target": target, "query": "query+secret", "input": "probe",
		"header": "first,second", "forged": "", "internalId": id, "id": id, "externalId": "", "caller": "server",
	} {
		if result.Data[key] != want {
			t.Errorf("%s = %q，期望 %q", key, result.Data[key], want)
		}
	}
	log := await(t, logs.access)
	if log["request_id"] != id || log["path"] != probeAPI+"/a%2Fb" || log["http_status"] != float64(http.StatusCreated) ||
		strings.Contains(fmt.Sprint(log), "query") || strings.Contains(fmt.Sprint(log), "client-supplied") {
		t.Errorf("访问日志不符：%v", log)
	}
}

func TestHTTPRouteStreamsUploadAndResponse(t *testing.T) {
	logs := newServerLog()
	finish := make(chan struct{})
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var first [1]byte
		if _, err := io.ReadFull(r.Body, first[:]); err != nil {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if _, err := fmt.Fprintf(w, "data: %s\n\n", first[:]); err != nil {
			return
		}
		n, err := io.Copy(io.Discard, r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := fmt.Fprintf(w, "data: %d\n\n", n); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
		case <-finish:
		}
	}))
	startServer(t, logs, probe)
	upload, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, await(t, logs.address)+probeAPI+"/stream",
		io.MultiReader(strings.NewReader("a"), upload))
	if err != nil {
		t.Fatal(err)
	}
	res, err := testClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("未建立流式响应：%d %v", res.StatusCode, res.Header)
	}
	reader := bufio.NewReader(res.Body)
	assertEvent := func(want string) {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil || line != want+"\n" {
			t.Fatalf("事件为 %q (%v)，期望 %s", line, err, want)
		}
		if line, err := reader.ReadString('\n'); err != nil || line != "\n" {
			t.Fatalf("事件缺少空行：%q (%v)", line, err)
		}
	}
	assertEvent("data: a")
	const size = 5 * 1024 * 1024
	go func() {
		_, err := writer.Write(bytes.Repeat([]byte("b"), size))
		_ = writer.CloseWithError(err)
	}()
	assertEvent(fmt.Sprintf("data: %d", size))
	close(finish)
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
}

func assertHTTPError(t *testing.T, res *http.Response, readErr error, code int, errorCode, message string) {
	t.Helper()
	body := readHTTP(t, res, readErr)
	var result struct {
		Code      int             `json:"code"`
		Message   string          `json:"message"`
		Data      json.RawMessage `json:"data"`
		ErrorCode string          `json:"errorCode"`
		TraceID   string          `json:"traceId"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatalf("错误响应不是 JSON：%s (%v)", body, err)
	}
	if res.StatusCode != code || result.Code != code || result.ErrorCode != errorCode || result.TraceID == "" ||
		result.TraceID != res.Header.Get("X-Request-Id") || string(result.Data) != "null" || result.Message == "" ||
		(message != "" && result.Message != message) || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("错误响应不符：%d %v %s", res.StatusCode, res.Header, body)
	}
}

func TestHTTPRouteConvertsBusinessErrorAndRejectsWebSocket(t *testing.T) {
	logs := newServerLog()
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 业务错误必须保留 gRPC ErrorInfo 中的自定义 HTTP 状态。
		conflict := errs.New("PROBE_CONFLICT", http.StatusConflict, codes.FailedPrecondition, "测试资源冲突")
		if err := httpx.WriteError(w, r, conflict.GRPCStatus().Err()); err != nil {
			t.Error(err)
		}
	}))
	startServer(t, logs, probe)
	client := testClient(t)
	url := await(t, logs.address) + probeAPI + "/"
	res, err := client.Get(url)
	assertHTTPError(t, res, err, http.StatusConflict, "PROBE_CONFLICT", "测试资源冲突")
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "WebSocket")
	res, err = client.Do(req)
	assertHTTPError(t, res, err, http.StatusBadRequest, "WEBSOCKET_UNSUPPORTED", "")
	req.Header.Del("Upgrade")
	req.Header.Set("X-Large", strings.Repeat("x", 70*1024))
	res, err = client.Do(req)
	assertHTTPError(t, res, err, http.StatusRequestHeaderFieldsTooLarge, "REQUEST_HEADER_TOO_LARGE", "")
}

func TestHTTPRouteRespondsBeforeUploadEnds(t *testing.T) {
	logs := newServerLog()
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
			t.Error(err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	startServer(t, logs, probe)
	address := strings.TrimPrefix(await(t, logs.address), "http://")
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST %s/early HTTP/1.1\r\nHost: %s\r\nContent-Length: 1048576\r\n\r\na", probeAPI, address); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodPost})
	body := readHTTP(t, res, err)
	if res.StatusCode != http.StatusAccepted || body != "" {
		t.Fatalf("未结束的上传应能收到完整的提前响应：%d %q", res.StatusCode, body)
	}
}

func TestHTTPRouteAbortsResponseAfterStreamingError(t *testing.T) {
	logs := newServerLog()
	chunk := bytes.Repeat([]byte("response\n"), 600*1024)
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := w.Write(chunk); err != nil {
			t.Error(err)
			return
		}
		if err := httpx.WriteError(w, r, errs.New("PROBE_FAILED", http.StatusConflict, codes.Aborted, "测试流中断")); err != nil {
			t.Error(err)
		}
	}))
	startServer(t, logs, probe)
	res, err := testClient(t).Get(await(t, logs.address) + probeAPI + "/long-response")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || !bytes.Equal(body, chunk) || err != io.ErrUnexpectedEOF {
		t.Fatalf("流中断时应保留已发送的状态和正文：状态 %d，收到 %d 字节，错误 %v", res.StatusCode, len(body), err)
	}
}

func TestHTTPRouteBecomesAvailableOnProviderStart(t *testing.T) {
	logs := newServerLog()
	client := testClient(t)
	release := make(chan struct{})
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	register := probe.start
	probe.start = func(ctx context.Context, host sdk.Host) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return register(ctx, host)
		}
	}
	type result struct {
		url string
		res *http.Response
		err error
	}
	initial := make(chan result, 1)
	go func() {
		defer close(release)
		select {
		case base := <-logs.address:
			url := base + probeAPI + "/"
			res, err := client.Get(url)
			initial <- result{url: url, res: res, err: err}
		case <-t.Context().Done():
			initial <- result{err: t.Context().Err()}
		}
	}()
	startServer(t, logs, probe)
	first := await(t, initial)
	assertHTTPError(t, first.res, first.err, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "")
	res, err := client.Get(first.url)
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusNoContent || body != "" {
		t.Fatalf("同一监听地址未随提供方启动恢复：%d %q", res.StatusCode, body)
	}
}

func TestHTTPRouteServesStaticFilesAndQueriesPublicPaths(t *testing.T) {
	logs := newServerLog()
	files := fstest.MapFS{"app.123.js": {Data: []byte("export {};\n")}}
	probe := routeProbe(http.StripPrefix("/plugins/routeprobe", http.FileServerFS(files)))
	probe.manifest.Http.Enabled = false
	probe.manifest.Http.PublicPaths = append(probe.manifest.Http.PublicPaths, "/plugins/routeprobe/app.123.js")
	var manifests kernelv1.PluginServiceClient
	reader := testPlugin{
		manifest: &kernelv1.Manifest{Id: "routereader", Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: kernelv1.PluginService_ServiceDesc.ServiceName},
		}},
		start: func(_ context.Context, host sdk.Host) error {
			conn, err := host.Dependency(kernelv1.PluginService_ServiceDesc.ServiceName)
			if err != nil {
				return err
			}
			manifests = kernelv1.NewPluginServiceClient(conn)
			return nil
		},
	}
	startServer(t, logs, probe, reader)
	base := await(t, logs.address)
	client := testClient(t)
	const asset = "/plugins/routeprobe/app.123.js"
	res, err := client.Get(base + asset)
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || body != "export {};\n" {
		t.Fatalf("插件前端包响应不符：%d %q", res.StatusCode, body)
	}
	res, err = client.Get(base + probeAPI + "/public")
	assertHTTPError(t, res, err, http.StatusNotFound, "NOT_FOUND", "")
	res, err = client.Get(base + "/settings")
	assertHTTPError(t, res, err, http.StatusNotFound, "NOT_FOUND", "")
	for path, want := range map[string]bool{asset: true, asset + "/child": false, "/api/other/public": false, probeAPI + "/public": false} {
		got, err := server.IsPublicPath(t.Context(), manifests, path)
		if err != nil || got != want {
			t.Errorf("免登录查询 %q = %t (%v)，期望 %t", path, got, err, want)
		}
	}
}
