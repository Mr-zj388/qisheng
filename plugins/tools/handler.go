package tools

import (
	"context"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
)

type handler struct {
	toolsv1.UnimplementedToolServiceServer
	files   spillStore
	storage *storage.Client
	toolsv1.UnimplementedApprovalRuleServiceServer
	db      *sqlite.DB
	host    sdk.Host
	plugins kernelv1.PluginServiceClient
}

func (h *handler) ListTools(ctx context.Context, _ *toolsv1.ListToolsRequest) (*toolsv1.ListToolsResponse, error) {
	catalog, err := h.catalog(ctx)
	if err != nil {
		return nil, err
	}
	response := &toolsv1.ListToolsResponse{}
	for _, name := range slices.Sorted(maps.Keys(catalog)) {
		response.Tools = append(response.Tools, catalog[name].definition)
	}
	return response, nil
}

func (h *handler) policy(ctx context.Context, run *toolsv1.ApprovalContext) (*approvalPolicy, error) {
	catalog, err := h.catalog(ctx)
	if err != nil {
		return nil, err
	}
	mode := run.GetMode()
	if mode == 0 {
		mode, err = h.findDefaultMode(ctx)
		if err != nil {
			return nil, err
		}
	}
	if mode < request || mode > fullAccess {
		return nil, errModeInvalid
	}
	known := make(map[string]bool, len(run.GetKnownUrls()))
	for _, raw := range run.GetKnownUrls() {
		target, _, _ := strings.Cut(raw, "#")
		known[target] = true
	}
	_, rules, err := h.findApprovalRules(ctx)
	if err != nil {
		return nil, err
	}
	return &approvalPolicy{
		rules: rules, tools: catalog, known: known, mode: mode,
		interactive: sdk.Requester(ctx).GetKind() == commonv1.RequesterKind_REQUESTER_KIND_USER,
	}, nil
}

// 调用 ID 只在当前批次去重，跨次推进须允许同一调用获批后重入。
func assertCallIDs(calls ...*toolsv1.ToolCall) error {
	seen := make(map[string]bool, len(calls))
	for _, call := range calls {
		id := call.GetCallId()
		if strings.TrimSpace(id) == "" {
			return errCallIDRequired
		}
		if seen[id] {
			return errCallIDDuplicate
		}
		seen[id] = true
	}
	return nil
}

func (h *handler) EvaluateTools(ctx context.Context, req *toolsv1.EvaluateToolsRequest) (*toolsv1.EvaluateToolsResponse, error) {
	if err := assertCallIDs(req.GetCalls()...); err != nil {
		return nil, err
	}
	policy, err := h.policy(ctx, req.GetContext())
	if err != nil {
		return nil, err
	}
	response := &toolsv1.EvaluateToolsResponse{}
	for _, call := range req.GetCalls() {
		response.Evaluations = append(response.Evaluations, policy.evaluate(call))
	}
	return response, nil
}

func (h *handler) CallTool(ctx context.Context, req *toolsv1.CallToolRequest) (*toolsv1.CallToolResponse, error) {
	scope := h.storage.NewScope()
	defer scope.RevokeAll()
	result, err := h.callTool(ctx, req, scope)
	if err == nil && len(result.GetImages()) > 0 {
		scope.Disarm()
	}
	return result, err
}

// CallToolScoped 将入站图片的生命周期绑定到调用流，避免只吊销最后一跳而遗留父授权。
func (h *handler) CallToolScoped(stream toolsv1.ToolService_CallToolScopedServer) error {
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	scope := h.storage.NewScope()
	defer scope.RevokeAll()
	result, err := h.callTool(stream.Context(), frame.GetRequest(), scope)
	if err != nil {
		return err
	}
	if err := stream.Send(&toolsv1.CallToolScopedResponse{Response: result}); err != nil {
		return err
	}
	if len(result.Images) == 0 {
		return nil
	}
	_, err = stream.Recv()
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errProtocol
	}
	return err
}

func (h *handler) callTool(ctx context.Context, req *toolsv1.CallToolRequest, scope *storage.Scope) (*toolsv1.CallToolResponse, error) {
	if err := assertCallIDs(req.GetCall()); err != nil {
		return nil, err
	}
	policy, err := h.policy(ctx, req.GetContext())
	if err != nil {
		return nil, err
	}
	return h.execute(ctx, policy, req, scope)
}

func stopped(e *toolsv1.ToolEvaluation) *toolsv1.CallToolResponse {
	response := &toolsv1.CallToolResponse{Evaluation: e}
	if e.GetDecision() == deny {
		response.Result = &commonv1.ToolResultItem{CallId: e.GetCallId(), IsError: true, Content: textContent(e.GetReason())}
	}
	return response
}

func textContent(text string) []*commonv1.MessageContent {
	return []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}}
}
