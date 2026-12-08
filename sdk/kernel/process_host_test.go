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
	stop, err := kernel.Start(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)), []sdk.Plugin{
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
		return strings.Contains(log, "structured-probe") && strings.Contains(log, "stdout-probe") &&
			strings.Contains(log, "stderr-end") && strings.Contains(log, "native-stderr-probe")
	})
	killTestPluginProcess(t, ctx, client, 0)
	waitProcessLogs(t, &logs, func(log string) bool { return strings.Contains(log, "不可信 stderr 尾部") })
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
		if record.Message == "structured-probe" || record.Output == "stdout-probe" ||
			strings.Contains(record.Output, "stderr-end") || strings.Contains(record.Output, "native-stderr-probe") {
			verified++
			if strings.Count(line, `"plugin_id":`) != 1 || !strings.Contains(line, `"plugin_id":"processlogs"`) {
				t.Fatalf("日志插件 ID 未由内核唯一标记: %s", line)
			}
			if record.Message == "structured-probe" && !strings.Contains(line, `"counter":7`) {
				t.Fatalf("结构化属性丢失: %s", line)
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
				!strings.Contains(reason, "不可信 stderr 尾部（已截断）") {
				t.Fatalf("失败状态的 stderr 摘要不安全或不完整，长度 %d", len(reason))
			}
			return
		}
	}
	t.Fatal("缺少带 stderr 诊断的 FAILED 状态变更")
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
			stop, err := kernel.Start(t.Context(), slog.New(slog.NewTextHandler(&logs, nil)), []sdk.Plugin{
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
			for _, tc := range []struct {
				action string
				want   *commonv1.Requester
			}{
				{"register", user}, {"registered-ended", system}, {"retained", user}, {"release", system}, {"register", user},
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
				return strings.Contains(log, "已释放保留的请求者 plugin_id="+id) &&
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

func processEventPlugin() sdk.Plugin {
	return testPlugin{
		id: "processevents", provides: []string{probeService},
		publishes: []string{processEventTopic}, subscribes: []string{processEventTopic},
		start: func(_ context.Context, host sdk.Host) error {
			sub, err := host.Subscribe(processEventTopic)
			if err != nil {
				return err
			}
			untilUnload, err := host.Subscribe(processEventTopic)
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
			testv1.RegisterProbeServiceServer(host, processEvents{host: host, sub: sub})
			return nil
		},
	}
}

type processEvents struct {
	testv1.UnimplementedProbeServiceServer
	host sdk.Host
	sub  sdk.EventSubscription
}

func (p processEvents) Exchange(ctx context.Context, req *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	switch req.GetAction() {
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
