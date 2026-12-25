package conversations

import (
	"context"
	"fmt"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

type listCursor struct {
	At string `json:"at"`
	ID string `json:"id"`
}

func findConversations(ctx context.Context, db *sqlite.DB, cursor listCursor, limit int) ([]*conversationsv1.Conversation, error) {
	rows, err := db.Read.QueryContext(ctx, `
		SELECT id, type, project_id, project_directory, title, created_at, updated_at, branch_leaf_event_id
		FROM conversations
		WHERE deleted_at IS NULL AND (? = '' OR (updated_at, id) < (?, ?))
		ORDER BY updated_at DESC, id DESC LIMIT ?`, cursor.At, cursor.At, cursor.ID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询会话列表: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var items []*conversationsv1.Conversation
	for rows.Next() {
		metadata := &conversationsv1.ConversationMetadata{ProjectId: new(""), ProjectDirectory: new("")}
		item := &conversationsv1.Conversation{Metadata: metadata}
		if err := rows.Scan(&metadata.Id, &metadata.Type, metadata.ProjectId, metadata.ProjectDirectory,
			&item.Title, &item.CreatedAt, &item.UpdatedAt, &item.BranchLeafEventId); err != nil {
			return nil, fmt.Errorf("读取会话索引行: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历会话索引: %w", err)
	}
	return items, nil
}

func updateIndex(ctx context.Context, db *sqlite.DB, state *conversationsv1.Conversation, sequence int64, runs map[string]commonv1.RunStatus, attachments []attachmentRecord) error {
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始更新会话索引: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	metadata := state.GetMetadata()
	_, err = tx.ExecContext(ctx, `
		INSERT INTO conversations (id, type, project_id, project_directory, title, created_at, updated_at, branch_leaf_event_id, last_sequence, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''))
		ON CONFLICT (id) DO UPDATE SET
			title = excluded.title, updated_at = excluded.updated_at,
			branch_leaf_event_id = excluded.branch_leaf_event_id, last_sequence = excluded.last_sequence,
			deleted_at = excluded.deleted_at`,
		metadata.GetId(), metadata.GetType(), metadata.GetProjectId(), metadata.GetProjectDirectory(),
		state.GetTitle(), state.GetCreatedAt(), state.GetUpdatedAt(), state.GetBranchLeafEventId(), sequence, state.GetDeletedAt())
	if err != nil {
		return fmt.Errorf("写入会话索引: %w", err)
	}
	for id, status := range runs {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO runs (id, conversation_id, status) VALUES (?, ?, ?)
			ON CONFLICT (id) DO UPDATE SET status = excluded.status`, id, metadata.GetId(), status); err != nil {
			return fmt.Errorf("写入运行索引: %w", err)
		}
		switch status {
		case commonv1.RunStatus_RUN_STATUS_COMPLETED, commonv1.RunStatus_RUN_STATUS_FAILED,
			commonv1.RunStatus_RUN_STATUS_STOPPED, commonv1.RunStatus_RUN_STATUS_INTERRUPTED:
			// 终态在日志刷盘后才进入此事务，检查点才可丢弃。
			if _, err := tx.ExecContext(ctx, "DELETE FROM run_checkpoints WHERE run_id = ?", id); err != nil {
				return fmt.Errorf("清除已结束运行的检查点: %w", err)
			}
		}
	}
	if len(attachments) > 0 {
		if err := upsertCommittedAttachmentsTx(ctx, tx, attachments); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交会话索引: %w", err)
	}
	return nil
}

type indexPosition struct {
	sequence  int64
	deletedAt string
	leaf      string
	updatedAt string
}

func indexPositions(ctx context.Context, db *sqlite.DB) (map[string]indexPosition, error) {
	rows, err := db.Read.QueryContext(ctx, "SELECT id, last_sequence, COALESCE(deleted_at, ''), branch_leaf_event_id, updated_at FROM conversations")
	if err != nil {
		return nil, fmt.Errorf("读取会话索引位置: %w", err)
	}
	defer func() { _ = rows.Close() }()
	positions := make(map[string]indexPosition)
	for rows.Next() {
		var id string
		var position indexPosition
		if err := rows.Scan(&id, &position.sequence, &position.deletedAt, &position.leaf, &position.updatedAt); err != nil {
			return nil, fmt.Errorf("读取会话索引位置: %w", err)
		}
		positions[id] = position
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历会话索引位置: %w", err)
	}
	return positions, nil
}
