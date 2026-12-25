package conversations

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const logVersion = 1

type journalPosition struct {
	offset int64
	size   int
}

type journalEntry struct {
	id string
	journalPosition
}

// appendRecord 由持有写入锁的唯一写入者调用，只有同步成功后才允许发布。
func appendRecord(path string, record *conversationsv1.ConversationEvent, create bool) (journalPosition, error) {
	return appendRecordWithSync(path, record, create, (*os.File).Sync)
}

func appendRecordWithSync(path string, record *conversationsv1.ConversationEvent, create bool, syncFile func(*os.File) error) (position journalPosition, err error) {
	data, err := protojson.Marshal(record)
	if err != nil {
		return position, fmt.Errorf("编码会话日志: %w", err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return position, fmt.Errorf("整理会话日志 JSON: %w", err)
	}
	compact.WriteByte('\n')
	data = compact.Bytes()
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return position, fmt.Errorf("打开会话日志: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭会话日志: %w", closeErr))
		}
	}()
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return position, fmt.Errorf("定位会话日志尾部: %w", err)
	}
	position = journalPosition{offset: end, size: len(data)}
	if end > 0 {
		var tail [1]byte
		if _, err := file.ReadAt(tail[:], end-1); err != nil {
			return position, fmt.Errorf("读取会话日志尾部: %w", err)
		}
		if tail[0] != '\n' {
			data = append([]byte{'\n'}, data...)
			position.offset++
		}
	}
	if _, err := file.Write(data); err != nil {
		return position, errors.Join(fmt.Errorf("追加会话日志: %w", err), file.Truncate(end), file.Sync())
	}
	if err := syncFile(file); err != nil {
		return position, errors.Join(fmt.Errorf("同步会话日志: %w", err), file.Truncate(end), file.Sync())
	}
	return position, nil
}

// through 为零时读到文件末尾，否则在指定的已提交事件处停止。
func readJournal(ctx context.Context, path string, through int64, warn func(int),
	visit func(*conversationsv1.ConversationEvent, journalPosition) error) error {
	file, err := openJournal(path)
	if err != nil {
		return err
	}
	return scanJournal(ctx, file, through, warn, visit)
}

// Root.Open 的读取句柄在 Windows 上允许在下载或补发期间移动文件。
func openJournal(path string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("打开会话日志目录: %w", err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.Open(filepath.Base(path))
	if err != nil {
		return nil, fmt.Errorf("打开会话日志: %w", err)
	}
	return file, nil
}

func scanJournal(ctx context.Context, file *os.File, through int64, warn func(int),
	visit func(*conversationsv1.ConversationEvent, journalPosition) error) (err error) {
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭会话日志: %w", closeErr))
		}
	}()
	reader := bufio.NewReader(file)
	decode := protojson.UnmarshalOptions{DiscardUnknown: true}
	var sequence, offset int64
	for number := 1; ; number++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, readErr := reader.ReadBytes('\n')
		position := journalPosition{offset: offset, size: len(line)}
		offset += int64(len(line))
		if err := ctx.Err(); err != nil {
			return err
		}
		if readErr != nil && readErr != io.EOF {
			return fmt.Errorf("读取会话日志第 %d 行: %w", number, readErr)
		}
		if len(line) != 0 {
			record := &conversationsv1.ConversationEvent{}
			parseErr := decode.Unmarshal(line, record)
			if parseErr != nil || record.GetSequence() <= sequence || record.GetId() == "" || record.GetType() == "" ||
				(number == 1 && record.GetMetadata().GetId() == "") {
				if number == 1 {
					return errors.New("会话日志缺少有效的元信息")
				}
				warn(number)
			} else {
				if through != 0 && record.GetSequence() > through {
					return nil
				}
				if record.GetVersion() != logVersion {
					return fmt.Errorf("会话日志版本 %d 不受支持", record.GetVersion())
				}
				sequence = record.GetSequence()
				if err := visit(record, position); err != nil {
					return err
				}
				if sequence == through {
					return nil
				}
			}
		}
		if readErr == io.EOF {
			if sequence == 0 {
				return errors.New("会话日志为空")
			}
			return nil
		}
	}
}

// 快照及保留条目已经有日志位置，按分支顺序直接读取这些行。
func readJournalEntries(ctx context.Context, path string, entries []journalEntry,
	visit func(*conversationsv1.ConversationEvent)) (err error) {
	file, err := openJournal(path)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭会话日志: %w", closeErr))
		}
	}()
	decode := protojson.UnmarshalOptions{DiscardUnknown: true}
	var line []byte
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if cap(line) < entry.size {
			line = make([]byte, entry.size)
		}
		line = line[:entry.size]
		if _, err := file.ReadAt(line, entry.offset); err != nil {
			return errors.Join(errBranchDamaged, err)
		}
		record := &conversationsv1.ConversationEvent{}
		if err := decode.Unmarshal(line, record); err != nil || record.GetId() != entry.id || record.GetVersion() != logVersion || record.GetType() == "" {
			return errBranchDamaged
		}
		visit(record)
	}
	return nil
}
