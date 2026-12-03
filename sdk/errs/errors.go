// Package errs 定义跨插件传递、可直接对用户展示的错误。
package errs

import (
	"errors"
	"net/http"
	"strconv"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	domain        = "qisheng"
	httpStatusKey = "http_status"
)

// Error 的字段构造后保持不变。Message 可直接展示给用户。
type Error struct {
	Code       string
	HTTPStatus int
	GRPCCode   codes.Code
	Message    string
}

func New(code string, httpStatus int, grpcCode codes.Code, message string) *Error {
	return &Error{Code: code, HTTPStatus: httpStatus, GRPCCode: grpcCode, Message: message}
}

func (e *Error) Error() string {
	return e.Message
}

// GRPCStatus 将业务错误码和 HTTP 状态写入标准 gRPC 错误详情。
func (e *Error) GRPCStatus() *status.Status {
	st := status.New(e.GRPCCode, e.Message)
	withDetails, err := st.WithDetails(&errdetails.ErrorInfo{
		Domain:   domain,
		Reason:   e.Code,
		Metadata: map[string]string{httpStatusKey: strconv.Itoa(e.HTTPStatus)},
	})
	if err != nil {
		return status.New(codes.Internal, "内部错误")
	}
	return withDetails
}

// FromGRPC 从本项目的错误详情还原业务错误，支持被包装的错误。
func FromGRPC(err error) (*Error, bool) {
	var appErr *Error
	if errors.As(err, &appErr) {
		return appErr, true
	}
	var grpcErr interface{ GRPCStatus() *status.Status }
	if !errors.As(err, &grpcErr) {
		return nil, false
	}
	st := grpcErr.GRPCStatus()
	if st == nil {
		return nil, false
	}
	for _, detail := range st.Details() {
		info, ok := detail.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != domain || info.GetReason() == "" {
			continue
		}
		httpStatus, err := strconv.Atoi(info.GetMetadata()[httpStatusKey])
		if err == nil && httpStatus >= http.StatusBadRequest && httpStatus <= 599 {
			return New(info.GetReason(), httpStatus, st.Code(), st.Message()), true
		}
	}
	return nil, false
}
