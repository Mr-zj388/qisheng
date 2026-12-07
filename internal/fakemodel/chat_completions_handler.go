package fakemodel

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"
)

type chatChunk struct {
	ID      string       `json:"id"`
	Object  string       `json:"object"`
	Created int64        `json:"created"`
	Model   string       `json:"model"`
	Choices []chatChoice `json:"choices"`
	Usage   *chatUsage   `json:"usage,omitempty"`
}

type chatChoice struct {
	Index        int            `json:"index"`
	Delta        map[string]any `json:"delta"`
	FinishReason *string        `json:"finish_reason"`
}

type chatUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

func exceedsChatWindow(body []byte, window int) bool {
	var request struct {
		Messages            []struct{ Role, Content string }
		MaxTokens           int `json:"max_tokens"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return true
	}
	tokens := max(request.MaxTokens, request.MaxCompletionTokens)
	for _, message := range request.Messages {
		var units int
		for _, char := range message.Content {
			units++
			if char > 0xffff {
				units++
			}
		}
		tokens += (units+3)/4 + 4
		if message.Role != "system" && message.Role != "developer" {
			tokens += 4
		}
	}
	return tokens > window
}

func (s *Server) listChatModels(w http.ResponseWriter) {
	type model struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	data := make([]model, 0, len(s.script.Models))
	for _, id := range s.script.Models {
		data = append(data, model{ID: id, Object: "model", OwnedBy: "fakemodel"})
	}
	writeChatJSON(w, http.StatusOK, struct {
		Object string  `json:"object"`
		Data   []model `json:"data"`
	}{Object: "list", Data: data})
}

func (s *Server) serveChatCompletion(w http.ResponseWriter, r *http.Request, model string, index int, response Response) {
	if fault := response.Fault; fault != nil {
		switch fault.Kind {
		case FaultHTTP, FaultContextOverflow, FaultQuotaExceeded:
			writeChatFault(w, *fault)
			return
		case FaultOverloaded:
			writeChatFault(w, Fault{Kind: FaultHTTP, Status: 529})
			return
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	controller := http.NewResponseController(w)
	if err := controller.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
	frame := chatChunk{
		ID: "chatcmpl-fake-" + strconv.Itoa(index+1), Object: "chat.completion.chunk",
		Created: time.Now().Unix(), Model: model,
	}
	err := s.replay(r.Context(), response, func(i int, chunk Chunk) {
		delta := make(map[string]any, len(chunk.Fields)+3)
		for key, value := range chunk.Fields {
			delta[key] = value
		}
		if i == 0 {
			delta["role"] = "assistant"
		}
		if chunk.Reasoning != "" {
			delta["reasoning_content"] = chunk.Reasoning
		}
		if chunk.Text != "" {
			delta["content"] = chunk.Text
		}
		frame.Choices = []chatChoice{{Delta: delta}}
		writeChatEvent(w, controller, frame)
	})
	if err != nil {
		// 中止 HTTP 响应，客户端能区分断流和正常结束。
		panic(http.ErrAbortHandler)
	}
	if response.FinishReason != "" {
		delta := map[string]any{}
		if len(response.Chunks) == 0 {
			delta["role"] = "assistant"
		}
		frame.Choices = []chatChoice{{Delta: delta, FinishReason: &response.FinishReason}}
		writeChatEvent(w, controller, frame)
	}
	if usage := response.Usage; usage != nil {
		frame.Choices = []chatChoice{}
		frame.Usage = &chatUsage{PromptTokens: usage.InputTokens, CompletionTokens: usage.OutputTokens, TotalTokens: usage.InputTokens + usage.OutputTokens}
		writeChatEvent(w, controller, frame)
	}
	if !response.OmitDone {
		writeChatData(w, controller, []byte("[DONE]"))
	}
}

func writeChatEvent(w http.ResponseWriter, controller *http.ResponseController, frame any) {
	payload, err := json.Marshal(frame)
	if err != nil {
		panic(err)
	}
	writeChatData(w, controller, payload)
}

func writeChatData(w http.ResponseWriter, controller *http.ResponseController, payload []byte) {
	if _, err := w.Write(append(append([]byte("data: "), payload...), '\n', '\n')); err != nil {
		panic(http.ErrAbortHandler)
	}
	if err := controller.Flush(); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func writeChatJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		panic(http.ErrAbortHandler)
	}
}
