// Package fakemodel 按剧本回放模型服务响应，供测试使用。
package fakemodel

import "encoding/json"

type Script struct {
	Models              []string   `json:"models"`
	Responses           []Response `json:"responses"`
	TitleResponses      []Response `json:"titleResponses,omitempty"`
	CompactionResponses []Response `json:"compactionResponses,omitempty"`
	SnapshotFile        string     `json:"snapshotFile,omitempty"`
	// Chat Completions 请求按估算输入和请求声明的输出上限检查窗口。
	ChatContextWindowTokens int `json:"chatContextWindowTokens,omitempty"`
}

// FileSnapshot 保存聊天请求进入处理器时读取的文件内容或读取错误。
type FileSnapshot struct {
	Content string `json:"content"`
	Error   string `json:"error,omitempty"`
}

type Response struct {
	Chunks                    []Chunk `json:"chunks,omitempty"`
	Usage                     *Usage  `json:"usage,omitempty"`
	FinishReason              string  `json:"finishReason,omitempty"`
	OmitDone                  bool    `json:"omitDone,omitempty"`
	DelayMS                   int64   `json:"delayMs,omitempty"`
	Fault                     *Fault  `json:"fault,omitempty"`
	EncryptedReasoningContent string  `json:"encryptedReasoningContent,omitempty"`
}

type Chunk struct {
	BeforeGate string                     `json:"beforeGate,omitempty"`
	Text       string                     `json:"text,omitempty"`
	Reasoning  string                     `json:"reasoning,omitempty"`
	Signature  string                     `json:"signature,omitempty"`
	Fields     map[string]json.RawMessage `json:"fields,omitempty"`
}

type Usage struct {
	InputTokens       int `json:"inputTokens"`
	OutputTokens      int `json:"outputTokens"`
	CachedInputTokens int `json:"cachedInputTokens,omitempty"`
	ThinkingTokens    int `json:"thinkingTokens,omitempty"`
}

type FaultKind string

const (
	FaultHTTP            FaultKind = "http"
	FaultContextOverflow FaultKind = "contextOverflow"
	FaultQuotaExceeded   FaultKind = "quotaExceeded"
	FaultDisconnect      FaultKind = "disconnect"
	FaultIdle            FaultKind = "idle"
	FaultOverloaded      FaultKind = "overloaded"
)

type Fault struct {
	Kind        FaultKind `json:"kind"`
	Status      int       `json:"status,omitempty"`
	RetryAfter  string    `json:"retryAfter,omitempty"`
	AfterChunks int       `json:"afterChunks,omitempty"`
}
