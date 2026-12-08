package kernel_test

import (
	"context"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/kernel"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

const testRequestID = "0193f68c-9c00-7000-8000-000000000001"

func TestRPCRequestIDFromMetadata(t *testing.T) {
	received := make(chan string, 1)
	provider := testPlugin{id: "provider", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		testv1.RegisterProbeServiceServer(host, traceProbe{received: received})
		return nil
	}}
	var client grpc.ClientConnInterface
	caller := testPlugin{id: "caller", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
		var err error
		client, err = host.Dependency(probeService)
		return err
	}}
	startTestPlugins(t, caller, provider)
	for _, value := range []string{testRequestID, "invalid-trace"} {
		ctx := metadata.AppendToOutgoingContext(t.Context(), "qisheng-request-id", value)
		if _, err := testv1.NewProbeServiceClient(client).Exchange(ctx, &testv1.ExchangeRequest{}); err != nil {
			t.Fatal(err)
		}
		got := <-received
		if value == testRequestID && got != value {
			t.Fatalf("处理函数收到请求 ID %q，想要 %q", got, value)
		}
		if id, err := uuid.Parse(got); err != nil || id.Version() != 7 {
			t.Fatalf("请求 ID 应为 UUIDv7，实际 %q", got)
		}
	}
}

func TestDependencyRejectsPerRPCCredentials(t *testing.T) {
	for _, mode := range []string{"inproc", "process"} {
		t.Run(mode, func(t *testing.T) {
			var conn grpc.ClientConnInterface
			if mode == "process" {
				conn, _ = startProcessTest(t, "processprobe", kernel.Options{})
			} else {
				provider := testPlugin{id: "provider", provides: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
					testv1.RegisterProbeServiceServer(host, processProbe{})
					return nil
				}}
				caller := testPlugin{id: "caller", dependencies: []string{probeService}, start: func(_ context.Context, host sdk.Host) error {
					var err error
					conn, err = host.Dependency(probeService)
					return err
				}}
				startTestPlugins(t, caller, provider)
			}
			client := testv1.NewProbeServiceClient(conn)
			creds := &testMetadataCredentials{}
			options := []grpc.CallOption{grpc.PerRPCCredentials(creds), struct{ grpc.CallOption }{grpc.PerRPCCredentials(creds)}}
			for _, opt := range options {
				if _, err := client.Exchange(t.Context(), &testv1.ExchangeRequest{}, opt); status.Code(err) != codes.PermissionDenied {
					t.Errorf("一元调用应在凭据运行前拒绝 %T，实际 %v", opt, err)
				}
				if _, err := client.Tunnel(t.Context(), opt); status.Code(err) != codes.PermissionDenied {
					t.Errorf("流式调用应在凭据运行前拒绝 %T，实际 %v", opt, err)
				}
			}
			if creds.called {
				t.Error("插件提供的逐 RPC 凭据不应得到执行机会")
			}
		})
	}
}

type testMetadataCredentials struct{ called bool }

func (c *testMetadataCredentials) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	c.called = true
	return map[string]string{sdk.IdentityCallerIDKey: "test-value", tracecontext.MetadataKey: testRequestID}, nil
}

func (*testMetadataCredentials) RequireTransportSecurity() bool { return false }

type traceProbe struct {
	testv1.UnimplementedProbeServiceServer
	received chan<- string
}

func (p traceProbe) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	p.received <- tracecontext.RequestID(ctx)
	return &testv1.ExchangeResponse{}, nil
}
