package fakemodel

import (
	"encoding/json"
	"strings"
)

// 与会话插件的标题提示开头一致。只检查各协议传递系统指令的位置。
const titlePromptPrefix = "根据用户的提问生成一个便于识别会话的简短标题"

type modelRequest struct {
	Model             string            `json:"model"`
	Contents          []json.RawMessage `json:"contents"`
	Instructions      string            `json:"instructions"`
	System            json.RawMessage   `json:"system"`
	SystemInstruction struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	} `json:"systemInstruction"`
	Messages []requestMessage `json:"messages"`
	Input    json.RawMessage  `json:"input"`
}

type requestMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

func (r modelRequest) requestsTitle(path string, gemini bool) bool {
	if gemini {
		for _, part := range r.SystemInstruction.Parts {
			if isTitlePrompt(part.Text) {
				return true
			}
		}
		return false
	}
	switch path {
	case "/responses":
		return isTitlePrompt(r.Instructions)
	case "/v1/messages":
		return hasTitlePrompt(r.System)
	default:
		for _, message := range r.Messages {
			if (message.Role == "system" || message.Role == "developer") && hasTitlePrompt(message.Content) {
				return true
			}
		}
		return false
	}
}

func hasTitlePrompt(content json.RawMessage) bool {
	var text string
	if err := json.Unmarshal(content, &text); err == nil {
		return isTitlePrompt(text)
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(content, &blocks); err == nil {
		for _, block := range blocks {
			if isTitlePrompt(block.Text) {
				return true
			}
		}
	}
	return false
}

func isTitlePrompt(text string) bool {
	return strings.HasPrefix(strings.TrimSpace(text), titlePromptPrefix)
}
