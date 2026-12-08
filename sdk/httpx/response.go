// Package httpx 提供插件 HTTP 处理器与隧道的适配及响应辅助。
package httpx

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/tracecontext"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

const (
	RequestIDHeader      = "X-Request-Id"
	InternalHeaderPrefix = "X-Qisheng-"
	errorResponseHeaders = "qisheng-http-error-headers-bin"
)

// RequestID 返回当前 HTTP 请求的追踪 ID。
func RequestID(ctx context.Context) string {
	return tracecontext.RequestID(ctx)
}

type response struct {
	Code      int             `json:"code"`
	Message   string          `json:"message"`
	Data      json.RawMessage `json:"data"`
	ErrorCode string          `json:"errorCode,omitempty"`
	TraceID   string          `json:"traceId,omitempty"`
}

// DecodeJSON 用 protojson 解码一个 JSON 请求。调用方按接口需要限制读取大小。
func DecodeJSON(body io.Reader, message proto.Message) error {
	data, err := io.ReadAll(body)
	if err != nil {
		return fmt.Errorf("读取 JSON 请求: %w", err)
	}
	return protojson.Unmarshal(data, message)
}

// WriteJSON 写入统一成功响应。data 为 nil 时响应中的 data 为 null。
func WriteJSON(w http.ResponseWriter, code int, data proto.Message) error {
	var payload json.RawMessage
	if data != nil {
		encoded, err := protojson.Marshal(data)
		if err != nil {
			return fmt.Errorf("编码 JSON 响应: %w", err)
		}
		payload = encoded
	}
	return writeResponse(w, response{Code: code, Message: http.StatusText(code), Data: payload})
}

// WriteError 在隧道插件端结束 RPC 并交由 server 转换，在本地 HTTP 入口直接写响应。
// 插件调用后应结束处理。未写出响应时保留显式设置的响应头，已写出时中止当前响应。
func WriteError(w http.ResponseWriter, r *http.Request, err error) error {
	if writer, ok := w.(*tunnelWriter); ok {
		if writer.err != nil {
			return nil
		}
		writer.err = err
		if writer.sent || len(writer.header) == 0 {
			return nil
		}
		// 用 gRPC 元数据传递头部，让内核和 server 继续按原流程处理 RPC 错误。
		head := &serverv1.ResponseHead{Headers: encodeHeaders(writer.header)}
		if proto.Size(head) > maxHeadBytes {
			return fmt.Errorf("HTTP 隧道错误响应头部超过 %d 字节", maxHeadBytes)
		}
		data, err := proto.Marshal(head)
		if err != nil {
			return fmt.Errorf("编码 HTTP 隧道错误响应头部: %w", err)
		}
		return writer.stream.SetHeader(metadata.Pairs(errorResponseHeaders, string(data)))
	}
	appErr, ok := errs.FromGRPC(err)
	if !ok {
		appErr = errs.New("INTERNAL_ERROR", http.StatusInternalServerError, codes.Internal, "内部错误")
	}
	return writeResponse(w, response{
		Code: appErr.HTTPStatus, Message: appErr.Message, ErrorCode: appErr.Code, TraceID: RequestID(r.Context()),
	})
}

func writeResponse(w http.ResponseWriter, body response) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(body.Code)
	return json.NewEncoder(w).Encode(body)
}
