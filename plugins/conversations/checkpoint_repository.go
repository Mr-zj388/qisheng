package conversations

import (
	"context"
	"fmt"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/protobuf/proto"
)

func (writer *checkpointWriter) save(db *sqlite.DB, runID string, items []*commonv1.ConversationItem) error {
	ctx := writer.ctx
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("开始写入运行检查点: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM run_checkpoints WHERE run_id = ?", runID); err != nil {
		return fmt.Errorf("清除旧运行检查点: %w", err)
	}
	for position, item := range items {
		data, err := proto.Marshal(item)
		if err != nil {
			return fmt.Errorf("编码检查点条目: %w", err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO run_checkpoints (run_id, position, item) VALUES (?, ?, ?)",
			runID, position, data); err != nil {
			return fmt.Errorf("写入检查点条目: %w", err)
		}
	}
	writer.commitMu.Lock()
	defer writer.commitMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("提交运行检查点: %w", err)
	}
	writer.committed++
	return nil
}

func findCheckpoint(ctx context.Context, db *sqlite.DB, runID string) ([]*commonv1.ConversationItem, error) {
	rows, err := db.Read.QueryContext(ctx, "SELECT item FROM run_checkpoints WHERE run_id = ? ORDER BY position", runID)
	if err != nil {
		return nil, fmt.Errorf("查询运行检查点: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var items []*commonv1.ConversationItem
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("读取检查点条目: %w", err)
		}
		item := &commonv1.ConversationItem{}
		if err := proto.Unmarshal(data, item); err != nil {
			return nil, fmt.Errorf("解码检查点条目: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历运行检查点: %w", err)
	}
	return items, nil
}
