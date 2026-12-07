package desktop

import (
	"context"
	"log/slog"
	"net/http"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	desktopv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/desktop/v1"
	"google.golang.org/grpc/codes"
)

var (
	errDialogForbidden   = errs.New("DESKTOP_CLIENT_REQUIRED", http.StatusForbidden, codes.PermissionDenied, "此操作仅供桌面窗口使用")
	errDialogUnavailable = errs.New("DESKTOP_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable, "桌面窗口正在关闭，无法选择文件夹")
	errDialogBusy        = errs.New("DIRECTORY_PICKER_BUSY", http.StatusConflict, codes.FailedPrecondition, "请先关闭已打开的文件夹选择框")
	errPickDirectory     = errs.New("PICK_DIRECTORY_FAILED", http.StatusInternalServerError, codes.Internal, "无法打开文件夹选择框")
)

type directoryRequest struct {
	ctx     context.Context
	result  chan directoryResult
	release func()
}

type directoryResult struct {
	path string
	err  error
}

func (r directoryRequest) complete(result directoryResult) {
	r.release()
	r.result <- result
}

type dialogHandler struct {
	desktopv1.UnimplementedDialogServiceServer
	requests   chan<- directoryRequest
	windowDone <-chan struct{}
	logger     *slog.Logger
	picker     sync.Mutex
}

func (h *dialogHandler) GetDialogCapabilities(ctx context.Context, _ *desktopv1.GetDialogCapabilitiesRequest) (*desktopv1.GetDialogCapabilitiesResponse, error) {
	if !isDesktopDialogRequest(ctx) {
		return nil, errDialogForbidden
	}
	select {
	case <-h.windowDone:
		return nil, errDialogUnavailable
	default:
		return &desktopv1.GetDialogCapabilitiesResponse{CanPickDirectory: true}, nil
	}
}

func (h *dialogHandler) PickDirectory(ctx context.Context, _ *desktopv1.PickDirectoryRequest) (*desktopv1.PickDirectoryResponse, error) {
	if !isDesktopDialogRequest(ctx) {
		return nil, errDialogForbidden
	}
	select {
	case <-h.windowDone:
		return nil, errDialogUnavailable
	default:
	}
	if !h.picker.TryLock() {
		return nil, errDialogBusy
	}
	request := directoryRequest{ctx: ctx, result: make(chan directoryResult, 1), release: h.picker.Unlock}
	select {
	case h.requests <- request:
		// 窗口接收后负责释放。HTTP 请求取消时，原生对话框可能仍然打开。
	case <-ctx.Done():
		h.picker.Unlock()
		return nil, ctx.Err()
	case <-h.windowDone:
		h.picker.Unlock()
		return nil, errDialogUnavailable
	}
	select {
	case result := <-request.result:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if result.err != nil {
			if _, ok := errs.FromGRPC(result.err); ok {
				return nil, result.err
			}
			h.logger.ErrorContext(ctx, "选择项目目录失败", "error", result.err)
			return nil, errPickDirectory
		}
		return &desktopv1.PickDirectoryResponse{Directory: result.path}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-h.windowDone:
		return nil, errDialogUnavailable
	}
}

func isDesktopDialogRequest(ctx context.Context) bool {
	requester := sdk.Requester(ctx)
	return sdk.CallerID(ctx) == "conversations" &&
		requester.GetKind() == commonv1.RequesterKind_REQUESTER_KIND_USER &&
		requester.GetClient() == commonv1.ClientKind_CLIENT_KIND_DESKTOP
}
