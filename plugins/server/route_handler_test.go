package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	authv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/auth/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
			Id: "routeprobe", Http: &kernelv1.HTTPManifest{Enabled: true, PublicPaths: []string{
				probeAPI + "/public", probeAPI + "/", probeAPI + "/a%2Fb",
				probeAPI + "/stream", probeAPI + "/early", probeAPI + "/multipart", probeAPI + "/long-response",
			}},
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
	address  chan string
	access   chan map[string]any
	failures chan map[string]any
}

func newServerLog() *serverLog {
	return &serverLog{address: make(chan string, 1), access: make(chan map[string]any, 16), failures: make(chan map[string]any, 16)}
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
	if record["level"] == "ERROR" && record["plugin_id"] == "server" {
		l.failures <- record
	}
	return len(data), nil
}

func startServer(t *testing.T, logs *serverLog, plugins ...sdk.Plugin) {
	t.Helper()
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	if err := plugintest.Start(t, plugintest.Options{Logger: logger}, append([]sdk.Plugin{New("test", "", nil), sessionProbe(testLoginSessions{})}, plugins...)...); err != nil {
		t.Fatal(err)
	}
}

type testLoginSessions struct {
	authv1.UnimplementedLoginSessionServiceServer
}

func (testLoginSessions) ValidateLoginSession(_ context.Context, req *authv1.ValidateLoginSessionRequest) (*authv1.ValidateLoginSessionResponse, error) {
	if req.GetSessionToken() != "test" {
		return nil, status.Error(codes.Unauthenticated, "测试登录会话无效")
	}
	if req.GetRequireControlToken() && req.GetControlToken() != "test-control" {
		return nil, errs.New("CONTROL_TOKEN_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "需要控制令牌")
	}
	return &authv1.ValidateLoginSessionResponse{Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP}, nil
}

func (testLoginSessions) ExchangeLoginToken(context.Context, *authv1.ExchangeLoginTokenRequest) (*authv1.ExchangeLoginTokenResponse, error) {
	return &authv1.ExchangeLoginTokenResponse{
		SessionToken: "test", Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP, ControlToken: "test-control",
	}, nil
}

type gatedLoginSessions struct {
	testLoginSessions
	entered chan<- struct{}
	release <-chan struct{}
}

func (s gatedLoginSessions) ValidateLoginSession(ctx context.Context, req *authv1.ValidateLoginSessionRequest) (*authv1.ValidateLoginSessionResponse, error) {
	s.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return s.testLoginSessions.ValidateLoginSession(ctx, req)
	}
}

func sessionProbe(sessions authv1.LoginSessionServiceServer) testPlugin {
	return testPlugin{
		manifest: &kernelv1.Manifest{Id: "testauth", Provides: []*kernelv1.ServiceProvision{
			{ServiceName: authv1.LoginSessionService_ServiceDesc.ServiceName},
		}},
		start: func(_ context.Context, host sdk.Host) error {
			authv1.RegisterLoginSessionServiceServer(host, sessions)
			return nil
		},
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
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{}} //egress:exempt 测试进程向本机 HTTP 隧道发送请求。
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
			"controlToken": r.Header.Get("X-Qisheng-Control-Token"),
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
	req.Header.Set("X-Qisheng-Control-Token", "client-supplied")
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
		"controlToken": "",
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

func TestHTTPRouteRequiresControlTokenForDeclaredWrites(t *testing.T) {
	logs := newServerLog()
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.Header.Values("X-Qisheng-Control-Token")) != 0 {
			t.Error("路由提供方收到了控制令牌请求头")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	probe.manifest.Http.ControlTokenPathPrefixes = []string{probeAPI + "/control/"}
	startServer(t, logs, probe)
	base := await(t, logs.address)
	client := testClient(t)
	res, err := client.Post(base+"/login", "application/json", strings.NewReader(`{"token":"test"}`))
	body := readHTTP(t, res, err)
	if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" || len(res.Cookies()) != 1 {
		t.Fatalf("登录兑换响应不符：HTTP %d", res.StatusCode)
	}
	session := res.Cookies()[0]
	for _, tc := range []struct {
		method, path, token string
		want                int
	}{
		{http.MethodPost, "/control/action", "", http.StatusForbidden},
		{http.MethodPut, "/control/action", "", http.StatusForbidden},
		{http.MethodPatch, "/control/action", "", http.StatusForbidden},
		{http.MethodDelete, "/control/action", "", http.StatusForbidden},
		{http.MethodPost, "/control/action", "wrong", http.StatusForbidden},
		{http.MethodPost, "/%63ontrol/action", "", http.StatusForbidden},
		{http.MethodPost, "/control/action", "test-control", http.StatusNoContent},
		{http.MethodGet, "/control/action", "", http.StatusNoContent},
		{http.MethodPost, "/ordinary", "", http.StatusNoContent},
	} {
		t.Run(tc.method+tc.path+"/"+tc.token, func(t *testing.T) {
			req, err := http.NewRequestWithContext(t.Context(), tc.method, base+probeAPI+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.AddCookie(session)
			if tc.token != "" {
				req.Header.Set("X-Qisheng-Control-Token", tc.token)
			}
			res, err := client.Do(req)
			if tc.want == http.StatusForbidden {
				assertHTTPError(t, res, err, tc.want, "CONTROL_TOKEN_REQUIRED", "")
				return
			}
			if body := readHTTP(t, res, err); res.StatusCode != tc.want {
				t.Fatalf("预期 HTTP %d，实际 HTTP %d，响应 %s", tc.want, res.StatusCode, body)
			}
		})
	}
	var login struct {
		Data struct {
			ControlToken string `json:"controlToken"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &login); err != nil || login.Data.ControlToken != "test-control" {
		t.Fatalf("登录响应必须返回控制令牌，解码错误 %v", err)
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
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Length", "0")
		w.Header().Set("X-Request-Id", "plugin-supplied")
		w.Header().Set("X-Qisheng-Probe", "internal")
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
	if res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("X-Request-Id") == "plugin-supplied" ||
		res.Header.Get("X-Qisheng-Probe") != "" {
		t.Fatal("错误响应应保留业务缓存头，并继续过滤插件提供的内部头和追踪 ID")
	}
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
	sendBody := make(chan struct{}, 1)
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
			t.Error(err)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-sendBody:
		}
		if _, err := io.WriteString(w, "提前响应"); err != nil {
			t.Error(err)
		}
	}))
	startServer(t, logs, probe)
	address := strings.TrimPrefix(await(t, logs.address), "http://")
	for _, expect := range []bool{false, true} {
		t.Run(fmt.Sprintf("Expect=%t", expect), func(t *testing.T) {
			_, reader := partialUpload(t, address, expect)
			res, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
			if err != nil {
				t.Fatal(err)
			}
			sendBody <- struct{}{}
			if body := readHTTP(t, res, nil); res.StatusCode != http.StatusAccepted || body != "提前响应" {
				t.Fatalf("未结束的上传应能收到完整的提前响应：%d %q", res.StatusCode, body)
			}
		})
	}
}

func TestHTTPRouteRejectsBeforeUploadEnds(t *testing.T) {
	logs := newServerLog()
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
			t.Error(err)
			return
		}
		err := errs.New("PROBE_REJECTED", http.StatusUnprocessableEntity, codes.InvalidArgument, "测试上传被拒绝")
		if err := httpx.WriteError(w, r, err); err != nil {
			t.Error(err)
		}
	}))
	startServer(t, logs, probe)
	address := strings.TrimPrefix(await(t, logs.address), "http://")
	for _, expect := range []bool{false, true} {
		t.Run(fmt.Sprintf("Expect=%t", expect), func(t *testing.T) {
			_, reader := partialUpload(t, address, expect)
			res, err := http.ReadResponse(reader, &http.Request{Method: http.MethodPost})
			assertHTTPError(t, res, err, http.StatusUnprocessableEntity, "PROBE_REJECTED", "测试上传被拒绝")
		})
	}
}

func TestHTTPRouteCancelsWhenUploadClientDisconnects(t *testing.T) {
	logs := newServerLog()
	received := make(chan struct{}, 1)
	canceled := make(chan error, 1)
	probe := routeProbe(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadFull(r.Body, make([]byte, 1)); err != nil {
			t.Error(err)
			return
		}
		received <- struct{}{}
		<-r.Context().Done()
		canceled <- r.Context().Err()
	}))
	startServer(t, logs, probe)
	address := strings.TrimPrefix(await(t, logs.address), "http://")
	conn, _ := partialUpload(t, address, true)
	await(t, received)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := await(t, canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("客户端断开后应取消插件请求，实际为 %v", err)
	}
}

func partialUpload(t *testing.T, address string, expect bool) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	header := ""
	if expect {
		header = "Expect: 100-continue\r\n"
	}
	if _, err := fmt.Fprintf(conn, "POST %s/early HTTP/1.1\r\nHost: %s\r\nContent-Length: 1048576\r\n%s\r\n", probeAPI, address, header); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	req := &http.Request{Method: http.MethodPost}
	if expect {
		res, err := http.ReadResponse(reader, req)
		if body := readHTTP(t, res, err); res.StatusCode != http.StatusContinue || body != "" {
			t.Fatalf("发送部分正文前应收到 100 Continue：%d %q", res.StatusCode, body)
		}
	}
	if _, err := io.WriteString(conn, "a"); err != nil {
		t.Fatal(err)
	}
	return conn, reader
}

func TestHTTPRouteRemovesMultipartTempFiles(t *testing.T) {
	for _, panics := range []bool{false, true} {
		t.Run(fmt.Sprintf("panic=%t", panics), func(t *testing.T) {
			logs := newServerLog()
			diskFile := make(chan string, 1)
			probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseMultipartForm(1024); err != nil {
					t.Error(err)
					return
				}
				file, _, err := r.FormFile("upload")
				if err != nil {
					t.Error(err)
					return
				}
				defer func() { _ = file.Close() }()
				onDisk, ok := file.(*os.File)
				if !ok {
					t.Error("multipart 文件应超过内存阈值并落盘")
					return
				}
				info, err := os.Stat(onDisk.Name())
				if err != nil || info.Size() != 128*1024 {
					t.Errorf("无法确认落盘的 multipart 文件：%v", err)
					return
				}
				diskFile <- onDisk.Name()
				if panics {
					panic("测试 multipart 处理器异常")
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			startServer(t, logs, probe)
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			part, err := writer.CreateFormFile("upload", "probe.bin")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := part.Write(bytes.Repeat([]byte("x"), 128*1024)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			res, err := testClient(t).Post(await(t, logs.address)+probeAPI+"/multipart", writer.FormDataContentType(), &body)
			if panics {
				assertHTTPError(t, res, err, http.StatusInternalServerError, "INTERNAL_ERROR", "")
			} else if body := readHTTP(t, res, err); res.StatusCode != http.StatusNoContent || body != "" {
				t.Fatalf("multipart 响应不符：%d %q", res.StatusCode, body)
			}
			path := await(t, diskFile)
			t.Cleanup(func() { _ = os.Remove(path) })
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Errorf("处理器结束后临时文件应已清理，实际检查错误为 %v", err)
			}
		})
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
	client.Timeout = time.Second
	release, finishStart := context.WithCancel(t.Context())
	registered := make(chan struct{})
	authEntered := make(chan struct{}, 2)
	const privatePath = probeAPI + "/private"
	const localPath = probeAPI + "/local"
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	probe.manifest.Http.LocalSocketPaths = []string{localPath}
	register := probe.start
	probe.start = func(ctx context.Context, host sdk.Host) error {
		if err := register(ctx, host); err != nil {
			return err
		}
		close(registered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release.Done():
			return ctx.Err()
		}
	}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	auth := sessionProbe(gatedLoginSessions{entered: authEntered, release: release.Done()})
	started := make(chan error, 1)
	startDone := make(chan struct{})
	go func() {
		defer close(startDone)
		started <- plugintest.Start(t, plugintest.Options{Logger: logger}, New("test", "", nil), auth, probe)
	}()
	defer func() {
		finishStart()
		<-startDone
	}()

	base := await(t, logs.address)
	await(t, registered)
	send := func(path, token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.AddCookie(&http.Cookie{Name: loginCookieName(""), Value: token})
		}
		return client.Do(req)
	}
	res, err := send(privatePath, "")
	assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")
	res, err = send(localPath, "test")
	assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")
	// 路由仍未发布时，存在 Cookie 的请求按 ADR-0016 返回 503。
	res, err = send(privatePath, "invalid")
	assertHTTPError(t, res, err, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "")
	if len(authEntered) != 0 {
		t.Fatal("提供方仍在 Start 时进入了会话校验")
	}

	finishStart()
	if err := await(t, started); err != nil {
		t.Fatal(err)
	}
	res, err = send(privatePath, "invalid")
	assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")
	res, err = send(localPath, "test")
	assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")
	res, err = send(privatePath, "test")
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusNoContent || body != "" {
		t.Fatalf("同一监听地址未随提供方启动恢复：%d %q", res.StatusCode, body)
	}
}

func TestHTTPLogsCancellationDuringAuthentication(t *testing.T) {
	logs := newServerLog()
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	entered := make(chan struct{}, 1)
	auth := sessionProbe(gatedLoginSessions{entered: entered})
	probe := routeProbe(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("取消校验时不应进入插件处理器")
	}))
	if err := plugintest.Start(t, plugintest.Options{Logger: logger}, New("test", "", nil), auth, probe); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, await(t, logs.address)+probeAPI+"/private", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: loginCookieName(""), Value: "test"})
	assertHTTPClientCancellation(t, testClient(t), req, entered, logs)
}

type gatedReadiness struct {
	kernelv1.PluginServiceClient
	entered chan<- struct{}
}

func (s gatedReadiness) GetReadiness(ctx context.Context, _ *kernelv1.GetReadinessRequest, _ ...grpc.CallOption) (*kernelv1.GetReadinessResponse, error) {
	s.entered <- struct{}{}
	<-ctx.Done()
	return nil, status.FromContextError(ctx.Err()).Err()
}

func TestHTTPLogsCancellationDuringReadiness(t *testing.T) {
	logs := newServerLog()
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	entered := make(chan struct{}, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", readinessHandler(gatedReadiness{entered: entered}))
	server := httptest.NewServer(accessLog(logger, "", mux))
	defer server.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/readyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	assertHTTPClientCancellation(t, server.Client(), req, entered, logs)
}

func assertHTTPClientCancellation(t *testing.T, client *http.Client, req *http.Request, entered <-chan struct{}, logs *serverLog) {
	t.Helper()
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		res, err := client.Do(req.WithContext(ctx))
		if res != nil {
			_ = res.Body.Close()
		}
		done <- err
	}()
	await(t, entered)
	cancel()
	if err := await(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("客户端请求未取消：%v", err)
	}
	if record := await(t, logs.access); record["http_status"] != float64(499) {
		t.Fatalf("客户端取消应记录为 499：%v", record)
	}
	select {
	case record := <-logs.failures:
		t.Fatalf("客户端取消不应记为服务端错误：%v", record)
	default:
	}
}

func TestHTTPRouteRecoversAfterProviderRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 用内存连接承载真实 HTTP，使 Accept 和空闲连接的读取能随假时钟等待。
		lifetime, closeListener := context.WithCancel(t.Context())
		defer closeListener()
		listener := &pipeListener{ctx: lifetime, close: closeListener, incoming: make(chan net.Conn)}

		server := &plugin{version: "test"}
		serverUnderTest := testPlugin{manifest: server.Manifest(), start: func(ctx context.Context, host sdk.Host) error {
			return server.start(ctx, host, func(context.Context, string, string) (net.Listener, error) { return listener, nil })
		}}
		trigger := make(chan struct{})
		attempt := 0
		probe := routeProbe(nil)
		probe.start = func(_ context.Context, host sdk.Host) error {
			attempt++
			instance := fmt.Sprintf("实例 %d", attempt)
			httpx.RegisterRouteProvider(host, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if _, err := io.WriteString(w, instance); err != nil {
					t.Error(err)
				}
			}))
			if attempt == 1 {
				host.Go(func(ctx context.Context) error {
					select {
					case <-trigger:
						return errors.New("测试提供方运行中失败")
					case <-ctx.Done():
						return nil
					}
				})
			}
			return nil
		}
		if err := plugintest.Start(t, plugintest.Options{}, serverUnderTest, sessionProbe(testLoginSessions{}), probe); err != nil {
			t.Fatal(err)
		}

		client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: listener.dial}} //egress:exempt 测试通过内存连接驱动隧道。
		t.Cleanup(client.CloseIdleConnections)
		url := "http://" + listener.Addr().String() + probeAPI + "/"
		checkInstance := func(want string) {
			t.Helper()
			res, err := client.Get(url)
			if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || body != want {
				t.Fatalf("同一地址应返回 %q，实际为 %d %q", want, res.StatusCode, body)
			}
		}
		checkInstance("实例 1")
		close(trigger)
		synctest.Wait()
		time.Sleep(time.Second - time.Nanosecond)
		synctest.Wait()
		res, err := client.Get(url)
		assertHTTPError(t, res, err, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "")
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		checkInstance("实例 2")
	})
}

type pipeListener struct {
	ctx      context.Context
	close    context.CancelFunc
	incoming chan net.Conn
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error { l.close(); return nil }

func (l *pipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}
}

func (l *pipeListener) dial(ctx context.Context, _, _ string) (conn net.Conn, err error) {
	client, server := net.Pipe()
	select {
	case l.incoming <- server:
		return client, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.ctx.Done():
		err = net.ErrClosed
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}

func TestHTTPRouteServesStaticFilesAndChecksPublicPaths(t *testing.T) {
	logs := newServerLog()
	files := fstest.MapFS{"app.123.js": {Data: []byte("export {};\n")}}
	probe := routeProbe(http.StripPrefix("/plugins/routeprobe", http.FileServerFS(files)))
	probe.manifest.Http.Enabled = false
	probe.manifest.Http.PublicPaths = append(probe.manifest.Http.PublicPaths, "/plugins/routeprobe/app.123.js")
	startServer(t, logs, probe)
	base := await(t, logs.address)
	client := testClient(t)
	const asset = "/plugins/routeprobe/app.123.js"
	res, err := client.Get(base + asset)
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || body != "export {};\n" {
		t.Fatalf("插件前端包响应不符：%d %q", res.StatusCode, body)
	}
	for _, path := range []string{asset + "/child", probeAPI + "/public"} {
		t.Run(path, func(t *testing.T) {
			res, err := client.Get(base + path)
			assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")
		})
	}
	res, err = client.Post(base+"/login", "application/json", strings.NewReader(`{"token":"test"}`))
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || len(res.Cookies()) != 1 {
		t.Fatalf("测试登录失败：%d %s", res.StatusCode, body)
	}
	session := res.Cookies()[0]
	for _, path := range []string{probeAPI + "/public", "/settings"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(session)
		res, err := client.Do(req)
		assertHTTPError(t, res, err, http.StatusNotFound, "NOT_FOUND", "")
	}
}

func TestHTTPRoutePublicPathsApplyOnlyToOwningPlugin(t *testing.T) {
	const path = "/api/other/public"
	logs := newServerLog()
	declaring := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "routeprobe")
	}))
	declaring.manifest.Http.PublicPaths = append(declaring.manifest.Http.PublicPaths, path)
	owner := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "other")
	}))
	owner.manifest.Id = "other"
	owner.manifest.Http.PublicPaths = nil
	startServer(t, logs, declaring, owner)
	base := await(t, logs.address)
	client := testClient(t)

	res, err := client.Get(base + probeAPI + "/public")
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || body != "routeprobe" {
		t.Fatalf("声明方的自身免登录接口响应不符：%d %q", res.StatusCode, body)
	}
	res, err = client.Get(base + path)
	assertHTTPError(t, res, err, http.StatusUnauthorized, "UNAUTHORIZED", "")

	res, err = client.Post(base+"/login", "application/json", strings.NewReader(`{"token":"test"}`))
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || len(res.Cookies()) != 1 {
		t.Fatalf("测试登录失败：%d %s", res.StatusCode, body)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(res.Cookies()[0])
	res, err = client.Do(req)
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || body != "other" {
		t.Fatalf("登录请求应命中所属插件 other：%d %q", res.StatusCode, body)
	}
}
