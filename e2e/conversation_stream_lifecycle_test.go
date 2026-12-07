//go:build e2e

package e2e

import (
	"context"
	"errors"
	"io"
	"runtime"
	"testing"
	"testing/synctest"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/fullstorydev/grpchan/inprocgrpc"
)

func TestModelChatCancelsProviderStreamUnderBackpressure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		providerClient := make(chan context.Context, 1)
		upstream := &reliabilityProvider{respond: func(_ int32, stream modelsv1.Provider_ChatServer) error {
			providerClient <- inprocgrpc.ClientContext(stream.Context())
			if err := stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
				Event: &commonv1.RunEvent_Usage{Usage: &commonv1.TokenUsage{}},
			}}); err != nil {
				return err
			}
			return sendModelResult(stream, nil)
		}}
		api := startReliabilityPlugins(t, upstream)
		model := api.register(t, "")

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		stream, err := api.models.Chat(ctx, &modelsv1.ChatRequest{Model: model})
		if err != nil {
			t.Fatal(err)
		}
		child := <-providerClient
		// 未读的用量响应占满模型服务的出站缓冲。父 RPC 无法发送终态，
		// 但提供方客户端流已读到业务终态，应在此时收尾。
		synctest.Wait()
		runtime.GC()
		runtime.Gosched()
		if err := child.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("模型服务等待下游接收期间，提供方客户端流应已取消：%v", err)
		}

		usage, err := stream.Recv()
		if err != nil || usage.GetEvent().GetUsage() == nil {
			t.Fatalf("取消提供方流后应保留此前的用量响应：%v，%v", usage, err)
		}
		finished, err := stream.Recv()
		if err != nil || finished.GetEvent().GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("取消提供方流后应继续转发成功终态：%v，%v", finished, err)
		}
		if _, err := stream.Recv(); err != io.EOF {
			t.Fatalf("期望流结束，实际 %v", err)
		}
	})
}
