package tools

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"unicode/utf8"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/filestore"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
)

const (
	inlineTokens  = 12000
	unitsPerToken = 4
	// 留出 Protobuf 字段标签与长度前缀。
	spillChunkBytes = (256 << 10) - 4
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

func (h *handler) inline(text string) (string, *toolsv1.SpillReference, error) {
	units := textUnits(text)
	if units <= inlineTokens*unitsPerToken {
		return text, nil, nil
	}
	hash, err := h.files.Put(strings.NewReader(text))
	if err != nil {
		return "", nil, fmt.Errorf("保存工具全文: %w", err)
	}
	const notice = "\n… 已截断约 %d token，全文只读引用 %s …\n"
	// 以全文长度的位数为提示留出预算，头尾各半，在字符边界切分。
	upper := (units + unitsPerToken - 1) / unitsPerToken
	half := (inlineTokens*unitsPerToken - textUnits(fmt.Sprintf(notice, upper, hash))) / 2
	budget := half
	left, right := 0, len(text)
	for _, r := range text {
		cost := runeUnits(r)
		if cost > budget {
			break
		}
		left += utf8.RuneLen(r)
		budget -= cost
	}
	budget = half
	for right > left {
		r, size := utf8.DecodeLastRuneInString(text[:right])
		cost := runeUnits(r)
		if cost > budget {
			break
		}
		right -= size
		budget -= cost
	}
	omitted := (units - textUnits(text[:left]) - textUnits(text[right:]) + unitsPerToken - 1) / unitsPerToken
	ref := &toolsv1.SpillReference{Hash: hash, SizeBytes: int64(len(text)), OmittedTokens: int64(omitted)}
	return text[:left] + fmt.Sprintf(notice, omitted, hash) + text[right:], ref, nil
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
