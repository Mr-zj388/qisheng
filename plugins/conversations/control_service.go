package conversations

import (
	"context"
	"net/http"
	"net/url"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
)

var errControlInvalid = errs.New("VALIDATION_FAILED", http.StatusUnprocessableEntity, codes.InvalidArgument, "请检查审批模式、审批或恢复选项")

func (s *service) setApprovalMode(c *session, req *cv.SetApprovalModeRequest) error {
	c.lockWrite()
	defer c.unlockWrite()
	if c.state.DeletedAt != "" {
		return errNotFound
	}
	if c.viewRevision != req.ViewRevision {
		return errViewChanged
	}
	return s.append(c, &cv.ConversationEvent{Type: "approval_mode_changed", Content: &cv.ConversationEvent_ApprovalModeChanged{ApprovalModeChanged: &cv.ApprovalModeChanged{Mode: req.GetMode()}}}, false)
}

func (s *service) controlRun(ctx context.Context, c *session, runID string, req interface{ GetViewRevision() string }) error {
	c.lockWrite()
	defer c.unlockWrite()
	if c.state.DeletedAt != "" {
		return errNotFound
	}
	if req.GetViewRevision() != c.viewRevision {
		return errViewChanged
	}
	if c.activeRun != nil {
		return errRunActive
	}
	if c.selectedBranch().damaged {
		return errBranchDamaged
	}
	f := newToolRun()
	if err := s.readBranch(ctx, c, f.apply); err != nil {
		return err
	}
	if f.id != runID || f.started == nil || f.maxSteps == 0 || f.started.IsCompaction {
		return errRunNotActive
	}
	var additional int32
	switch request := req.(type) {
	case *cv.DecideApprovalsRequest:
		if f.status != commonv1.RunStatus_RUN_STATUS_WAITING_APPROVAL {
			return errRunNotActive
		}
		ready, err := s.decide(ctx, c, f, request.Decisions)
		if err != nil || !ready {
			return err
		}
	case *cv.ExtendRunRequest:
		if f.status != commonv1.RunStatus_RUN_STATUS_WAITING_CONTINUATION {
			return errRunNotActive
		}
		additional = f.started.MaxSteps
	case *cv.ResumeRunRequest:
		if !canContinue(f.status) || len(f.order) == 0 || c.state.Metadata.Type == cv.ConversationType_CONVERSATION_TYPE_AUTOMATION {
			return errRunNotActive
		}
		choices := make(map[string]bool)
		for _, d := range request.Choices {
			p := f.pending[d.GetCallId()]
			if p == nil || !p.unknown || choices[d.CallId] || d.Action != cv.RecoveryAction_RECOVERY_ACTION_RETRY && d.Action != cv.RecoveryAction_RECOVERY_ACTION_SKIP {
				return errControlInvalid
			}
			choices[d.CallId] = true
		}
		for id, p := range f.pending {
			if p.unknown && !choices[id] {
				return errControlInvalid
			}
		}
		for _, d := range request.Choices {
			if err := s.append(c, &cv.ConversationEvent{Type: "tool_recovery_decided", RunId: f.id, Content: &cv.ConversationEvent_ToolRecoveryDecided{ToolRecoveryDecided: d}}, false); err != nil {
				return err
			}
		}
	default:
		return errControlInvalid
	}
	return s.resume(ctx, c, f, additional)
}

// 调用方持有会话写锁，复用原运行快照，不再请求上一次的模型输出。
func (s *service) resume(ctx context.Context, c *session, f *toolRun, additional int32) error {
	if err := s.append(c, &cv.ConversationEvent{Type: "run_resumed", RunId: f.id, Content: &cv.ConversationEvent_RunResumed{RunResumed: &cv.RunResumed{AdditionalSteps: additional}}}, false); err != nil {
		return err
	}
	start := f.started
	run := &activeRun{id: f.id, model: start.Model, thinkingLevel: start.ThinkingLevel, mode: start.ApprovalMode, maxSteps: f.maxSteps + additional, steps: f.steps, output: &runOutput{}}
	s.launchRun(ctx, c, run, func(ctx context.Context, c *session, run *activeRun) error {
		request := &agentsv1.AdvanceRunRequest{RunId: run.id, StartedAt: f.at, Model: run.model, ThinkingLevel: run.thinkingLevel, Agent: &agentsv1.Agent{Id: start.AgentId, SystemPrompt: start.SystemPrompt}}
		done, err := s.advanceTools(ctx, c, run, request)
		if done || err != nil {
			return err
		}
		model, err := s.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: run.model})
		if err != nil {
			return s.finishRun(ctx, c, run, nil, nil, err)
		}
		return s.runWithRetries(ctx, c, run, request, model.GetRetryPolicy())
	})
	return nil
}

func (s *service) decide(ctx context.Context, c *session, f *toolRun, choices []*cv.ApprovalChoice) (bool, error) {
	pending := make(map[string]*pendingTool)
	for _, p := range f.pending {
		if p.approval != nil {
			pending[p.approval.ApprovalId] = p
		}
	}
	if len(choices) == 0 && len(pending) != 0 {
		return false, errControlInvalid
	}
	type decision struct {
		event *cv.ApprovalDecided
		rule  *toolsv1.CreateApprovalRuleRequest
	}
	var decisions []decision
	for _, choice := range choices {
		p := pending[choice.GetApprovalId()]
		if p == nil {
			return false, errRunNotActive
		}
		delete(pending, choice.ApprovalId)
		if choice.Approved == nil || !choice.GetApproved() && choice.Scope != 0 {
			return false, errControlInvalid
		}
		d := decision{event: &cv.ApprovalDecided{ApprovalId: choice.ApprovalId, CallId: p.call.CallId, Approved: choice.GetApproved(), Scope: choice.Scope}}
		if choice.Scope != 0 {
			e := p.approval.Evaluation
			rule := &toolsv1.CreateApprovalRuleRequest{Scope: choice.Scope, ToolSource: e.GetToolSource()}
			switch choice.Scope {
			case toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_DOMAIN:
				origin, err := url.Parse(e.GetDestinationOrigin())
				if err != nil || origin.Hostname() == "" {
					return false, errControlInvalid
				}
				rule.Target = origin.Hostname()
			case toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_TOOL:
				rule.Target = p.call.Name
			case toolsv1.ApprovalRuleScope_APPROVAL_RULE_SCOPE_MCP_SERVER:
				rule.Target = e.GetMcpServerId()
				if rule.Target == "" {
					return false, errControlInvalid
				}
			default:
				return false, errControlInvalid
			}
			d.rule = rule
		}
		decisions = append(decisions, d)
	}
	for _, d := range decisions {
		if d.rule != nil {
			if _, err := s.rules.CreateApprovalRule(ctx, d.rule); err != nil {
				return false, err
			}
		}
		if err := s.append(c, &cv.ConversationEvent{Type: "approval_decided", RunId: f.id, Content: &cv.ConversationEvent_ApprovalDecided{ApprovalDecided: d.event}}, false); err != nil {
			return false, err
		}
	}
	return len(pending) == 0, nil
}

func (s *service) resumeAutomation(ctx context.Context, c *session) error {
	f := newToolRun()
	if err := s.readBranch(ctx, c, f.apply); err != nil {
		return err
	}
	if f.started.GetMaxSteps() == 0 || len(f.order) == 0 || f.status != commonv1.RunStatus_RUN_STATUS_INTERRUPTED {
		return nil
	}
	for _, id := range f.order {
		if p := f.pending[id]; p != nil && p.unknown {
			skip := &cv.ToolRecoveryDecided{CallId: id, Action: cv.RecoveryAction_RECOVERY_ACTION_SKIP}
			if err := s.append(c, &cv.ConversationEvent{Type: "tool_recovery_decided", RunId: f.id, Content: &cv.ConversationEvent_ToolRecoveryDecided{ToolRecoveryDecided: skip}}, false); err != nil {
				return err
			}
		}
	}
	return s.resume(ctx, c, f, 0)
}
