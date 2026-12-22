package conversations

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

const archiveTimeFormat = "2006-01-02T15-04-05.000Z"

func (s *service) renameConversation(ctx context.Context, current *session, title string) error {
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetDeletedAt() != "" {
		return errNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.append(current, titleRecord(title, conversationsv1.TitleSource_TITLE_SOURCE_USER), false)
}

func (s *service) setArchived(ctx context.Context, current *session, archived bool) error {
	current.lockWrite()
	defer current.unlockWrite()
	if err := ctx.Err(); err != nil {
		return err
	}
	if (current.state.GetDeletedAt() != "") == archived {
		s.scheduleIndex(current)
		return nil
	}
	if current.activeRun != nil || current.paused != 0 {
		return errRunActive
	}

	// 移动文件即提交删除或撤销，归档时间和原相对路径随文件一起保留。
	files, err := os.OpenRoot(filepath.Dir(s.root))
	if err != nil {
		return fmt.Errorf("打开会话文件目录: %w", err)
	}
	defer func() { _ = files.Close() }()
	source, err := filepath.Rel(files.Name(), current.path)
	if err != nil {
		return fmt.Errorf("定位会话日志: %w", err)
	}
	var target, deletedAt string
	if archived {
		now := time.Now().UTC()
		deletedAt = now.Format(logTimeFormat)
		dir := now.Format(archiveTimeFormat) + "_" + current.state.GetMetadata().GetId()
		target = filepath.Join(filepath.Base(s.archive), dir, source)
	} else {
		_, rest, _ := strings.Cut(source, string(filepath.Separator))
		_, target, _ = strings.Cut(rest, string(filepath.Separator))
	}
	if err := files.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return fmt.Errorf("创建会话日志目标目录: %w", err)
	}
	if _, err := files.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = fs.ErrExist
		}
		return fmt.Errorf("检查会话日志目标: %w", err)
	}
	if err := files.Rename(source, target); err != nil {
		return fmt.Errorf("移动会话日志: %w", err)
	}
	current.path = filepath.Join(files.Name(), target)
	current.state.DeletedAt = deletedAt
	s.scheduleIndex(current)
	if !archived {
		// 只清理这次撤销后留下的空目录。
		for dir := filepath.Dir(source); dir != filepath.Base(s.archive); dir = filepath.Dir(dir) {
			if err := files.Remove(dir); err != nil {
				break
			}
		}
	}
	return nil
}

// openExport 固定下载开始时的日志长度，释放锁后允许继续追加或移动日志。
func (current *session) openExport() (*os.File, *io.SectionReader, error) {
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetDeletedAt() != "" {
		return nil, nil, errNotFound
	}
	file, err := openJournal(current.path)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("读取会话日志大小: %w", err)
	}
	return file, io.NewSectionReader(file, 0, info.Size()), nil
}
