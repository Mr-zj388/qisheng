package desktop

import (
	"context"
	"testing"
	"testing/synctest"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestPickDirectoryRejectsOverlapBeforeWindowCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		posted := make(chan directoryRequest, 2)
		original := runWindow
		runWindow = func(ctx context.Context, options windowOptions) error {
			close(options.ready)
			for {
				select {
				case request := <-options.directories:
					posted <- request
				case <-ctx.Done():
					return nil
				}
			}
		}
		t.Cleanup(func() { runWindow = original })
		desktop := &plugin{version: "test", webView2Version: func() (string, error) { return "120.0.0.0", nil }}
		caller := &dialogCaller{}
		if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"desktop", "conversations"}},
			&loginDependencies{}, desktop, caller); err != nil {
			t.Fatal(err)
		}
		ctx := caller.host.WithRequester(t.Context(), &commonv1.Requester{
			Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_DESKTOP,
		})
		type response struct {
			*desktopv1.PickDirectoryResponse
			err error
		}
		start := func(ctx context.Context) <-chan response {
			result := make(chan response, 1)
			go func() {
				pick, err := caller.client.PickDirectory(ctx, &desktopv1.PickDirectoryRequest{})
				result <- response{pick, err}
			}()
			return result
		}
		assertBusy := func() {
			t.Helper()
			overlap := start(ctx)
			synctest.Wait()
			select {
			case result := <-overlap:
				if failure, ok := errs.FromGRPC(result.err); !ok || failure.Code != "DIRECTORY_PICKER_BUSY" {
					t.Fatalf("预期目录选择器忙碌，实际 %v", result.err)
				}
			default:
				t.Fatal("重叠请求未被立即拒绝")
			}
			select {
			case <-posted:
				t.Fatal("重叠请求进入了窗口回调队列")
			default:
			}
		}

		firstCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		first := start(firstCtx)
		pending := <-posted
		assertBusy()
		cancel()
		if err := (<-first).err; status.Code(err) != codes.Canceled {
			t.Fatalf("取消请求后应结束等待：%v", err)
		}
		assertBusy()
		pending.complete(directoryResult{})

		second := start(ctx)
		(<-posted).complete(directoryResult{})
		if result := <-second; result.err != nil || result.GetDirectory() != "" {
			t.Fatalf("取消选择应成功返回空目录：%v", result)
		}

		const path = "C:\\项目"
		third := start(ctx)
		(<-posted).complete(directoryResult{path: path})
		if result := <-third; result.err != nil || result.GetDirectory() != path {
			t.Fatalf("再次打开应成功返回所选目录：%v", result)
		}
	})
}

type dialogCaller struct {
	host   sdk.Host
	client desktopv1.DialogServiceClient
}

func (*dialogCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "conversations", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: desktopv1.DialogService_ServiceDesc.ServiceName}},
	}
}

func (p *dialogCaller) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(desktopv1.DialogService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.host = host
	p.client = desktopv1.NewDialogServiceClient(conn)
	return nil
}
