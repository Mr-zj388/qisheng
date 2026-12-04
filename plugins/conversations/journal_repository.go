package conversations

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const logVersion = 1

// appendRecord 由持有会话锁的唯一写入者调用，只有同步成功后才允许发布。
func appendRecord(path string, record *conversationsv1.ConversationEvent, create bool) (err error) {
	data, err := protojson.Marshal(record)
	if err != nil {
		return fmt.Errorf("编码会话日志: %w", err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return fmt.Errorf("整理会话日志 JSON: %w", err)
	}
	compact.WriteByte('\n')
	data = compact.Bytes()
	flags := os.O_RDWR
	if create {
		flags |= os.O_CREATE | os.O_EXCL
	}
	file, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return fmt.Errorf("打开会话日志: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭会话日志: %w", closeErr))
		}
	}()
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil {
		return fmt.Errorf("定位会话日志尾部: %w", err)
	}
	if end > 0 {
		var tail [1]byte
		if _, err := file.ReadAt(tail[:], end-1); err != nil {
			return fmt.Errorf("读取会话日志尾部: %w", err)
		}
		if tail[0] != '\n' {
			data = append([]byte{'\n'}, data...)
		}
	}
	if _, err := file.Write(data); err != nil {
		return errors.Join(fmt.Errorf("追加会话日志: %w", err), file.Truncate(end), file.Sync())
	}
	if err := file.Sync(); err != nil {
		return errors.Join(fmt.Errorf("同步会话日志: %w", err), file.Truncate(end), file.Sync())
	}
	return nil
}

func readJournal(path string, warn func(int), visit func(*conversationsv1.ConversationEvent)) (err error) {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("打开会话日志: %w", err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("关闭会话日志: %w", closeErr))
		}
	}()
	reader := bufio.NewReader(file)
	decode := protojson.UnmarshalOptions{DiscardUnknown: true}
	var sequence int64
	for number := 1; ; number++ {
		line, readErr := reader.ReadBytes('\n')
		if readErr != nil && readErr != io.EOF {
			return fmt.Errorf("读取会话日志第 %d 行: %w", number, readErr)
		}
		if len(line) != 0 {
			record := &conversationsv1.ConversationEvent{}
			parseErr := decode.Unmarshal(line, record)
			if parseErr != nil || record.GetSequence() <= sequence || record.GetId() == "" ||
				(number == 1 && record.GetMetadata().GetId() == "") {
				if number == 1 {
					return errors.New("会话日志缺少有效的元信息")
				}
				warn(number)
			} else {
				if record.GetVersion() != logVersion {
					return fmt.Errorf("会话日志版本 %d 不受支持", record.GetVersion())
				}
				sequence = record.GetSequence()
				visit(record)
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
