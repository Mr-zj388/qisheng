package kernel

import (
	"context"
	"testing"

	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestProcessEventRecvKeepsSuccessfulResponseAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	want := wrapperspb.String("已出队")
	wire, err := anypb.New(want)
	if err != nil {
		t.Fatal(err)
	}
	sub := &processEventSubscription{ctx: t.Context(), hostCtx: t.Context(), client: eventRecvClient{
		recv: func() *kernelv1.RecvEventResponse {
			cancel()
			return &kernelv1.RecvEventResponse{Event: wire}
		},
	}}
	msg, err := sub.Recv(ctx)
	if err != nil || !proto.Equal(msg, want) {
		t.Fatalf("已收到的事件不应被取消覆盖，实际 %v，错误 %v", msg, err)
	}
}

type eventRecvClient struct {
	kernelv1.HostBridgeServiceClient
	recv func() *kernelv1.RecvEventResponse
}

func (c eventRecvClient) RecvEvent(context.Context, *kernelv1.RecvEventRequest, ...grpc.CallOption) (*kernelv1.RecvEventResponse, error) {
	return c.recv(), nil
}
