package tools

import (
	"context"
	"io"

	"github.com/Mr-zj388/qisheng/sdk"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc"
)

// NewCancelOnSpillPlugin 让两种运行方式在同一位置取消工具执行，外层 RPC 仍能观察处理结果。
func NewCancelOnSpillPlugin() sdk.Plugin {
	return &cancelOnSpillPlugin{Plugin: New("0.0.0")}
}

type cancelOnSpillPlugin struct {
	sdk.Plugin
	sdk.Host
}

func (p *cancelOnSpillPlugin) Start(ctx context.Context, host sdk.Host) error {
	p.Host = host
	return p.Plugin.Start(ctx, p)
}

func (p *cancelOnSpillPlugin) RegisterService(desc *grpc.ServiceDesc, server any) {
	if desc.ServiceName == toolsv1.ToolService_ServiceDesc.ServiceName {
		server = cancelOnSpillService{server.(*handler)}
	}
	p.Host.RegisterService(desc, server)
}

type cancelOnSpillService struct{ *handler }

func (s cancelOnSpillService) CallTool(ctx context.Context, req *toolsv1.CallToolRequest) (*toolsv1.CallToolResponse, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	h := *s.handler
	h.files = cancelBeforePutReturns{spillStore: h.files, ctx: ctx, cancel: cancel}
	return h.CallTool(ctx, req)
}

type cancelBeforePutReturns struct {
	spillStore
	ctx    context.Context
	cancel context.CancelFunc
}

func (s cancelBeforePutReturns) Put(src io.Reader) (string, error) {
	// 真实 Put 读到 EOF 并成功落盘时，图片已转授，finish 仍在等待写入结果。
	hash, err := s.spillStore.Put(src)
	if err != nil {
		return "", err
	}
	s.cancel()
	<-s.ctx.Done()
	return hash, nil
}
