package proto_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
)

var (
	buildOnce     sync.Once
	pluginBinPath string
	buildErr      error
)

func buildPluginBin(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "m2-proto-bin-*")
		if err != nil {
			buildErr = err
			return
		}
		pluginBinPath = filepath.Join(dir, "m2plugin.exe")
		cmd := exec.Command("go", "build", "-o", pluginBinPath, "./cmd/plugin")
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			buildErr = fmt.Errorf("go build plugin: %w\n%s", err, string(out))
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return pluginBinPath
}

type hostCallbackImpl struct {
	name string
}

func (h *hostCallbackImpl) EchoMetadata(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	out := map[string]any{
		"server":     h.name,
		"req":        req.GetValue(),
		"caller_id":  md.Get("qisheng-identity-caller-id"),
		"handle":     md.Get("qisheng-identity-requester-handle"),
		"req_bin_ok": len(md.Get("qisheng-identity-requester-bin")) == 1 && bytes.Equal([]byte(md.Get("qisheng-identity-requester-bin")[0]), []byte{0x08, 0x01, 0x00, 0xff, 0xfe}),
	}
	b, _ := json.Marshal(out)
	return wrapperspb.String(string(b)), nil
}

func (h *hostCallbackImpl) BidiCallback(stream grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error {
	return shared.DrainBidiAndReply(stream, "host-cb-"+h.name)
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startPluginClient(t *testing.T, bin string, slogBuf, syncOut, syncErr *lockedBuffer) (*plugin.Client, *shared.ClientBundle, []uint32) {
	t.Helper()
	var logger *slog.Logger
	if slogBuf != nil {
		logger = slog.New(slog.NewJSONHandler(slogBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	} else {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	cfg := &plugin.ClientConfig{
		HandshakeConfig: shared.Handshake,
		Plugins: map[string]plugin.Plugin{
			shared.PluginName: &shared.GRPCPlugin{},
		},
		Cmd:                 exec.Command(bin),
		AllowedProtocols:    []plugin.Protocol{plugin.ProtocolGRPC},
		AutoMTLS:            true,
		GRPCBrokerMultiplex: true,
		Logger:              shared.NewSlogHCLogger(logger, "host"),
	}
	if syncOut != nil {
		cfg.SyncStdout = syncOut
	}
	if syncErr != nil {
		cfg.SyncStderr = syncErr
	}

	client := plugin.NewClient(cfg)
	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		t.Fatalf("client.Client(): %v", err)
	}
	raw, err := rpcClient.Dispense(shared.PluginName)
	if err != nil {
		client.Kill()
		t.Fatalf("Dispense: %v", err)
	}
	bundle := raw.(*shared.ClientBundle)

	// Start 3 multiplexed broker callback servers sequentially
	brokerIDs := []uint32{1, 2, 3}
	var servers []*grpc.Server
	var srvMu sync.Mutex
	for _, id := range brokerIDs {
		id := id
		go bundle.Broker.AcceptAndServe(id, func(opts []grpc.ServerOption) *grpc.Server {
			s := grpc.NewServer(opts...)
			s.RegisterService(&shared.HostCallbackDesc, &hostCallbackImpl{name: fmt.Sprintf("broker-%d", id)})
			srvMu.Lock()
			servers = append(servers, s)
			srvMu.Unlock()
			return s
		})
	}
	t.Cleanup(func() {
		srvMu.Lock()
		for _, s := range servers {
			s.Stop()
		}
		srvMu.Unlock()
		client.Kill()
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := bundle.Client.SetupBrokers(ctx, wrapperspb.String(shared.EncodeBrokerConfig(brokerIDs...)))
	if err != nil {
		t.Fatalf("SetupBrokers: %v", err)
	}
	if resp.GetValue() != "dialed:3" {
		t.Fatalf("unexpected SetupBrokers resp: %s", resp.GetValue())
	}
	return client, bundle, brokerIDs
}

func TestAutoMTLS_BrokerMultiplex_Metadata_BidiHalfClose_Logging(t *testing.T) {
	bin := buildPluginBin(t)
	slogBuf := &lockedBuffer{}
	syncOut := &lockedBuffer{}
	syncErr := &lockedBuffer{}

	start := time.Now()
	_, bundle, _ := startPluginClient(t, bin, slogBuf, syncOut, syncErr)
	t.Logf("single plugin start + 3 broker dial elapsed: %v", time.Since(start))

	// 1. Unary + 3 Broker callbacks (Unary + Bidi) + qisheng-identity-* metadata (including -bin)
	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"qisheng-identity-caller-id", "server",
		"qisheng-identity-requester-handle", "handle-xyz-123",
		"qisheng-identity-requester-bin", string([]byte{0x08, 0x01, 0x00, 0xff, 0xfe}),
	))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	resp, err := bundle.Client.UnaryCall(ctx, wrapperspb.String("hello-m2"))
	if err != nil {
		t.Fatalf("UnaryCall failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(resp.GetValue()), &parsed); err != nil {
		t.Fatalf("unmarshal UnaryCall resp: %v", err)
	}
	for i := 0; i < 3; i++ {
		rawCB := parsed[fmt.Sprintf("cb_unary_%d", i)].(string)
		var cb map[string]any
		if err := json.Unmarshal([]byte(rawCB), &cb); err != nil {
			t.Fatalf("unmarshal cb_unary_%d: %v", i, err)
		}
		if cb["req_bin_ok"] != true {
			t.Fatalf("broker %d binary metadata mismatch: %s", i, rawCB)
		}
		callerIDs := cb["caller_id"].([]any)
		handles := cb["handle"].([]any)
		if len(callerIDs) != 1 || callerIDs[0] != "server" || len(handles) != 1 || handles[0] != "handle-xyz-123" {
			t.Fatalf("broker %d identity metadata mismatch: %s", i, rawCB)
		}
		bidi := parsed[fmt.Sprintf("cb_bidi_%d", i)].([]any)
		if len(bidi) != 3 {
			t.Fatalf("broker %d bidi expected 3 chunks, got %v", i, bidi)
		}
	}
	t.Logf("3 broker channels (unary + bidi half-close + identity metadata incl. -bin) verified OK")

	// 2. Main channel BidiTunnel half-close (HTTP tunnel simulation)
	stream, err := bundle.Client.BidiTunnel(ctx)
	if err != nil {
		t.Fatalf("BidiTunnel: %v", err)
	}
	for i := 0; i < 4; i++ {
		if err := stream.Send(wrapperspb.Bytes([]byte(fmt.Sprintf("http-req-chunk-%d", i)))); err != nil {
			t.Fatalf("BidiTunnel Send: %v", err)
		}
	}
	if err := stream.CloseSend(); err != nil {
		t.Fatalf("BidiTunnel CloseSend: %v", err)
	}
	var tunnelChunks []string
	for {
		msg, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("BidiTunnel Recv after CloseSend: %v", err)
		}
		tunnelChunks = append(tunnelChunks, string(msg.GetValue()))
	}
	if len(tunnelChunks) != 3 || !strings.Contains(tunnelChunks[0], "reqCount=4") {
		t.Fatalf("unexpected tunnelChunks: %v", tunnelChunks)
	}
	t.Logf("Main channel BidiTunnel half-close verified OK: %v", tunnelChunks)

	// 3. Logging check (give small grace for stderr/stdout pipe goroutines to flush)
	time.Sleep(100 * time.Millisecond)
	slogText := slogBuf.String()
	outText := syncOut.String()
	errText := syncErr.String()
	hasStructuredHclog := strings.Contains(slogText, "plugin handling unary") && strings.Contains(slogText, "hello-m2")
	hasRawStderrInSlog := strings.Contains(slogText, "RAW_STDERR_LINE:hello-m2")
	hasRawStderrInSync := strings.Contains(errText, "RAW_STDERR_LINE:hello-m2")
	hasRawStdoutInSync := strings.Contains(outText, "RAW_STDOUT_LINE:hello-m2")
	t.Logf("Logging verification: structuredHclogInSlog=%v, rawStderrInSlog=%v, rawStderrInSyncStderr=%v, rawStdoutInSyncStdout=%v",
		hasStructuredHclog, hasRawStderrInSlog, hasRawStderrInSync, hasRawStdoutInSync)
	if !hasStructuredHclog {
		t.Fatalf("expected structured hclog forwarded to slog, got:\n%s", slogText)
	}
}

func TestConcurrent5Plugins(t *testing.T) {
	bin := buildPluginBin(t)
	const n = 5
	start := time.Now()

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, bundle, _ := startPluginClient(t, bin, nil, nil, nil)
			// Fire 5 concurrent RPCs + BidiTunnels per plugin instance
			var inner sync.WaitGroup
			for j := 0; j < 5; j++ {
				j := j
				inner.Add(1)
				go func() {
					defer inner.Done()
					ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
						"qisheng-identity-caller-id", fmt.Sprintf("caller-%d", i),
						"qisheng-identity-requester-handle", fmt.Sprintf("h-%d-%d", i, j),
						"qisheng-identity-requester-bin", string([]byte{0x08, 0x01, 0x00, 0xff, 0xfe}),
					))
					ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
					defer cancel()
					if _, err := bundle.Client.UnaryCall(ctx, wrapperspb.String(fmt.Sprintf("p%d-r%d", i, j))); err != nil {
						errs <- fmt.Errorf("plugin %d req %d unary: %w", i, j, err)
						return
					}
					st, err := bundle.Client.BidiTunnel(ctx)
					if err != nil {
						errs <- fmt.Errorf("plugin %d req %d bidi: %w", i, j, err)
						return
					}
					_ = st.Send(wrapperspb.Bytes([]byte("ping")))
					_ = st.CloseSend()
					count := 0
					for {
						if _, err := st.Recv(); err == io.EOF {
							break
						} else if err != nil {
							errs <- fmt.Errorf("plugin %d req %d bidi recv: %w", i, j, err)
							return
						}
						count++
					}
					if count != 3 {
						errs <- fmt.Errorf("plugin %d req %d bidi count=%d", i, j, count)
					}
				}()
			}
			inner.Wait()
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	t.Logf("Concurrent %d plugins x 5 (Unary + 3 Broker Unary/Bidi + Main Bidi) completed in %v", n, time.Since(start))
}

func TestCrashDetection_Exit1_And_Taskkill(t *testing.T) {
	bin := buildPluginBin(t)

	for _, mode := range []string{"exit1", "taskkill"} {
		t.Run(mode, func(t *testing.T) {
			client, bundle, _ := startPluginClient(t, bin, nil, nil, nil)
			reattach := client.ReattachConfig()
			pid := reattach.Pid

			// Start an in-flight bidi stream
			streamCtx, streamCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer streamCancel()
			stream, err := bundle.Client.BidiTunnel(streamCtx)
			if err != nil {
				t.Fatalf("BidiTunnel open: %v", err)
			}
			if err := stream.Send(wrapperspb.Bytes([]byte("inflight"))); err != nil {
				t.Fatalf("BidiTunnel send: %v", err)
			}

			// Start an in-flight unary call
			unaryCtx, unaryCancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer unaryCancel()
			unaryErrCh := make(chan error, 1)
			go func() {
				_, err := bundle.Client.Crash(unaryCtx, wrapperspb.String(mode))
				unaryErrCh <- err
			}()

			streamErrCh := make(chan error, 1)
			go func() {
				_, err := stream.Recv()
				streamErrCh <- err
			}()

			t0 := time.Now()
			if mode == "taskkill" {
				time.Sleep(50 * time.Millisecond)
				t0 = time.Now()
				out, err := exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", pid)).CombinedOutput()
				if err != nil {
					t.Fatalf("taskkill /F /PID %d failed: %v (%s)", pid, err, string(out))
				}
			}

			unaryErr := <-unaryErrCh
			unaryDur := time.Since(t0)
			streamErr := <-streamErrCh
			streamDur := time.Since(t0)

			// Wait for client.Exited() to become true
			deadline := time.Now().Add(5 * time.Second)
			for !client.Exited() && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			exitedDur := time.Since(t0)

			t.Logf("[%s] pid=%d | unaryErr=%v (code=%s, %v) | streamErr=%v (code=%s, %v) | client.Exited()=%v (%v)",
				mode, pid, unaryErr, status.Code(unaryErr), unaryDur, streamErr, status.Code(streamErr), streamDur, client.Exited(), exitedDur)

			if !client.Exited() {
				t.Fatalf("[%s] client.Exited() did not become true", mode)
			}
			if unaryErr == nil || streamErr == nil {
				t.Fatalf("[%s] expected errors on crash", mode)
			}
		})
	}
}
