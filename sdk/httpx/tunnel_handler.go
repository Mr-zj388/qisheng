package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// RouteHandler 将远端路由提供方适配为标准 HTTP 处理器。
func RouteHandler(client serverv1.RouteProviderClient, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started, err := forwardHTTP(w, r, client)
		if err == nil {
			return
		}
		if started {
			logger.ErrorContext(r.Context(), "HTTP 隧道响应中断", "request_id", RequestID(r.Context()), "error", err)
			panic(http.ErrAbortHandler)
		}
		if _, ok := errs.FromGRPC(err); !ok {
			switch status.Code(err) {
			case codes.Canceled, codes.Unavailable:
				err = errs.New("SERVICE_UNAVAILABLE", http.StatusServiceUnavailable, codes.Unavailable, "插件暂不可用")
			default:
				logger.ErrorContext(r.Context(), "HTTP 隧道调用失败", "request_id", RequestID(r.Context()), "error", err)
			}
		}
		if err := WriteError(w, r, err); err != nil {
			logger.DebugContext(r.Context(), "写入 HTTP 错误响应失败", "request_id", RequestID(r.Context()), "error", err)
		}
	})
}

func forwardHTTP(w http.ResponseWriter, r *http.Request, client serverv1.RouteProviderClient) (started bool, err error) {
	hasBody := r.Body != nil && r.Body != http.NoBody
	requestID := RequestID(r.Context())
	headers := encodeHeaders(r.Header)
	headers[InternalHeaderPrefix+"Request-Id"] = &serverv1.HeaderValues{Values: []string{requestID}}
	// 和请求 ID 一样，内部 nonce 不受外部 Connection 头指定的逐跳字段影响。
	if nonce := CSPNonce(r); nonce != "" {
		headers[CSPNonceHeader] = &serverv1.HeaderValues{Values: []string{nonce}}
	}
	head := &serverv1.ServeHTTPRequest{Frame: &serverv1.ServeHTTPRequest_Head{Head: &serverv1.RequestHead{
		Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery,
		Headers: headers, RequestId: requestID, Host: r.Host, ContentLengthBytes: r.ContentLength, HasBody: hasBody,
	}}}
	if proto.Size(head) > maxHeadBytes {
		return false, errs.New("REQUEST_HEADER_TOO_LARGE", http.StatusRequestHeaderFieldsTooLarge, codes.ResourceExhausted, "请求头部过大")
	}
	requestCtx := r.Context()
	parent := requestCtx
	expectContinue := hasBody && r.ProtoMajor == 1 && slices.ContainsFunc(strings.Split(r.Header.Get("Expect"), ","), func(value string) bool {
		return strings.EqualFold(strings.TrimSpace(value), "100-continue")
	})
	if expectContinue {
		parent = context.WithoutCancel(parent)
	}
	ctx, cancel := context.WithCancelCause(parent)
	stopClientCancel := func() bool { return false }
	if expectContinue {
		// HTTP/1.1 的读取截止时间也会取消请求上下文。需要在本地主动中断前断开此转发。
		stopClientCancel = context.AfterFunc(requestCtx, func() { cancel(requestCtx.Err()) })
	}
	controller := http.NewResponseController(w)
	var upload *bodyUpload
	var interruptedLocally bool
	defer func() {
		// 在清理上传前判断客户端是否断开，保留已经收到的业务错误。
		if !interruptedLocally && requestCtx.Err() != nil {
			err = nil
		}
		stopClientCancel()
		cancel(nil)
		if upload != nil {
			upload.interrupt(controller, nil)
			<-upload.done
		}
	}()
	stream, err := client.ServeHTTP(ctx)
	if err != nil {
		return false, err
	}
	if err := stream.Send(head); err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}

	if hasBody {
		if err := controller.EnableFullDuplex(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false, fmt.Errorf("启用 HTTP 双向传输: %w", err)
		}
		upload = &bodyUpload{body: r.Body, done: make(chan struct{})}
		go func() {
			defer close(upload.done)
			if err := sendBody(stream, upload); err != nil && !errors.Is(err, io.EOF) {
				cancel(err)
			}
		}()
	} else if err := stream.CloseSend(); err != nil {
		return false, err
	}

	beforeResponse := func() {
		if expectContinue {
			// net/http 在首次写出最终响应时会锁住 Expect 请求的正文，先结束上传读取。
			upload.interrupt(controller, func() {
				interruptedLocally = stopClientCancel() && requestCtx.Err() == nil
			})
		}
	}
	started, err = receiveResponse(w, controller, stream, beforeResponse)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return started, cause
		}
	}
	return started, err
}

type bodyUpload struct {
	body     io.ReadCloser
	done     chan struct{}
	stopping atomic.Bool
}

func (u *bodyUpload) Read(data []byte) (int, error) {
	if u.stopping.Load() {
		return 0, io.EOF
	}
	n, err := u.body.Read(data)
	if u.stopping.Load() {
		return n, io.EOF
	}
	return n, err
}

func (u *bodyUpload) interrupt(controller *http.ResponseController, beforeInterrupt func()) {
	if u.stopping.Swap(true) {
		return
	}
	select {
	case <-u.done:
		return
	default:
	}
	if beforeInterrupt != nil {
		beforeInterrupt()
	}
	// 先唤醒阻塞在网络读取的 goroutine。随后关闭正文，等待 net/http 交还读锁。
	_ = controller.SetReadDeadline(time.Now())
	_ = u.body.Close()
}

func sendBody(stream serverv1.RouteProvider_ServeHTTPClient, body io.Reader) error {
	buffer := make([]byte, bodyChunkBytes)
	for {
		n, err := body.Read(buffer)
		if n > 0 {
			frame := &serverv1.ServeHTTPRequest{Frame: &serverv1.ServeHTTPRequest_Body{Body: slices.Clone(buffer[:n])}}
			if err := stream.Send(frame); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return stream.CloseSend()
		}
		if err != nil {
			return errs.New("INVALID_REQUEST_BODY", http.StatusBadRequest, codes.InvalidArgument, "无法读取请求正文")
		}
	}
}

func receiveResponse(w http.ResponseWriter, controller *http.ResponseController, stream serverv1.RouteProvider_ServeHTTPClient, beforeResponse func()) (bool, error) {
	first, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return false, fmt.Errorf("HTTP 隧道未返回响应头部")
	}
	if err != nil {
		md, _ := stream.Header()
		if values := md.Get(errorResponseHeaders); len(values) == 1 && len(values[0]) <= maxHeadBytes {
			var head serverv1.ResponseHead
			if proto.Unmarshal([]byte(values[0]), &head) == nil {
				headers := decodeHeaders(head.GetHeaders())
				// 错误正文由 server 重新生成，原响应的长度和编码不适用。
				headers.Del("Content-Length")
				headers.Del("Content-Encoding")
				copyResponseHeaders(w.Header(), headers)
			}
		}
		return false, err
	}
	head := first.GetHead()
	if head == nil || head.GetStatusCode() < 200 || head.GetStatusCode() > 599 || proto.Size(first) > maxHeadBytes {
		return false, fmt.Errorf("HTTP 隧道响应头部无效")
	}
	copyResponseHeaders(w.Header(), decodeHeaders(head.GetHeaders()))
	beforeResponse()
	w.WriteHeader(int(head.GetStatusCode()))
	for {
		if err := controller.Flush(); err != nil {
			return true, fmt.Errorf("发送 HTTP 隧道响应: %w", err)
		}
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return true, err
		}
		body := frame.GetBody()
		if len(body) == 0 || len(body) > bodyChunkBytes {
			return true, fmt.Errorf("HTTP 隧道响应正文块无效")
		}
		if _, err := w.Write(body); err != nil {
			return true, fmt.Errorf("写入 HTTP 隧道响应: %w", err)
		}
	}
}

func copyResponseHeaders(dst, src http.Header) {
	for name, values := range src {
		if !strings.EqualFold(name, RequestIDHeader) && !strings.HasPrefix(strings.ToLower(name), strings.ToLower(InternalHeaderPrefix)) {
			dst[name] = values
		}
	}
}
