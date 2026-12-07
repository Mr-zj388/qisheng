package fakemodel

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var gateName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func snapshotScript(script Script) (Script, error) {
	if script.ChatContextWindowTokens < 0 {
		return Script{}, fmt.Errorf("chatContextWindowTokens 不能为负数")
	}
	script.Models = slices.Clone(script.Models)
	for i, model := range script.Models {
		if strings.TrimSpace(model) == "" {
			return Script{}, fmt.Errorf("models[%d] 不能为空", i)
		}
	}
	var err error
	script.Responses, err = snapshotResponses("responses", script.Responses)
	if err != nil {
		return Script{}, err
	}
	script.TitleResponses, err = snapshotResponses("titleResponses", script.TitleResponses)
	if err != nil {
		return Script{}, err
	}
	script.CompactionResponses, err = snapshotResponses("compactionResponses", script.CompactionResponses)
	if err != nil {
		return Script{}, err
	}
	return script, nil
}

func snapshotResponses(field string, responses []Response) ([]Response, error) {
	responses = slices.Clone(responses)
	for i := range responses {
		response := &responses[i]
		if response.DelayMS < 0 || response.DelayMS > math.MaxInt64/int64(time.Millisecond) {
			return nil, fmt.Errorf("%s[%d].delayMs 超出范围", field, i)
		}
		if response.Usage != nil {
			usage := *response.Usage
			if usage.InputTokens < 0 || usage.OutputTokens < 0 || usage.InputTokens > math.MaxInt-usage.OutputTokens ||
				usage.CachedInputTokens < 0 || usage.CachedInputTokens > usage.InputTokens ||
				usage.ThinkingTokens < 0 {
				return nil, fmt.Errorf("%s[%d].usage 超出范围", field, i)
			}
			response.Usage = &usage
		}
		if response.Fault != nil {
			fault := *response.Fault
			if err := assertFault(&fault, len(response.Chunks)); err != nil {
				return nil, fmt.Errorf("%s[%d].fault: %w", field, i, err)
			}
			response.Fault = &fault
		}
		response.Chunks = slices.Clone(response.Chunks)
		for j := range response.Chunks {
			chunk := &response.Chunks[j]
			if chunk.BeforeGate != "" && !gateName.MatchString(chunk.BeforeGate) {
				return nil, fmt.Errorf("%s[%d].chunks[%d].beforeGate 只允许英文字母、数字、短横线和下划线", field, i, j)
			}
			fields := make(map[string]json.RawMessage, len(chunk.Fields))
			for key, value := range chunk.Fields {
				if !json.Valid(value) {
					return nil, fmt.Errorf("%s[%d].chunks[%d].fields[%q] 不是有效 JSON", field, i, j, key)
				}
				fields[key] = slices.Clone(value)
			}
			chunk.Fields = fields
		}
	}
	return responses, nil
}

func assertFault(fault *Fault, chunkCount int) error {
	switch fault.Kind {
	case FaultHTTP:
		switch fault.Status {
		case http.StatusTooManyRequests:
			if fault.RetryAfter == "" {
				fault.RetryAfter = "1"
			}
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		default:
			if fault.Status < 500 || fault.Status > 599 {
				return fmt.Errorf("不支持 HTTP 状态 %d", fault.Status)
			}
		}
		if fault.RetryAfter != "" {
			_, secondsErr := strconv.ParseUint(fault.RetryAfter, 10, 32)
			if _, dateErr := http.ParseTime(fault.RetryAfter); dateErr != nil && secondsErr != nil {
				return fmt.Errorf("retryAfter 必须是秒数或 HTTP 日期")
			}
		}
	case FaultContextOverflow, FaultQuotaExceeded:
	case FaultDisconnect, FaultIdle, FaultOverloaded:
		if fault.AfterChunks < 0 || fault.AfterChunks > chunkCount {
			return fmt.Errorf("afterChunks 必须在 0 到 %d 之间", chunkCount)
		}
	default:
		return fmt.Errorf("未知故障类型 %q", fault.Kind)
	}
	return nil
}
