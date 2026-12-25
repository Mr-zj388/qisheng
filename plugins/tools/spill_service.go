package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
)

const (
	inlineTokens  = 12000
	unitsPerToken = 4
	inlineUnits   = inlineTokens * unitsPerToken
	// 每个字符的字节数不超过其预算单位数，半份预算的字节窗口足够保留任意一端。
	windowBytes = inlineUnits / 2
	// 留出 Protobuf 字段标签与长度前缀。
	spillChunkBytes = (256 << 10) - 4
	maxOutputBytes  = 64 << 20
)

// 以四分之一 token 为整数单位，ASCII 占一份，中文等非 ASCII 字符占四份。
func runeUnits(r rune) int {
	if r < utf8.RuneSelf {
		return 1
	}
	return unitsPerToken
}

func textUnits(text string) int {
	units := 0
	for _, r := range text {
		units += runeUnits(r)
	}
	return units
}

type spillStore interface {
	Put(io.Reader) (string, error)
	Verify(string) error
	Open(string) (*os.File, error)
}

// 超出内联预算后通过同步管道写入文件存储，内存只保留首尾窗口。
type toolOutput struct {
	files       spillStore
	head, tail  []byte
	units, size int64
	writer      *io.PipeWriter
	done        chan spillResult
}

type spillResult struct {
	hash string
	err  error
}

func (o *toolOutput) write(text string) error {
	// 进程内提供方可能直接交出非法字符串。逐字节替换，保留连续坏字节的计数。
	if !utf8.ValidString(text) {
		text = string([]rune(text))
	}
	if int64(len(text)) > maxOutputBytes-o.size {
		return errOutputTooLarge
	}
	o.units += int64(textUnits(text))
	o.size += int64(len(text))
	if o.units <= inlineUnits {
		o.head = append(o.head, text...)
		return nil
	}
	if o.writer == nil {
		reader, writer := io.Pipe()
		o.writer = writer
		o.done = make(chan spillResult, 1)
		go func() {
			hash, err := o.files.Put(reader)
			// 文件系统提前失败时也要唤醒可能正在写管道的调用方。
			_ = reader.CloseWithError(err)
			o.done <- spillResult{hash, err}
		}()
		if _, err := o.writer.Write(o.head); err != nil {
			return err
		}
		o.tail = append(o.tail, o.head[max(0, len(o.head)-windowBytes):]...)
		o.head = o.head[:min(len(o.head), windowBytes)]
	}
	if _, err := io.WriteString(o.writer, text); err != nil {
		return err
	}
	o.head = append(o.head, text[:min(len(text), windowBytes-len(o.head))]...)
	if len(text) >= windowBytes {
		o.tail = append(o.tail[:0], text[len(text)-windowBytes:]...)
	} else {
		drop := max(0, len(o.tail)+len(text)-windowBytes)
		o.tail = append(o.tail[drop:], text...)
	}
	return nil
}

// 非正常退出时让 Put 放弃临时文件，并在返回前等到清理结束。
func (o *toolOutput) abort() {
	if o.writer != nil {
		_ = o.writer.CloseWithError(context.Canceled)
		<-o.done
	}
}

func (o *toolOutput) finish() (string, *toolsv1.SpillReference, error) {
	if o.writer == nil {
		return string(o.head), nil, nil
	}
	_ = o.writer.Close()
	result := <-o.done
	o.writer = nil
	if result.err != nil {
		return "", nil, fmt.Errorf("保存工具全文: %w", result.err)
	}
	const notice = "\n… 已截断约 %d token，全文只读引用 %s …\n"
	// 以全文长度的位数为提示留出预算，头尾各半，按实际字符宽度取整。
	upper := (o.units + unitsPerToken - 1) / unitsPerToken
	half := (inlineUnits - textUnits(fmt.Sprintf(notice, upper, result.hash))) / 2
	head, tail := string(o.head), string(o.tail)
	left, right := 0, len(tail)
	omitted := o.units
	for budget := half; left < len(head); {
		r, size := utf8.DecodeRuneInString(head[left:])
		cost := runeUnits(r)
		if cost > budget {
			break
		}
		left += size
		budget -= cost
		omitted -= int64(cost)
	}
	for budget := half; right > 0; {
		r, size := utf8.DecodeLastRuneInString(tail[:right])
		cost := runeUnits(r)
		if cost > budget {
			break
		}
		right -= size
		budget -= cost
		omitted -= int64(cost)
	}
	ref := &toolsv1.SpillReference{Hash: result.hash, SizeBytes: o.size, OmittedTokens: (omitted + unitsPerToken - 1) / unitsPerToken}
	return head[:left] + fmt.Sprintf(notice, ref.GetOmittedTokens(), result.hash) + tail[right:], ref, nil
}

func (h *handler) ReadSpill(req *toolsv1.ReadSpillRequest, stream toolsv1.ToolService_ReadSpillServer) error {
	if err := h.files.Verify(req.GetHash()); err != nil {
		switch {
		case errors.Is(err, filestore.ErrInvalidHash):
			return errSpillInvalid
		case errors.Is(err, fs.ErrNotExist):
			return errs.New("TOOL_SPILL_NOT_FOUND", 404, codes.NotFound, "找不到工具全文")
		case errors.Is(err, filestore.ErrCorrupt):
			return errSpillCorrupt
		default:
			return fmt.Errorf("校验工具全文: %w", err)
		}
	}
	f, err := h.files.Open(req.GetHash())
	if err != nil {
		return fmt.Errorf("打开工具全文: %w", err)
	}
	defer func() { _ = f.Close() }()
	for {
		buf := make([]byte, spillChunkBytes)
		n, err := f.Read(buf)
		if n > 0 {
			if sendErr := stream.Send(&toolsv1.ReadSpillResponse{Data: buf[:n]}); sendErr != nil {
				return fmt.Errorf("发送工具全文: %w", sendErr)
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("读取工具全文: %w", err)
		}
	}
}
