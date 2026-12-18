package tools_test

import (
	"crypto/sha256"
	"fmt"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestSpill(t *testing.T) {
	dir := t.TempDir()
	full := "头部" + strings.Repeat("甲乙😀a", 460000) + "尾部"
	var hash string
	t.Run("头尾预算", func(t *testing.T) {
		p := static("demo", definition("demo_text"))
		p.run = func(stream toolsv1.ToolProvider_ExecuteToolServer, req *toolsv1.Execution) error {
			text := full
			switch req.GetCallId() {
			case "exact":
				text = strings.Repeat("中", 12000)
			case "ascii":
				text = strings.Repeat("a", 48000)
			case "above":
				text = strings.Repeat("中", 12001)
			}
			for len(text) > 0 {
				size := min(256<<10, len(text))
				for size < len(text) && !utf8.RuneStart(text[size]) {
					size--
				}
				if err := stream.Send(&toolsv1.ExecuteToolResponse{Frame: &toolsv1.ExecuteToolResponse_Text{Text: text[:size]}}); err != nil {
					return err
				}
				text = text[size:]
			}
			return nil
		}
		client := start(t, dir, p)
		for _, id := range []string{"exact", "ascii", "above", "large"} {
			c := call("demo_text")
			c.CallId = id
			response, err := client.CallTool(t.Context(), &toolsv1.CallToolRequest{Call: c})
			if err != nil || response.GetResult() == nil {
				t.Fatal(err)
			}
			ref := response.GetSpill()
			if id == "exact" || id == "ascii" {
				if ref != nil {
					t.Fatalf("恰在预算内不应截断 %v", ref)
				}
				continue
			}
			if ref == nil || ref.GetOmittedTokens() <= 0 {
				t.Fatal("缺少截断引用")
			}
			text := response.GetResult().GetContent()[0].GetText().GetText()
			units := 0
			for _, r := range text {
				units++
				if r >= 128 {
					units += 3
				}
			}
			if units > 48000 || !strings.Contains(text, ref.GetHash()) || !strings.Contains(text, "截断") {
				t.Fatalf("截断提示或长度不符 %d", units)
			}
			if id == "large" {
				hash = ref.GetHash()
				if hash != fmt.Sprintf("%x", sha256.Sum256([]byte(full))) || ref.GetSizeBytes() != int64(len(full)) || !strings.HasPrefix(text, "头部甲乙") || !strings.HasSuffix(text, "😀a尾部") {
					t.Fatalf("引用或正文不符 %v", ref)
				}
			}
		}
	})
	if hash == "" {
		return
	}
	t.Run("重启后跨帧读回全文", func(t *testing.T) {
		client := start(t, dir)
		stream, err := client.ReadSpill(t.Context(), &toolsv1.ReadSpillRequest{Hash: hash})
		if err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		for {
			part, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil || proto.Size(part) > 256<<10 {
				t.Fatalf("分块 %d，%v", proto.Size(part), err)
			}
			got.Write(part.GetData())
		}
		if got.String() != full {
			t.Fatalf("读回 %d 字节", got.Len())
		}
		for _, bad := range []string{"../../private", strings.Repeat("a", 64)} {
			s, err := client.ReadSpill(t.Context(), &toolsv1.ReadSpillRequest{Hash: bad})
			if err == nil {
				_, err = s.Recv()
			}
			if status.Code(err) != codes.InvalidArgument && status.Code(err) != codes.NotFound {
				t.Fatalf("无效引用 %v", err)
			}
		}
	})
}
