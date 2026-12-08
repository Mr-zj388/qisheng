package kernel_test

import (
	"context"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk"
	testv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/testplugin/v1"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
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

type traceProbe struct {
	testv1.UnimplementedProbeServiceServer
	received chan<- string
}

func (p traceProbe) Exchange(ctx context.Context, _ *testv1.ExchangeRequest) (*testv1.ExchangeResponse, error) {
	p.received <- tracecontext.RequestID(ctx)
	return &testv1.ExchangeResponse{}, nil
}
