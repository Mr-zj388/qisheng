package httpx

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// 头部与正文都限制在远低于内核 4 MiB 上限的范围内。
const (
	maxHeadBytes   = 64 * 1024
	bodyChunkBytes = 32 * 1024
)

// RegisterRouteProvider 将标准 HTTP 处理器登记为插件的路由提供方。
func RegisterRouteProvider(registrar grpc.ServiceRegistrar, handler http.Handler) {
	serverv1.RegisterRouteProviderServer(registrar, &routeProvider{handler: handler})
}

type routeProvider struct {
	serverv1.UnimplementedRouteProviderServer
	handler http.Handler
}

func (p *routeProvider) ServeHTTP(stream serverv1.RouteProvider_ServeHTTPServer) error {
	first, err := stream.Recv()
	if err != nil && err != io.EOF {
		return err
	}
	head := first.GetHead()
	if head == nil || proto.Size(first) > maxHeadBytes || !strings.HasPrefix(head.GetPath(), "/") || head.GetMethod() == "" {
		return status.Error(codes.InvalidArgument, "HTTP 隧道需要有效的请求头部")
	}
	// 派生自 RPC 上下文，保留内核传来的调用方、请求者与取消信号。
	ctx := stream.Context()
	if tracecontext.RequestID(ctx) == "" {
		ctx = tracecontext.WithRequestID(ctx, head.GetRequestId())
	}
	request, err := http.NewRequestWithContext(ctx, head.GetMethod(), head.GetPath(), nil)
	if err != nil || request.URL.Host != "" || request.URL.EscapedPath() != head.GetPath() {
		return status.Error(codes.InvalidArgument, "HTTP 隧道请求目标无效")
	}
	request.URL.RawQuery = head.GetRawQuery()
	request.URL.ForceQuery = head.GetForceQuery()
	request.RequestURI = request.URL.RequestURI()
	request.Header = decodeHeaders(head.GetHeaders())
	request.Host = head.GetHost()
	request.ContentLength = head.GetContentLengthBytes()
	request.Body = http.NoBody
	if head.GetHasBody() {
		request.Body = io.NopCloser(&tunnelBody{stream: stream})
	}
	writer := &tunnelWriter{stream: stream, header: make(http.Header)}
	// 请求由隧道重建，外层 net/http 看不到它解析出的 multipart 临时文件。
	var cleanupErr error
	func() {
		defer func() {
			if request.MultipartForm != nil {
				cleanupErr = request.MultipartForm.RemoveAll()
			}
		}()
		p.handler.ServeHTTP(writer, request)
	}()
	if cleanupErr != nil {
		return errors.Join(writer.err, fmt.Errorf("清理 HTTP 隧道 multipart 临时文件: %w", cleanupErr))
	}
	return writer.FlushError()
}

type tunnelBody struct {
	stream    serverv1.RouteProvider_ServeHTTPServer
	remaining []byte
}

func (b *tunnelBody) Read(dst []byte) (int, error) {
	if len(b.remaining) == 0 {
		frame, err := b.stream.Recv()
		if err != nil {
			return 0, err
		}
		b.remaining = frame.GetBody()
		if len(b.remaining) == 0 || len(b.remaining) > bodyChunkBytes {
			return 0, status.Error(codes.InvalidArgument, "HTTP 隧道请求正文块无效")
		}
	}
	n := copy(dst, b.remaining)
	b.remaining = b.remaining[n:]
	return n, nil
}

type tunnelWriter struct {
	stream serverv1.RouteProvider_ServeHTTPServer
	header http.Header
	head   *serverv1.ResponseHead
	sent   bool
	err    error
}

func (w *tunnelWriter) Header() http.Header { return w.header }

func (w *tunnelWriter) WriteHeader(code int) {
	if w.head != nil || w.err != nil {
		return
	}
	if code < 200 || code > 599 {
		w.err = fmt.Errorf("HTTP 隧道不支持响应状态 %d", code)
		return
	}
	w.head = &serverv1.ResponseHead{StatusCode: int32(code), Headers: encodeHeaders(w.header)}
}

func (w *tunnelWriter) Write(data []byte) (int, error) {
	if w.head == nil {
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	if w.head.GetStatusCode() == http.StatusNoContent || w.head.GetStatusCode() == http.StatusNotModified {
		return 0, http.ErrBodyNotAllowed
	}
	if !w.sent && len(data) > 0 {
		if _, exists := w.head.Headers["Content-Type"]; !exists && w.head.Headers["Content-Encoding"].GetValues() == nil {
			w.head.Headers["Content-Type"] = &serverv1.HeaderValues{Values: []string{http.DetectContentType(data)}}
		}
	}
	if err := w.FlushError(); err != nil {
		return 0, err
	}
	written := 0
	for written < len(data) {
		end := min(written+bodyChunkBytes, len(data))
		frame := &serverv1.ServeHTTPResponse{Frame: &serverv1.ServeHTTPResponse_Body{Body: slices.Clone(data[written:end])}}
		if err := w.stream.Send(frame); err != nil {
			w.err = err
			return written, err
		}
		written = end
	}
	return written, nil
}

func (w *tunnelWriter) Flush() { _ = w.FlushError() }

func (w *tunnelWriter) EnableFullDuplex() error { return nil }

func (w *tunnelWriter) FlushError() error {
	if w.err != nil || w.sent {
		return w.err
	}
	if w.head == nil {
		w.WriteHeader(http.StatusOK)
	}
	frame := &serverv1.ServeHTTPResponse{Frame: &serverv1.ServeHTTPResponse_Head{Head: w.head}}
	if proto.Size(frame) > maxHeadBytes {
		w.err = fmt.Errorf("HTTP 隧道响应头部超过 %d 字节", maxHeadBytes)
		return w.err
	}
	w.err = w.stream.Send(frame)
	w.sent = w.err == nil
	return w.err
}
