package tools

import (
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestSpillWindow(t *testing.T) {
	files, err := filestore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	out := toolOutput{files: files}
	defer out.abort()
	frame := strings.Repeat("x", 4096)
	for range 1024 {
		if err := out.write(frame); err != nil {
			t.Fatal(err)
		}
		if out.writer != nil && (len(out.head) > windowBytes || len(out.tail) > windowBytes) {
			t.Fatalf("溢出后窗口超过上限，首尾分别为 %d、%d 字节", len(out.head), len(out.tail))
		}
	}
	inline, ref, err := out.finish()
	if err != nil || ref.GetSizeBytes() != 4<<20 || strings.Count(inline, "x") < 47700 || len(inline) > 48000 {
		t.Fatalf("内联预算使用异常，长度 %d，%v，%v", len(inline), ref, err)
	}
}

func TestSpillByteLimit(t *testing.T) {
	files, err := filestore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	out := toolOutput{files: files}
	defer out.abort()
	frame := strings.Repeat("中", 1<<18)
	for range 85 {
		if err := out.write(frame); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.write(strings.Repeat("x", 1<<18)); err != nil {
		t.Fatal(err)
	}
	if err := out.write("!"); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("超过 64 MiB 应拒绝，得到 %v", err)
	}
}
