package conversations

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

const (
	attachmentSourceUser = "user"
	attachmentSourceTool = "tool"

	attachmentStatusDraft     = "draft"
	attachmentStatusCommitted = "committed"
)

type attachmentRecord struct {
	ID                string
	ConversationID    string
	Source            string
	Status            string
	OriginalHash      string
	OriginalMIME      string
	OriginalSizeBytes int64
	ViewHash          string
	ViewMIME          string
	ViewSizeBytes     int64
	Width             int32
	Height            int32
	CreatedAt         string
	ExpiresAt         string
	CommittedAt       string
}

func (r attachmentRecord) toProto() *conversationsv1.Attachment {
	status := conversationsv1.AttachmentStatus_ATTACHMENT_STATUS_DRAFT
	if r.Status == attachmentStatusCommitted {
		status = conversationsv1.AttachmentStatus_ATTACHMENT_STATUS_COMMITTED
	}
	return &conversationsv1.Attachment{
		Id:        r.ID,
		Url:       attachmentURL(r.ConversationID, r.ID),
		MimeType:  r.OriginalMIME,
		SizeBytes: r.OriginalSizeBytes,
		WidthPx:   r.Width,
		HeightPx:  r.Height,
		Status:    status,
	}
}

func attachmentURL(conversationID, attachmentID string) string {
	return conversationsPath + "/" + conversationID + "/attachments/" + attachmentID
}

func insertAttachment(ctx context.Context, db *sqlite.DB, rec attachmentRecord) error {
	_, err := db.Write.ExecContext(ctx, `
		INSERT INTO attachments (
			id, conversation_id, source, status,
			original_hash, original_mime, original_size_bytes,
			view_hash, view_mime, view_size_bytes,
			width, height, created_at, expires_at, committed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''))`,
		rec.ID, rec.ConversationID, rec.Source, rec.Status,
		rec.OriginalHash, rec.OriginalMIME, rec.OriginalSizeBytes,
		rec.ViewHash, rec.ViewMIME, rec.ViewSizeBytes,
		rec.Width, rec.Height, rec.CreatedAt, rec.ExpiresAt, rec.CommittedAt)
	if err != nil {
		return fmt.Errorf("写入附件元数据: %w", err)
	}
	return nil
}

func findAttachment(ctx context.Context, db *sqlite.DB, conversationID, attachmentID string) (attachmentRecord, bool, error) {
	var rec attachmentRecord
	err := db.Read.QueryRowContext(ctx, `
		SELECT id, conversation_id, source, status,
			original_hash, original_mime, original_size_bytes,
			view_hash, view_mime, view_size_bytes,
			width, height, created_at, COALESCE(expires_at, ''), COALESCE(committed_at, '')
		FROM attachments
		WHERE id = ? AND conversation_id = ?`, attachmentID, conversationID).Scan(
		&rec.ID, &rec.ConversationID, &rec.Source, &rec.Status,
		&rec.OriginalHash, &rec.OriginalMIME, &rec.OriginalSizeBytes,
		&rec.ViewHash, &rec.ViewMIME, &rec.ViewSizeBytes,
		&rec.Width, &rec.Height, &rec.CreatedAt, &rec.ExpiresAt, &rec.CommittedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return attachmentRecord{}, false, nil
	}
	if err != nil {
		return attachmentRecord{}, false, fmt.Errorf("查询附件元数据: %w", err)
	}
	return rec, true, nil
}

func findAttachmentsByIDs(ctx context.Context, db *sqlite.DB, conversationID string, ids []string) (map[string]attachmentRecord, error) {
	result := make(map[string]attachmentRecord, len(ids))
	if len(ids) == 0 {
		return result, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, 0, len(ids)+1)
	args = append(args, conversationID)
	for _, id := range ids {
		args = append(args, id)
	}
	rows, err := db.Read.QueryContext(ctx, `
		SELECT id, conversation_id, source, status,
			original_hash, original_mime, original_size_bytes,
			view_hash, view_mime, view_size_bytes,
			width, height, created_at, COALESCE(expires_at, ''), COALESCE(committed_at, '')
		FROM attachments
		WHERE conversation_id = ? AND id IN (`+placeholders+`)`, args...)
	if err != nil {
		return nil, fmt.Errorf("批量查询附件元数据: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var rec attachmentRecord
		if err := rows.Scan(
			&rec.ID, &rec.ConversationID, &rec.Source, &rec.Status,
			&rec.OriginalHash, &rec.OriginalMIME, &rec.OriginalSizeBytes,
			&rec.ViewHash, &rec.ViewMIME, &rec.ViewSizeBytes,
			&rec.Width, &rec.Height, &rec.CreatedAt, &rec.ExpiresAt, &rec.CommittedAt); err != nil {
			return nil, fmt.Errorf("读取附件元数据行: %w", err)
		}
		result[rec.ID] = rec
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历附件元数据: %w", err)
	}
	return result, nil
}

func commitDraftAttachments(ctx context.Context, db *sqlite.DB, conversationID string, ids []string, committedAt string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始提交附件事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		res, err := tx.ExecContext(ctx, `
			UPDATE attachments
			SET status = ?, expires_at = NULL, committed_at = ?
			WHERE id = ? AND conversation_id = ? AND status = ? AND expires_at > ?`,
			attachmentStatusCommitted, committedAt, id, conversationID, attachmentStatusDraft, committedAt)
		if err != nil {
			return fmt.Errorf("更新附件提交状态: %w", err)
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return fmt.Errorf("读取附件提交影响行数: %w", err)
		}
		if affected != 1 {
			return errAttachmentNotFound
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交附件状态事务: %w", err)
	}
	return nil
}

func deleteDraftAttachmentRow(ctx context.Context, db *sqlite.DB, conversationID, attachmentID string) ([]string, error) {
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开始删除草稿附件事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var status, originalHash, viewHash string
	err = tx.QueryRowContext(ctx, `
		SELECT status, original_hash, view_hash
		FROM attachments
		WHERE id = ? AND conversation_id = ?`, attachmentID, conversationID).Scan(&status, &originalHash, &viewHash)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查询待删除附件: %w", err)
	}
	if status != attachmentStatusDraft {
		return nil, errAttachmentCommitted
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM attachments WHERE id = ? AND conversation_id = ?`, attachmentID, conversationID); err != nil {
		return nil, fmt.Errorf("删除草稿附件记录: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交草稿附件删除: %w", err)
	}
	hashes := []string{originalHash}
	if viewHash != originalHash {
		hashes = append(hashes, viewHash)
	}
	return hashes, nil
}

func deleteExpiredDraftAttachmentRows(ctx context.Context, db *sqlite.DB, now string) ([]string, error) {
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开始清理过期草稿事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, `
		SELECT original_hash, view_hash
		FROM attachments
		WHERE status = ? AND expires_at IS NOT NULL AND expires_at <= ?`, attachmentStatusDraft, now)
	if err != nil {
		return nil, fmt.Errorf("查询过期草稿附件: %w", err)
	}
	var hashes []string
	for rows.Next() {
		var originalHash, viewHash string
		if err := rows.Scan(&originalHash, &viewHash); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("读取过期草稿哈希: %w", err)
		}
		if !slices.Contains(hashes, originalHash) {
			hashes = append(hashes, originalHash)
		}
		if !slices.Contains(hashes, viewHash) {
			hashes = append(hashes, viewHash)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("遍历过期草稿附件: %w", err)
	}
	_ = rows.Close()
	if len(hashes) == 0 {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM attachments
		WHERE status = ? AND expires_at IS NOT NULL AND expires_at <= ?`, attachmentStatusDraft, now); err != nil {
		return nil, fmt.Errorf("删除过期草稿附件: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交过期草稿清理: %w", err)
	}
	return hashes, nil
}

func countAttachmentHashRefs(ctx context.Context, db *sqlite.DB, hash string) (int, error) {
	var count int
	if err := db.Read.QueryRowContext(ctx, `
		SELECT COUNT(1) FROM attachments WHERE original_hash = ? OR view_hash = ?`, hash, hash).Scan(&count); err != nil {
		return 0, fmt.Errorf("统计附件哈希引用数: %w", err)
	}
	return count, nil
}
