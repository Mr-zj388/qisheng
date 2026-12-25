package conversations

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	projectsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/projects/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"github.com/google/uuid"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const logTimeFormat = "2006-01-02T15:04:05.000Z"

type service struct {
	ctx        context.Context
	host       sdk.Host
	runTimeout time.Duration
	draftTTL   time.Duration
	root       string
	archive    string
	files      *filestore.Store
	storage    *storage.Client
	db         *sqlite.DB
	logger     *slog.Logger
	agents     agentsv1.AgentServiceClient
	models     modelsv1.ModelServiceClient
	projects   projectsv1.ProjectServiceClient

	writeRecord func(string, *conversationsv1.ConversationEvent, bool) (journalPosition, error)

	blobMu           sync.RWMutex
	mu               sync.RWMutex
	sessions         map[string]*session
	failedRecoveries map[string]struct{}
	runs             sync.WaitGroup
	titles           sync.WaitGroup
	indexWrites      sync.WaitGroup
	listEvents       conversationListEvents
}

type session struct {
	mu                sync.Mutex
	writeMu           sync.Mutex
	indexMu           sync.Mutex
	path              string
	state             *conversationsv1.Conversation
	model             *commonv1.ModelRef
	sequence          int64
	nodes             map[string]branchNode
	leaves            map[string]int64
	viewRevision      string
	activeRun         *activeRun
	writeFailed       bool
	pendingIndex      map[string]commonv1.RunStatus
	indexedSequence   int64
	indexedListEntry  conversationListEntry
	indexing          bool
	subscribers       eventSubscribers[sessionEvent]
	storageFailure    *conversationsv1.ConversationEvent
	pendingListEvents []*conversationsv1.ConversationListEvent
	firstQuestion     *conversationsv1.ConversationEvent
	firstCompleted    bool
}

// 写入者按 indexMu（需要时）、writeMu、mu 的顺序加锁。
// 日志刷盘期间保留 writeMu，让读者可以在 mu 下取得最近一次提交的状态。
func (c *session) lockWrite() {
	c.writeMu.Lock()
	c.mu.Lock()
}

func (c *session) unlockWrite() {
	c.mu.Unlock()
	c.writeMu.Unlock()
}

func (s *service) loadSessions(ctx context.Context) error {
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return fmt.Errorf("创建会话日志目录: %w", err)
	}
	indexed, err := indexPositions(ctx, s.db)
	if err != nil {
		return err
	}
	indexedAttachments, err := countCommittedAttachmentsByConversation(ctx, s.db)
	if err != nil {
		return err
	}
	s.failedRecoveries = make(map[string]struct{})
	load := func(path string, entry fs.DirEntry, err error) error {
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
		if entryPath, err := filepath.Rel(s.archive, path); err == nil && filepath.IsLocal(entryPath) {
			separator := string(filepath.Separator)
			dir, original, _ := strings.Cut(entryPath, separator)
			stamp, archiveID, _ := strings.Cut(dir, "_")
			deletedAt, err := time.Parse(archiveTimeFormat, stamp)
			if err != nil || filepath.Base(path) != archiveID+".jsonl" || !strings.HasPrefix(original, filepath.Base(s.root)+separator) {
				s.logger.WarnContext(ctx, "跳过归档路径无效的会话日志", "file", filepath.Base(path))
				return nil
			}
			current.state.DeletedAt = deletedAt.Format(logTimeFormat)
		}
		var recovery interruptedRun
		rebuiltAttachments := make(map[string]attachmentRecord)
		err = s.readSession(ctx, current, func(record *conversationsv1.ConversationEvent, position journalPosition) {
			current.apply(record, position)
			recovery.apply(record)
			collectCommittedAttachments(current.state.GetMetadata().GetId(), record, rebuiltAttachments, func(attachmentID string) {
				s.logger.WarnContext(ctx, "跳过缺少不可变元数据的历史图片附件引用",
					"conversation_id", current.state.GetMetadata().GetId(), "attachment_id", attachmentID)
			})
		})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.logger.WarnContext(ctx, "跳过无法读取的会话日志", "file", filepath.Base(path), "error", err)
			return nil
		}
		id := current.state.GetMetadata().GetId()
		_, failedRecovery := s.failedRecoveries[id]
		if failedRecovery || s.sessions[id] != nil || filepath.Base(path) != id+".jsonl" {
			s.logger.WarnContext(ctx, "跳过会话 ID 与文件不匹配的日志", "file", filepath.Base(path))
			return nil
		}
		replayedSequence := current.sequence
		current.lockWrite()
		defer current.unlockWrite()
		if recovery.id != "" {
			if err := s.recoverRun(ctx, current, recovery); err != nil {
				// 只有日志文件追加失败可隔离，共享检查点数据库的错误仍需上报。
				if !current.writeFailed {
					return err
				}
				s.logger.WarnContext(ctx, "会话日志无法追加，恢复失败", "conversation_id", id, "run_id", recovery.id, "error", err)
				s.failedRecoveries[id] = struct{}{}
				return nil
			}
		}
		if current.firstCompleted && current.firstQuestion != nil && current.state.GetTitle() == "" {
			// 首轮已落盘。启动恢复使用同一回退规则，无需重复发送模型请求。
			record := titleRecord(fallbackTitle(current.firstQuestion), conversationsv1.TitleSource_TITLE_SOURCE_AUTOMATIC)
			if err := s.appendJournal(current, record, false); err != nil {
				s.logger.WarnContext(ctx, "恢复会话标题失败", "conversation_id", id, "error", err)
			}
		}
		position := indexed[id]
		// 只有索引落后于新的分支事件时，才以日志中的最新分支为准。
		if _, exists := current.leaves[position.leaf]; exists && position.sequence >= current.selectedBranch().sequence {
			current.state.BranchLeafEventId = position.leaf
		}
		revision, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("生成会话视图修订号: %w", err)
		}
		current.viewRevision = revision.String()
		var attachmentsToRebuild []attachmentRecord
		if len(rebuiltAttachments) > 0 {
			attachmentsToRebuild = make([]attachmentRecord, 0, len(rebuiltAttachments))
			for _, rec := range rebuiltAttachments {
				attachmentsToRebuild = append(attachmentsToRebuild, rec)
			}
		}
		if current.sequence != replayedSequence || position.sequence != current.sequence ||
			position.deletedAt != current.state.GetDeletedAt() || position.leaf != current.state.GetBranchLeafEventId() ||
			position.updatedAt != current.state.GetUpdatedAt() || len(attachmentsToRebuild) > indexedAttachments[id] {
			if err := updateIndex(ctx, s.db, current.state, current.sequence, current.pendingIndex, attachmentsToRebuild); err != nil {
				return err
			}
		}
		current.pendingIndex = nil
		current.indexedSequence = current.sequence
		current.indexedListEntry = listEntry(current.state)
		s.sessions[id] = current
		return nil
	}
	if err := filepath.WalkDir(s.root, load); err != nil {
		return err
	}
	if err := os.MkdirAll(s.archive, 0o700); err != nil {
		return fmt.Errorf("创建会话归档目录: %w", err)
	}
	return filepath.WalkDir(s.archive, load)
}

func (s *service) createConversation(ctx context.Context, projectID string) (*conversationsv1.Conversation, error) {
	var project *projectsv1.Project
	if projectID != "" {
		result, err := s.projects.GetProject(ctx, &projectsv1.GetProjectRequest{ProjectId: projectID})
		if err != nil {
			return nil, err
		}
		project = result.GetProject()
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成会话 ID: %w", err)
	}
	model, err := s.conversationModel(ctx, nil)
	if err != nil {
		return nil, err
	}
	metadata := &conversationsv1.ConversationMetadata{
		Id: id.String(), Type: conversationsv1.ConversationType_CONVERSATION_TYPE_GENERAL,
		ProjectId: new(project.GetId()), ProjectDirectory: new(project.GetDirectory()), InitialModel: model.GetRef(),
	}
	if project != nil {
		metadata.Type = conversationsv1.ConversationType_CONVERSATION_TYPE_PROJECT
	}
	dir := filepath.Join(s.root, time.Now().UTC().Format("2006/01/02"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建会话日期目录: %w", err)
	}
	current := &session{path: filepath.Join(dir, id.String()+".jsonl"), state: &conversationsv1.Conversation{}}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	current.lockWrite()
	err = s.append(current, &conversationsv1.ConversationEvent{
		Type: "metadata", Content: &conversationsv1.ConversationEvent_Metadata{Metadata: metadata},
	}, true)
	current.unlockWrite()
	if err != nil {
		return nil, err
	}
	// 创建接口返回前让新会话在列表可见。后续日志更新交给索引任务。
	created := &conversationsv1.ConversationListEvent{
		Type: conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_CREATED, ConversationId: id.String(),
	}
	if err := updateIndex(s.ctx, s.db, current.state, current.sequence, current.pendingIndex, nil); err != nil {
		s.logger.ErrorContext(ctx, "新会话已写入日志，索引更新失败", "conversation_id", id.String(), "error", err)
		current.pendingListEvents = append(current.pendingListEvents, created)
	} else {
		current.indexedSequence = current.sequence
		current.indexedListEntry = listEntry(current.state)
		current.pendingIndex = nil
	}
	result := proto.CloneOf(current.state)
	s.mu.Lock()
	s.sessions[id.String()] = current
	if current.indexedSequence == current.sequence {
		s.listEvents.publish(created)
	}
	s.mu.Unlock()
	return result, nil
}

func (s *service) findSession(id string) (*session, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	current := s.sessions[id]
	if current == nil {
		if _, failed := s.failedRecoveries[id]; failed {
			return nil, errRecoveryFailed
		}
		return nil, errNotFound
	}
	return current, nil
}

func (s *service) readSession(ctx context.Context, current *session, visit func(*conversationsv1.ConversationEvent, journalPosition)) error {
	return readJournal(ctx, current.path, 0, s.warnJournalLine(current.path), func(record *conversationsv1.ConversationEvent, position journalPosition) error {
		visit(record, position)
		return nil
	})
}

func (s *service) warnJournalLine(path string) func(int) {
	return func(line int) {
		s.logger.Warn("跳过无法解析的会话日志行", "file", filepath.Base(path), "line", line)
	}
}

func (s *service) getConversation(ctx context.Context, current *session) (*conversationsv1.GetConversationResponse, error) {
	current.mu.Lock()
	if current.state.GetDeletedAt() != "" {
		current.mu.Unlock()
		return nil, errNotFound
	}
	ref := current.model
	result := &conversationsv1.GetConversationResponse{
		Conversation: proto.CloneOf(current.state), LastSequence: current.sequence,
		LastRun: current.selectedBranch().lastRun, Branches: current.branchNavigation(),
		Model: ref, ViewRevision: current.viewRevision, BranchDamaged: current.selectedBranch().damaged,
		CompactionError: current.selectedBranch().compactionError,
	}
	if current.activeRun != nil {
		result.ActiveRunId = current.activeRun.id
		result.ActiveRetry = current.activeRun.retry
		result.ActiveCompaction = current.activeRun.isCompaction
	}
	var modelRunID, answerModelName, answerProviderName string
	err := s.readBranch(ctx, current, func(record *conversationsv1.ConversationEvent) {
		switch {
		case record.GetRun().GetRunStarted() != nil && !record.GetRun().GetRunStarted().GetIsCompaction():
			started := record.GetRun().GetRunStarted()
			modelRunID = record.GetRunId()
			answerModelName = started.GetModelName()
			answerProviderName = started.GetProviderName()
			if answerModelName == "" {
				answerModelName = started.GetModel().GetModelId()
			}
			if answerProviderName == "" {
				answerProviderName = started.GetModel().GetProviderId()
			}
			if modelRunID == result.ActiveRunId {
				result.ActiveModelName = answerModelName
				result.ActiveProviderName = answerProviderName
			}
		case record.GetQuestion() != nil:
			question := record.GetQuestion()
			item := question.GetItem()
			stripItemImageMetadata(item)
			result.Items = append(result.Items, item)
			if question.GetType() == conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE {
				result.ContinuationItemIds = append(result.ContinuationItemIds, item.GetId())
			}
		case record.GetRun().GetContextCompacted() != nil:
			result.Items = append(result.Items, compactionItem(record))
		case record.GetRun().GetItemCompleted() != nil:
			item := record.GetRun().GetItemCompleted()
			item.ProviderData = nil
			stripItemImageMetadata(item)
			result.Items = append(result.Items, item)
			if item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT && record.GetRunId() == modelRunID {
				if result.AnswerModelNames == nil {
					result.AnswerModelNames = make(map[string]string)
					result.AnswerProviderNames = make(map[string]string)
				}
				result.AnswerModelNames[item.GetId()] = answerModelName
				result.AnswerProviderNames[item.GetId()] = answerProviderName
			}
		case record.GetRun().GetRunFinished() != nil && !record.GetRun().GetRunFinished().GetIsCompaction() && result.LastRun != nil:
			result.LastRunId = record.GetRunId()
		}
	})
	current.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if ids := collectReferencedAttachmentIDs(result.GetItems()); len(ids) > 0 {
		records, err := findAttachmentsByIDs(ctx, s.db, result.GetConversation().GetMetadata().GetId(), ids)
		if err != nil {
			s.logger.WarnContext(ctx, "读取会话附件元数据失败", "error", err)
		} else if len(records) > 0 {
			result.Attachments = make(map[string]*conversationsv1.Attachment, len(records))
			for id, rec := range records {
				result.Attachments[id] = rec.toProto()
			}
		}
	}
	model, err := s.conversationModel(ctx, ref)
	if err != nil {
		s.logger.WarnContext(ctx, "读取会话模型能力失败", "status", status.Code(err))
		return result, nil
	}
	result.ThinkingLevels = model.GetCapabilities().GetThinkingLevels()
	result.ModelCapabilities = model.GetCapabilities()
	result.ModelName = model.GetName()
	if model != nil {
		result.Model = model.GetRef()
	}
	return result, nil
}

type runInput struct {
	kind          conversationsv1.QuestionType
	text          string
	thinkingLevel string
	itemID        string
	regenerate    bool
	viewRevision  string
	targetRunID   string
	attachmentIDs []string
}

func (s *service) ask(ctx context.Context, current *session, input runInput) (string, error) {
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetDeletedAt() != "" {
		return "", errNotFound
	}
	if input.viewRevision != "" && input.viewRevision != current.viewRevision {
		return "", errViewChanged
	}
	if current.activeRun != nil {
		return "", errRunActive
	}
	if current.selectedBranch().damaged {
		return "", errBranchDamaged
	}
	if input.kind == conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE {
		if !canContinue(current.selectedBranch().lastRun.GetStatus()) {
			return "", errCannotContinue
		}
		input.text = continueInstruction
	}
	if len(input.attachmentIDs) > maxAttachmentsPerMessage {
		return "", errTooManyAttachments
	}
	seenAttachments := make(map[string]struct{}, len(input.attachmentIDs))
	for _, id := range input.attachmentIDs {
		if id == "" {
			return "", errInvalidAttachment
		}
		if _, dup := seenAttachments[id]; dup {
			return "", errInvalidAttachment
		}
		seenAttachments[id] = struct{}{}
	}
	if !input.regenerate && strings.TrimSpace(input.text) == "" && len(input.attachmentIDs) == 0 {
		return "", errInvalidQuestion
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var parent string
	if input.regenerate || input.kind == conversationsv1.QuestionType_QUESTION_TYPE_EDIT {
		var err error
		parent, err = s.forkParent(ctx, current, input)
		if err != nil {
			return "", err
		}
	}
	model := current.model
	if input.thinkingLevel != "" || len(input.attachmentIDs) > 0 {
		configured, err := s.conversationModel(ctx, model)
		if err != nil {
			return "", err
		}
		if input.thinkingLevel != "" && !slices.Contains(configured.GetCapabilities().GetThinkingLevels(), input.thinkingLevel) {
			return "", errInvalidThinking
		}
		if len(input.attachmentIDs) > 0 && !configured.GetCapabilities().GetSupportsImageInput() {
			return "", errVisionUnsupported
		}
		if configured != nil {
			model = configured.GetRef()
		}
	}
	var draftIDsToCommit []string
	var imageRefs []*commonv1.ImageReference
	if len(input.attachmentIDs) > 0 {
		conversationID := current.state.GetMetadata().GetId()
		records, err := findAttachmentsByIDs(ctx, s.db, conversationID, input.attachmentIDs)
		if err != nil {
			return "", err
		}
		now := time.Now().UTC().Format(logTimeFormat)
		imageRefs = make([]*commonv1.ImageReference, 0, len(input.attachmentIDs))
		for _, id := range input.attachmentIDs {
			rec, ok := records[id]
			if !ok {
				return "", errAttachmentNotFound
			}
			if rec.Status == attachmentStatusDraft {
				if rec.ExpiresAt != "" && rec.ExpiresAt <= now {
					return "", errAttachmentNotFound
				}
				draftIDsToCommit = append(draftIDsToCommit, id)
			} else if input.kind != conversationsv1.QuestionType_QUESTION_TYPE_EDIT {
				return "", errAttachmentNotFound
			}
			imageRefs = append(imageRefs, rec.toImageReference())
		}
	}
	runID, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("生成运行 ID: %w", err)
	}
	record := &conversationsv1.ConversationEvent{RunId: runID.String(), ParentId: parent}
	if input.regenerate {
		record.Type = "regeneration"
		record.Content = &conversationsv1.ConversationEvent_Regeneration{Regeneration: &conversationsv1.Regeneration{
			Requester: sdk.Requester(ctx), ThinkingLevel: input.thinkingLevel,
		}}
	} else {
		itemID, err := uuid.NewV7()
		if err != nil {
			return "", fmt.Errorf("生成提问条目 ID: %w", err)
		}
		record.Type = "question"
		record.Content = &conversationsv1.ConversationEvent_Question{Question: &conversationsv1.Question{
			Type: input.kind, Requester: sdk.Requester(ctx),
			Item:          userMessageWithImageRefs(itemID.String(), input.text, imageRefs),
			ThinkingLevel: input.thinkingLevel,
		}}
	}
	if len(draftIDsToCommit) > 0 {
		if err := commitDraftAttachments(ctx, s.db, current.state.GetMetadata().GetId(), draftIDsToCommit, time.Now().UTC().Format(logTimeFormat)); err != nil {
			return "", err
		}
	}
	if err := s.append(current, record, false); err != nil {
		return "", err
	}
	run := &activeRun{id: runID.String(), model: model, thinkingLevel: input.thinkingLevel}
	if !input.regenerate && input.kind != conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE {
		run.newUserItemID = record.GetQuestion().GetItem().GetId()
	}
	s.launchRun(ctx, current, run, s.run)
	return run.id, nil
}

// 调用方持有写入锁和会话锁，运行只向当前分支追加事件。
func (s *service) launchRun(ctx context.Context, current *session, run *activeRun,
	execute func(context.Context, *session, *activeRun) error) {
	// 显式保留请求者与追踪信息。HTTP 断开不影响运行截止时间。
	retainedCtx, releaseRequester := retainRequester(s.host, ctx, s.runTimeout)
	runCtx, cancel := context.WithTimeout(retainedCtx, s.runTimeout)
	stop := context.AfterFunc(s.ctx, cancel)
	run.cancel, run.done = cancel, make(chan struct{})
	current.activeRun = run
	s.runs.Go(func() {
		defer releaseRequester()
		run.err = execute(runCtx, current, run)
		stop()
		cancel()
		current.lockWrite()
		if current.activeRun == run {
			current.activeRun = nil
		}
		close(run.done)
		current.unlockWrite()
		if run.err != nil && s.ctx.Err() == nil {
			s.logger.ErrorContext(runCtx, "推进会话运行失败", "run_id", run.id, "error", run.err)
		}
	})
}

func retainRequester(host sdk.Host, ctx context.Context, ttl time.Duration) (context.Context, func()) {
	if host != nil {
		return host.RetainRequester(ctx, ttl)
	}
	return context.WithoutCancel(ctx), func() {}
}

func runRecord(kind string, event *commonv1.RunEvent) *conversationsv1.ConversationEvent {
	return &conversationsv1.ConversationEvent{
		Type: kind, RunId: event.GetRunId(), Content: &conversationsv1.ConversationEvent_Run{Run: event},
	}
}

func (s *service) append(current *session, record *conversationsv1.ConversationEvent, create bool) error {
	previousLeaf := current.state.GetBranchLeafEventId()
	if err := s.appendJournal(current, record, create); err != nil {
		if current.activeRun != nil {
			// 追加失败的记录没有持久序号，只通知订阅者该运行无法保存。
			current.storageFailure = runRecord("run_storage_failed", &commonv1.RunEvent{
				RunId: current.activeRun.id, Event: &commonv1.RunEvent_Error{Error: &commonv1.RunError{
					Code: errStorage.Code, Message: errStorage.Message,
				}},
			})
			current.subscribers.publish(sessionEvent{record: current.storageFailure})
		}
		return err
	}
	if run := current.activeRun; run != nil && run.id == record.GetRunId() {
		if completed := record.GetRun().GetItemCompleted(); completed != nil {
			// 条目一旦可从日志读取，就从未落盘快照移除。旧游标仍可补发缓冲中的增量。
			run.output.removeItem(completed.GetId())
		} else if invalidated := record.GetRun().GetItemInvalidated(); invalidated != nil {
			run.output.removeItem(invalidated.GetItemId())
			run.buffer.discardItem(invalidated.GetItemId())
		}
	}
	if status := runStatus(record); status != commonv1.RunStatus_RUN_STATUS_UNSPECIFIED {
		current.pendingListEvents = append(current.pendingListEvents, &conversationsv1.ConversationListEvent{
			Type:           conversationsv1.ConversationListEventType_CONVERSATION_LIST_EVENT_TYPE_RUN_STATUS_CHANGED,
			ConversationId: current.state.GetMetadata().GetId(), RunId: record.GetRunId(), RunStatus: status,
		})
	}
	if !create {
		s.scheduleIndex(current)
	}
	if create {
		current.viewRevision = record.GetId()
	} else if record.GetModelChanged() != nil || record.GetParentId() != previousLeaf {
		current.changeView(record.GetId())
	}
	current.subscribers.publish(sessionEvent{cursor: eventCursor{sequence: record.GetSequence()}, record: record})
	return nil
}

// 调用方持有写入锁和会话锁。只有日志写入成功后才推进会话状态。
func (s *service) appendJournal(current *session, record *conversationsv1.ConversationEvent, create bool) error {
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
	if record.GetParentId() == "" {
		record.ParentId = current.state.GetBranchLeafEventId()
	}
	position, err := func() (journalPosition, error) {
		path := current.path
		current.mu.Unlock()
		defer current.mu.Lock()
		return s.writeRecord(path, record, create)
	}()
	if err != nil {
		current.writeFailed = true
		return err
	}
	current.apply(record, position)
	return nil
}

func (c *session) apply(record *conversationsv1.ConversationEvent, position journalPosition) {
	sequenceGap := record.GetSequence() > c.sequence+1
	c.sequence = record.GetSequence()
	if title := record.GetTitleSet(); title != nil {
		c.state.Title = title.GetTitle()
		c.firstQuestion = nil
		return
	}
	if record.GetTitleRequested() != nil {
		return
	}
	if change := record.GetModelChanged(); change != nil {
		// 模型绑定是会话设置，保持最近活动时间和分支叶节点。
		c.model = change.GetModel()
		return
	}
	c.state.UpdatedAt = record.GetAt()
	c.applyBranch(record, sequenceGap, position)
	if metadata := record.GetMetadata(); metadata != nil {
		c.state.Metadata = metadata
		c.state.CreatedAt = record.GetAt()
		c.model = metadata.GetInitialModel()
	}
	finished := record.GetRun().GetRunFinished()
	if !c.firstCompleted && !finished.GetIsCompaction() && finished.GetStatus() == commonv1.RunStatus_RUN_STATUS_COMPLETED {
		c.firstCompleted = true
		c.firstQuestion = c.selectedBranch().firstQuestion
	}
	if c.model == nil && record.GetRun().GetRunStarted() != nil && !record.GetRun().GetRunStarted().GetIsCompaction() {
		c.model = record.GetRun().GetRunStarted().GetModel()
	}
	status := runStatus(record)
	if status == commonv1.RunStatus_RUN_STATUS_UNSPECIFIED {
		return
	}
	if c.pendingIndex == nil {
		c.pendingIndex = make(map[string]commonv1.RunStatus)
	}
	c.pendingIndex[record.GetRunId()] = status
}

func runStatus(record *conversationsv1.ConversationEvent) commonv1.RunStatus {
	switch {
	case record.GetQuestion() != nil || record.GetRegeneration() != nil:
		return commonv1.RunStatus_RUN_STATUS_QUEUED
	case record.GetRun().GetRunStarted() != nil:
		return commonv1.RunStatus_RUN_STATUS_RUNNING
	default:
		return record.GetRun().GetRunFinished().GetStatus()
	}
}
