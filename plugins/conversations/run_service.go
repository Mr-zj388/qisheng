package conversations

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

type activeRun struct {
	newUserItemID      string
	supportsImageInput bool
	id                 string
	model              *commonv1.ModelRef
	thinkingLevel      string
	isCompaction       bool
	cancel             context.CancelFunc
	stopping           bool // 由会话锁保护，与运行终态的写入互斥。
	done               chan struct{}
	err                error                    // 关闭 done 后读取。
	retry              *commonv1.RetryScheduled // 由会话锁保护，下一次尝试开始输出时清除。
	checkpoints        int                      // 由运行协程维护，跨重试继续计数。
	output             *runOutput               // 当前尝试的输出，由会话锁保护。
	firstSequence      int64
	cursor             eventCursor
	buffer             eventBuffer
}

func (s *service) stopRun(ctx context.Context, current *session, runID string) error {
	current.lockWrite()
	if current.state.GetDeletedAt() != "" {
		current.unlockWrite()
		return errNotFound
	}
	run := current.activeRun
	if run == nil || run.id != runID {
		current.unlockWrite()
		return errRunNotActive
	}
	run.stopping = true
	run.cancel()
	current.unlockWrite()

	select {
	case <-run.done:
		return run.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *service) run(ctx context.Context, current *session, run *activeRun) error {
	ref := run.model
	var preparationErr error
	var policy *modelsv1.RetryPolicy
	var configured *modelsv1.Model
	var providerName string
	if ref == nil {
		model, err := s.models.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
		ref, preparationErr = model.GetModel().GetRef(), err
		policy = model.GetRetryPolicy()
		configured = model.GetModel()
		providerName = model.GetProviderName()
	} else {
		model, err := s.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: ref})
		policy, preparationErr = model.GetRetryPolicy(), err
		configured = model.GetModel()
		providerName = model.GetProviderName()
	}
	var agent *agentsv1.GetDefaultAgentResponse
	if preparationErr == nil {
		run.supportsImageInput = configured.GetCapabilities().GetSupportsImageInput()
		agent, preparationErr = s.agents.GetDefaultAgent(ctx, &agentsv1.GetDefaultAgentRequest{})
	}
	request := &agentsv1.AdvanceRunRequest{
		RunId: run.id, Model: ref, Agent: agent.GetAgent(), ThinkingLevel: run.thinkingLevel, NewUserItemId: run.newUserItemID,
	}
	start := &commonv1.RunEvent{RunId: run.id, Event: &commonv1.RunEvent_RunStarted{RunStarted: &commonv1.RunStarted{
		Model: request.Model, AgentId: request.GetAgent().GetId(), SystemPrompt: request.GetAgent().GetSystemPrompt(),
		ThinkingLevel: request.GetThinkingLevel(), ModelName: configured.GetName(), ProviderName: providerName,
		ContextWindowTokens: configured.GetCapabilities().GetContextWindowTokens(),
	}}}
	startRecord := runRecord("run_started", start)
	current.lockWrite()
	if run.stopping {
		current.unlockWrite()
		return s.finishRun(ctx, current, run, nil, nil, nil)
	}
	var err error
	if preparationErr == nil {
		err = s.appendSystemPromptChange(current, run.id, request.GetAgent())
	}
	if err == nil {
		err = s.append(current, startRecord, false)
	}
	current.unlockWrite()
	if err != nil {
		return err
	}
	if preparationErr != nil {
		return s.finishRun(ctx, current, run, nil, nil, preparationErr)
	}
	return s.runWithRetries(ctx, current, run, request, policy)
}

type attemptResult struct {
	finished *commonv1.RunFinished
	cause    error
}

func (s *service) advanceAttempt(ctx context.Context, current *session, run *activeRun,
	request *agentsv1.AdvanceRunRequest, output *runOutput) (attemptResult, error) {
	// 每次模型调用尝试（成功、失败或取消）结束后立即主动吊销该次签发的全部根句柄，级联作废整棵授权树。
	if s.storage != nil {
		scope := s.storage.NewScope()
		defer scope.RevokeAll()
		attemptReq, failure, cause := s.prepareAttemptImageHandles(ctx, current, run, request, scope)
		if cause != nil {
			return attemptResult{cause: cause}, nil
		}
		if failure != nil {
			return attemptResult{finished: failure}, nil
		}
		request = attemptReq
	}
	streamCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := s.agents.AdvanceRun(streamCtx, request)
	if err != nil {
		return attemptResult{cause: err}, nil
	}
	type received struct {
		event *commonv1.RunEvent
		err   error
	}
	events := make(chan received)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			response, err := stream.Recv()
			select {
			case events <- received{event: response.GetEvent(), err: err}:
			case <-streamCtx.Done():
				return
			}
			if err != nil || response.GetEvent().GetRunFinished() != nil {
				return
			}
		}
	}()
	defer func() {
		cancel()
		<-readerDone
	}()

	// 先结束本次尝试的检查点提交，再由调用方作废条目或写入运行终态。
	checkpoints := s.startRunCheckpoints(ctx, current, run, output)
	defer func() { run.checkpoints = checkpoints.stop() }()
	for {
		select {
		case <-ctx.Done():
			return attemptResult{cause: ctx.Err()}, nil
		case result := <-events:
			if result.err != nil || result.event.GetRunFinished() != nil {
				cause := result.err
				if cause == io.EOF {
					cause = errors.New("智能体未返回运行结束事件")
				}
				return attemptResult{finished: result.event.GetRunFinished(), cause: cause}, nil
			}
			if err := s.applyRunEvent(ctx, current, run, result.event); err != nil {
				return attemptResult{}, err
			}
		}
	}
}

type runOutput struct {
	items []*pendingItem
	dirty bool
}

type pendingItem struct {
	item *commonv1.ConversationItem
	text strings.Builder
}

func (s *service) applyRunEvent(ctx context.Context, current *session, run *activeRun, event *commonv1.RunEvent) error {
	if completed := event.GetItemCompleted(); completed != nil {
		current.mu.Lock()
		conversationID := current.state.GetMetadata().GetId()
		current.mu.Unlock()
		enriched, err := s.enrichItemImageReferences(ctx, conversationID, completed)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if enriched != completed {
			cloned := proto.CloneOf(event)
			cloned.Event = &commonv1.RunEvent_ItemCompleted{ItemCompleted: enriched}
			event = cloned
		}
	}
	current.lockWrite()
	defer current.unlockWrite()
	if ctx.Err() != nil {
		return nil
	}
	output := run.output
	switch {
	case event.GetItemStarted() != nil:
		run.retry = nil
		item := proto.CloneOf(event.GetItemStarted())
		output.items = append(output.items, &pendingItem{item: item})
		output.dirty = output.dirty || len(item.GetProviderData().GetData()) != 0
		current.publishTransient(run, "item_started", event)
	case event.GetItemDelta() != nil:
		delta := event.GetItemDelta()
		for _, item := range output.items {
			if item.item.GetId() == delta.GetItemId() {
				item.text.WriteString(delta.GetText())
				item.text.WriteString(delta.GetThinking())
				if data := item.item.GetProviderData(); data != nil {
					data.Data = append(data.Data, delta.GetProviderDataDelta()...)
				}
				output.dirty = true
				if len(delta.GetProviderDataDelta()) == 0 || delta.GetText() != "" ||
					delta.GetThinking() != "" || delta.GetToolArgumentsDelta() != "" {
					current.publishTransient(run, "item_delta", event)
				}
				break
			}
		}
	case event.GetItemCompleted() != nil:
		if err := s.append(current, runRecord("item_completed", event), false); err != nil {
			return err
		}
		run.retry = nil
	case event.GetItemInvalidated() != nil:
		return s.append(current, runRecord("item_invalidated", event), false)
	case event.GetUsage() != nil:
		return s.append(current, runRecord("usage", event), false)
	}
	return nil
}

func (output *runOutput) removeItem(id string) {
	index := slices.IndexFunc(output.items, func(item *pendingItem) bool {
		return item.item.GetId() == id
	})
	if index >= 0 {
		output.items = slices.Delete(output.items, index, index+1)
		output.dirty = true
	}
}

func (output *runOutput) snapshots() []*commonv1.ConversationItem {
	var items []*commonv1.ConversationItem
	for _, pending := range output.items {
		if item := pending.snapshot(); item != nil {
			items = append(items, item)
		}
	}
	return items
}

func (pending *pendingItem) snapshot() *commonv1.ConversationItem {
	if pending.text.Len() == 0 && len(pending.item.GetProviderData().GetData()) == 0 {
		return nil
	}
	item := proto.CloneOf(pending.item)
	switch {
	case item.GetMessage() != nil:
		item.GetMessage().Content = []*commonv1.MessageContent{textContent(pending.text.String())}
	case item.GetThinking() != nil:
		item.GetThinking().Text += pending.text.String()
	default:
		return nil
	}
	return item
}

func (s *service) finishRun(ctx context.Context, current *session, run *activeRun, partials []*commonv1.ConversationItem,
	finished *commonv1.RunFinished, cause error) error {
	current.lockWrite()
	defer current.unlockWrite()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	reason := commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR
	if run.stopping {
		finished = &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_STOPPED}
		cause = nil
		reason = commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED
	} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		cause = errRunTimeout
	}
	if cause != nil {
		failure := &commonv1.RunError{Code: "INTERNAL_ERROR", Message: "生成回答时发生错误，请稍后再试"}
		if run.isCompaction {
			failure.Message = "压缩上下文时发生错误，请稍后再试"
		}
		if appErr, ok := errs.FromGRPC(cause); ok {
			failure.Code, failure.Message = appErr.Code, appErr.Message
		} else {
			s.logger.ErrorContext(ctx, "运行未能获得模型结果", "run_id", run.id, "error", cause)
		}
		finished = &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_FAILED, Error: failure}
	}
	finished.IsCompaction = run.isCompaction
	for _, item := range partials {
		if reason == commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR {
			// 模型失败的增量只保留可见内容，停止和进程恢复的快照仍可保留专有数据。
			item.ProviderData = nil
		}
		if err := s.append(current, incompleteItem(run.id, item, reason), false); err != nil {
			return err
		}
	}
	if failure := finished.GetError(); failure != nil {
		if err := s.append(current, runRecord("error", &commonv1.RunEvent{RunId: run.id,
			Event: &commonv1.RunEvent_Error{Error: failure}}), false); err != nil {
			return err
		}
	}
	shouldTitle := !run.isCompaction && !current.firstCompleted && current.state.GetTitle() == "" &&
		finished.GetStatus() == commonv1.RunStatus_RUN_STATUS_COMPLETED
	if err := s.append(current, finishedRun(run.id, finished), false); err != nil {
		return err
	}
	current.activeRun = nil
	if question := current.firstQuestion; shouldTitle && question != nil {
		model := current.model
		s.titles.Go(func() { s.generateTitle(current, model, question) })
	}
	return nil
}

func incompleteItem(runID string, item *commonv1.ConversationItem, reason commonv1.IncompleteReason) *conversationsv1.ConversationEvent {
	item.Status = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE
	item.IncompleteReason = reason
	return runRecord("item_completed", &commonv1.RunEvent{RunId: runID,
		Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}})
}

func (s *service) prepareAttemptImageHandles(ctx context.Context, current *session, run *activeRun,
	request *agentsv1.AdvanceRunRequest, scope *storage.Scope) (*agentsv1.AdvanceRunRequest, *commonv1.RunFinished, error) {
	if !run.supportsImageInput {
		return request, nil, nil
	}
	ids := collectReferencedAttachmentIDs(request.GetItems())
	if len(ids) == 0 {
		return request, nil, nil
	}
	current.mu.Lock()
	conversationID := current.state.GetMetadata().GetId()
	current.mu.Unlock()
	records, err := findAttachmentsByIDs(ctx, s.db, conversationID, ids)
	if err != nil {
		return nil, nil, err
	}
	handles := make(map[string]*modelsv1.ImageHandle, len(ids))
	for _, id := range ids {
		rec, ok := records[id]
		if !ok {
			s.logger.WarnContext(ctx, "找不到会话图片附件元数据", "attachment_id", id)
			return nil, invalidAttachmentFinished(), nil
		}
		grant, err := scope.Issue(ctx, rec.ViewHash, "agents", 0)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			s.logger.WarnContext(ctx, "签发会话图片只读句柄失败", "attachment_id", id, "status", status.Code(err))
			return nil, invalidAttachmentFinished(), nil
		}
		handles[id] = &modelsv1.ImageHandle{
			Handle:    grant.Handle,
			MimeType:  rec.ViewMIME,
			SizeBytes: grant.SizeBytes,
		}
	}
	cloned := proto.CloneOf(request)
	cloned.ImageHandles = handles
	return cloned, nil, nil
}

func invalidAttachmentFinished() *commonv1.RunFinished {
	return &commonv1.RunFinished{
		Status: commonv1.RunStatus_RUN_STATUS_FAILED,
		Error:  &commonv1.RunError{Code: "MODEL_ATTACHMENT_INVALID", Message: "图片附件无效或已失效，请重新上传"},
	}
}

func finishedRun(runID string, finished *commonv1.RunFinished) *conversationsv1.ConversationEvent {
	return runRecord("run_finished", &commonv1.RunEvent{RunId: runID,
		Event: &commonv1.RunEvent_RunFinished{RunFinished: finished}})
}
