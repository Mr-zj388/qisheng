package llmapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
)

const maxUpstreamErrorBytes = 64 << 10

type upstreamError struct {
	Code    string `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
}

func modelFailure(code commonv1.ModelErrorCode, hasOutput bool) *commonv1.RunFinished {
	var message string
	var retryable bool
	switch code {
	case commonv1.ModelErrorCode_MODEL_AUTH_FAILED:
		message = "模型服务拒绝了 API Key，请检查模型服务的配置"
	case commonv1.ModelErrorCode_MODEL_QUOTA_EXCEEDED:
		message = "模型服务的额度已用尽，请检查账户额度"
	case commonv1.ModelErrorCode_MODEL_RATE_LIMITED:
		message, retryable = "模型服务请求过于频繁，请稍后再试", true
	case commonv1.ModelErrorCode_MODEL_SERVER_ERROR:
		message, retryable = "模型服务暂时无法处理请求，请稍后再试", true
	case commonv1.ModelErrorCode_MODEL_TIMEOUT:
		message, retryable = "等待模型服务响应超时", true
	case commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR:
		message, retryable = "无法建立或完成与模型服务的连接", true
	case commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW:
		message = "当前对话超过模型的上下文限制"
	case commonv1.ModelErrorCode_MODEL_NOT_FOUND:
		message = "模型服务中找不到所选模型，请检查模型 ID"
	default:
		message = "模型服务拒绝了本次请求，请检查模型配置"
	}
	return &commonv1.RunFinished{
		Status: commonv1.RunStatus_RUN_STATUS_FAILED,
		Error:  &commonv1.RunError{Code: code.String(), Message: message, Retryable: retryable, HasOutput: hasOutput},
	}
}

func transportFailure(ctx context.Context, err error, hasOutput bool) *commonv1.RunFinished {
	networkErr, isNetworkErr := errors.AsType[net.Error](err)
	if errors.Is(context.Cause(ctx), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (isNetworkErr && networkErr.Timeout()) {
		return modelFailure(commonv1.ModelErrorCode_MODEL_TIMEOUT, hasOutput)
	}
	return modelFailure(commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, hasOutput)
}

func readUpstreamError(response *http.Response) upstreamError {
	var body struct {
		Error upstreamError `json:"error"`
	}
	// 只识别结构化原因，避免在日志或界面回显上游正文。
	_ = json.NewDecoder(io.LimitReader(response.Body, maxUpstreamErrorBytes)).Decode(&body)
	return body.Error
}

func classifyResponse(response *http.Response) *commonv1.RunFinished {
	finished := modelFailure(classifyUpstream(response.StatusCode, readUpstreamError(response)), false)
	if finished.GetError().GetRetryable() {
		finished.Error.RetryAfterMs = retryAfter(response.Header.Get("Retry-After"), time.Now())
	}
	return finished
}

func classifyUpstream(status int, upstream upstreamError) commonv1.ModelErrorCode {
	for _, reason := range []string{upstream.Code, upstream.Type} {
		switch strings.ToLower(reason) {
		case "invalid_api_key", "authentication_error", "invalid_authentication":
			return commonv1.ModelErrorCode_MODEL_AUTH_FAILED
		case "insufficient_quota", "billing_hard_limit_reached":
			return commonv1.ModelErrorCode_MODEL_QUOTA_EXCEEDED
		case "model_not_found":
			return commonv1.ModelErrorCode_MODEL_NOT_FOUND
		case "context_length_exceeded", "context_window_exceeded":
			return commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW
		case "rate_limit_exceeded", "rate_limit_error":
			return commonv1.ModelErrorCode_MODEL_RATE_LIMITED
		case "timeout_error":
			return commonv1.ModelErrorCode_MODEL_TIMEOUT
		case "server_error", "internal_server_error":
			return commonv1.ModelErrorCode_MODEL_SERVER_ERROR
		}
	}
	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return commonv1.ModelErrorCode_MODEL_AUTH_FAILED
	case status == http.StatusPaymentRequired:
		return commonv1.ModelErrorCode_MODEL_QUOTA_EXCEEDED
	case status == http.StatusProxyAuthRequired:
		return commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR
	case status == http.StatusNotFound:
		return commonv1.ModelErrorCode_MODEL_NOT_FOUND
	case status == http.StatusTooManyRequests:
		return commonv1.ModelErrorCode_MODEL_RATE_LIMITED
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return commonv1.ModelErrorCode_MODEL_TIMEOUT
	case status == http.StatusRequestEntityTooLarge:
		return commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW
	case status >= http.StatusInternalServerError:
		return commonv1.ModelErrorCode_MODEL_SERVER_ERROR
	default:
		return commonv1.ModelErrorCode_MODEL_INVALID_REQUEST
	}
}

func retryAfter(value string, now time.Time) int64 {
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		return int64(seconds) * 1000
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(0, at.Sub(now).Milliseconds())
	}
	return 0
}
