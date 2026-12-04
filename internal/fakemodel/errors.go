package fakemodel

import (
	"net/http"
)

type chatError struct {
	status  int
	message string
	kind    string
	param   string
	code    string
}

func writeChatFault(w http.ResponseWriter, fault Fault) {
	if fault.RetryAfter != "" {
		w.Header().Set("Retry-After", fault.RetryAfter)
	}
	var failure chatError
	switch fault.Kind {
	case FaultContextOverflow:
		failure = chatError{
			status: http.StatusBadRequest, kind: "invalid_request_error", code: "context_length_exceeded", param: "messages",
			message: "This model's maximum context length is 4096 tokens. However, your messages resulted in 5000 tokens. Please reduce the length of the messages.",
		}
	case FaultQuotaExceeded:
		failure = chatError{
			status: http.StatusTooManyRequests, kind: "insufficient_quota", code: "insufficient_quota",
			message: "You exceeded your current quota, please check your plan and billing details.",
		}
	default:
		failure = chatError{status: fault.Status, kind: "invalid_request_error"}
		switch fault.Status {
		case http.StatusBadRequest:
			failure.message, failure.code = "Invalid request.", "invalid_request"
		case http.StatusUnauthorized:
			failure.message, failure.code = "Incorrect API key provided.", "invalid_api_key"
		case http.StatusForbidden:
			failure.message, failure.code = "You do not have access to this model.", "permission_denied"
		case http.StatusNotFound:
			failure.message, failure.code = "The model does not exist or you do not have access to it.", "model_not_found"
		case http.StatusTooManyRequests:
			failure.message, failure.kind, failure.code = "Rate limit reached.", "rate_limit_error", "rate_limit_exceeded"
		default:
			failure.message, failure.kind = "The server had an error while processing your request.", "server_error"
		}
	}
	writeChatError(w, failure)
}

func writeChatError(w http.ResponseWriter, failure chatError) {
	// 各家客户端从提供方的 error 对象读取错误类型与原因码。
	var param, code *string
	if failure.param != "" {
		param = &failure.param
	}
	if failure.code != "" {
		code = &failure.code
	}
	writeChatJSON(w, failure.status, map[string]any{"error": map[string]any{
		"message": failure.message, "type": failure.kind, "param": param, "code": code,
	}})
}
