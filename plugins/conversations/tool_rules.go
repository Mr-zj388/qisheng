package conversations

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/protobuf/proto"
)

type pendingTool struct {
	call       *toolsv1.ToolCall
	approval   *cv.PendingApproval
	dispatched toolsv1.ToolRiskLevel
	unknown    bool
	skip       string
}

// 仅从当前分支日志投影。压缩事件只改变模型输入，不改变可信 URL 来源或批准记录。
type toolRun struct {
	at              string
	arguments       string
	id              string
	started         *commonv1.RunStarted
	status          commonv1.RunStatus
	steps, maxSteps int32
	repeated        string
	count           int32
	order           []string
	pending         map[string]*pendingTool
	activities      map[string]*cv.ToolActivity
	entries         []knownurl.Entry
}

func newToolRun() *toolRun { return &toolRun{activities: make(map[string]*cv.ToolActivity)} }

func (f *toolRun) apply(record *cv.ConversationEvent) {
	r := record.GetRun()
	// 手动压缩另有运行 ID，不能覆盖原回答的恢复位置、步数或未闭环调用。
	if r.GetRunStarted().GetIsCompaction() {
		return
	}
	item := r.GetItemCompleted()
	result := item.GetToolResult()
	var source knownurl.Source
	var parts []*commonv1.MessageContent
	if q := record.GetQuestion().GetItem(); q != nil && q.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED {
		source, parts = knownurl.User, q.GetMessage().GetContent()
	} else if result != nil && !result.IsError && item.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED {
		source, parts = knownurl.ToolResult, result.Content
	}
	for _, part := range parts {
		if text := part.GetText().GetText(); text != "" {
			f.entries = append(f.entries, knownurl.Entry{Source: source, Text: text, Completed: true, Committed: true})
		}
	}
	if record.GetQuestion() != nil || record.GetRegeneration() != nil || r.GetRunStarted() != nil {
		*f = toolRun{id: record.RunId, at: record.At, started: r.GetRunStarted(), maxSteps: r.GetRunStarted().GetMaxSteps(), pending: make(map[string]*pendingTool), activities: f.activities, entries: f.entries}
	}
	if record.RunId != f.id || f.id == "" {
		return
	}
	if status := runStatus(record); status != 0 {
		f.status = status
	}
	switch {
	// 带工具的模型步在派发前已记入日志。最终回答直接以成功终态计步，不再走挂起判断。
	case r.GetRunFinished().GetStatus() == commonv1.RunStatus_RUN_STATUS_COMPLETED && !r.GetRunFinished().IsCompaction:
		f.steps++
	case record.GetToolStepStarted() != nil:
		f.steps = record.GetToolStepStarted().Step
	case record.GetRunResumed() != nil:
		f.maxSteps += record.GetRunResumed().AdditionalSteps
	case item.GetToolCall() != nil && item.GetStatus() == commonv1.ItemStatus_ITEM_STATUS_COMPLETED:
		call := item.GetToolCall()
		// 比较规范化 JSON，保留原始数字精度。实际派发和回放始终使用原文。
		args := call.RawArguments
		if call.Arguments != nil {
			decoder := json.NewDecoder(strings.NewReader(args))
			decoder.UseNumber()
			var value any
			if decoder.Decode(&value) == nil {
				if canonical, err := json.Marshal(value); err == nil {
					args = string(canonical)
				}
			}
		}
		if call.Name != f.repeated || args != f.arguments {
			f.repeated, f.arguments, f.count = call.Name, args, 0
		}
		f.count++
		f.order = append(f.order, call.CallId)
		f.pending[call.CallId] = &pendingTool{call: &toolsv1.ToolCall{CallId: call.CallId, Name: call.Name, RawArguments: call.RawArguments}}
		f.activities[call.CallId] = &cv.ToolActivity{RunId: f.id}
	case result != nil:
		delete(f.pending, result.CallId)
		if a := f.activities[result.CallId]; a != nil {
			a.CompletedAt = record.At
			a.Spill = record.Spill
		}
	case record.GetToolDispatched() != nil:
		d := record.GetToolDispatched()
		if p := f.pending[d.CallId]; p != nil {
			p.dispatched = d.RiskLevel
			f.activities[d.CallId].DispatchedAt = record.At
		}
	case r.GetApprovalRequested() != nil:
		a := r.GetApprovalRequested()
		if p := f.pending[a.CallId]; p != nil {
			p.unknown = false
			p.approval = &cv.PendingApproval{ApprovalId: a.ApprovalId, Evaluation: record.Evaluation}
			// 复核或重定向要求审批，已收到明确的未完成响应。
			p.dispatched = 0
		}
	case record.GetApprovalDecided() != nil:
		d := record.GetApprovalDecided()
		if p := f.pending[d.CallId]; p != nil && p.approval.GetApprovalId() == d.ApprovalId {
			if d.Approved {
				p.call.ApprovedFingerprints = append(p.call.ApprovedFingerprints, p.approval.GetEvaluation().GetApprovalFingerprint())
			} else {
				p.skip = "用户拒绝了这次工具调用，请换一种方法。"
			}
			p.approval = nil
		}
	case record.GetToolResultUnknown() != nil:
		if p := f.pending[record.GetToolResultUnknown().CallId]; p != nil {
			// 旧日志可能在未决审批后仍继续派发。进入结果未知态时清除未决审批，避免同一调用同时待审批和待恢复。
			p.approval = nil
			p.unknown = true
		}
	case record.GetToolRecoveryDecided() != nil:
		d := record.GetToolRecoveryDecided()
		if p := f.pending[d.CallId]; p != nil {
			p.unknown = false
			p.dispatched = 0
			p.call.ApprovedFingerprints = nil
			if d.Action == cv.RecoveryAction_RECOVERY_ACTION_SKIP {
				p.skip = "上次调用的结果未知，用户选择跳过。请先核实外部状态或询问用户，勿盲目重试。"
			}
		}
	case canContinue(r.GetRunFinished().GetStatus()):
		for _, p := range f.pending {
			if p.dispatched != 0 {
				p.call.ApprovedFingerprints = nil
			}
		}
	}
}

func (f *toolRun) describe(d *cv.GetConversationResponse) {
	d.RunStatus, d.Steps, d.MaxSteps = f.status, f.steps, f.maxSteps
	d.RunApprovalMode = f.started.GetApprovalMode()
	d.ToolActivities = f.activities
	if f.status == commonv1.RunStatus_RUN_STATUS_WAITING_APPROVAL || f.status == commonv1.RunStatus_RUN_STATUS_WAITING_CONTINUATION {
		d.ActiveRunId = f.id
	}
	for _, id := range f.order {
		p := f.pending[id]
		if p == nil {
			continue
		}
		if p.unknown {
			d.UnknownCalls = append(d.UnknownCalls, id)
		}
		if p.approval != nil {
			a := proto.CloneOf(p.approval)
			if a.Evaluation != nil {
				a.Evaluation.ApprovalFingerprint = ""
			}
			d.PendingApprovals = append(d.PendingApprovals, a)
		}
	}
}

func (s *service) approvalMode(ctx context.Context, mode commonv1.ApprovalMode, agent *agentsv1.Agent) (commonv1.ApprovalMode, error) {
	if mode != 0 {
		return mode, nil
	}
	if agent.GetApprovalMode() != 0 {
		return agent.GetApprovalMode(), nil
	}
	result, err := s.tools.GetDefaultApprovalMode(ctx, &toolsv1.GetDefaultApprovalModeRequest{})
	return result.GetMode(), err
}
