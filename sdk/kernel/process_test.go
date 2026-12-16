package kernel_test

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/internal/childrace"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"go.yaml.in/yaml/v4"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestProcessPluginHelper(t *testing.T) {
	if args := flag.Args(); len(args) >= 2 && args[0] == "qisheng-test-plugin" {
		if len(args) == 3 {
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			// ServePlugin 会重定向输出，因此要在调用它前继承宿主的原始管道。
			holder := exec.Command(exe, "-test.run=^TestProcessPluginPipeHolder$", "--", "qisheng-test-pipe-holder", args[2])
			holder.Stdout, holder.Stderr = os.Stdout, os.Stderr
			if err := holder.Start(); err != nil {
				t.Fatal(err)
			}
			go func() { _ = holder.Wait() }()
		}
		if args[1] == "processstalledtls" {
			ready := waitForProcessFile(t, args[2]+".ready")
			_, address, _ := strings.Cut(ready, "\n")
			// 孙进程接受连接但不响应 yamux/TLS。go-plugin 的 stdio 建流会等待它。
			fmt.Printf("1|1|tcp|%s|grpc||true\n", address)
		}
		if args[1] == "processhandshake" || args[1] == "processstalledtls" {
			// 模拟启动了孙进程、但还没发出 go-plugin 握手的插件。
			time.Sleep(time.Minute)
			return
		}
		if args[1] == "processlogs" {
			_, _ = fmt.Fprintln(os.Stderr, `{"@message":7,"text":"native-stderr-probe"}`)
			_, _ = fmt.Fprintln(os.Stderr, "native-long-probe\x1b"+strings.Repeat("z", 70<<10))
		}
		if err := kernel.ServePlugin(processTestPlugin(args[1]), slog.Default()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProcessPluginPipeHolder(t *testing.T) {
	if args := flag.Args(); len(args) == 2 && args[0] == "qisheng-test-pipe-holder" {
		release := args[1]
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		go func() {
			conn, err := listener.Accept()
			if err == nil {
				defer func() { _ = conn.Close() }()
				_ = os.WriteFile(release+".connected", []byte("connected"), 0o600)
				<-t.Context().Done()
			}
		}()
		ready := fmt.Sprintf("%d\n%s", os.Getpid(), listener.Addr())
		if err := os.WriteFile(release+".ready", []byte(ready), 0o600); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(18 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(release); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err := os.WriteFile(release+".done", nil, 0o600); err != nil {
			t.Error(err)
		}
	}
}

func TestProcessPluginUnaryAndConfig(t *testing.T) {
	var config yaml.Node
	if err := yaml.Unmarshal([]byte("message: 跨进程配置"), &config); err != nil {
		t.Fatal(err)
	}
	const id = "processprobe"
	command := processCommand(t, id)
	// 普通环境覆盖项不能替换内核的握手和证书配置。
	command.Env = append(command.Env, "QISHENG_PLUGIN_HANDSHAKE=incorrect", "PLUGIN_CLIENT_CERT=incorrect")
	conn, _ := startProcessTest(t, id, kernel.Options{
		UserConfig: map[string]yaml.Node{id: config}, OutOfProcess: map[string]kernel.ProcessCommand{id: command},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	resp, err := testv1.NewProbeServiceClient(conn).Exchange(ctx, &testv1.ExchangeRequest{})
	if err != nil || string(resp.GetPayload()) != "跨进程配置" || resp.GetCallerId() != "testcaller" {
		t.Fatalf("跨进程调用返回 %v，错误 %v", resp, err)
	}
}

func TestProcessPluginControlReportsExecutionModeAndPID(t *testing.T) {
	const id = "processprobe"
	const outOfProcess = kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS
	var reader kernelv1.PluginServiceClient
	var caller sdk.Host
	var dependency grpc.ClientConnInterface
	consumer := testPlugin{id: "consumer", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		var err error
		dependency, err = host.Dependency(probeService)
		return err
	}}
	options := kernel.Options{DataDir: t.TempDir(), OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}}
	stop, err := kernel.Start(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil)), []sdk.Plugin{
		processTestPlugin(id), consumer, controlCaller("server", &caller), pluginObserver(&reader),
	}, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopForTest(t, stop) })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	checkRunning := func(restarts uint32) {
		t.Helper()
		item := assertPluginState(t, supervisionList(t, reader), id, running)
		pid, err := testv1.NewProbeServiceClient(dependency).Exchange(ctx, &testv1.ExchangeRequest{Action: "pid"})
		if err != nil || string(pid.GetPayload()) != strconv.FormatUint(uint64(item.GetPid()), 10) ||
			item.GetPid() == 0 || item.GetExecutionMode() != outOfProcess || item.GetRestartCount() != restarts {
			t.Fatalf("进程外实例状态应包含实际 PID 和重启次数，状态 %v，进程返回 %v，错误 %v", item, pid, err)
		}
	}
	checkRunning(0)
	control := pluginControlClient(t, caller)
	userCtx := userRequest(ctx, caller)
	if _, err := control.DisablePlugin(userCtx, &kernelv1.DisablePluginRequest{PluginId: id}); err != nil {
		t.Fatal(err)
	}
	list := supervisionList(t, reader)
	assertPluginState(t, list, "consumer", kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES)
	item := assertPluginState(t, list, id, disabled)
	if item.GetPid() != 0 || item.GetExecutionMode() != outOfProcess {
		t.Fatalf("停用后应清空 PID 并保留运行方式，实际 %v", item)
	}
	if _, err := control.EnablePlugin(userCtx, &kernelv1.EnablePluginRequest{PluginId: id}); err != nil {
		t.Fatal(err)
	}
	stream, err := reader.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{AfterSequence: list.GetLastSequence()})
	if err != nil {
		t.Fatal(err)
	}
	for {
		update, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if change := update.GetChange(); change.GetPluginId() == "consumer" && change.GetState() == running {
			break
		}
	}
	checkRunning(1)
	for _, change := range assertPluginState(t, supervisionList(t, reader), id, running).GetStateChanges() {
		if change.GetState() == failed {
			t.Fatalf("正常停用和启用不得产生失败状态: %v", change)
		}
	}
}

func processCommand(t *testing.T, id string) kernel.ProcessCommand {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return kernel.ProcessCommand{
		Path: exe, Args: []string{"-test.run=^TestProcessPluginHelper$", "--", "qisheng-test-plugin", id},
		Env: childrace.Env(t),
	}
}

func startProcessTest(t *testing.T, id string, options kernel.Options, others ...sdk.Plugin) (grpc.ClientConnInterface, sdk.Host) {
	t.Helper()
	return startProcessTestWithLogger(t, id, slog.New(slog.NewTextHandler(io.Discard, nil)), options, others...)
}

func startProcessTestWithLogger(t *testing.T, id string, logger *slog.Logger, options kernel.Options, others ...sdk.Plugin) (grpc.ClientConnInterface, sdk.Host) {
	t.Helper()
	if options.OutOfProcess == nil {
		options.OutOfProcess = map[string]kernel.ProcessCommand{}
	}
	if _, ok := options.OutOfProcess[id]; !ok {
		options.OutOfProcess[id] = processCommand(t, id)
	}
	options.CriticalPluginIDs = append(options.CriticalPluginIDs, id, "testcaller")
	var conn grpc.ClientConnInterface
	var callerHost sdk.Host
	caller := testPlugin{id: "testcaller", setRequester: true, dependencies: []string{probeService, serverv1.RouteProvider_ServiceDesc.ServiceName}, start: func(_ context.Context, host sdk.Host) error {
		callerHost = host
		var err error
		conn, err = host.Dependency(probeService)
		return err
	}}
	plugins := append([]sdk.Plugin{processTestPlugin(id), caller}, others...)
	stop, err := kernel.Start(t.Context(), logger, plugins, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return conn, callerHost
}

func TestProcessPluginRelay(t *testing.T) {
	for _, remote := range []bool{false, true} {
		t.Run(fmt.Sprintf("remote-target=%t", remote), func(t *testing.T) {
			target := processTestPlugin("processtarget")
			options := kernel.Options{CriticalPluginIDs: []string{"processtarget"}}
			if remote {
				options.OutOfProcess = map[string]kernel.ProcessCommand{"processtarget": processCommand(t, "processtarget")}
			}
			conn, caller := startProcessTest(t, "processrelay", options, target)
			client := testv1.NewProbeServiceClient(conn)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			user := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP}
			userCtx := caller.WithRequester(ctx, user)
			var header, trailer metadata.MD
			resp, err := client.Exchange(tracecontext.WithRequestID(userCtx, testRequestID), &testv1.ExchangeRequest{}, grpc.Header(&header), grpc.Trailer(&trailer))
			if err != nil || resp.GetCallerId() != "testcaller" || resp.GetForwardedCallerId() != "processrelay" ||
				resp.GetRequestId() != testRequestID || resp.GetForwardedRequestId() != testRequestID {
				t.Fatalf("逐跳调用方或请求 ID 错误，响应 %v，错误 %v", resp, err)
			}
			assertRequester(t, resp.GetRequester(), user)
			assertRequester(t, resp.GetForwardedRequester(), user)
			assertProcessMetadata(t, header, trailer, "unary")
			resp, err = client.Exchange(userCtx, &testv1.ExchangeRequest{Action: "wrong-handle"})
			if err != nil || resp.GetRequestId() == "" || resp.GetForwardedRequestId() != resp.GetRequestId() || resp.GetForwardedCallerId() != "processrelay" {
				t.Fatalf("缺失请求 ID 时应生成并透传，响应 %v，错误 %v", resp, err)
			}
			assertRequester(t, resp.GetRequester(), user)
			assertRequester(t, resp.GetForwardedRequester(), sdk.Requester(ctx))
			_, err = client.Exchange(ctx, &testv1.ExchangeRequest{Action: "wrong-service"})
			assertRPCError(t, err, "SERVICE_CONNECTION_MISMATCH", codes.PermissionDenied, http.StatusForbidden, probeService)
			assertProcessTunnel(t, client, userCtx, "processrelay", user)
		})
	}
}

func TestProcessPluginStreamAndError(t *testing.T) {
	conn, host := startProcessTest(t, "processprobe", kernel.Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client := testv1.NewProbeServiceClient(conn)
	_, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "invalid"})
	assertRPCError(t, err, "PROBE_REJECTED", codes.InvalidArgument, http.StatusUnprocessableEntity, "测试请求无效")
	assertProcessTunnel(t, client, ctx, "testcaller", sdk.Requester(ctx))
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Payload: make([]byte, 4*1024*1024)}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("超过 4 MiB 的请求应被拒绝，实际 %v", err)
	}
	handler := httpx.RouteHandler(processRouteClient(t, host), slog.Default())
	body := strings.Repeat("body-", 16384)
	for _, id := range []string{testRequestID, ""} {
		request := httptest.NewRequestWithContext(tracecontext.WithRequestID(ctx, id), http.MethodPost, "/echo", strings.NewReader(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		gotID := response.Header().Get("X-Test-Trace")
		if response.Code != http.StatusOK || gotID == "" || (id != "" && gotID != id) || response.Body.String() != body {
			t.Fatalf("HTTP 隧道应完整返回半关闭后的响应，实际状态 %d、请求 ID %q、正文 %d 字节", response.Code, gotID, response.Body.Len())
		}
	}
}

func assertProcessTunnel(t *testing.T, client testv1.ProbeServiceClient, ctx context.Context, caller string, requester *commonv1.Requester) {
	t.Helper()
	stream, err := client.Tunnel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&testv1.TunnelRequest{Payload: []byte("after-half-close")}); err != nil {
		t.Fatal(err)
	}
	header, err := stream.Header()
	if err != nil || len(header.Get("test-header")) == 0 {
		t.Fatalf("半关闭前应收到首个响应头，实际 %v、错误 %v", header, err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	resp, err := stream.Recv()
	if err != nil || string(resp.GetPayload()) != "after-half-close" || resp.GetCallerId() != caller {
		t.Fatalf("半关闭后响应错误，得到 %v，错误 %v", resp, err)
	}
	assertRequester(t, resp.GetRequester(), requester)
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("期望流正常结束，实际 %v", err)
	}
	assertProcessMetadata(t, header, stream.Trailer(), "stream")
	stream, err = client.Tunnel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&testv1.TunnelRequest{Action: "empty-header", Payload: []byte("after-empty-header")}); err != nil {
		t.Fatal(err)
	}
	if header, err := stream.Header(); err != nil || header == nil || ctx.Err() != nil {
		t.Fatalf("应在半关闭前收到空响应头，实际 %v、错误 %v", header, err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if resp, err := stream.Recv(); err != nil || string(resp.GetPayload()) != "after-empty-header" {
		t.Fatalf("空响应头后的流应正常半关闭，得到 %v，错误 %v", resp, err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("期望流正常结束，实际 %v", err)
	}

	for action, wantCode := range map[string]codes.Code{"early-error": codes.InvalidArgument, "large-response": codes.ResourceExhausted} {
		stream, err := client.Tunnel(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(&testv1.TunnelRequest{Action: action}); err != nil {
			t.Fatal(err)
		}
		// 保持发送方向开放，确保上游提前结束时代理不会等 RecvMsg。
		_, err = stream.Recv()
		if status.Code(err) != wantCode {
			t.Fatalf("%s 返回 %v，期望 %v", action, err, wantCode)
		}
		if action == "early-error" {
			assertRPCError(t, err, "PROBE_REJECTED", codes.InvalidArgument, http.StatusUnprocessableEntity, "测试请求无效")
		}
	}
}

func assertProcessMetadata(t *testing.T, header, trailer metadata.MD, value string) {
	t.Helper()
	if strings.Join(header.Get("test-header"), ",") != value || strings.Join(trailer.Get("test-trailer"), ",") != value {
		t.Fatalf("响应头或尾未透传，得到 %v 和 %v，期望 %q", header, trailer, value)
	}
}

func processRouteClient(t *testing.T, host sdk.Host) serverv1.RouteProviderClient {
	t.Helper()
	providers, err := host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 {
		t.Fatalf("寻找 HTTP 路由提供方，得到 %v，错误 %v", providers, err)
	}
	return serverv1.NewRouteProviderClient(providers[0].Conn)
}

func TestProcessPluginGracefulStop(t *testing.T) {
	for _, path := range []string{"/drain", "/drain-slow"} {
		t.Run(strings.TrimPrefix(path, "/"), func(t *testing.T) { checkProcessPluginDrain(t, path) })
	}
}

var slowDrainBody = bytes.Repeat([]byte("slow-drain"), 10_000)

func checkProcessPluginDrain(t *testing.T, path string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	file := filepath.Join(t.TempDir(), "cleanup.txt")
	var config yaml.Node
	if err := config.Encode(map[string]string{"file": file}); err != nil {
		t.Fatal(err)
	}
	const id = "processdrain"
	var callerHost sdk.Host
	// HTTP 扩展点允许调用方在提供方停止期间继续运行。
	caller := testPlugin{id: "draincaller", dependencies: []string{serverv1.RouteProvider_ServiceDesc.ServiceName}, start: func(_ context.Context, host sdk.Host) error {
		callerHost = host
		return nil
	}}
	stop, err := kernel.Start(t.Context(), slog.Default(), []sdk.Plugin{caller, processTestPlugin(id)}, kernel.Options{
		CriticalPluginIDs: []string{id}, OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}, UserConfig: map[string]yaml.Node{id: config},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stop() })
	client := processRouteClient(t, callerHost)
	stream, err := client.ServeHTTP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&serverv1.ServeHTTPRequest{Frame: &serverv1.ServeHTTPRequest_Head{Head: &serverv1.RequestHead{
		Method: http.MethodPost, Path: path, HasBody: true,
	}}}); err != nil {
		t.Fatal(err)
	}
	if frame, err := stream.Recv(); err != nil || frame.GetHead().GetStatusCode() != http.StatusOK {
		t.Fatalf("等待在途 RPC 开始，得到 %v，错误 %v", frame, err)
	}
	stopped := make(chan error, 1)
	go func() { stopped <- stop() }()
	if frame, err := stream.Recv(); err != nil || string(frame.GetBody()) != "stopping" {
		t.Fatalf("提供方停止时在途调用应仍能响应，得到 %v，错误 %v", frame, err)
	}
	if _, err := client.ServeHTTP(ctx); status.Code(err) != codes.Unavailable {
		t.Fatalf("卸载期间的新 RPC 应被拒绝，实际 %v", err)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("排空前不应清理，实际 %v", err)
	}
	if err := stream.Send(&serverv1.ServeHTTPRequest{Frame: &serverv1.ServeHTTPRequest_Body{Body: []byte("drained")}}); err != nil {
		t.Fatal(err)
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	want := []byte("drained")
	if path == "/drain-slow" {
		want = slowDrainBody
		// 等提供方结束处理后再读响应，迫使挂起的响应跨过 HTTP/2 流控窗口。
		for {
			got, _ := os.ReadFile(file)
			if string(got) == "last\ntask\nfirst\n" {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		select {
		case err := <-stopped:
			t.Fatalf("慢读流尚未接收响应时不应结束关停，实际 %v", err)
		case <-time.After(200 * time.Millisecond):
		}
	}
	var received []byte
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("已读 %d 字节，等待在途 RPC 正常结束时收到 %v", len(received), err)
		}
		received = append(received, frame.GetBody()...)
	}
	if !bytes.Equal(received, want) {
		t.Fatalf("排空时应完整传输 %d 字节，实际 %d 字节", len(want), len(received))
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, []byte("last\ntask\nfirst\n")) {
		t.Fatalf("应按逆序清理并等待受管任务，得到 %q，错误 %v", got, err)
	}
}

func TestProcessPluginShutdownBudget(t *testing.T) {
	const id = "processbudget"
	dir := t.TempDir()
	file := filepath.Join(dir, "cleanup-started")
	release := filepath.Join(dir, "release-pipe-holder")
	var config yaml.Node
	if err := config.Encode(map[string]string{"file": file}); err != nil {
		t.Fatal(err)
	}
	command := processCommand(t, id)
	command.Args = append(command.Args, release)
	t.Cleanup(func() { releaseProcessPipeHolder(t, release) })
	stop, err := kernel.StartWithChildProcessStateForTest(t.Context(), slog.New(slog.NewTextHandler(io.Discard, nil)), processTestPlugin(id), kernel.Options{
		CriticalPluginIDs: []string{id}, OutOfProcess: map[string]kernel.ProcessCommand{id: command}, UserConfig: map[string]yaml.Node{id: config},
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	state, err := stop()
	if err != nil {
		t.Fatal(err)
	}
	if state == nil {
		t.Fatal("内核关停返回时 go-plugin 尚未回收直系子进程")
	}
	wantExitCode := -1 // Unix 的 SIGKILL 没有正常退出码。
	if runtime.GOOS == "windows" {
		wantExitCode = 1 // Windows 的 TerminateJobObject 使用退出码 1。
	}
	if state.Success() || state.ExitCode() != wantExitCode {
		t.Fatalf("期望 PID %d 被强制终止，实际退出状态 %v", state.Pid(), state)
	}
	if elapsed := time.Since(started); elapsed < 9*time.Second || elapsed > 12*time.Second {
		t.Fatalf("未在约 10 秒的卸载预算内结束，实际 %s", elapsed)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("插件应在超时前执行清理函数，实际 %v", err)
	}
	assertPipeHolderExited(t, waitForProcessFile(t, release+".ready"))
	if _, err := os.Stat(release + ".done"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("持有管道的孙进程应被强杀，实际 %v", err)
	}
}

func TestProcessPluginCancelHandshakeWithInheritedPipes(t *testing.T) {
	for id, ready := range map[string]string{"processhandshake": ".ready", "processstalledtls": ".connected"} {
		t.Run(id, func(t *testing.T) { checkProcessPluginCancelStart(t, id, ready) })
	}
}

func checkProcessPluginCancelStart(t *testing.T, id, ready string) {
	t.Helper()
	release := filepath.Join(t.TempDir(), "release-pipe-holder")
	command := processCommand(t, id)
	command.Args = append(command.Args, release)
	t.Cleanup(func() { releaseProcessPipeHolder(t, release) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- kernel.Run(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)), []sdk.Plugin{processTestPlugin(id)}, kernel.Options{
			CriticalPluginIDs: []string{id}, OutOfProcess: map[string]kernel.ProcessCommand{id: command},
		})
	}()
	waitForProcessFile(t, release+ready)
	started := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("取消握手时关停失败: %v", err)
		}
	case <-time.After(11 * time.Second):
		t.Fatal("取消握手超出卸载预算")
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("取消握手仍在等待继承的管道关闭，实际 %s", elapsed)
	}
	assertPipeHolderExited(t, waitForProcessFile(t, release+".ready"))
}

func releaseProcessPipeHolder(t *testing.T, release string) {
	t.Helper()
	if data, err := os.ReadFile(release + ".ready"); err == nil {
		if err := os.WriteFile(release, nil, 0o600); err != nil {
			t.Error(err)
		}
		assertPipeHolderExited(t, string(data))
	}
}

func waitForProcessFile(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(path); err == nil && len(data) != 0 {
			return string(data)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("测试进程未写入 %s", path)
	return ""
}

func assertPipeHolderExited(t *testing.T, ready string) {
	t.Helper()
	_, address, ok := strings.Cut(ready, "\n")
	if !ok || address == "" {
		t.Errorf("无效的测试孙进程地址: %q", ready)
		return
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err != nil {
			return
		}
		_ = conn.Close()
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("持有回环端口 %s 的测试孙进程仍在运行", address)
}

func registerProcessTestRoute(instance context.Context, host sdk.Host, file string) {
	if file != "" {
		releaseTask := make(chan struct{})
		appendEvent := func(event string) error {
			f, err := os.OpenFile(file, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(f, event)
			return errors.Join(err, f.Close())
		}
		host.Defer(func() error { return appendEvent("first") })
		host.Go(func(ctx context.Context) error {
			<-ctx.Done()
			<-releaseTask
			return appendEvent("task")
		})
		host.Defer(func() error {
			defer close(releaseTask)
			return appendEvent("last")
		})
	}
	httpx.RegisterRouteProvider(host, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Test-Trace", httpx.RequestID(r.Context()))
		if r.URL.Path == "/drain" || r.URL.Path == "/drain-slow" {
			controller := http.NewResponseController(w)
			if controller.Flush() != nil {
				return
			}
			select {
			case <-instance.Done():
				if _, err := io.WriteString(w, "stopping"); err != nil {
					return
				}
			case <-r.Context().Done():
				return
			}
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		if r.URL.Path == "/drain-slow" {
			body = slowDrainBody
		}
		_, _ = w.Write(body)
	}))
}

func processTestPlugin(id string) sdk.Plugin {
	if id == "processstartpanic" {
		return testPlugin{id: id, start: func(context.Context, sdk.Host) error {
			panic("startup-panic-begin" + strings.Repeat("x", 18<<10) + "\x1bstartup-panic-end")
		}}
	}
	if id == "processrequester" {
		return processRequesterPlugin()
	}
	if id == "processevents" {
		return processEventPlugin()
	}
	if id == "processhook" {
		return processHookProvider()
	}
	if id == "processtarget" {
		return testPlugin{id: id, provides: []string{targetService}, start: func(_ context.Context, host sdk.Host) error {
			testv1.RegisterTargetServiceServer(host, processTarget{})
			return nil
		}}
	}
	schema, _ := structpb.NewStruct(map[string]any{
		"type": "object", "properties": map[string]any{
			"message": map[string]any{"type": "string"}, "file": map[string]any{"type": "string"},
		},
	})
	plugin := testPlugin{id: id, provides: []string{probeService, serverv1.RouteProvider_ServiceDesc.ServiceName}, configSchema: schema}
	if id == "processrelay" {
		plugin.dependencies = []string{targetService}
	}
	if id == "processhooks" {
		plugin.dependencies = []string{hookService}
	}
	// ServePlugin 会重定向 os.Stderr。测试需要保留进程继承的原生管道。
	nativeStderr := os.Stderr
	plugin.start = func(ctx context.Context, host sdk.Host) error {
		var config struct{ Message, File string }
		if err := host.Config(&config); err != nil {
			return err
		}
		probe := processProbe{message: config.Message, host: host, id: id, nativeStderr: nativeStderr}
		if id == "processrelay" {
			conn, err := host.Dependency(targetService)
			if err != nil {
				return err
			}
			probe.conn = conn
			if _, err := testv1.NewTargetServiceClient(conn).Identify(ctx, &testv1.IdentifyRequest{}); err != nil {
				return fmt.Errorf("启动期间调用依赖: %w", err)
			}
		}
		testv1.RegisterProbeServiceServer(host, probe)
		file := config.File
		if id == "processbudget" {
			host.Defer(func() error {
				if err := os.WriteFile(config.File, []byte("started"), 0o600); err != nil {
					return err
				}
				// 阻塞时间超过卸载预算，宿主必须终止子进程。
				time.Sleep(time.Minute)
				return nil
			})
			file = ""
		}
		if id == "processlogdrain" {
			host.Defer(func() error {
				_, _ = fmt.Fprint(os.Stdout, strings.Repeat("d", 32<<10)+"stdout-drain-end")
				_, _ = fmt.Fprint(os.Stderr, "stderr-drain-end")
				_, err := fmt.Fprintln(nativeStderr, strings.Repeat("n", 3<<10)+"native-stderr-stop-end")
				return err
			})
		}
		registerProcessTestRoute(ctx, host, file)
		return nil
	}
	return plugin
}

type processProbe struct {
	testv1.UnimplementedProbeServiceServer
	message      string
	conn         grpc.ClientConnInterface
	host         sdk.Host
	id           string
	nativeStderr *os.File
}

func (p processProbe) Exchange(ctx context.Context, req *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	if p.id == "processlogs" && req.GetAction() == "crash" {
		if _, err := p.nativeStderr.Write(req.GetPayload()); err != nil {
			return nil, err
		}
		os.Exit(7)
	}
	if p.id == "processlogs" && req.GetAction() == "log" {
		p.host.Logger().With("plugin_id", "伪造").InfoContext(ctx, "structured-probe", "counter", 7)
		var group sync.WaitGroup
		for range 8 {
			group.Go(func() {
				p.host.Logger().InfoContext(ctx, "concurrent-probe", "plugin_id", "伪造", "detail", map[string]string{"note": "before\x1bafter"})
			})
		}
		group.Wait()
		_, _ = fmt.Fprint(os.Stdout, "stdout-")
		_, _ = fmt.Fprintln(os.Stdout, "probe")
		_, _ = fmt.Fprintln(os.Stderr, "stderr-begin"+strings.Repeat("x", 18<<10)+"\x1bstderr-end")
		return &testv1.ExchangeResponse{}, nil
	}
	if p.id == "processlogdrain" && req.GetAction() == "hold-log" {
		_, _ = fmt.Fprintln(os.Stdout, "stdout-hold")
		return &testv1.ExchangeResponse{}, nil
	}
	if p.id == "processhooks" {
		result, err := runProcessHooks(ctx, p.host, string(req.GetPayload()))
		if err != nil {
			return nil, err
		}
		return &testv1.ExchangeResponse{Payload: []byte(result)}, nil
	}
	if req.GetAction() == "invalid" {
		return nil, invalidProbe
	}
	if req.GetAction() == "pid" {
		return &testv1.ExchangeResponse{Payload: []byte(strconv.Itoa(os.Getpid()))}, nil
	}
	resp := &testv1.ExchangeResponse{Payload: []byte(p.message), CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx), RequestId: tracecontext.RequestID(ctx)}
	if p.conn == nil {
		return resp, nil
	}
	if req.GetAction() == "wrong-service" {
		_, err := testv1.NewProbeServiceClient(p.conn).Exchange(ctx, &testv1.ExchangeRequest{})
		return nil, err
	}
	forged, err := proto.Marshal(&commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_ACCESS_TOKEN, AccessTokenId: "forged"})
	if err != nil {
		return nil, err
	}
	ctx = metadata.AppendToOutgoingContext(ctx, sdk.IdentityCallerIDKey, "impostor", sdk.IdentityRequesterKey, string(forged), sdk.IdentityMetadataPrefix+"extra", "forged")
	if req.GetAction() == "wrong-handle" {
		ctx = metadata.AppendToOutgoingContext(ctx, sdk.IdentityRequesterHandleKey, "invalid-handle")
	}
	var header, trailer metadata.MD
	result, err := testv1.NewTargetServiceClient(p.conn).Identify(ctx, &testv1.IdentifyRequest{}, grpc.Header(&header), grpc.Trailer(&trailer))
	if err != nil {
		return nil, err
	}
	if err := grpc.SetHeader(ctx, header); err != nil {
		return nil, err
	}
	if err := grpc.SetTrailer(ctx, trailer); err != nil {
		return nil, err
	}
	resp.ForwardedCallerId, resp.ForwardedRequester = result.GetCallerId(), result.GetRequester()
	resp.ForwardedRequestId = result.GetRequestId()
	return resp, nil
}

type processTarget struct {
	testv1.UnimplementedTargetServiceServer
}

func (processTarget) Identify(ctx context.Context, _ *testv1.IdentifyRequest) (*testv1.IdentifyResponse, error) {
	if len(metadata.ValueFromIncomingContext(ctx, sdk.IdentityMetadataPrefix+"extra")) > 0 {
		return nil, status.Error(codes.Internal, "伪造的身份字段到达目标")
	}
	if err := grpc.SetHeader(ctx, metadata.Pairs("test-header", "unary")); err != nil {
		return nil, err
	}
	if err := grpc.SetTrailer(ctx, metadata.Pairs("test-trailer", "unary")); err != nil {
		return nil, err
	}
	return &testv1.IdentifyResponse{CallerId: sdk.CallerID(ctx), Requester: sdk.Requester(ctx), RequestId: tracecontext.RequestID(ctx)}, nil
}

func (processTarget) ForwardTunnel(stream grpc.BidiStreamingServer[testv1.ForwardTunnelRequest, testv1.ForwardTunnelResponse]) error {
	return finishProcessTunnel(processTargetTunnel{stream})
}

type processTargetTunnel struct {
	grpc.BidiStreamingServer[testv1.ForwardTunnelRequest, testv1.ForwardTunnelResponse]
}

func (s processTargetTunnel) Recv() (*testv1.TunnelRequest, error) {
	req, err := s.BidiStreamingServer.Recv()
	return req.GetRequest(), err
}

func (s processTargetTunnel) Send(resp *testv1.TunnelResponse) error {
	return s.BidiStreamingServer.Send(&testv1.ForwardTunnelResponse{Response: resp})
}

func (p processProbe) Tunnel(stream grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error {
	if p.conn == nil {
		return finishProcessTunnel(stream)
	}
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	upstream, err := testv1.NewTargetServiceClient(p.conn).ForwardTunnel(stream.Context())
	if err != nil {
		return err
	}
	if err := upstream.Send(&testv1.ForwardTunnelRequest{Request: req}); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if header, err := upstream.Header(); err == nil && header != nil {
		header.Delete("content-type")
		if err := stream.SendHeader(header); err != nil {
			return err
		}
	}
	if req.GetAction() != "early-error" && req.GetAction() != "large-response" {
		if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
			return fmt.Errorf("等待请求半关闭: %w", err)
		}
		if err := upstream.CloseSend(); err != nil {
			return err
		}
	}
	for {
		resp, err := upstream.Recv()
		if err != nil {
			stream.SetTrailer(upstream.Trailer())
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := stream.Send(resp.GetResponse()); err != nil {
			return err
		}
	}
}

func finishProcessTunnel(stream grpc.BidiStreamingServer[testv1.TunnelRequest, testv1.TunnelResponse]) error {
	req, err := stream.Recv()
	if err != nil {
		return err
	}
	header := metadata.Pairs("test-header", "stream")
	if req.GetAction() == "empty-header" {
		header = nil
	}
	if err := stream.SendHeader(header); err != nil {
		return err
	}
	stream.SetTrailer(metadata.Pairs("test-trailer", "stream"))
	switch req.GetAction() {
	case "early-error":
		return invalidProbe
	case "large-response":
		return stream.Send(&testv1.TunnelResponse{Payload: make([]byte, 4*1024*1024)})
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		return fmt.Errorf("等待请求半关闭: %w", err)
	}
	return stream.Send(&testv1.TunnelResponse{Payload: req.GetPayload(), CallerId: sdk.CallerID(stream.Context()), Requester: sdk.Requester(stream.Context())})
}
