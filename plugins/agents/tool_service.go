package agents

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/Mr-zj388/qisheng/sdk"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func (h *handler) AdvanceTools(stream agentsv1.AgentService_AdvanceToolsServer) error {
	first, err := stream.Recv()
	if err != nil {
		return err
	}
	batch := first.GetStart()
	if batch.GetRunId() == "" || len(batch.GetCalls()) == 0 {
		return status.Error(codes.InvalidArgument, "工具步进缺少运行或调用")
	}
	ctx := stream.Context()
	plan, err := h.tools.EvaluateTools(ctx, &toolsv1.EvaluateToolsRequest{Context: batch.Context, Calls: batch.Calls})
	if err != nil {
		return err
	}
	evaluations := plan.GetEvaluations()
	if len(evaluations) != len(batch.Calls) {
		return errors.New("工具评估数量不符")
	}
	// 先收集整批的审批请求。只派发首个待审批项之前的调用。
	end := len(evaluations)
	var approvals []*toolsv1.ToolEvaluation
	for i, e := range evaluations {
		if e.GetCallId() != batch.Calls[i].GetCallId() {
			return errors.New("工具评估顺序不符")
		}
		switch e.GetDecision() {
		case toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL:
			end = min(end, i)
			approvals = append(approvals, e)
		case toolsv1.ApprovalDecision_APPROVAL_DECISION_DENY:
			result := &commonv1.ToolResultItem{CallId: e.CallId, IsError: true, Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: e.Reason}}}}}
			if err := stream.Send(&agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_Completed{Completed: &toolsv1.CallToolResponse{Evaluation: e, Result: result}}}); err != nil {
				return err
			}
		case toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW:
		default:
			return errors.New("工具评估缺少决定")
		}
	}
	for i := 0; i < end; {
		if evaluations[i].GetDecision() != toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW {
			i++
			continue
		}
		j := i + 1
		if parallelRead(evaluations[i]) {
			for j < end && parallelRead(evaluations[j]) && evaluations[j].GetDecision() == toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW {
				j++
			}
		}
		waiting, err := h.dispatchGroup(stream, batch, evaluations[i:j], batch.Calls[i:j])
		if err != nil {
			return err
		}
		if waiting {
			break
		}
		i = j
	}
	// 最后一组帧一次报告剩余待审调用，随后结束流，不在流上等待审批。
	for _, e := range approvals {
		if err := stream.Send(&agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_ApprovalRequired{ApprovalRequired: e}}); err != nil {
			return err
		}
	}
	return nil
}

func parallelRead(e *toolsv1.ToolEvaluation) bool {
	return e.GetConcurrencySafe() && e.GetRiskLevel() == toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY
}

// 同一流只有当前协程读写。每个调用拿到自己的持久化确认后方可开始。
func (h *handler) dispatchGroup(stream agentsv1.AgentService_AdvanceToolsServer, batch *agentsv1.ToolBatch, plan []*toolsv1.ToolEvaluation, calls []*toolsv1.ToolCall) (bool, error) {
	ctx, cancel := context.WithCancel(stream.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	type outcome struct {
		response *toolsv1.CallToolResponse
		delivery toolsv1.ToolService_CallToolScopedClient
		err      error
	}
	results := make(chan outcome)
	for i, e := range plan {
		if err := stream.Send(&agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_Dispatch{Dispatch: e}}); err != nil {
			return false, err
		}
		ack, err := stream.Recv()
		if err != nil {
			return false, err
		}
		if ack.GetDispatchAck() != e.GetCallId() {
			return false, status.Error(codes.InvalidArgument, "派发确认与工具调用不符")
		}
		wg.Go(func() {
			delivery, err := h.tools.CallToolScoped(ctx)
			if err == nil {
				err = delivery.Send(&toolsv1.CallToolScopedRequest{Request: &toolsv1.CallToolRequest{Context: batch.Context, Call: calls[i], Expected: e}})
			}
			var frame *toolsv1.CallToolScopedResponse
			if err == nil {
				frame, err = delivery.Recv()
			}
			select {
			case results <- outcome{frame.GetResponse(), delivery, err}:
			case <-ctx.Done():
			}
		})
	}
	var waiting bool
	for range calls {
		var out outcome
		select {
		case out = <-results:
		case <-ctx.Done():
			return false, ctx.Err()
		}
		if out.err != nil {
			return false, out.err
		}
		r := out.response
		if r.GetEvaluation().GetDecision() == toolsv1.ApprovalDecision_APPROVAL_DECISION_REQUIRE_APPROVAL {
			waiting = true
			if err := stream.Send(&agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_ApprovalRequired{ApprovalRequired: r.Evaluation}}); err != nil {
				return false, err
			}
			continue
		}
		if r.GetResult() == nil {
			return false, errors.New("工具执行缺少结果")
		}
		if err := h.sendToolResult(stream, r); err != nil {
			return false, err
		}
		if len(r.Images) != 0 {
			if err := out.delivery.CloseSend(); err != nil {
				return false, err
			}
			if _, err := out.delivery.Recv(); err != io.EOF {
				if err == nil {
					return false, errors.New("工具返回了多次结果")
				}
				return false, err
			}
		}
	}
	return waiting, nil
}

func (h *handler) sendToolResult(stream agentsv1.AgentService_AdvanceToolsServer, r *toolsv1.CallToolResponse) error {
	scope := h.storage.NewScope()
	defer scope.RevokeAll()
	for _, image := range r.Images {
		scope.Track(image.GetHandle())
	}
	for _, image := range r.Images {
		grant, err := scope.Delegate(stream.Context(), image.Handle, sdk.CallerID(stream.Context()), 0)
		if err != nil {
			return err
		}
		image.Handle = grant.Handle
	}
	if err := stream.Send(&agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_Completed{Completed: r}}); err != nil {
		return err
	}
	if len(r.Images) > 0 {
		ack, err := stream.Recv()
		if err != nil {
			return err
		}
		if ack.GetImagesReceived() != r.Result.CallId {
			return status.Error(codes.InvalidArgument, "图片接收确认与工具调用不符")
		}
	}
	return nil
}
