package tools

import (
	"context"
	"fmt"
	"io"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
)

func (h *handler) execute(ctx context.Context, p *approvalPolicy, call *toolsv1.ToolCall) (*toolsv1.CallToolResponse, error) {
	e := p.evaluate(call)
	if e.GetDecision() != allow {
		return stopped(e), nil
	}
	tool := p.tools[call.GetName()]
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := tool.client.ExecuteTool(ctx)
	if err != nil {
		return nil, fmt.Errorf("连接工具提供方: %w", err)
	}
	start := &toolsv1.Execution{
		CallId: call.GetCallId(), Name: tool.originalName,
		RawArguments: call.GetRawArguments(), McpServerId: tool.definition.GetMcpServerId(),
	}
	if err := stream.Send(&toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_Start{Start: start}}); err != nil {
		return nil, fmt.Errorf("发送工具调用: %w", err)
	}
	text := toolOutput{files: h.files}
	defer text.abort()
	var images []*toolsv1.ToolImage
	// 调用方拿到整批结果前，入站句柄仍由 tools 负责。吊销父授权会同时回收已转授的子句柄。
	var inbound []string
	defer func() {
		cleanup := context.WithoutCancel(ctx)
		for _, handle := range inbound {
			if _, err := h.storage.RevokeBlobHandle(cleanup, &storagev1.RevokeBlobHandleRequest{Handle: handle}); err != nil {
				h.host.Logger().ErrorContext(cleanup, "回收工具图片句柄失败", "error", err)
			}
		}
	}()
	result := &commonv1.ToolResultItem{CallId: call.GetCallId()}
	for {
		frame, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("读取工具结果: %w", err)
		}
		switch target := frame.GetFrame().(type) {
		case *toolsv1.ExecuteToolResponse_Destination:
			if tool.definition.GetDestinationParameter() == "" {
				return nil, errProtocol
			}
			p.checkDestination(call, e, target.Destination)
			if e.GetDecision() != allow {
				return stopped(e), nil
			}
			if err := stream.Send(&toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_DestinationAllowed{DestinationAllowed: true}}); err != nil {
				return nil, fmt.Errorf("确认工具跳转: %w", err)
			}
		case *toolsv1.ExecuteToolResponse_Text:
			if err := text.write(target.Text); err != nil {
				return nil, fmt.Errorf("写入工具结果: %w", err)
			}
		case *toolsv1.ExecuteToolResponse_Image:
			image := target.Image
			if image.GetHandle() == "" {
				return nil, errProtocol
			}
			inbound = append(inbound, image.GetHandle())
			if image.GetAttachmentId() == "" {
				return nil, errProtocol
			}
			images = append(images, image)
		default:
			return nil, errProtocol
		}
		result.IsError = result.GetIsError() || frame.GetIsError()
	}
	for _, image := range images {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		delegated, err := h.storage.DelegateBlobHandle(ctx, &storagev1.DelegateBlobHandleRequest{Handle: image.GetHandle(), ReaderPluginId: sdk.CallerID(ctx)})
		if err != nil {
			return nil, fmt.Errorf("转授工具图片句柄: %w", err)
		}
		image.Handle = delegated.GetHandle()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	inline, spill, err := text.finish()
	if err != nil {
		return nil, err
	}
	if inline != "" || len(images) == 0 {
		result.Content = textContent(inline)
	}
	for _, image := range images {
		ref := &commonv1.ImageReference{AttachmentId: image.GetAttachmentId()}
		result.Content = append(result.Content, &commonv1.MessageContent{Content: &commonv1.MessageContent_Image{Image: ref}})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	inbound = nil
	return &toolsv1.CallToolResponse{Evaluation: e, Result: result, Images: images, Spill: spill}, nil
}
