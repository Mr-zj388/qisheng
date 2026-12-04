package conversations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

const (
	logTimeFormat      = "2006-01-02T15:04:05.000Z"
	subscriberCapacity = 128
)

type service struct {
	ctx        context.Context
	runTimeout time.Duration
	root       string
	db         *sqlite.DB
	logger     *slog.Logger
	agents     agentsv1.AgentServiceClient
	models     modelsv1.ModelServiceClient

	mu          sync.RWMutex
	sessions    map[string]*session
	runs        sync.WaitGroup
	indexWrites sync.WaitGroup
}

type session struct {
	mu              sync.Mutex
	path            string
	state           *conversationsv1.Conversation
	sequence        int64
	activeRunID     string
	systemPrompt    *string
	writeFailed     bool
	pendingIndex    map[string]commonv1.RunStatus
	indexedSequence int64
	indexing        bool
	subscribers     map[chan sessionEvent]struct{}
}

type sessionEvent struct {
	id     string
	record *conversationsv1.ConversationEvent
}

func (s *service) loadSessions(ctx context.Context) error {
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return fmt.Errorf("创建会话日志目录: %w", err)
	}
	indexed, err := indexSequences(ctx, s.db)
	if err != nil {
		return err
	}
	return filepath.WalkDir(s.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("遍历会话日志目录: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() || filepath.Ext(path) != ".jsonl" {
			return nil
		}
		current := &session{path: path, state: &conversationsv1.Conversation{}}
		err = s.readSession(current, func(record *conversationsv1.ConversationEvent) {
			current.apply(record)
		})
		if err != nil {
			s.logger.WarnContext(ctx, "跳过无法读取的会话日志", "file", filepath.Base(path), "error", err)
			return nil
		}
		id := current.state.GetMetadata().GetId()
		if s.sessions[id] != nil || filepath.Base(path) != id+".jsonl" {
			s.logger.WarnContext(ctx, "跳过会话 ID 与文件不匹配的日志", "file", filepath.Base(path))
			return nil
		}
		if indexed[id] != current.sequence {
			if err := updateIndex(ctx, s.db, current.state, current.sequence, current.pendingIndex); err != nil {
				return err
			}
		}
		current.pendingIndex = nil
		current.indexedSequence = current.sequence
		s.sessions[id] = current
		return nil
	})
}

func (s *service) createConversation(ctx context.Context) (*conversationsv1.Conversation, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成会话 ID: %w", err)
	}
	metadata := &conversationsv1.ConversationMetadata{
		Id: id.String(), Type: conversationsv1.ConversationType_CONVERSATION_TYPE_GENERAL,
		ProjectId: new(""), ProjectDirectory: new(""),
	}
	dir := filepath.Join(s.root, time.Now().UTC().Format("2006/01/02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建会话日期目录: %w", err)
	}
	current := &session{path: filepath.Join(dir, id.String()+".jsonl"), state: &conversationsv1.Conversation{}}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.append(current, &conversationsv1.ConversationEvent{
		Type: "metadata", Content: &conversationsv1.ConversationEvent_Metadata{Metadata: metadata},
	}, true); err != nil {
		return nil, err
	}
	// 创建接口返回前让新会话在列表可见。后续日志更新交给索引任务。
	if err := updateIndex(s.ctx, s.db, current.state, current.sequence, current.pendingIndex); err != nil {
		s.logger.ErrorContext(ctx, "新会话已写入日志，索引更新失败", "conversation_id", id.String(), "error", err)
	} else {
		current.indexedSequence = current.sequence
		current.pendingIndex = nil
	}
	result := proto.CloneOf(current.state)
	s.mu.Lock()
	s.sessions[id.String()] = current
	s.mu.Unlock()
	return result, nil
}

func (s *service) findSession(id string) (*session, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current := s.sessions[id]
	if current == nil {
		return nil, errNotFound
	}
	return current, nil
}

func (s *service) readSession(current *session, visit func(*conversationsv1.ConversationEvent)) error {
	return readJournal(current.path, func(line int) {
		s.logger.Warn("跳过无法解析的会话日志行", "file", filepath.Base(current.path), "line", line)
	}, visit)
}

func (s *service) getConversation(current *session) (*conversationsv1.GetConversationResponse, error) {
	current.mu.Lock()
	defer current.mu.Unlock()
	result := &conversationsv1.GetConversationResponse{
		Conversation: proto.CloneOf(current.state), ActiveRunId: current.activeRunID, LastSequence: current.sequence,
	}
	err := s.readSession(current, func(record *conversationsv1.ConversationEvent) {
		switch {
		case record.GetQuestion() != nil:
			result.Items = append(result.Items, record.GetQuestion().GetItem())
			result.LastRun = nil
		case record.GetRun().GetItemCompleted() != nil:
			item := record.GetRun().GetItemCompleted()
			item.ProviderData = nil
			result.Items = append(result.Items, item)
		case record.GetRun().GetRunFinished() != nil:
			result.LastRun = record.GetRun().GetRunFinished()
		}
	})
	return result, err
}

func (s *service) ask(ctx context.Context, current *session, text string) (string, error) {
	current.mu.Lock()
	defer current.mu.Unlock()
	if current.activeRunID != "" {
		return "", errRunActive
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	runID, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("生成运行 ID: %w", err)
	}
	itemID, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("生成提问条目 ID: %w", err)
	}
	question := &conversationsv1.Question{
		Type: conversationsv1.QuestionType_QUESTION_TYPE_NORMAL, Requester: sdk.Requester(ctx),
		Item: &commonv1.ConversationItem{
			Id: itemID.String(), Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
			Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
				Role:    commonv1.MessageRole_MESSAGE_ROLE_USER,
				Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}},
			}},
		},
	}
	if err := s.append(current, &conversationsv1.ConversationEvent{
		Type: "question", RunId: runID.String(), Content: &conversationsv1.ConversationEvent_Question{Question: question},
	}, false); err != nil {
		return "", err
	}
	current.activeRunID = runID.String()
	// 保留请求者与追踪信息。HTTP 断开不影响运行截止时间。
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.runTimeout)
	stop := context.AfterFunc(s.ctx, cancel)
	s.runs.Go(func() {
		defer cancel()
		defer stop()
		if err := s.run(runCtx, current, runID.String()); err != nil && s.ctx.Err() == nil {
			s.logger.ErrorContext(runCtx, "推进会话运行失败", "run_id", runID.String(), "error", err)
		}
	})
	return runID.String(), nil
}

func (s *service) run(ctx context.Context, current *session, runID string) error {
	defer func() {
		current.mu.Lock()
		if current.activeRunID == runID {
			current.activeRunID = ""
		}
		current.mu.Unlock()
	}()
	model, preparationErr := s.models.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
	var agent *agentsv1.GetDefaultAgentResponse
	if preparationErr == nil {
		agent, preparationErr = s.agents.GetDefaultAgent(ctx, &agentsv1.GetDefaultAgentRequest{})
	}
	request := &agentsv1.AdvanceRunRequest{RunId: runID, Model: model.GetModel().GetRef(), Agent: agent.GetAgent()}
	start := &commonv1.RunEvent{RunId: runID, Event: &commonv1.RunEvent_RunStarted{RunStarted: &commonv1.RunStarted{
		Model: request.Model, AgentId: request.GetAgent().GetId(), SystemPrompt: request.GetAgent().GetSystemPrompt(),
	}}}
	startRecord := runRecord("run_started", start)
	current.mu.Lock()
	var err error
	if preparationErr == nil {
		err = s.appendSystemPromptChange(current, runID, request.GetAgent())
	}
	if err == nil {
		err = s.append(current, startRecord, false)
	}
	if err == nil && preparationErr == nil {
		if start.GetRunStarted().GetAgentId() != "" {
			// 使用已落盘事件推导出的系统提示词。
			request.Agent.SystemPrompt = *current.systemPrompt
		}
		preparationErr = s.readSession(current, func(record *conversationsv1.ConversationEvent) {
			if item := record.GetQuestion().GetItem(); item != nil {
				request.Items = append(request.Items, item)
			}
			if item := record.GetRun().GetItemCompleted(); item != nil &&
				item.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR {
				request.Items = append(request.Items, item)
			}
		})
	}
	current.mu.Unlock()
	if err != nil {
		return err
	}
	if preparationErr != nil {
		return s.finishRun(ctx, current, runID, nil, preparationErr)
	}
	return s.advanceRun(ctx, current, request, startRecord)
}

func (s *service) advanceRun(ctx context.Context, current *session, request *agentsv1.AdvanceRunRequest, start *conversationsv1.ConversationEvent) error {
	stream, err := s.agents.AdvanceRun(ctx, request)
	if err != nil {
		return s.finishRun(ctx, current, request.GetRunId(), nil, err)
	}
	var chunk int64
	var partial *commonv1.ConversationItem
	var text strings.Builder
	for {
		response, err := stream.Recv()
		if err != nil {
			if err == io.EOF {
				err = errors.New("智能体未返回运行结束事件")
			}
			return s.finishWithPartial(ctx, current, request.GetRunId(), partial, text.String(), nil, err)
		}
		event := response.GetEvent()
		switch {
		case event.GetItemStarted() != nil:
			partial = proto.CloneOf(event.GetItemStarted())
			chunk++
			current.broadcastTransient(start, chunk, "item_started", event)
		case event.GetItemDelta() != nil:
			text.WriteString(event.GetItemDelta().GetText())
			chunk++
			current.broadcastTransient(start, chunk, "item_delta", event)
		case event.GetItemCompleted() != nil:
			partial = nil
			text.Reset()
			if err := s.appendRunEvent(current, "item_completed", event); err != nil {
				return err
			}
		case event.GetUsage() != nil:
			if err := s.appendRunEvent(current, "usage", event); err != nil {
				return err
			}
		case event.GetRunFinished() != nil:
			return s.finishWithPartial(ctx, current, request.GetRunId(), partial, text.String(), event.GetRunFinished(), nil)
		}
	}
}

func (s *service) finishWithPartial(ctx context.Context, current *session, runID string, item *commonv1.ConversationItem,
	text string, finished *commonv1.RunFinished, cause error) error {
	if item != nil && text != "" && s.ctx.Err() == nil {
		item.Status = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE
		item.IncompleteReason = commonv1.IncompleteReason_INCOMPLETE_REASON_MODEL_ERROR
		item.GetMessage().Content = []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}}
		if err := s.appendRunEvent(current, "item_completed", &commonv1.RunEvent{RunId: runID,
			Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item}}); err != nil {
			return err
		}
	}
	return s.finishRun(ctx, current, runID, finished, cause)
}

func (s *service) finishRun(ctx context.Context, current *session, runID string, finished *commonv1.RunFinished, cause error) error {
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		cause = errRunTimeout
	}
	if cause != nil {
		failure := &commonv1.RunError{Code: "INTERNAL_ERROR", Message: "生成回答时发生错误，请稍后再试"}
		if appErr, ok := errs.FromGRPC(cause); ok {
			failure.Code, failure.Message = appErr.Code, appErr.Message
		} else {
			s.logger.ErrorContext(ctx, "运行未能获得模型结果", "run_id", runID, "error", cause)
		}
		finished = &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_FAILED, Error: failure}
	}
	current.mu.Lock()
	defer current.mu.Unlock()
	if failure := finished.GetError(); failure != nil {
		if err := s.append(current, runRecord("error", &commonv1.RunEvent{RunId: runID,
			Event: &commonv1.RunEvent_Error{Error: failure}}), false); err != nil {
			return err
		}
	}
	err := s.append(current, runRecord("run_finished", &commonv1.RunEvent{RunId: runID,
		Event: &commonv1.RunEvent_RunFinished{RunFinished: finished}}), false)
	current.activeRunID = ""
	return err
}

func runRecord(kind string, event *commonv1.RunEvent) *conversationsv1.ConversationEvent {
	return &conversationsv1.ConversationEvent{
		Type: kind, RunId: event.GetRunId(), Content: &conversationsv1.ConversationEvent_Run{Run: event},
	}
}

func (s *service) appendRunEvent(current *session, kind string, event *commonv1.RunEvent) error {
	current.mu.Lock()
	defer current.mu.Unlock()
	return s.append(current, runRecord(kind, event), false)
}

func (s *service) append(current *session, record *conversationsv1.ConversationEvent, create bool) error {
	if current.writeFailed {
		return errStorage
	}
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("生成会话事件 ID: %w", err)
	}
	record.Version = logVersion
	record.At = time.Now().UTC().Format(logTimeFormat)
	record.Sequence = current.sequence + 1
	record.Id = id.String()
	record.ParentId = current.state.GetBranchLeafEventId()
	if err := appendRecord(current.path, record, create); err != nil {
		current.writeFailed = true
		if current.activeRunID != "" {
			// 追加失败的记录没有持久序号。只通知订阅者该运行无法保存。
			current.broadcast(sessionEvent{record: runRecord("run_storage_failed", &commonv1.RunEvent{
				RunId: current.activeRunID, Event: &commonv1.RunEvent_Error{Error: &commonv1.RunError{
					Code: errStorage.Code, Message: errStorage.Message,
				}},
			})})
		}
		return err
	}
	current.apply(record)
	if !create && !current.indexing {
		current.indexing = true
		conversationID := current.state.GetMetadata().GetId()
		s.indexWrites.Go(func() {
			if err := s.flushIndex(current); err != nil {
				s.logger.Error("会话已写入日志，索引更新失败", "conversation_id", conversationID, "error", err)
			}
		})
	}
	current.broadcast(sessionEvent{id: strconv.FormatInt(record.GetSequence(), 10), record: record})
	return nil
}

func (c *session) apply(record *conversationsv1.ConversationEvent) {
	c.sequence = record.GetSequence()
	c.state.UpdatedAt = record.GetAt()
	c.state.BranchLeafEventId = record.GetId()
	c.applySystemPrompt(record)
	if metadata := record.GetMetadata(); metadata != nil {
		c.state.Metadata = metadata
		c.state.CreatedAt = record.GetAt()
	}
	if record.GetTitleSet() != nil {
		c.state.Title = record.GetTitleSet().GetTitle()
	}
	var status commonv1.RunStatus
	switch {
	case record.GetQuestion() != nil:
		status = commonv1.RunStatus_RUN_STATUS_QUEUED
	case record.GetRun().GetRunStarted() != nil:
		status = commonv1.RunStatus_RUN_STATUS_RUNNING
	case record.GetRun().GetRunFinished() != nil:
		status = record.GetRun().GetRunFinished().GetStatus()
	default:
		return
	}
	if c.pendingIndex == nil {
		c.pendingIndex = make(map[string]commonv1.RunStatus)
	}
	c.pendingIndex[record.GetRunId()] = status
}

func (c *session) broadcastTransient(start *conversationsv1.ConversationEvent, chunk int64, kind string, event *commonv1.RunEvent) {
	record := runRecord(kind, event)
	record.Version, record.At, record.Sequence = logVersion, time.Now().UTC().Format(logTimeFormat), start.GetSequence()
	record.ParentId = start.GetId()
	id := strconv.FormatInt(start.GetSequence(), 10) + "." + strconv.FormatInt(chunk, 10)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.broadcast(sessionEvent{id: id, record: record})
}

func (c *session) broadcast(event sessionEvent) {
	for subscriber := range c.subscribers {
		select {
		case subscriber <- event:
		default:
			// 慢客户端只影响自己的连接。运行写入与其他订阅继续。
			delete(c.subscribers, subscriber)
			close(subscriber)
		}
	}
}
