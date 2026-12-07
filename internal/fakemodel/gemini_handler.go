package fakemodel

import (
	"math"
	"net/http"
	"strings"
)

func (s *Server) listGeminiModels(w http.ResponseWriter) {
	models := make([]map[string]any, 0, len(s.script.Models))
	for _, id := range s.script.Models {
		models = append(models, map[string]any{
			"name": "models/" + id, "displayName": id, "supportedGenerationMethods": []string{"generateContent", "countTokens"},
		})
	}
	writeChatJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) serveGemini(w http.ResponseWriter, r *http.Request, response Response) {
	if fault := response.Fault; fault != nil {
		switch fault.Kind {
		case FaultHTTP, FaultContextOverflow, FaultQuotaExceeded:
			writeGeminiFault(w, *fault)
			return
		case FaultOverloaded:
			writeGeminiError(w, http.StatusServiceUnavailable, "UNAVAILABLE", "假模型已过载")
			return
		}
	}
	if usage := response.Usage; usage != nil && usage.InputTokens+usage.OutputTokens > math.MaxInt-usage.ThinkingTokens {
		writeGeminiError(w, http.StatusInternalServerError, "INTERNAL", "Gemini 的总用量超出范围")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
	err := s.replay(r.Context(), response, func(_ int, chunk Chunk) {
		part := make(map[string]any, len(chunk.Fields)+2)
		for key, value := range chunk.Fields {
			part[key] = value
		}
		parts := make([]map[string]any, 0, 2)
		if chunk.Reasoning != "" {
			if chunk.Text == "" {
				part["text"], part["thought"] = chunk.Reasoning, true
			} else {
				parts = append(parts, map[string]any{"text": chunk.Reasoning, "thought": true})
			}
		}
		if chunk.Text != "" {
			part["text"] = chunk.Text
		}
		if len(part) != 0 {
			parts = append(parts, part)
		}
		writeChatEvent(w, controller, map[string]any{"candidates": []any{map[string]any{
			"index": 0, "content": map[string]any{"role": "model", "parts": parts},
		}}})
	})
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	frame := make(map[string]any)
	if response.FinishReason != "" {
		reason := strings.ToUpper(response.FinishReason)
		switch reason {
		case "LENGTH":
			reason = "MAX_TOKENS"
		case "CONTENT_FILTER":
			reason = "SAFETY"
		}
		frame["candidates"] = []any{map[string]any{"index": 0, "finishReason": reason}}
	}
	if usage := response.Usage; usage != nil {
		frame["usageMetadata"] = map[string]int{
			"promptTokenCount": usage.InputTokens, "candidatesTokenCount": usage.OutputTokens,
			"cachedContentTokenCount": usage.CachedInputTokens, "thoughtsTokenCount": usage.ThinkingTokens,
			"totalTokenCount": usage.InputTokens + usage.OutputTokens + usage.ThinkingTokens,
		}
	}
	if len(frame) > 0 {
		writeChatEvent(w, controller, frame)
	}
}

func writeGeminiFault(w http.ResponseWriter, fault Fault) {
	if fault.RetryAfter != "" {
		w.Header().Set("Retry-After", fault.RetryAfter)
	}
	switch fault.Kind {
	case FaultContextOverflow:
		writeGeminiError(w, http.StatusBadRequest, "INVALID_ARGUMENT", "The input token count (5000) exceeds the maximum number of tokens allowed (4096).")
		return
	case FaultQuotaExceeded:
		writeChatJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]any{
			"code": http.StatusTooManyRequests, "status": "RESOURCE_EXHAUSTED", "message": "模型服务的额度已用尽",
			"details": []map[string]string{{
				"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "RESOURCE_QUOTA_EXCEEDED", "domain": "googleapis.com",
			}},
		}})
		return
	}
	status, message := "INTERNAL", "模型服务暂时无法处理请求"
	switch fault.Status {
	case http.StatusBadRequest:
		status, message = "INVALID_ARGUMENT", "请求无效"
	case http.StatusUnauthorized:
		status, message = "UNAUTHENTICATED", "API Key 无效"
	case http.StatusForbidden:
		status, message = "PERMISSION_DENIED", "没有访问权限"
	case http.StatusNotFound:
		status, message = "NOT_FOUND", "找不到模型"
	case http.StatusTooManyRequests:
		status, message = "RESOURCE_EXHAUSTED", "请求过于频繁"
	case http.StatusServiceUnavailable:
		status = "UNAVAILABLE"
	case http.StatusGatewayTimeout:
		status = "DEADLINE_EXCEEDED"
	}
	writeGeminiError(w, fault.Status, status, message)
}

func writeGeminiError(w http.ResponseWriter, code int, status, message string) {
	writeChatJSON(w, code, map[string]any{"error": map[string]any{
		"code": code, "status": status, "message": message,
	}})
}
