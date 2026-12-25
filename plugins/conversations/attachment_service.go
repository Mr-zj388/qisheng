package conversations

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
)

const (
	defaultDraftAttachmentTTL = 24 * time.Hour
	maxDraftCleanupInterval   = 10 * time.Minute
	minDraftCleanupInterval   = 100 * time.Millisecond
	blobGCTimeout             = 5 * time.Second
)

type openedAttachment struct {
	file      *os.File
	mimeType  string
	hash      string
	sizeBytes int64
	modTime   time.Time
}

func (s *service) uploadAttachment(ctx context.Context, current *session, raw []byte) (*conversationsv1.Attachment, error) {
	current.mu.Lock()
	deleted := current.state.GetDeletedAt() != ""
	conversationID := current.state.GetMetadata().GetId()
	current.mu.Unlock()
	if deleted {
		return nil, errNotFound
	}
	return s.saveImageAttachment(ctx, conversationID, attachmentSourceUser, attachmentStatusDraft, raw)
}

func (s *service) saveImageAttachment(ctx context.Context, conversationID, source, status string, raw []byte) (*conversationsv1.Attachment, error) {
	processed, err := processImage(ctx, raw)
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成附件 ID: %w", err)
	}
	now := time.Now().UTC()
	rec := attachmentRecord{
		ID:                id.String(),
		ConversationID:    conversationID,
		Source:            source,
		Status:            status,
		OriginalMIME:      processed.originalMIME,
		OriginalSizeBytes: int64(len(raw)),
		ViewMIME:          processed.viewMIME,
		ViewSizeBytes:     int64(len(processed.viewBytes)),
		Width:             int32(processed.width),
		Height:            int32(processed.height),
		CreatedAt:         now.Format(logTimeFormat),
	}
	if status == attachmentStatusDraft {
		rec.ExpiresAt = now.Add(s.draftTTL).Format(logTimeFormat)
	} else {
		rec.CommittedAt = rec.CreatedAt
	}

	var writtenHashes []string
	err = func() error {
		s.blobMu.RLock()
		defer s.blobMu.RUnlock()
		originalHash, putErr := s.files.Put(bytes.NewReader(raw))
		if putErr != nil {
			return fmt.Errorf("保存原图文件: %w", putErr)
		}
		writtenHashes = append(writtenHashes, originalHash)
		viewHash := originalHash
		if !bytes.Equal(processed.viewBytes, raw) {
			viewHash, putErr = s.files.Put(bytes.NewReader(processed.viewBytes))
			if putErr != nil {
				return fmt.Errorf("保存看图副本: %w", putErr)
			}
			if viewHash != originalHash {
				writtenHashes = append(writtenHashes, viewHash)
			}
		}
		rec.OriginalHash = originalHash
		rec.ViewHash = viewHash
		return insertAttachment(ctx, s.db, rec)
	}()
	if err != nil {
		// 必须在释放 blobMu.RUnlock() 之后再回收，避免与 gcUnreferencedBlobs 的写锁死锁。
		s.gcUnreferencedBlobs(ctx, writtenHashes)
		return nil, err
	}
	return rec.toProto(), nil
}

func (s *service) deleteDraftAttachment(ctx context.Context, current *session, attachmentID string) error {
	current.mu.Lock()
	deleted := current.state.GetDeletedAt() != ""
	conversationID := current.state.GetMetadata().GetId()
	current.mu.Unlock()
	if deleted {
		return errNotFound
	}
	hashes, err := deleteDraftAttachmentRow(ctx, s.db, conversationID, attachmentID)
	if err != nil {
		return err
	}
	s.gcUnreferencedBlobs(ctx, hashes)
	return nil
}

func (s *service) openAttachment(ctx context.Context, current *session, attachmentID, variant string) (*openedAttachment, error) {
	if variant != "" && variant != "original" && variant != "view" {
		return nil, errInvalidAttachment
	}
	current.mu.Lock()
	deleted := current.state.GetDeletedAt() != ""
	conversationID := current.state.GetMetadata().GetId()
	current.mu.Unlock()
	if deleted {
		return nil, errNotFound
	}
	rec, found, err := findAttachment(ctx, s.db, conversationID, attachmentID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errAttachmentNotFound
	}
	if rec.Status == attachmentStatusDraft && rec.ExpiresAt != "" && rec.ExpiresAt <= time.Now().UTC().Format(logTimeFormat) {
		return nil, errAttachmentNotFound
	}
	hash, mimeType, sizeBytes := rec.OriginalHash, rec.OriginalMIME, rec.OriginalSizeBytes
	if variant == "view" {
		hash, mimeType, sizeBytes = rec.ViewHash, rec.ViewMIME, rec.ViewSizeBytes
	}
	file, err := s.files.Open(hash)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errAttachmentNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("打开附件文件: %w", err)
	}
	modTime, _ := time.Parse(logTimeFormat, rec.CreatedAt)
	return &openedAttachment{
		file:      file,
		mimeType:  mimeType,
		hash:      hash,
		sizeBytes: sizeBytes,
		modTime:   modTime,
	}, nil
}

func (s *service) cleanupExpiredDrafts(ctx context.Context) error {
	now := time.Now().UTC().Format(logTimeFormat)
	hashes, err := deleteExpiredDraftAttachmentRows(ctx, s.db, now)
	if err != nil {
		return err
	}
	s.gcUnreferencedBlobs(ctx, hashes)
	return nil
}

func (s *service) gcUnreferencedBlobs(ctx context.Context, hashes []string) {
	if len(hashes) == 0 {
		return
	}
	s.blobMu.Lock()
	defer s.blobMu.Unlock()
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), blobGCTimeout)
	defer cancel()
	for _, hash := range hashes {
		refs, err := countAttachmentHashRefs(cleanupCtx, s.db, hash)
		if err != nil {
			s.logger.WarnContext(cleanupCtx, "统计附件引用计数失败", "error", err)
			continue
		}
		if refs == 0 {
			if err := s.files.Delete(hash); err != nil && !errors.Is(err, fs.ErrNotExist) {
				s.logger.WarnContext(cleanupCtx, "清理无引用附件文件失败", "error", err)
			}
		}
	}
}

func (s *service) startDraftCleanupLoop() {
	interval := min(maxDraftCleanupInterval, max(minDraftCleanupInterval, s.draftTTL/2))
	s.host.Go(func(ctx context.Context) error {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				if err := s.cleanupExpiredDrafts(ctx); err != nil && ctx.Err() == nil {
					s.logger.WarnContext(ctx, "定期清理过期草稿附件失败", "error", err)
				}
			}
		}
	})
}

// ingestToolImages 接收工具或 MCP 回传的图片只读句柄，读取、缩放去重落盘为当前会话的已提交附件，
// 并在返回前（无论成功、失败或取消）立即主动回收全部入站句柄。
func (s *service) ingestToolImages(ctx context.Context, current *session, images []*toolsv1.ToolImage) (map[string]*conversationsv1.Attachment, error) {
	if len(images) == 0 {
		return nil, nil
	}
	scope := s.storage.NewScope()
	defer scope.RevokeAll()
	for _, img := range images {
		scope.Track(img.GetHandle())
	}
	current.mu.Lock()
	deleted := current.state.GetDeletedAt() != ""
	conversationID := current.state.GetMetadata().GetId()
	current.mu.Unlock()
	if deleted {
		return nil, errNotFound
	}
	saved := make(map[string]*conversationsv1.Attachment, len(images))
	for _, img := range images {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		handle := img.GetHandle()
		if handle == "" {
			return nil, errInvalidAttachment
		}
		raw, err := s.storage.ReadBytes(ctx, handle, maxAttachmentBytes)
		if errors.Is(err, storage.ErrTooLarge) {
			return nil, errAttachmentTooLarge
		}
		if err != nil {
			s.logger.WarnContext(ctx, "读取工具图片附件失败", "source_attachment_id", img.GetAttachmentId(), "error", err)
			return nil, errInvalidAttachment
		}
		att, err := s.saveImageAttachment(ctx, conversationID, attachmentSourceTool, attachmentStatusCommitted, raw)
		if err != nil {
			return nil, err
		}
		key := img.GetAttachmentId()
		if key == "" {
			key = att.GetId()
		}
		saved[key] = att
	}
	return saved, nil
}

// collectReferencedAttachmentIDs 按出现顺序去重提取条目中的全部图片附件 ID。
func collectReferencedAttachmentIDs(items []*commonv1.ConversationItem) []string {
	var ids []string
	appendParts := func(parts []*commonv1.MessageContent) {
		for _, part := range parts {
			if id := part.GetImage().GetAttachmentId(); id != "" && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	for _, item := range items {
		appendParts(item.GetMessage().GetContent())
		appendParts(item.GetToolResult().GetContent())
	}
	return ids
}

// enrichItemImageReferences 在条目写入会话日志前，为仅含 attachment_id 的图片引用补齐不可变元数据。
func (s *service) enrichItemImageReferences(ctx context.Context, conversationID string, item *commonv1.ConversationItem) (*commonv1.ConversationItem, error) {
	if item == nil || s.db == nil || conversationID == "" {
		return item, nil
	}
	var missing []string
	collectMissing := func(parts []*commonv1.MessageContent) {
		for _, part := range parts {
			ref := part.GetImage()
			if ref.GetAttachmentId() != "" && !hasCompleteImageMetadata(ref) && !slices.Contains(missing, ref.GetAttachmentId()) {
				missing = append(missing, ref.GetAttachmentId())
			}
		}
	}
	collectMissing(item.GetMessage().GetContent())
	collectMissing(item.GetToolResult().GetContent())
	if len(missing) == 0 {
		return item, nil
	}
	records, err := findAttachmentsByIDs(ctx, s.db, conversationID, missing)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return item, nil
	}
	cloned := proto.CloneOf(item)
	fillParts := func(parts []*commonv1.MessageContent) {
		for _, part := range parts {
			ref := part.GetImage()
			if ref == nil || hasCompleteImageMetadata(ref) {
				continue
			}
			if rec, ok := records[ref.GetAttachmentId()]; ok {
				part.Content = &commonv1.MessageContent_Image{Image: rec.toImageReference()}
			}
		}
	}
	fillParts(cloned.GetMessage().GetContent())
	fillParts(cloned.GetToolResult().GetContent())
	return cloned, nil
}

// collectCommittedAttachments 从单条已落盘的会话事件中提取可重建的已提交附件元数据。
// 历史日志中缺少不可变元数据的旧 ImageReference 通过 onIncomplete 回调记告警并跳过，不阻断其他记录重建。
func collectCommittedAttachments(conversationID string, record *conversationsv1.ConversationEvent,
	out map[string]attachmentRecord, onIncomplete func(attachmentID string)) {
	if conversationID == "" || record == nil {
		return
	}
	committedAt := record.GetAt()
	collectParts := func(source string, parts []*commonv1.MessageContent) {
		for _, part := range parts {
			ref := part.GetImage()
			id := ref.GetAttachmentId()
			if id == "" {
				continue
			}
			if _, exists := out[id]; exists {
				continue
			}
			rec, ok := attachmentRecordFromImageReference(conversationID, source, committedAt, ref)
			if !ok {
				if onIncomplete != nil {
					onIncomplete(id)
				}
				continue
			}
			out[id] = rec
		}
	}
	collectParts(attachmentSourceUser, record.GetQuestion().GetItem().GetMessage().GetContent())
	collectParts(attachmentSourceTool, record.GetRun().GetItemCompleted().GetToolResult().GetContent())
	collectParts(attachmentSourceTool, record.GetRun().GetItemCompleted().GetMessage().GetContent())
}

func hasImageMetadata(item *commonv1.ConversationItem) bool {
	if item == nil {
		return false
	}
	checkParts := func(parts []*commonv1.MessageContent) bool {
		for _, part := range parts {
			ref := part.GetImage()
			if ref == nil {
				continue
			}
			if ref.GetOriginalHash() != "" || ref.GetOriginalMimeType() != "" || ref.GetOriginalSizeBytes() != 0 ||
				ref.GetViewHash() != "" || ref.GetViewMimeType() != "" || ref.GetViewSizeBytes() != 0 ||
				ref.GetWidthPx() != 0 || ref.GetHeightPx() != 0 {
				return true
			}
		}
		return false
	}
	return checkParts(item.GetMessage().GetContent()) || checkParts(item.GetToolResult().GetContent())
}

// stripItemImageMetadata 移除对外响应与浏览器 SSE 中不应暴露的内部存储哈希及副本元数据，仅保留 attachment_id。
func stripItemImageMetadata(item *commonv1.ConversationItem) {
	if item == nil {
		return
	}
	stripParts := func(parts []*commonv1.MessageContent) {
		for _, part := range parts {
			if ref := part.GetImage(); ref != nil {
				part.Content = &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: ref.GetAttachmentId()}}
			}
		}
	}
	stripParts(item.GetMessage().GetContent())
	stripParts(item.GetToolResult().GetContent())
}
