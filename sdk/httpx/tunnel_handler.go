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
	"time"

	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// RouteHandler 将远端路由提供方适配为标准 HTTP 处理器。
func RouteHandler(client serverv1.RouteProviderClient, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started, err := forwardHTTP(w, r, client)
		if err == nil || r.Context().Err() != nil {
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

func forwardHTTP(w http.ResponseWriter, r *http.Request, client serverv1.RouteProviderClient) (bool, error) {
	hasBody := r.Body != nil && r.Body != http.NoBody
	requestID := RequestID(r.Context())
	headers := encodeHeaders(r.Header)
	headers[InternalHeaderPrefix+"Request-Id"] = &serverv1.HeaderValues{Values: []string{requestID}}
	head := &serverv1.ServeHTTPRequest{Frame: &serverv1.ServeHTTPRequest_Head{Head: &serverv1.RequestHead{
		Method: r.Method, Path: r.URL.EscapedPath(), RawQuery: r.URL.RawQuery, ForceQuery: r.URL.ForceQuery,
		Headers: headers, RequestId: requestID, Host: r.Host, ContentLengthBytes: r.ContentLength, HasBody: hasBody,
	}}}
	if proto.Size(head) > maxHeadBytes {
		return false, errs.New("REQUEST_HEADER_TOO_LARGE", http.StatusRequestHeaderFieldsTooLarge, codes.ResourceExhausted, "请求头部过大")
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	stream, err := client.ServeHTTP(ctx)
	if err != nil {
		return false, err
	}
	if err := stream.Send(head); err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}

	controller := http.NewResponseController(w)
	if hasBody {
		if err := controller.EnableFullDuplex(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false, fmt.Errorf("启用 HTTP 双向传输: %w", err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			if err := sendBody(stream, r.Body); err != nil && !errors.Is(err, io.EOF) {
				cancel(err)
			}
		}()
		defer func() {
			cancel(nil)
			select {
			case <-done:
			default:
				// 提供方可以提前响应。打断仍在等待上传的读取，再交还连接给 net/http。
				if err := controller.SetReadDeadline(time.Now()); err != nil {
					_ = r.Body.Close()
				}
				<-done
			}
		}()
	} else if err := stream.CloseSend(); err != nil {
		return false, err
	}

	started, err := receiveResponse(w, controller, stream)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil && r.Context().Err() == nil {
			return started, cause
		}
	}
	return started, err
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

func receiveResponse(w http.ResponseWriter, controller *http.ResponseController, stream serverv1.RouteProvider_ServeHTTPClient) (bool, error) {
	first, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return false, fmt.Errorf("HTTP 隧道未返回响应头部")
	}
	if err != nil {
		return false, err
	}
	head := first.GetHead()
	if head == nil || head.GetStatusCode() < 200 || head.GetStatusCode() > 599 || proto.Size(first) > maxHeadBytes {
		return false, fmt.Errorf("HTTP 隧道响应头部无效")
	}
	for name, values := range decodeHeaders(head.GetHeaders()) {
		if !strings.EqualFold(name, RequestIDHeader) && !strings.HasPrefix(strings.ToLower(name), strings.ToLower(InternalHeaderPrefix)) {
			w.Header()[name] = values
		}
	}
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
