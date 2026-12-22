package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Mr-zj388/qisheng/sdk"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func (h *handler) Describe(ctx context.Context, _ *toolsv1.DescribeRequest) (*toolsv1.DescribeResponse, error) {
	if sdk.CallerID(ctx) != "tools" {
		return nil, status.Error(codes.PermissionDenied, "请通过工具服务读取目录")
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	result := &toolsv1.DescribeResponse{}
	for _, s := range h.servers {
		for _, d := range s.tools {
			result.Tools = append(result.Tools, proto.CloneOf(d))
		}
	}
	return result, nil
}

func (h *handler) ExecuteTool(stream toolsv1.ToolProvider_ExecuteToolServer) error {
	if sdk.CallerID(stream.Context()) != "tools" {
		return status.Error(codes.PermissionDenied, "请通过工具服务调用")
	}
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	call := frame.GetStart()
	h.mu.RLock()
	s := h.servers[call.GetMcpServerId()]
	if s == nil || s.ctx.Err() != nil || s.session == nil {
		h.mu.RUnlock()
		return status.Error(codes.NotFound, "MCP 工具已不可用")
	}
	// 与目录发布共用锁，在同一份快照上核对原名和评估版本并取得会话。
	if call.GetMcpDefinitionVersion() == "" || !slices.ContainsFunc(s.tools, func(d *toolsv1.ToolDefinition) bool {
		return d.Name == call.GetName() && d.McpDefinitionVersion == call.GetMcpDefinitionVersion()
	}) {
		h.mu.RUnlock()
		return errDefinitionChanged
	}
	session := s.session
	h.mu.RUnlock()
	ctx, cancel := context.WithTimeout(stream.Context(), callTimeout)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	result, err := session.CallTool(ctx, &protocol.CallToolParams{Name: call.Name, Arguments: json.RawMessage(call.RawArguments)})
	if err != nil || result.NeedsInput() {
		message := "MCP 工具调用失败，请检查服务连接"
		if errors.Is(err, errToolChanged) {
			s.cancel()
			message = errToolChanged.Error()
			h.failed(s, message)
		} else if ctx.Err() == context.DeadlineExceeded {
			message = "MCP 工具调用超时"
		}
		if stream.Context().Err() != nil {
			return stream.Context().Err()
		}
		return stream.Send(&toolsv1.ExecuteToolResponse{IsError: true, Frame: &toolsv1.ExecuteToolResponse_Text{Text: message}})
	}
	return h.sendResult(ctx, stream, result)
}
