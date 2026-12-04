package llmapi

import (
	"encoding/json"
	"fmt"
	"strings"
)

type chatReasoningReplay struct {
	value chatReplay
	// 只在同一详情条目内拼接文本。其他字段保留收到的原始 JSON。
	fields map[string]json.RawMessage
	field  string
	text   strings.Builder
}

func (replay *chatReasoningReplay) add(delta chatReplay) error {
	if replay.value.Field == "" {
		replay.value.Field = delta.Field
	}
	if presentJSON(delta.ReasoningOpaque) {
		replay.value.ReasoningOpaque = delta.ReasoningOpaque
	}
	if presentJSON(delta.ExtraContent) {
		replay.value.ExtraContent = delta.ExtraContent
	}
	for _, detail := range delta.ReasoningDetails {
		if err := replay.addDetail(detail); err != nil {
			return err
		}
	}
	return nil
}

func (replay *chatReasoningReplay) addDetail(raw json.RawMessage) error {
	var next map[string]json.RawMessage
	// 非文本详情（包括密文和厂商扩展）逐个保留。
	_ = json.Unmarshal(raw, &next)
	var field string
	switch string(next["type"]) {
	case `"reasoning.text"`:
		field = "text"
	case `"reasoning.summary"`:
		field = "summary"
	}
	var text string
	invalid := presentJSON(next[field]) && json.Unmarshal(next[field], &text) != nil
	currentIndex, nextIndex := replay.fields["index"], next["index"]
	sameIndex := !presentJSON(currentIndex) || !presentJSON(nextIndex) || string(currentIndex) == string(nextIndex)
	if field == "" || invalid || field != replay.field || !sameIndex {
		if err := replay.flushDetail(); err != nil {
			return err
		}
	}
	if field == "" || invalid {
		replay.value.ReasoningDetails = append(replay.value.ReasoningDetails, raw)
		return nil
	}
	if replay.fields == nil {
		replay.fields = next
		replay.field = field
	} else {
		for key, value := range next {
			existing := replay.fields[key]
			if key != field && (!presentJSON(existing) || string(existing) == `""`) {
				replay.fields[key] = value
			}
		}
	}
	replay.text.WriteString(text)
	return nil
}

func (replay *chatReasoningReplay) flushDetail() error {
	if replay.fields == nil {
		return nil
	}
	replay.fields[replay.field], _ = json.Marshal(replay.text.String())
	detail, err := json.Marshal(replay.fields)
	if err != nil {
		return fmt.Errorf("编码 Chat Completions 推理详情: %w", err)
	}
	replay.value.ReasoningDetails = append(replay.value.ReasoningDetails, detail)
	replay.fields, replay.field = nil, ""
	replay.text.Reset()
	return nil
}
