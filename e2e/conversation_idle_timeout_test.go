//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
)

func TestConversationRetriesIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream, err := fakemodel.New(fakemodel.Script{
			Models: []string{"demo"},
			Responses: []fakemodel.Response{
				{Fault: &fakemodel.Fault{Kind: fakemodel.FaultIdle}},
				{Chunks: []fakemodel.Chunk{{Text: "超时重试后的回答"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "超时重试会话"}}, FinishReason: "stop"},
			},
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
		transport := startFakeModelOnPipe(t, upstream)
		dataDir := t.TempDir()
		api, _ := launchReliabilityPlugins(t, llmapi.NewWithTransportForTest("test", transport), dataDir, reliabilityOptions{})
		api.register(t, "")
		path, _ := api.ask(t)
		synctest.Wait()
		if count := len(upstream.Requests()); count != 1 {
			t.Fatalf("假模型收到 %d 次初始请求，期望 1 次", count)
		}

		time.Sleep(300*time.Second - time.Nanosecond)
		synctest.Wait()
		if snapshot := api.get(t, path); snapshot.GetActiveRetry() != nil || snapshot.GetActiveRunId() == "" || len(upstream.Requests()) != 1 {
			t.Fatalf("空闲未满 300 秒，运行应继续等候首次响应：%v", snapshot)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		retry := api.get(t, path).GetActiveRetry()
		if retry.GetError().GetCode() != "MODEL_TIMEOUT" || !retry.GetError().GetRetryable() || retry.GetAttempt() != 1 {
			t.Fatalf("流空闲超时未安排可重试的计划：%v", retry)
		}
		journal, err := os.ReadFile(conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/")))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(journal, []byte(`"type":"retry_scheduled"`)) != 1 ||
			!bytes.Contains(journal, []byte(`"code":"MODEL_TIMEOUT"`)) || len(upstream.Requests()) != 1 {
			t.Fatalf("发出第二次请求前应已记录唯一的超时重试计划：%s", journal)
		}
		time.Sleep(time.Duration(retry.GetDelayMs()) * time.Millisecond)
		synctest.Wait()
		snapshot := api.get(t, path)
		requests := upstream.Requests()
		if len(requests) != 3 || !bytes.Equal(requests[0].Body, requests[1].Body) ||
			snapshot.GetLastRun().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("应沿相同上下文发出第二次请求并成功结束，实际请求 %d 次：%v", len(requests), snapshot)
		}
	})
}

// 内存连接保留 net/http 的 SSE 编解码，使套接字不妨碍假时钟推进。
func startFakeModelOnPipe(t *testing.T, upstream http.Handler) *http.Transport {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	listener := &modelPipeListener{ctx: ctx, cancel: cancel, incoming: make(chan net.Conn)}
	server := &httptest.Server{Listener: listener, Config: &http.Server{Handler: upstream}}
	server.Start()
	t.Cleanup(server.Close)
	return &http.Transport{DialContext: listener.dial}
}

type modelPipeListener struct {
	ctx      context.Context
	cancel   context.CancelFunc
	incoming chan net.Conn
}

func (l *modelPipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.incoming:
		return conn, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

func (l *modelPipeListener) Close() error { l.cancel(); return nil }

func (l *modelPipeListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345}
}

func (l *modelPipeListener) dial(ctx context.Context, _, _ string) (_ net.Conn, err error) {
	client, server := net.Pipe()
	select {
	case l.incoming <- server:
		return client, nil
	case <-ctx.Done():
		err = ctx.Err()
	case <-l.ctx.Done():
		err = net.ErrClosed
	}
	_ = client.Close()
	_ = server.Close()
	return nil, err
}
