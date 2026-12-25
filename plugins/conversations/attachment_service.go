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
