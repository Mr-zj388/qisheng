package conversations

import (
	"context"
	"errors"
	"io"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/google/uuid"
)

func (s *service) markUnknown(c *session, id string, startup bool) error {
	f := newToolRun()
	if err := s.readBranch(s.ctx, c, f.apply); err != nil {
		return err
	}
	for _, key := range f.order {
		p := f.pending[key]
		if p == nil || p.dispatched == 0 || p.dispatched == toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_READ_ONLY || p.unknown || p.approval != nil {
			continue
		}
		event := &cv.ConversationEvent{RunId: id, Type: "tool_result_unknown", Content: &cv.ConversationEvent_ToolResultUnknown{ToolResultUnknown: &cv.ToolResultUnknown{CallId: key}}}
		appendEvent := s.append
		if startup {
			appendEvent = s.appendJournal
		}
		if err := appendEvent(c, event, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) advanceTools(ctx context.Context, c *session, run *activeRun, req *agentsv1.AdvanceRunRequest) (bool, error) {
	f := newToolRun()
	c.mu.Lock()
	err := s.readBranch(ctx, c, f.apply)
	automation := c.state.Metadata.Type == cv.ConversationType_CONVERSATION_TYPE_AUTOMATION
	c.mu.Unlock()
	if err != nil {
		return true, s.finishRun(ctx, c, run, nil, nil, err)
	}
	req.NewUserItemId = ""
	req.RepeatedToolName, req.ConsecutiveCalls = f.repeated, f.count
	batch := &agentsv1.ToolBatch{RunId: run.id, Context: &toolsv1.ApprovalContext{Mode: run.mode, KnownUrls: knownurl.Extract(nil, f.entries)}}
	var waiting bool
	for _, id := range f.order {
		if p := f.pending[id]; p != nil && p.approval != nil {
			// 未决审批也可能来自工具漂移或重定向，单靠重新评估原参数无法还原它。
			// 保留原审批 ID，待全部待审批项决出后再派发。
			waiting = true
			break
		}
	}
	if !waiting {
		for _, id := range f.order {
			p := f.pending[id]
			if p == nil {
				continue
			}
			if p.unknown {
				return true, s.finishRun(ctx, c, run, nil, &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_INTERRUPTED}, nil)
			}
			if p.skip != "" {
				err := s.storeResult(c, run.id, &toolsv1.CallToolResponse{Result: &commonv1.ToolResultItem{CallId: id, IsError: true, Content: []*commonv1.MessageContent{textContent(p.skip)}}})
				if err != nil {
					return true, err
				}
				continue
			}
			batch.Calls = append(batch.Calls, p.call)
		}
	}
	if !waiting && len(batch.Calls) > 0 {
		waiting, err = s.runTools(ctx, c, batch)
		if err != nil {
			// 传输中断不等同于工具返回错误。保留未闭环调用，恢复时逐个判定。
			if ctx.Err() == nil {
				s.logger.WarnContext(ctx, "工具步进中断", "run_id", run.id, "error", err)
			}
			return true, s.finishRun(ctx, c, run, nil, &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_INTERRUPTED}, nil)
		}
	}
	var pause commonv1.RunStatus
	switch {
	case waiting:
		pause = commonv1.RunStatus_RUN_STATUS_WAITING_APPROVAL
	case run.steps >= run.maxSteps:
		if automation {
			return true, s.finishRun(ctx, c, run, nil, &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_STOPPED, Error: &commonv1.RunError{Code: "RUN_STEP_LIMIT", Message: "已达到运行步数上限"}}, nil)
		}
		pause = commonv1.RunStatus_RUN_STATUS_WAITING_CONTINUATION
	default:
		return false, nil
	}
	c.lockWrite()
	if ctx.Err() != nil {
		c.unlockWrite()
		return true, s.finishRun(ctx, c, run, nil, nil, ctx.Err())
	}
	defer c.unlockWrite()
	err = s.append(c, &cv.ConversationEvent{RunId: run.id, Type: "run_paused", Content: &cv.ConversationEvent_RunPaused{RunPaused: &cv.RunPaused{Status: pause}}}, false)
	c.activeRun = nil
	return true, err
}

func (s *service) runTools(ctx context.Context, c *session, batch *agentsv1.ToolBatch) (bool, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := s.agents.AdvanceTools(ctx)
	if err != nil {
		return false, err
	}
	if err := stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_Start{Start: batch}}); err != nil {
		return false, err
	}
	waiting := false
	remaining := len(batch.Calls)
	for {
		event, err := stream.Recv()
		if err == io.EOF {
			if remaining != 0 && !waiting {
				return false, errors.New("工具步进提前结束")
			}
			return waiting, nil
		}
		if err != nil {
			return false, err
		}
		if r := event.GetCompleted(); r != nil {
			if err := s.storeResult(c, batch.RunId, r); err != nil {
				return false, err
			}
			if len(r.Images) > 0 {
				if err := stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_ImagesReceived{ImagesReceived: r.Result.CallId}}); err != nil {
					return false, err
				}
			}
			remaining--
			continue
		}
		var record *cv.ConversationEvent
		switch {
		case event.GetApprovalRequired() != nil:
			e := event.GetApprovalRequired()
			id, err := uuid.NewV7()
			if err != nil {
				return false, err
			}
			record = runRecord("approval_requested", &commonv1.RunEvent{RunId: batch.RunId, Event: &commonv1.RunEvent_ApprovalRequested{ApprovalRequested: &commonv1.ApprovalRequested{CallId: e.CallId, ApprovalId: id.String()}}})
			record.Evaluation = e
			waiting = true
		case event.GetDispatch() != nil:
			e := event.GetDispatch()
			record = &cv.ConversationEvent{Type: "tool_dispatched", RunId: batch.RunId, Content: &cv.ConversationEvent_ToolDispatched{ToolDispatched: &cv.ToolDispatched{CallId: e.CallId, RiskLevel: e.RiskLevel}}}
		default:
			return false, errors.New("无法识别工具步进事件")
		}
		c.lockWrite()
		err = ctx.Err()
		if err == nil {
			err = s.append(c, record, false)
		}
		c.unlockWrite()
		if err != nil {
			return false, err
		}
		if dispatch := record.GetToolDispatched(); dispatch != nil {
			if err := stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_DispatchAck{DispatchAck: dispatch.CallId}}); err != nil {
				return false, err
			}
		}
	}
}

func (s *service) storeResult(c *session, runID string, response *toolsv1.CallToolResponse) error {
	// 会话附件入库由 #153 接入。不能把短期句柄或未经保存的图片引用写入历史。
	if len(response.Images) > 0 {
		scope := s.storage.NewScope()
		for _, image := range response.Images {
			scope.Track(image.GetHandle())
		}
		scope.RevokeAll()
		for i, part := range response.Result.Content {
			if part.GetImage() != nil {
				response.Result.Content[i] = textContent("[工具返回图片，当前未保存]")
			}
		}
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	item := &commonv1.ConversationItem{Id: id.String(), Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED, Content: &commonv1.ConversationItem_ToolResult{ToolResult: response.Result}}
	record := runRecord("item_completed", &commonv1.RunEvent{RunId: runID, Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}})
	record.Spill = response.Spill
	c.lockWrite()
	defer c.unlockWrite()
	return s.append(c, record, false)
}

// 手动压缩和旧的继续操作都会另起运行。工具尚未闭环时须先恢复原运行。
func (s *service) requireSettledTools(ctx context.Context, c *session) error {
	f := newToolRun()
	if err := s.readBranch(ctx, c, f.apply); err != nil {
		return err
	}
	if len(f.pending) != 0 {
		return errToolRecoveryRequired
	}
	return nil
}
