package fakemodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
)

func (s *Server) listAnthropicModels(w http.ResponseWriter) {
	data := make([]map[string]string, 0, len(s.script.Models))
	page := map[string]any{"has_more": false, "first_id": nil, "last_id": nil}
	for _, id := range s.script.Models {
		data = append(data, map[string]string{"id": id, "display_name": id, "type": "model", "created_at": "2026-01-01T00:00:00Z"})
	}
	if len(data) > 0 {
		page["first_id"] = s.script.Models[0]
		page["last_id"] = s.script.Models[len(data)-1]
	}
	page["data"] = data
	writeChatJSON(w, http.StatusOK, page)
}

func (s *Server) serveAnthropicMessages(w http.ResponseWriter, r *http.Request, model string, index int) {
	response := s.script.Responses[index]
	if fault := response.Fault; fault != nil {
		if fault.RetryAfter != "" {
			w.Header().Set("Retry-After", fault.RetryAfter)
		}
		switch fault.Kind {
		case FaultHTTP:
			writeAnthropicHTTPFault(w, fault.Status)
			return
		case FaultContextOverflow:
			writeAnthropicError(w, http.StatusBadRequest, "invalid_request_error", "prompt is too long: 5000 tokens > 4096 maximum")
			return
		case FaultQuotaExceeded:
			writeAnthropicError(w, http.StatusPaymentRequired, "billing_error", "假模型额度已用尽")
			return
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	send := func(kind string, fields map[string]any) {
		if fields == nil {
			fields = map[string]any{}
		}
		fields["type"] = kind
		payload, err := json.Marshal(fields)
		if err != nil {
			panic(err)
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, payload); err != nil {
			panic(http.ErrAbortHandler)
		}
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	message := map[string]any{
		"id": "msg_fake_" + strconv.Itoa(index+1), "type": "message", "role": "assistant",
		"model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil,
	}
	if response.Usage != nil {
		message["usage"] = map[string]int{"input_tokens": response.Usage.InputTokens, "output_tokens": 0}
	}
	send("message_start", map[string]any{"message": message})
	blockIndex := -1
	var blockKind string
	stopBlock := func() {
		if blockKind != "" {
			send("content_block_stop", map[string]any{"index": blockIndex})
		}
	}
	sendDelta := func(kind, field, value string) {
		if blockKind != kind {
			stopBlock()
			blockIndex++
			blockKind = kind
			block := map[string]string{"type": kind, kind: ""}
			if kind == "thinking" {
				block["signature"] = ""
			}
			send("content_block_start", map[string]any{
				"index": blockIndex, "content_block": block,
			})
		}
		send("content_block_delta", map[string]any{
			"index": blockIndex, "delta": map[string]string{"type": field + "_delta", field: value},
		})
	}
	err := s.replay(r.Context(), response, func(_ int, chunk Chunk) {
		if chunk.Reasoning != "" {
			sendDelta("thinking", "thinking", chunk.Reasoning)
		}
		if chunk.Signature != "" {
			sendDelta("thinking", "signature", chunk.Signature)
		}
		if chunk.Text != "" {
			sendDelta("text", "text", chunk.Text)
		}
	})
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	if response.Fault != nil && response.Fault.Kind == FaultOverloaded {
		send("error", map[string]any{"error": map[string]string{"type": "overloaded_error", "message": "Overloaded"}})
		return
	}
	stopBlock()
	reason := response.FinishReason
	switch reason {
	case "", "stop":
		reason = "end_turn"
	case "length":
		reason = "max_tokens"
	case "content_filter":
		reason = "refusal"
	case "tool_calls":
		reason = "tool_use"
	}
	delta := map[string]any{"delta": map[string]any{"stop_reason": reason, "stop_sequence": nil}}
	if response.Usage != nil {
		delta["usage"] = map[string]int{"output_tokens": response.Usage.OutputTokens}
	}
	send("message_delta", delta)
	send("message_stop", nil)
}

func writeAnthropicHTTPFault(w http.ResponseWriter, status int) {
	kind := "api_error"
	switch status {
	case http.StatusBadRequest:
		kind = "invalid_request_error"
	case http.StatusUnauthorized:
		kind = "authentication_error"
	case http.StatusForbidden:
		kind = "permission_error"
	case http.StatusNotFound:
		kind = "not_found_error"
	case http.StatusTooManyRequests:
		kind = "rate_limit_error"
	case 529:
		kind = "overloaded_error"
	}
	writeAnthropicError(w, status, kind, "假模型按剧本返回错误")
}

func writeAnthropicError(w http.ResponseWriter, status int, kind, message string) {
	writeChatJSON(w, status, map[string]any{"type": "error", "error": map[string]string{
		"type": kind, "message": message,
	}})
}
