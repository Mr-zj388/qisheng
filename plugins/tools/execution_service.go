package tools

import (
	"context"
	"fmt"
	"io"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/protobuf/proto"
)

func (h *handler) execute(ctx context.Context, p *approvalPolicy, req *toolsv1.CallToolRequest, scope *storage.Scope) (*toolsv1.CallToolResponse, error) {
	call := req.GetCall()
	e := p.evaluate(call)
	expected := req.GetExpected()
	if e.Decision == allow && expected != nil && (expected.RiskLevel != e.RiskLevel ||
		expected.ConcurrencySafe != e.ConcurrencySafe || !proto.Equal(expected.ToolSource, e.ToolSource)) {
		// 即使完全访问也不能沿用过期的调度。重新审批后由会话重新评估整批并记录实际风险。
		p.require(&toolsv1.ToolCall{CallId: call.CallId, Name: call.Name, RawArguments: call.RawArguments}, e, "")
		e.Reason = "工具来源、风险或并行属性发生变化，已取消此次派发"
	}
	if e.GetDecision() != allow {
		return stopped(e), nil
	}
	tool := p.tools[call.GetName()]
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := tool.client.ExecuteTool(ctx)
	if err != nil {
		return nil, executionError(err, "连接工具提供方失败")
	}
	start := &toolsv1.Execution{
		CallId: call.GetCallId(), Name: tool.originalName,
		RawArguments: call.GetRawArguments(), McpServerId: tool.definition.GetMcpServerId(),
		McpDefinitionVersion:  tool.definition.GetMcpDefinitionVersion(),
		SupportsImageReceipts: true,
	}
	if err := stream.Send(&toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_Start{Start: start}}); err != nil {
		return nil, executionError(err, "发送工具调用失败")
	}
	text := toolOutput{files: h.files}
	defer text.abort()
	var images []*toolsv1.ToolImage
	result := &commonv1.ToolResultItem{CallId: call.GetCallId()}
	for {
		frame, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			// 只识别提供方的受控错误码，不回传它的消息、元数据或旧定义的批准指纹。
			if app, ok := errs.FromGRPC(err); ok && e.GetMcpServerId() != "" && app.Code == "TOOL_DEFINITION_CHANGED" {
				e.Decision = deny
				e.ErrorCode = app.Code
				e.Reason = "MCP 工具定义已变化，请重新评估并审批"
				return stopped(e), nil
			}
			return nil, executionError(err, "读取工具结果失败")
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
				return nil, executionError(err, "确认工具跳转失败")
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
			scope.Track(image.GetHandle())
			if image.GetAttachmentId() == "" {
				return nil, errProtocol
			}
			// 先登记再确认。旧提供方不等待回执，不能向其流中插入额外的帧。
			if frame.GetRequireImageReceipt() {
				if err := stream.Send(&toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_ImageReceived{ImageReceived: image.AttachmentId}}); err != nil {
					return nil, executionError(err, "确认接收工具图片失败")
				}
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
		delegated, err := scope.Delegate(ctx, image.GetHandle(), sdk.CallerID(ctx), 0)
		if err != nil {
			return nil, executionError(err, "转授工具图片句柄失败")
		}
		image.Handle = delegated.Handle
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
	return &toolsv1.CallToolResponse{Evaluation: e, Result: result, Images: images, Spill: spill}, nil
}
