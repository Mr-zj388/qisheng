package fakemodel

import (
	"encoding/json"

	"github.com/Mr-zj388/qisheng/internal/modelcontext"
)

func (r modelRequest) requestsCompaction(path string, gemini bool) bool {
	if gemini {
		var last struct {
			Role  string
			Parts []struct{ Text string }
		}
		return len(r.Contents) != 0 &&
			json.Unmarshal(r.Contents[len(r.Contents)-1], &last) == nil &&
			last.Role == "user" && len(last.Parts) != 0 &&
			last.Parts[len(last.Parts)-1].Text == modelcontext.CompactionInstruction
	}
	messages := r.Messages
	if path == "/responses" {
		if err := json.Unmarshal(r.Input, &messages); err != nil {
			return false
		}
	}
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		return false
	}
	content := messages[len(messages)-1].Content
	var text string
	if err := json.Unmarshal(content, &text); err == nil {
		return text == modelcontext.CompactionInstruction
	}
	// Anthropic 会把连续的用户消息并成一个消息，指令仍是最后一个文本块。
	var blocks []struct{ Text string }
	return json.Unmarshal(content, &blocks) == nil && len(blocks) != 0 &&
		blocks[len(blocks)-1].Text == modelcontext.CompactionInstruction
}
