package server

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestHTTPRouteStreamsSSE(t *testing.T) {
	logs := newServerLog()
	advance := make(chan struct{}, 1)
	type disconnect struct{ requestErr, writeErr error }
	disconnected := make(chan disconnect, 1)
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream, err := httpx.NewSSEWriter(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		defer stream.Close()
		if id := httpx.LastEventID(r); id != "" {
			if err := stream.WriteEvent(id, "resumed", wrapperspb.String(id)); err != nil {
				t.Error(err)
			}
			return
		}
		if err := stream.WriteEvent("12", "item-started", wrapperspb.Int64(9007199254740993)); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-advance:
		case <-stream.Context().Done():
			return
		}
		if err := stream.WriteEvent("12.37", "item-delta", wrapperspb.String("第一行\n第二行")); err != nil {
			t.Error(err)
			return
		}
		<-stream.Context().Done()
		result := disconnect{r.Context().Err(), stream.WriteEvent("13", "item-completed", wrapperspb.Bool(true))}
		stream.Close()
		disconnected <- result
	}))
	startServer(t, logs, probe)
	client := testClient(t)
	url := await(t, logs.address) + probeAPI + "/stream"
	res, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("SSE 响应头不符：%d %v", res.StatusCode, res.Header)
	}
	reader := bufio.NewReader(res.Body)
	assertSSEFrame(t, reader, "id: 12\nevent: item-started\ndata: \"9007199254740993\"\n\n")
	advance <- struct{}{}
	assertSSEFrame(t, reader, "id: 12.37\nevent: item-delta\ndata: \"第一行\\n第二行\"\n\n")
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if result := await(t, disconnected); !errors.Is(result.requestErr, context.Canceled) || !errors.Is(result.writeErr, context.Canceled) {
		t.Fatalf("断开后应取消插件请求和写入，实际为 %+v", result)
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", "12.37")
	reconnected, err := client.Do(req)
	if body := readHTTP(t, reconnected, err); reconnected.StatusCode != http.StatusOK || body != "id: 12.37\nevent: resumed\ndata: \"12.37\"\n\n" {
		t.Fatalf("重连响应应带回请求头中的续传位置，实际为 %d %q", reconnected.StatusCode, body)
	}
}

func TestHTTPRouteSSEHeadEndsHandler(t *testing.T) {
	logs := newServerLog()
	finished := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+probeAPI+"/stream", func(w http.ResponseWriter, r *http.Request) {
		defer close(finished)
		stream, err := httpx.NewSSEWriter(w, r)
		if errors.Is(err, httpx.ErrSSEHead) {
			return
		}
		if err != nil {
			t.Error(err)
			return
		}
		defer stream.Close()
		<-stream.Context().Done()
	})
	startServer(t, logs, routeProbe(mux))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodHead, await(t, logs.address)+probeAPI+"/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := testClient(t).Do(req)
	if body := readHTTP(t, res, err); res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "text/event-stream" ||
		res.Header.Get("Cache-Control") != "no-store" || body != "" {
		t.Fatalf("HEAD 应只收到 SSE 响应头：%d %v %q", res.StatusCode, res.Header, body)
	}
	await(t, finished)
}

func TestHTTPRouteSSEErrorAbortsResponse(t *testing.T) {
	logs := newServerLog()
	fail := make(chan struct{})
	probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stream, err := httpx.NewSSEWriter(w, r)
		if err != nil {
			t.Error(err)
			return
		}
		defer stream.Close()
		if err := stream.WriteEvent("12", "message", wrapperspb.Bool(true)); err != nil {
			t.Error(err)
			return
		}
		select {
		case <-fail:
		case <-stream.Context().Done():
			return
		}
		stream.Close()
		if err := httpx.WriteError(w, r, errors.New("测试事件源失败")); err != nil {
			t.Error(err)
		}
	}))
	startServer(t, logs, probe)
	res, err := testClient(t).Get(await(t, logs.address) + probeAPI + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	reader := bufio.NewReader(res.Body)
	assertSSEFrame(t, reader, "id: 12\nevent: message\ndata: true\n\n")
	close(fail)
	if body, err := io.ReadAll(reader); len(body) != 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("发生错误后应中止已建立的 SSE 响应：%q (%v)", body, err)
	}
}

func TestHTTPRouteSSEHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// 内存连接保留真实 HTTP 读写，并允许 synctest 推进时钟。
		lifetime, closeListener := context.WithCancel(t.Context())
		defer closeListener()
		listener := &pipeListener{ctx: lifetime, close: closeListener, incoming: make(chan net.Conn)}
		server := &plugin{version: "test"}
		serverUnderTest := testPlugin{manifest: server.Manifest(), start: func(ctx context.Context, host sdk.Host) error {
			return server.start(ctx, host, func(context.Context, string, string) (net.Listener, error) { return listener, nil })
		}}
		send := make(chan struct{}, 1)
		type closedStream struct {
			requestErr error
			output     *sseWriteObserver
		}
		closed := make(chan closedStream, 1)
		probe := routeProbe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			output := &sseWriteObserver{ResponseWriter: w}
			stream, err := httpx.NewSSEWriter(output, r)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				stream.Close()
				closed <- closedStream{r.Context().Err(), output}
			}()
			select {
			case <-send:
			case <-stream.Context().Done():
				return
			}
			if err := stream.WriteEvent("cursor: alpha", "message", wrapperspb.Bool(true)); err != nil {
				t.Error(err)
				return
			}
			<-stream.Context().Done()
		}))
		if err := plugintest.Start(t, plugintest.Options{}, serverUnderTest, sessionProbe(testLoginSessions{}), probe); err != nil {
			t.Fatal(err)
		}
		client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{DialContext: listener.dial}} //egress:exempt 测试通过内存连接驱动隧道。
		t.Cleanup(client.CloseIdleConnections)
		ctx, disconnect := context.WithCancel(t.Context())
		defer disconnect()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listener.Addr().String()+probeAPI+"/stream", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			disconnect()
			_ = res.Body.Close()
		}()
		frames := make(chan string, 4)
		go func() {
			defer close(frames)
			reader := bufio.NewReader(res.Body)
			for {
				frame, err := readSSEFrame(reader)
				if err != nil {
					return
				}
				select {
				case frames <- frame:
				case <-t.Context().Done():
					return
				}
			}
		}()
		assertIdle := func() {
			t.Helper()
			synctest.Wait()
			select {
			case frame := <-frames:
				t.Fatalf("空闲未满 15 秒已收到数据或连接已关闭：%q", frame)
			default:
			}
		}
		assertHeartbeat := func() {
			t.Helper()
			synctest.Wait()
			select {
			case frame := <-frames:
				if !strings.HasPrefix(frame, ":") || strings.Count(frame, "\n") != 2 {
					t.Fatalf("心跳应为一条 SSE 注释，实际为 %q", frame)
				}
			default:
				t.Fatal("空闲 15 秒后未收到心跳")
			}
		}
		time.Sleep(15*time.Second - time.Nanosecond)
		assertIdle()
		time.Sleep(time.Nanosecond)
		assertHeartbeat()

		time.Sleep(5 * time.Second)
		send <- struct{}{}
		synctest.Wait()
		select {
		case frame := <-frames:
			if frame != "id: cursor: alpha\nevent: message\ndata: true\n\n" {
				t.Fatalf("事件不符：%q", frame)
			}
		default:
			t.Fatal("事件未立即送达")
		}
		for range 2 {
			time.Sleep(15*time.Second - time.Nanosecond)
			assertIdle()
			time.Sleep(time.Nanosecond)
			assertHeartbeat()
		}
		disconnect()
		result := await(t, closed)
		if !errors.Is(result.requestErr, context.Canceled) {
			t.Fatalf("断开后应取消插件请求：%v", result.requestErr)
		}
		time.Sleep(15*time.Second + time.Nanosecond)
		synctest.Wait()
		if result.output.writes != 4 {
			t.Fatalf("断开后未停止写入：断开前收到 4 帧，插件共尝试写入 %d 帧", result.output.writes)
		}
	})
}

// 在插件的 HTTP 写入边界观察写入，连接断开后的失败写入也计入。
type sseWriteObserver struct {
	http.ResponseWriter
	writes int
}

func (w *sseWriteObserver) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *sseWriteObserver) Write(data []byte) (int, error) {
	w.writes++
	return w.ResponseWriter.Write(data)
}

func assertSSEFrame(t *testing.T, reader *bufio.Reader, want string) {
	t.Helper()
	if frame, err := readSSEFrame(reader); err != nil || frame != want {
		t.Fatalf("SSE 帧为 %q (%v)，期望 %q", frame, err, want)
	}
}

func readSSEFrame(reader *bufio.Reader) (string, error) {
	var frame strings.Builder
	for {
		line, err := reader.ReadString('\n')
		frame.WriteString(line)
		if err != nil || line == "\n" {
			return frame.String(), err
		}
	}
}
