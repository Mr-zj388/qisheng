package fakemodel_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
)

func TestSnapshotFileAtChatEntry(t *testing.T) {
	file := filepath.Join(t.TempDir(), "conversation.jsonl")
	fake, err := fakemodel.New(fakemodel.Script{
		SnapshotFile: file,
		Responses:    []fakemodel.Response{{}, {}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"读请求体时写入", "下一次读取请求体时覆盖"} {
		body := strings.NewReader(chatBody)
		request := httptest.NewRequest(http.MethodPost, "/chat/completions", body)
		writeFile := sync.OnceFunc(func() {
			if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		})
		request.Body = io.NopCloser(readFunc(func(buffer []byte) (int, error) {
			writeFile()
			return body.Read(buffer)
		}))
		response := httptest.NewRecorder()
		fake.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("聊天应照常完成，实际返回 HTTP %d", response.Code)
		}
	}
	requests := fake.Requests()
	if len(requests) != 2 {
		t.Fatalf("应保留两条请求记录，实际为 %d 条", len(requests))
	}
	first, second := requests[0].Snapshot, requests[1].Snapshot
	if first == nil || first.Error == "" || first.Content != "" {
		t.Fatalf("首轮进入处理器时文件尚未创建：%+v", first)
	}
	if second == nil || second.Error != "" || second.Content != "读请求体时写入" {
		t.Fatalf("第二轮应捕获读取请求体前的文件内容：%+v", second)
	}
	second.Content = "修改调用方的副本"
	if got := fake.Requests()[1].Snapshot.Content; got != "读请求体时写入" {
		t.Fatalf("改动副本影响了保留的请求记录：%q", got)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(buffer []byte) (int, error) { return f(buffer) }
