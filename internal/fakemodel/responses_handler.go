package fakemodel

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

type responsesItem struct {
	id    string
	kind  string
	index int
	text  strings.Builder
}

func (s *Server) serveResponses(w http.ResponseWriter, r *http.Request, model string, index int) {
	script := s.script.Responses[index]
	if fault := script.Fault; fault != nil {
		switch fault.Kind {
		case FaultHTTP, FaultQuotaExceeded:
			writeChatFault(w, *fault)
			return
		case FaultOverloaded:
			writeChatFault(w, Fault{Kind: FaultHTTP, Status: 529})
			return
		case FaultContextOverflow:
			writeChatError(w, chatError{
				status: http.StatusBadRequest, kind: "invalid_request_error", code: "context_length_exceeded", param: "input",
				message: "The input exceeds the context window of this model.",
			})
			return
		}
	}
	if usage := script.Usage; usage != nil && usage.ThinkingTokens > usage.OutputTokens {
		writeChatError(w, chatError{status: http.StatusInternalServerError, kind: "server_error", message: "Responses 的输出用量必须包含思考用量"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
	sequence := 0
	send := func(eventType string, event map[string]any) {
		event["type"], event["sequence_number"] = eventType, sequence
		sequence++
		payload, err := json.Marshal(event)
		if err != nil {
			panic(err)
		}
		if _, err := w.Write([]byte("event: " + eventType + "\n")); err != nil {
			panic(http.ErrAbortHandler)
		}
		writeChatData(w, controller, payload)
	}

	suffix := "-fake-" + strconv.Itoa(index+1)
	var items []*responsesItem
	start := func(kind, id string) *responsesItem {
		item := &responsesItem{id: id + suffix, kind: kind, index: len(items)}
		items = append(items, item)
		send("response.output_item.added", map[string]any{
			"item": item.payload("in_progress", ""), "output_index": item.index,
		})
		return item
	}
	var reasoning, message *responsesItem
	err := s.replay(r.Context(), script, func(_ int, chunk Chunk) {
		if reasoning == nil && (chunk.Reasoning != "" || script.EncryptedReasoningContent != "") {
			reasoning = start("reasoning", "rs")
		}
		if chunk.Reasoning != "" {
			reasoning.text.WriteString(chunk.Reasoning)
			send("response.reasoning_summary_text.delta", map[string]any{
				"item_id": reasoning.id, "output_index": reasoning.index, "summary_index": 0, "delta": chunk.Reasoning,
			})
		}
		if chunk.Text != "" {
			if message == nil {
				message = start("message", "msg")
			}
			message.text.WriteString(chunk.Text)
			send("response.output_text.delta", map[string]any{
				"item_id": message.id, "output_index": message.index, "content_index": 0, "delta": chunk.Text,
			})
		}
	})
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	if reasoning == nil && script.EncryptedReasoningContent != "" {
		start("reasoning", "rs")
	}

	status, reason := "completed", ""
	switch script.FinishReason {
	case "length":
		status, reason = "incomplete", "max_output_tokens"
	case "content_filter":
		status, reason = "incomplete", "content_filter"
	}
	output := make([]map[string]any, 0, len(items))
	for _, item := range items {
		itemStatus := status
		if item.kind == "reasoning" {
			itemStatus = "completed"
		}
		payload := item.payload(itemStatus, script.EncryptedReasoningContent)
		output = append(output, payload)
		send("response.output_item.done", map[string]any{"item": payload, "output_index": item.index})
	}
	response := map[string]any{"id": "resp" + suffix, "object": "response", "status": status, "model": model, "output": output}
	if reason != "" {
		response["incomplete_details"] = map[string]string{"reason": reason}
	}
	if usage := script.Usage; usage != nil {
		response["usage"] = map[string]any{
			"input_tokens": usage.InputTokens, "output_tokens": usage.OutputTokens,
			"total_tokens":          usage.InputTokens + usage.OutputTokens,
			"input_tokens_details":  map[string]int{"cached_tokens": usage.CachedInputTokens},
			"output_tokens_details": map[string]int{"reasoning_tokens": usage.ThinkingTokens},
		}
	}
	send("response."+status, map[string]any{"response": response})
}

func (item *responsesItem) payload(status, encrypted string) map[string]any {
	payload := map[string]any{"type": item.kind, "id": item.id, "status": status}
	if item.kind == "reasoning" {
		summary := []map[string]string{}
		if item.text.Len() != 0 {
			summary = append(summary, map[string]string{"type": "summary_text", "text": item.text.String()})
		}
		payload["summary"] = summary
		if encrypted != "" {
			payload["encrypted_content"] = encrypted
		}
	} else {
		content := []map[string]any{}
		if item.text.Len() != 0 {
			content = append(content, map[string]any{"type": "output_text", "text": item.text.String(), "annotations": []any{}})
		}
		payload["role"], payload["content"] = "assistant", content
	}
	return payload
}
