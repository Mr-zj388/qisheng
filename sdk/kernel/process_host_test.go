package kernel_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type processLogCapture struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (c *processLogCapture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.Write(p)
}

func (c *processLogCapture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func waitProcessLogs(t *testing.T, logs *processLogCapture, contains func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if contains(logs.String()) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("没有收到预期日志: %s", logs)
}

func TestProcessHostLogsAndCrashTail(t *testing.T) {
	const id = "processlogs"
	var logs processLogCapture
	var observer kernelv1.PluginServiceClient
	var client testv1.ProbeServiceClient
	caller := testPlugin{id: "logcaller", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(probeService)
		client = testv1.NewProbeServiceClient(conn)
		return err
	}}
	stop, err := kernel.Start(t.Context(), slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), []sdk.Plugin{
		processTestPlugin(id), caller, pluginObserver(&observer),
	}, kernel.Options{CriticalPluginIDs: []string{id, caller.id}, OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stopForTest(t, stop) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "log"}); err != nil {
		t.Fatal(err)
	}
	waitProcessLogs(t, &logs, func(log string) bool {
		return strings.Contains(log, `"msg":"插件 RPC 已结束","plugin_id":"processlogs"`) &&
			strings.Contains(log, "structured-probe") && strings.Contains(log, "stdout-probe") &&
			strings.Contains(log, "stderr-end") && strings.Contains(log, "native-stderr-probe") &&
			strings.Contains(log, "native-long-probe") && strings.Count(log, "concurrent-probe") == 8
	})
	crashLine := strings.Repeat("n", 3<<10) + "native-stderr-crash-end"
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "crash", Payload: []byte(crashLine)}); err == nil {
		t.Fatal("写入原生 stderr 后插件应退出，RPC 不应成功")
	}
	waitProcessLogs(t, &logs, func(log string) bool {
		return strings.Contains(log, "不可信 stderr 尾部") &&
			strings.Contains(log, `"output":"`+crashLine+`"`)
	})
	var verified int
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var record struct {
			Message string `json:"msg"`
			Output  string `json:"output"`
			Reason  string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(record.Message, "native-long-probe") || strings.Contains(record.Output, "\x1b") {
			t.Fatal("原生 stderr 长行进入了未清洗的日志字段")
		}
		if record.Message == "structured-probe" || record.Message == "concurrent-probe" || record.Output == "stdout-probe" ||
			strings.Contains(record.Output, "stderr-end") || strings.Contains(record.Output, "native-stderr-probe") ||
			strings.Contains(record.Output, "native-long-probe") || strings.HasSuffix(record.Output, "native-stderr-crash-end") {
			verified++
			if strings.Count(line, `"plugin_id":`) != 1 || !strings.Contains(line, `"plugin_id":"processlogs"`) {
				t.Fatalf("日志插件 ID 未由内核唯一标记: %s", line)
			}
			if record.Message == "structured-probe" && !strings.Contains(line, `"counter":7`) {
				t.Fatalf("结构化属性丢失: %s", line)
			}
			if record.Message == "concurrent-probe" && !strings.Contains(line, `"note":"before?after"`) {
				t.Fatalf("嵌套属性未清洗: %s", line)
			}
		}
	}
	if verified < 4 {
		t.Fatalf("可验证的结构化、stdout 和 stderr 日志缺失: %d", verified)
	}
	states := supervisionList(t, observer)
	for _, item := range states.GetPlugins() {
		if item.GetManifest().GetId() != id {
			continue
		}
		for _, change := range item.GetStateChanges() {
			if change.GetState() != failed {
				continue
			}
			reason := change.GetReason()
			if len(reason) > (16<<10)+256 || strings.Contains(reason, "stderr-begin") ||
				strings.ContainsAny(reason, "\x1b\r\n") || !strings.Contains(reason, "stderr-end") ||
				!strings.Contains(reason, "不可信 stderr 尾部（已截断）") || !strings.Contains(reason, "同步输出可能未排空") ||
				!strings.HasSuffix(reason, "native-stderr-crash-end") {
				t.Fatalf("失败状态的 stderr 摘要不安全或不完整，长度 %d", len(reason))
			}
			return
		}
	}
	t.Fatal("缺少带 stderr 诊断的 FAILED 状态变更")
}

func TestProcessHostLongStderrTail(t *testing.T) {
	const id = "processlogs"
	const debugPrefix = `{"@level":"DEBUG","@message":"`
	for _, tc := range []struct {
		name, stderr, want string
		assertChunkLogs    bool
	}{
		{"标识跨分片", strings.Repeat("x", 16377) + "native-stderr-crash-end", "native-stderr-crash-end", false},
		{"中文跨分片", strings.Repeat("x", 16383) + "崩溃原因\n最后一行", "崩溃原因 最后一行", true},
		{"正好64KiB且无末尾换行", strings.Repeat("x", 16383) + "中" + strings.Repeat("x", 49147) + "END", "END", false},
		{"截断从完整汉字开始", strings.Repeat("中", 6000) + "尾部!", "中尾部!", false},
		{"整行调试日志", "before\n" + `{"@timestamp":"2026-12-15T00:00:00Z","@level":"DEBUG","@message":"` +
			strings.Repeat("debug", 8000) + `debug-end"}` + "\nafter", "before after", false},
		{"整行跟踪日志", "before\n" + `{"@level":"TRACE","@message":"trace","detail":"` +
			strings.Repeat("t", 20<<10) + `trace-end"}` + "\nafter", "before after", false},
		{"调试日志同行尾随真实错误", debugPrefix +
			strings.Repeat("x", 18000) + `"}panic: real-error`, `"}panic: real-error`, false},
		{"跟踪日志未闭合", `{"@level":"TRACE","@message":"` +
			strings.Repeat("x", 18000) + "panic: real-error", "panic: real-error", false},
		{"候选行正好64KiB且未闭合", debugPrefix +
			strings.Repeat("x", (64<<10)-len(debugPrefix)-3) + "END", "END", false},
		{"候选超出缓冲后保留错误", debugPrefix +
			strings.Repeat("x", 300<<10) + "panic: real-error", "panic: real-error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var reader kernelv1.PluginServiceClient
			var logs processLogCapture
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			conn, _ := startProcessTestWithLogger(t, id, logger, kernel.Options{}, pluginObserver(&reader))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			stream, err := reader.WatchPluginStates(ctx, &kernelv1.WatchPluginStatesRequest{})
			if err != nil {
				t.Fatal(err)
			}
			_, err = testv1.NewProbeServiceClient(conn).Exchange(ctx, &testv1.ExchangeRequest{Action: "crash", Payload: []byte(tc.stderr)})
			if err == nil {
				t.Fatal("写入原生 stderr 后插件应退出")
			}
			for {
				update, err := stream.Recv()
				if err != nil {
					t.Fatal(err)
				}
				change := update.GetChange()
				if change.GetPluginId() != id || change.GetState() != failed {
					continue
				}
				reason := change.GetReason()
				if strings.ContainsAny(reason, "?�") {
					t.Error("原生 stderr 中的合法字符被替换")
				}
				if !strings.HasSuffix(reason, tc.want) {
					t.Fatalf("期望诊断以 %q 结尾，实际尾部 %q", tc.want, reason[max(0, len(reason)-80):])
				}
				if tc.assertChunkLogs {
					log := logs.String()
					if !strings.Contains(log, `"output":"`+strings.Repeat("x", 16383)+`"`) ||
						!strings.Contains(log, `"output":"崩溃原因"`) {
						t.Error("逐片写入日志时应将完整的“崩”字留到下一片")
					}
				}
				break
			}
		})
	}
}

type blockingProcessLogHandler struct {
	slog.Handler
	entered chan struct{}
	resume  chan struct{}
}

func (h blockingProcessLogHandler) Handle(ctx context.Context, record slog.Record) error {
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "output" && attr.Value.String() == "stdout-hold" {
			close(h.entered)
			<-h.resume
			return false
		}
		return true
	})
	return h.Handler.Handle(ctx, record)
}

func (h blockingProcessLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h blockingProcessLogHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func TestProcessHostWaitsForStdioDrain(t *testing.T) {
	const id = "processlogdrain"
	var logs processLogCapture
	handler := blockingProcessLogHandler{
		Handler: slog.NewJSONHandler(&logs, nil), entered: make(chan struct{}), resume: make(chan struct{}),
	}
	resume := sync.OnceFunc(func() { close(handler.resume) })
	var client testv1.ProbeServiceClient
	caller := testPlugin{id: "logcaller", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		conn, err := host.Dependency(probeService)
		client = testv1.NewProbeServiceClient(conn)
		return err
	}}
	stop, err := kernel.Start(t.Context(), slog.New(handler), []sdk.Plugin{
		processTestPlugin(id), caller,
	}, kernel.Options{CriticalPluginIDs: []string{id, caller.id}, OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		resume()
		stopForTest(t, stop)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "hold-log"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-handler.entered:
	case <-ctx.Done():
		t.Fatal("同步输出读端没有进入测试阻塞")
	}
	done := make(chan error, 1)
	go func() { done <- stop() }()
	select {
	case err := <-done:
		t.Fatalf("同步输出尚未排空即结束关停: %v", err)
	case <-time.After(200 * time.Millisecond):
		resume()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("排空同步输出后仍未完成关停")
	}
	output := logs.String()
	for _, marker := range []string{"stdout-drain-end", "stderr-drain-end", `native-stderr-stop-end"`, `"msg":"插件已停止","plugin_id":"processlogdrain"`} {
		if !strings.Contains(output, marker) {
			t.Errorf("关停返回时缺少输出尾部 %s", marker)
		}
	}
}

func TestProcessHostRequesterLifecycle(t *testing.T) {
	const id = "processrequester"
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprintf("crash=%t", crash), func(t *testing.T) {
			var client testv1.ProbeServiceClient
			caller := testPlugin{id: "observer", dependencies: []string{probeService},
				start: func(_ context.Context, host sdk.Host) error {
					conn, err := host.Dependency(probeService)
					client = testv1.NewProbeServiceClient(conn)
					return err
				}}
			var logs processLogCapture
			stop, err := kernel.Start(t.Context(), slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), []sdk.Plugin{
				processTestPlugin(id), processTestPlugin("processtarget"), caller,
			}, kernel.Options{CriticalPluginIDs: []string{id, caller.id}, OutOfProcess: map[string]kernel.ProcessCommand{id: processCommand(t, id)}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { stopForTest(t, stop) })
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			user := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER}
			system := &commonv1.Requester{Kind: commonv1.RequesterKind_REQUESTER_KIND_SYSTEM}
			reply, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "end-immediately"})
			if err != nil || !proto.Equal(reply.GetRequester(), system) {
				t.Fatalf("入口结束后应回退系统请求者，实际 %v，错误 %v", reply.GetRequester(), err)
			}
			waitProcessLogs(t, &logs, func(log string) bool {
				return strings.Contains(log, "level=WARN msg=请求者句柄无效、已过期或与插件实例不匹配，按系统请求者处理 plugin_id="+id) &&
					strings.Contains(log, "level=WARN msg=请求者句柄无效或已失效，无法保留，按系统请求者处理 plugin_id="+id)
			})
			for _, tc := range []struct {
				action string
				want   *commonv1.Requester
			}{
				{"register", user}, {"registered-ended", system},
				{"retained", user}, {"release", system}, {"register", user},
			} {
				reply, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: tc.action})
				if err != nil || !proto.Equal(reply.GetRequester(), tc.want) {
					t.Fatalf("%s 请求者为 %v，期望 %v，错误 %v", tc.action, reply.GetRequester(), tc.want, err)
				}
			}
			if crash {
				killTestPluginProcess(t, ctx, client, 0)
			} else {
				stopForTest(t, stop)
			}
			waitProcessLogs(t, &logs, func(log string) bool {
				return strings.Contains(log, "已回收入口请求者登记 plugin_id="+id) &&
					strings.Contains(log, "已释放保留的请求者 plugin_id="+id) &&
					strings.Contains(log, "插件实例停止，回收已保留的请求者 plugin_id="+id) &&
					(!crash || strings.Contains(log, "插件失败 plugin_id="+id))
			})
		})
	}
}

func processRequesterPlugin() sdk.Plugin {
	return testPlugin{id: "processrequester", setRequester: true, provides: []string{probeService}, dependencies: []string{targetService},
		start: func(_ context.Context, host sdk.Host) error {
			conn, err := host.Dependency(targetService)
			if err != nil {
				return err
			}
			testv1.RegisterProbeServiceServer(host, &processRequesters{host: host, target: testv1.NewTargetServiceClient(conn)})
			return nil
		}}
}

type processRequesters struct {
	testv1.UnimplementedProbeServiceServer
	host   sdk.Host
	target testv1.TargetServiceClient
	mu     sync.Mutex
	entry  context.Context
	kept   context.Context
	end    context.CancelFunc
}

func (p *processRequesters) Exchange(ctx context.Context, req *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch req.GetAction() {
	case "pid":
		return &testv1.ExchangeResponse{Payload: []byte(strconv.Itoa(os.Getpid()))}, nil
	case "disconnect-bridge":
		if err := kernel.CloseProcessHostBridgeForTest(p.host); err != nil {
			return nil, err
		}
		p.host.Logger().Info("测试插件关闭回调后仍在运行", "pid", os.Getpid())
		return &testv1.ExchangeResponse{}, nil
	case "end-immediately":
		entry, cancel := context.WithCancel(ctx)
		registered := p.host.WithRequester(entry, &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
		})
		ctx = sdk.OutgoingIdentityContext(context.WithoutCancel(registered))
		cancel()
		reply, err := p.target.Identify(ctx, &testv1.IdentifyRequest{})
		if err != nil {
			return nil, err
		}
		if reply.GetRequester().GetKind() != commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
			return nil, fmt.Errorf("入口取消后仍使用了登记句柄: %v", reply.GetRequester())
		}
		retained, release := p.host.RetainRequester(context.WithoutCancel(registered), time.Minute)
		defer release()
		if requester := sdk.Requester(retained); requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_SYSTEM {
			return nil, fmt.Errorf("入口取消后仍保留了登记句柄: %v", requester)
		}
	case "register":
		entry, cancel := context.WithCancel(ctx)
		defer cancel()
		ctx = p.host.WithRequester(entry, &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
		})
		p.entry = context.WithoutCancel(ctx)
		p.kept, p.end = p.host.RetainRequester(ctx, time.Minute)
	case "registered-ended":
		ctx = p.entry
	case "retained":
		ctx = p.kept
	case "release":
		p.end()
		p.end()
		ctx = p.kept
	}
	reply, err := p.target.Identify(ctx, &testv1.IdentifyRequest{})
	if err != nil {
		return nil, err
	}
	return &testv1.ExchangeResponse{Requester: reply.GetRequester()}, nil
}

const processEventTopic = "processevents.probe.updated"
const localEventTopic = "eventwatcher.probe.updated"
const maxTestEventValueBytes = (4 << 20) - 5

func processEventPlugin() sdk.Plugin {
	return testPlugin{
		id: "processevents", provides: []string{probeService},
		publishes: []string{processEventTopic}, subscribes: []string{processEventTopic, localEventTopic},
		start: func(_ context.Context, host sdk.Host) error {
			sub, err := host.Subscribe(processEventTopic)
			if err != nil {
				return err
			}
			untilUnload, err := host.Subscribe(processEventTopic)
			if err != nil {
				return err
			}
			inproc, err := host.Subscribe(localEventTopic)
			if err != nil {
				return err
			}
			host.Defer(func() error {
				_, err := untilUnload.Recv(context.Background())
				if !errors.Is(err, io.EOF) {
					return fmt.Errorf("卸载期间收取事件应返回 EOF: %v", err)
				}
				return nil
			})
			testv1.RegisterProbeServiceServer(host, processEvents{host: host, sub: sub, inproc: inproc})
			return nil
		},
	}
}

type processEvents struct {
	testv1.UnimplementedProbeServiceServer
	host   sdk.Host
	sub    sdk.EventSubscription
	inproc sdk.EventSubscription
}

func (p processEvents) Exchange(ctx context.Context, req *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	switch req.GetAction() {
	case "publish-event-limit":
		event := wrapperspb.Bytes(make([]byte, maxTestEventValueBytes))
		if size := proto.Size(event); size != 4<<20 {
			return nil, fmt.Errorf("测试事件大小为 %d 字节", size)
		}
		if err := p.host.Publish(processEventTopic, event); err != nil {
			return nil, err
		}
	case "publish-event-over-limit":
		if err := p.host.Publish(processEventTopic, wrapperspb.Bytes(make([]byte, maxTestEventValueBytes+1))); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("接受了超过 4 MiB 的事件")
	case "recv-event-limit", "recv-local-event-limit":
		sub := p.sub
		if req.GetAction() == "recv-local-event-limit" {
			sub = p.inproc
		}
		event, err := sub.Recv(ctx)
		if err != nil {
			return nil, err
		}
		if data, ok := event.(*wrapperspb.BytesValue); !ok || len(data.GetValue()) != maxTestEventValueBytes {
			return nil, fmt.Errorf("事件类型或大小错误: %T，%d 字节", event, proto.Size(event))
		}
	case "cancel-recv":
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := p.sub.Recv(canceled); !errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("取消收取应返回上下文错误: %v", err)
		}
	case "publish":
		for i := range 70 {
			if err := p.host.Publish(processEventTopic, wrapperspb.Int32(int32(i))); err != nil {
				return nil, err
			}
		}
	case "close":
		p.sub.Close()
		p.sub.Close()
		_, err := p.sub.Recv(ctx)
		if !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("关闭订阅后应返回 EOF: %v", err)
		}
	case "recv":
		event, err := p.sub.Recv(ctx)
		if err != nil {
			return nil, err
		}
		return &testv1.ExchangeResponse{Payload: []byte(strconv.Itoa(int(event.(*wrapperspb.Int32Value).GetValue())))}, nil
	}
	return &testv1.ExchangeResponse{Payload: []byte(strconv.FormatUint(p.sub.Dropped(), 10))}, nil
}

func TestProcessHostEventAtPayloadLimit(t *testing.T) {
	var local sdk.EventSubscription
	var localPublisher sdk.Host
	watcher := testPlugin{id: "eventwatcher", subscribes: []string{processEventTopic}, publishes: []string{localEventTopic},
		start: func(_ context.Context, h sdk.Host) error {
			localPublisher = h
			var err error
			local, err = h.Subscribe(processEventTopic)
			return err
		}}
	conn, _ := startProcessTest(t, "processevents", kernel.Options{}, watcher)
	client := testv1.NewProbeServiceClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, action := range []string{"publish-event-limit", "recv-event-limit"} {
		if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: action}); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	event, err := local.Recv(ctx)
	if err != nil || !proto.Equal(event, wrapperspb.Bytes(make([]byte, maxTestEventValueBytes))) {
		t.Fatalf("本地订阅应收到 4 MiB 事件，实际 %T，错误 %v", event, err)
	}
	if err := localPublisher.Publish(localEventTopic, event); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "recv-local-event-limit"}); err != nil {
		t.Fatalf("接收本地发布的 4 MiB 事件: %v", err)
	}
	if err := localPublisher.Publish(localEventTopic, wrapperspb.Bytes(make([]byte, maxTestEventValueBytes+1))); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("本地发布超过上限应失败: %v", err)
	}
	if _, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: "publish-event-over-limit"}); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("跨进程发布超过上限应失败: %v", err)
	}
}

func TestProcessHostBroadcastAndEventOverflow(t *testing.T) {
	var local sdk.EventSubscription
	watcher := testPlugin{id: "eventwatcher", subscribes: []string{processEventTopic}, start: func(_ context.Context, h sdk.Host) error {
		var err error
		local, err = h.Subscribe(processEventTopic)
		return err
	}}
	conn, _ := startProcessTest(t, "processevents", kernel.Options{}, watcher)
	client := testv1.NewProbeServiceClient(conn)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, tc := range []struct{ action, want string }{{"cancel-recv", "0"}, {"publish", "6"}, {"recv", "6"}, {"recv", "7"}, {"close", "6"}} {
		reply, err := client.Exchange(ctx, &testv1.ExchangeRequest{Action: tc.action})
		if err != nil || string(reply.GetPayload()) != tc.want {
			t.Fatalf("%s: 期望 %q，收到 %q，错误 %v", tc.action, tc.want, reply.GetPayload(), err)
		}
	}
	for i := 6; i < 70; i++ {
		msg, err := local.Recv(ctx)
		if err != nil || !proto.Equal(msg, wrapperspb.Int32(int32(i))) {
			t.Fatalf("本地订阅应收到第 %d 条事件，实际 %v，错误 %v", i, msg, err)
		}
	}
	if got := local.Dropped(); got != 6 {
		t.Fatalf("本地订阅丢弃了 %d 条事件，期望 6", got)
	}
}

func TestProcessHostRunsHooksAcrossBothModes(t *testing.T) {
	local := hookProvider("zzfirst", &kernelv1.ServiceProvision{ServiceName: hookService, Order: -1},
		func(ctx context.Context, req *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
			if sdk.CallerID(ctx) != "processhooks" {
				return nil, fmt.Errorf("调用方错误: %s", sdk.CallerID(ctx))
			}
			return &testv1.EvaluateResponse{UpdatedInput: proto.String(req.GetInput() + "A")}, nil
		})
	options := kernel.Options{OutOfProcess: map[string]kernel.ProcessCommand{
		"processhook": processCommand(t, "processhook"),
	}, CriticalPluginIDs: []string{"processhook", "zzfirst"}}
	conn, _ := startProcessTest(t, "processhooks", options, local, processTestPlugin("processhook"))
	client := testv1.NewProbeServiceClient(conn)
	for input, want := range map[string]string{"继续": "继续AB", "拦截": "拦截A|钩子拒绝"} {
		resp, err := client.Exchange(t.Context(), &testv1.ExchangeRequest{Payload: []byte(input)})
		if err != nil || string(resp.GetPayload()) != want {
			t.Fatalf("%q 的钩子结果为 %q，期望 %q，错误 %v", input, resp.GetPayload(), want, err)
		}
	}
}

func processHookProvider() sdk.Plugin {
	return hookProvider("processhook", &kernelv1.ServiceProvision{
		ServiceName: hookService, Order: 10, FailurePolicy: blockOnFailure, TimeoutMs: proto.Int32(900),
	}, func(ctx context.Context, req *testv1.EvaluateRequest) (*testv1.EvaluateResponse, error) {
		if sdk.CallerID(ctx) != "processhooks" {
			return nil, fmt.Errorf("调用方错误: %s", sdk.CallerID(ctx))
		}
		if req.GetInput() == "拦截A" {
			return &testv1.EvaluateResponse{BlockReason: "钩子拒绝"}, nil
		}
		return &testv1.EvaluateResponse{UpdatedInput: proto.String(req.GetInput() + "B")}, nil
	})
}

func runProcessHooks(ctx context.Context, host sdk.Host, input string) (string, error) {
	providers, err := host.Providers(hookService)
	if err != nil {
		return "", err
	}
	want := sdk.HookPolicy{Order: 10, FailurePolicy: blockOnFailure, Timeout: 900 * time.Millisecond}
	if len(providers) != 2 || providers[0].PluginID != "processhook" || providers[0].Hook != want || providers[1].PluginID != "zzfirst" {
		return "", fmt.Errorf("扩展点提供方顺序或策略错误: %v", providers)
	}
	result, err := sdk.RunHooks(ctx, host, hookService, &testv1.EvaluateRequest{Input: input}, invokeProbeHook)
	if err != nil {
		return "", err
	}
	value := result.State.GetInput()
	if result.BlockReason != "" {
		value += "|" + result.BlockReason
	}
	return value, nil
}
