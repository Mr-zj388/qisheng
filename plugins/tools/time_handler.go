package tools

import (
	"context"
	"fmt"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

type timeProvider struct {
	toolsv1.UnimplementedToolProviderServer
}

func (*timeProvider) Describe(context.Context, *toolsv1.DescribeRequest) (*toolsv1.DescribeResponse, error) {
	schema, _ := structpb.NewStruct(map[string]any{"type": "object", "additionalProperties": false})
	return &toolsv1.DescribeResponse{Tools: []*toolsv1.ToolDefinition{{
		Name: "current_time", Description: "查询本机当前日期、时间和时区", InputSchema: schema,
		RiskLevel: readOnly, ConcurrencySafe: true,
	}}}, nil
}

func (*timeProvider) ExecuteTool(stream toolsv1.ToolProvider_ExecuteToolServer) error {
	if sdk.CallerID(stream.Context()) != "tools" {
		return status.Error(codes.PermissionDenied, "请通过工具服务调用")
	}
	req, err := stream.Recv()
	if err != nil {
		return fmt.Errorf("读取时间调用: %w", err)
	}
	if req.GetStart().GetName() != "current_time" {
		return status.Error(codes.InvalidArgument, "时间工具名无效")
	}
	now := time.Now()
	zone, _ := now.Zone()
	return stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: now.Format(time.RFC3339) + " " + zone}})
}
