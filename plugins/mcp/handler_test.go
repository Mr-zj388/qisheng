package mcp

import (
	"context"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type executionStream struct {
	toolsv1.ToolProvider_ExecuteToolServer
	ctx    context.Context
	result *toolsv1.ExecuteToolResponse
}

func (s *executionStream) Context() context.Context { return s.ctx }
func (s *executionStream) Recv() (*toolsv1.ExecuteToolRequest, error) {
	return &toolsv1.ExecuteToolRequest{Frame: &toolsv1.ExecuteToolRequest_Start{Start: &toolsv1.Execution{Name: "slow", McpServerId: "local", McpDefinitionVersion: "current", RawArguments: "{}"}}}, nil
}
func (s *executionStream) Send(frame *toolsv1.ExecuteToolResponse) error {
	s.result = frame
	return nil
}

func TestMCPOriginRedirect(t *testing.T) {
	first, err := http.NewRequest(http.MethodPost, "https://σ.example", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []int{307, 308} {
		for _, host := range []string{"ς.example", "xn--4xa.example.:0443"} {
			req, err := http.NewRequest(http.MethodPost, "https://"+host+"/redirect", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Response = &http.Response{StatusCode: code}
			if err := checkRedirect(req, []*http.Request{first}); (err == nil) != (host == "xn--4xa.example.:0443") {
				t.Errorf("重定向 %d 至 %s 的同源判断错误，%v", code, host, err)
			}
		}
	}
}

func TestExecuteToolTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		h := &handler{}
		stream := &executionStream{ctx: ctx}
		if status.Code(h.ExecuteTool(stream)) != codes.PermissionDenied {
			t.Fatal("不应允许绕过 tools 调用")
		}
		remote := protocol.NewServer(&protocol.Implementation{Name: "remote", Version: "1"}, nil)
		remote.AddTool(&protocol.Tool{Name: "slow", InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, _ *protocol.CallToolRequest) (*protocol.CallToolResult, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(2 * time.Minute):
				return &protocol.CallToolResult{}, nil
			}
		})
		a, b := protocol.NewInMemoryTransports()
		upstream, err := remote.Connect(ctx, a, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = upstream.Close() }()
		client := protocol.NewClient(&protocol.Implementation{Name: "test", Version: "1"}, nil)
		session, err := client.Connect(ctx, b, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = session.Close() }()
		h.servers = map[string]*server{"local": {ctx: ctx, session: session, tools: []*toolsv1.ToolDefinition{{Name: "slow", McpDefinitionVersion: "current"}}}}
		stream.ctx = metadata.NewIncomingContext(ctx, metadata.Pairs(sdk.IdentityCallerIDKey, "tools"))
		start := time.Now()
		if err := h.ExecuteTool(stream); err != nil || !stream.result.GetIsError() || stream.result.GetText() != "MCP 工具调用超时" || time.Since(start) != time.Minute {
			t.Fatalf("单次调用应在 60 秒结束，耗时 %v，结果 %v，%v", time.Since(start), stream.result, err)
		}
	})
}
