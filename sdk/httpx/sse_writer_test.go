package httpx_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestSSEWriterRejectsInvalidFrames(t *testing.T) {
	response := httptest.NewRecorder()
	stream, err := httpx.NewSSEWriter(response, httptest.NewRequest(http.MethodGet, "/events", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	for _, tc := range []struct {
		name, id, event string
		message         proto.Message
	}{
		{"ID 含换行", "12\ndata: extra", "delta", wrapperspb.Bool(true)},
		{"ID 含 NUL", "12\x00", "delta", wrapperspb.Bool(true)},
		{"ID 不是 UTF-8", "\xff", "delta", wrapperspb.Bool(true)},
		{"事件类型含换行", "12", "delta\rdata: extra", wrapperspb.Bool(true)},
		{"事件类型不是 UTF-8", "12", "\xff", wrapperspb.Bool(true)},
		{"消息编码失败", "12", "delta", wrapperspb.String("\xff")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := stream.WriteEvent(tc.id, tc.event, tc.message); err == nil {
				t.Fatal("无效事件应返回错误")
			}
		})
	}
	if err := stream.WriteEvent("12", "delta", wrapperspb.Bool(true)); err != nil {
		t.Fatal(err)
	}
	if body := response.Body.String(); body != "id: 12\nevent: delta\ndata: true\n\n" {
		t.Fatalf("响应应只包含有效事件：%q", body)
	}
}

func TestSSEWriterStopsAfterHeartbeatWriteFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		response := &failedSSEOutput{ResponseRecorder: httptest.NewRecorder()}
		stream, err := httpx.NewSSEWriter(response, httptest.NewRequest(http.MethodGet, "/events", nil))
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		time.Sleep(15 * time.Second)
		synctest.Wait()
		if err := context.Cause(stream.Context()); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("心跳写入失败应结束 SSE 上下文并保留原因：%v", err)
		}
		if err := stream.WriteEvent("13", "delta", wrapperspb.Bool(true)); !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("后续写入应返回原始失败原因：%v", err)
		}
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if response.writes != 1 {
			t.Fatalf("出错后应停止写入，实际写入 %d 次", response.writes)
		}
	})
}

type failedSSEOutput struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *failedSSEOutput) WriteString(string) (int, error) {
	w.writes++
	return 0, io.ErrClosedPipe
}
