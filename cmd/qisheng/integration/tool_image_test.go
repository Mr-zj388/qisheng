package integration_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	tv "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// 从提供方的 Send 返回点取消最外层调用，不能等到 tools 已转授图片才取消。
type cancelImageSend struct {
	tv.ToolProvider_ExecuteToolServer
	cancel   context.CancelFunc
	sent     bool
	finished chan struct{}
}

func (p *cancelImageSend) Send(frame *tv.ExecuteToolResponse) error {
	if err := p.ToolProvider_ExecuteToolServer.Send(frame); err != nil {
		return err
	}
	p.sent = true
	p.cancel()
	return nil
}

type photoClient struct{ webCaller }

func (p *photoClient) Manifest() *kernelv1.Manifest {
	m := p.webCaller.Manifest()
	m.Dependencies = append(m.Dependencies, &kernelv1.ServiceDependency{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName})
	return m
}

func TestCancelToolImageAfterSend(t *testing.T) {
	for _, path := range []string{"CallToolScoped", "AdvanceTools"} {
		t.Run(path, func(t *testing.T) {
			caller := &photoClient{}
			provider := &photoTools{webTools: &webTools{}, interrupt: make(chan *cancelImageSend, 1)}
			options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "web", "models", "agents", "tools", "server"}}
			if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(), plugintest.WithHelper("tools", nil), plugintest.WithHelper("models", nil), plugintest.WithHelper("agents", nil), provider, caller); err != nil {
				t.Fatal(err)
			}
			conn, err := caller.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
			if err != nil {
				t.Fatal(err)
			}
			agents := agentsv1.NewAgentServiceClient(conn)
			for i := range 40 {
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				probe := &cancelImageSend{cancel: cancel, finished: make(chan struct{})}
				provider.interrupt <- probe
				call := &tv.ToolCall{CallId: strconv.Itoa(i), Name: "web_read", RawArguments: "{}"}
				if path == "CallToolScoped" {
					stream, openErr := caller.CallToolScoped(ctx)
					if openErr != nil {
						cancel()
						t.Fatal(openErr)
					}
					err = stream.Send(&tv.CallToolScopedRequest{Request: &tv.CallToolRequest{Call: call}})
					for err == nil {
						_, err = stream.Recv()
					}
				} else {
					stream, openErr := agents.AdvanceTools(ctx)
					if openErr != nil {
						cancel()
						t.Fatal(openErr)
					}
					err = stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_Start{Start: &agentsv1.ToolBatch{RunId: "run", Calls: []*tv.ToolCall{call}}}})
					if err != nil {
						cancel()
						t.Fatal(err)
					}
					event, recvErr := stream.Recv()
					if recvErr != nil || event.GetDispatch().GetCallId() != call.CallId {
						cancel()
						t.Fatalf("派发请求 %v %v", event, recvErr)
					}
					err = stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_DispatchAck{DispatchAck: call.CallId}})
					for err == nil {
						_, err = stream.Recv()
					}
				}
				cancel()
				if status.Code(err) != codes.Canceled {
					t.Fatalf("第 %d 次取消返回 %v", i, err)
				}
				select {
				case <-probe.finished:
					if !probe.sent {
						t.Fatal("取消早于图片发出")
					}
				case <-time.After(10 * time.Second):
					t.Fatal("取消后提供方没有退出")
				}
			}
			provider.assertQuota(t)
		})
	}
}
