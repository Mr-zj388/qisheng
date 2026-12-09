//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestChatCompletionsCompatibility(t *testing.T) {
	fixture := newChatContract(t, []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Reasoning: "先思考", Fields: map[string]json.RawMessage{"reasoning": json.RawMessage(`"重复增量"`)}}, {Reasoning: "再核对", Text: "最终回答"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "关闭思考后作答"}}, Usage: &fakemodel.Usage{InputTokens: 3, OutputTokens: 2}},
		{Chunks: []fakemodel.Chunk{{Text: "缺少结束原因"}}},
		{Chunks: []fakemodel.Chunk{{Text: "文本式回放"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "默认思考"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "模型能力关闭思考"}}, FinishReason: "stop"},
	})
	ref := fixture.register(t, "deepseek", `{}`)
	question := chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_USER, "问题")
	prior := chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT, "旧回答")
	start, finish, items, _ := fixture.chat(t, &modelsv1.ChatRequest{Model: ref, ThinkingLevel: "high", SystemPrompt: "系统提示", MaxOutputTokens: 128, Items: []*commonv1.ConversationItem{question, prior}})
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || len(items) != 2 ||
		items[0].GetThinking().GetText() != "先思考再核对" || items[1].GetMessage().GetContent()[0].GetText().GetText() != "最终回答" ||
		!slices.Equal(start, []string{"thinking:先思考", "thinking:再核对", "text:最终回答"}) {
		t.Fatalf("思考和回答流不符：%v，%v，%v", start, finish, items)
	}
	fixture.assertRequest(t, 0, `{"model":"deepseek-flash","messages":[{"role":"system","content":"系统提示"},{"role":"user","content":"问题"},{"role":"assistant","content":"旧回答","reasoning_content":""}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128,"thinking":{"type":"enabled"},"reasoning_effort":"high"}`)

	history := append([]*commonv1.ConversationItem{question}, items...)
	request := &modelsv1.ChatRequest{Model: ref, ThinkingLevel: "none", SystemPrompt: "系统提示", MaxOutputTokens: 128, Items: history}
	fixture.update(t, ref, `{"supportsDeveloperRole":true,"supportsReasoningEffort":false,"supportsUsageInStreaming":false,"maxTokensField":"max_completion_tokens","requiresReasoningContentOnAssistantMessages":false,"supportsFinishReason":false}`)
	_, finish, _, usage := fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || usage.GetTotalTokens() != 5 {
		t.Fatalf("缺省结束原因或自动返回的用量不符：%v，%v", finish, usage)
	}
	fixture.assertRequest(t, 1, `{"model":"deepseek-flash","messages":[{"role":"developer","content":"系统提示"},{"role":"user","content":"问题"},{"role":"assistant","content":"最终回答"}],"stream":true,"max_completion_tokens":128,"thinking":{"type":"disabled"}}`)

	request.ThinkingLevel = "max"
	fixture.update(t, ref, `{"supportsReasoningEffort":false}`)
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetError().GetCode() != "MODEL_TRANSPORT_ERROR" || !finish.GetError().GetHasOutput() {
		t.Fatalf("缺少必需的结束原因未报告断流：%v", finish)
	}
	fixture.assertRequest(t, 2, `{"model":"deepseek-flash","messages":[{"role":"system","content":"系统提示"},{"role":"user","content":"问题"},{"role":"assistant","content":"最终回答","reasoning_content":"先思考再核对"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128,"thinking":{"type":"enabled"}}`)

	fixture.update(t, ref, `{"requiresThinkingAsText":true,"requiresReasoningContentOnAssistantMessages":false}`)
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("文本式回放失败：%v", finish)
	}
	fixture.assertRequest(t, 3, `{"model":"deepseek-flash","messages":[{"role":"system","content":"系统提示"},{"role":"user","content":"问题"},{"role":"assistant","content":[{"type":"text","text":"先思考再核对"},{"type":"text","text":"最终回答"}]}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128,"thinking":{"type":"enabled"},"reasoning_effort":"max"}`)

	request.ThinkingLevel = ""
	fixture.update(t, ref, `{}`)
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("默认档位请求失败：%v", finish)
	}
	fixture.assertRequest(t, 4, `{"model":"deepseek-flash","messages":[{"role":"system","content":"系统提示"},{"role":"user","content":"问题"},{"role":"assistant","content":"最终回答","reasoning_content":"先思考再核对"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128}`)

	path := modelProvidersAPI + "/" + ref.GetProviderId() + "/models?modelId=" + url.QueryEscape(ref.GetModelId())
	fixture.settingsCall(t, http.MethodPut, path, `{"name":"仅回答模型","isEnabled":true,"capabilityOverrides":{"thinking":{}}}`, http.StatusOK)
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("关闭模型思考能力后的请求失败：%v", finish)
	}
	fixture.assertRequest(t, 5, `{"model":"deepseek-flash","messages":[{"role":"system","content":"系统提示"},{"role":"user","content":"问题"},{"role":"assistant","content":"最终回答","reasoning_content":"先思考再核对"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128,"thinking":{"type":"disabled"}}`)
}

func TestChatCompletionsReplayAfterProviderAddressChange(t *testing.T) {
	fixture := newChatContract(t, []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Reasoning: "旧网关思考", Text: "公开回答", Fields: map[string]json.RawMessage{
			"reasoning_details": json.RawMessage(`[{"type":"reasoning.encrypted","data":"旧网关密文"}]`),
		}}}, FinishReason: "stop"},
	})
	ref := fixture.register(t, "openrouter", `{}`)
	request := &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 128}
	_, finish, history, _ := fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || len(history) != 2 {
		t.Fatalf("旧网关未返回思考和回答：%v，%v", finish, history)
	}
	next, err := fakemodel.New(fakemodel.Script{Responses: []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Text: "新网关收到请求"}}, FinishReason: "stop"},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(next)
	defer server.Close()
	fixture.settingsCall(t, http.MethodPut, modelProvidersAPI+"/"+ref.GetProviderId(), fmt.Sprintf(
		`{"name":"新网关","baseUrl":%q,"protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS"}`, server.URL), http.StatusOK)
	request.Items = history
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("改址后的请求失败：%v", finish)
	}
	fixture.server = next
	fixture.assertRequest(t, 0, fmt.Sprintf(`{"model":%q,"messages":[{"role":"assistant","content":"公开回答"}],"stream":true,"max_tokens":128}`, ref.GetModelId()))
}

func TestChatCompletionsNeedsStreamEndMarker(t *testing.T) {
	fixture := newChatContract(t, []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Reasoning: "先思考"}, {Text: "正常回答"}}},
		{Chunks: []fakemodel.Chunk{{Reasoning: "半截思考"}, {Text: "半截回答"}}, OmitDone: true},
		{Chunks: []fakemodel.Chunk{{Text: "有结束原因"}}, FinishReason: "stop", OmitDone: true},
	})
	ref := fixture.register(t, "deepseek", `{"supportsFinishReason":false}`)
	request := &modelsv1.ChatRequest{Model: ref}
	_, finish, items, _ := fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || len(items) != 2 {
		t.Fatalf("收到 DONE 的流应成功：%v，%v", finish, items)
	}
	deltas, finish, items, _ := fixture.chat(t, request)
	if !slices.Equal(deltas, []string{"thinking:半截思考", "text:半截回答"}) ||
		finish.GetError().GetCode() != "MODEL_TRANSPORT_ERROR" || !finish.GetError().GetHasOutput() || len(items) != 0 {
		t.Fatalf("完整 SSE 帧之后的普通 EOF 应报告断流：%v，%v，%v", deltas, finish, items)
	}
	_, finish, items, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || len(items) != 1 {
		t.Fatalf("收到结束原因的流应成功：%v，%v", finish, items)
	}
}

func TestChatCompletionsOmitsThinkingWithoutAnAnswer(t *testing.T) {
	fixture := newChatContract(t, []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{{Reasoning: "只有思考"}}, FinishReason: "length"},
		{Chunks: []fakemodel.Chunk{{Text: "下一轮回答"}}, FinishReason: "stop"},
	})
	ref := fixture.register(t, "deepseek", `{"requiresThinkingAsText":true}`)
	question := chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_USER, "首轮提问")
	request := &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 128, Items: []*commonv1.ConversationItem{question}}
	_, finish, output, _ := fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_LENGTH || len(output) != 1 || output[0].GetThinking().GetText() != "只有思考" {
		t.Fatalf("未复现只有思考的输出：%v，%v", finish, output)
	}
	request.Items = append(request.Items, output[0], chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_USER, "第二轮提问"))
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("第二轮请求失败：%v", finish)
	}
	fixture.assertRequest(t, 1, `{"model":"deepseek-flash","messages":[{"role":"user","content":"首轮提问"},{"role":"user","content":"第二轮提问"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128}`)
}

func TestChatCompletionsPresetThinkingReplay(t *testing.T) {
	for _, example := range []struct {
		name, preset, field, maxTokens string
		streamOptions                  string
	}{
		{"Kimi 无可选档位仍回传历史", "kimi", "reasoning_content", "max_completion_tokens", `,"stream_options":{"include_usage":true}`},
		{"OpenRouter 字符串回放", "openrouter", "reasoning", "max_tokens", ""},
	} {
		t.Run(example.name, func(t *testing.T) {
			fixture := newChatContract(t, []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Reasoning: "历史思考", Text: "先前回答"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "再次回答"}}, FinishReason: "stop"},
			})
			ref := fixture.register(t, example.preset, `{}`)
			request := &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 128}
			_, finish, output, _ := fixture.chat(t, request)
			if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
				t.Fatalf("模型未返回历史：%v", finish)
			}
			if example.preset == "kimi" {
				path := modelProvidersAPI + "/" + ref.GetProviderId() + "/models?modelId=" + url.QueryEscape(ref.GetModelId())
				fixture.settingsCall(t, http.MethodPut, path, `{"name":"清空档位","isEnabled":true,"capabilityOverrides":{"thinking":{}}}`, http.StatusOK)
			}
			request.Items = output
			_, finish, _, _ = fixture.chat(t, request)
			if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
				t.Fatalf("历史回放失败：%v", finish)
			}
			fixture.assertRequest(t, 1, fmt.Sprintf(`{"model":%q,"messages":[{"role":"assistant","content":"先前回答",%q:"历史思考"}],"stream":true,%q:128%s}`,
				ref.GetModelId(), example.field, example.maxTokens, example.streamOptions))
		})
	}
}

func TestChatCompletionsReasoningDetailsFragments(t *testing.T) {
	const fragments = 1024
	chunks := slices.Repeat([]fakemodel.Chunk{{Fields: map[string]json.RawMessage{
		"reasoning_details": json.RawMessage(`[{"type":"reasoning.text","index":0,"text":"甲"}]`),
	}}}, fragments)
	chunks = append(chunks, fakemodel.Chunk{Fields: map[string]json.RawMessage{
		"reasoning_details": json.RawMessage(`[{"type":"reasoning.text","index":0,"signature":"签名","vendor_field":{"value":9007199254740993}}]`),
	}})
	chunks = append(chunks, slices.Repeat([]fakemodel.Chunk{{Fields: map[string]json.RawMessage{
		"reasoning_details": json.RawMessage(`[{"type":"reasoning.summary","index":1,"summary":"乙"}]`),
	}}}, fragments)...)
	chunks = append(chunks, fakemodel.Chunk{Text: "公开回答"})
	fixture := newChatContract(t, []fakemodel.Response{
		{Chunks: chunks, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "回放成功"}}, FinishReason: "stop"},
	})
	ref := fixture.register(t, "openrouter", `{}`)
	request := &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 128}
	deltas, finish, output, _ := fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP || len(output) != 2 ||
		output[0].GetThinking() == nil || output[0].GetThinking().GetText() != "" ||
		!slices.Equal(deltas, []string{"text:公开回答"}) {
		t.Fatalf("纯专有数据思考条目不符：%v，%v，%v", deltas, finish, output)
	}
	request.Items = output
	_, finish, _, _ = fixture.chat(t, request)
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("分片回放失败：%v", finish)
	}
	fixture.assertRequest(t, 1, fmt.Sprintf(`{"model":%q,"messages":[{"role":"assistant","content":"公开回答","reasoning_details":[{"type":"reasoning.text","index":0,"text":%q,"signature":"签名","vendor_field":{"value":9007199254740993}},{"type":"reasoning.summary","index":1,"summary":%q}]}],"stream":true,"max_tokens":128}`,
		ref.GetModelId(), strings.Repeat("甲", fragments), strings.Repeat("乙", fragments)))
}

func TestChatCompletionsPreservesModelSpecificReplay(t *testing.T) {
	fixture := newChatContract(t, []fakemodel.Response{
		{Chunks: []fakemodel.Chunk{
			{Fields: map[string]json.RawMessage{
				"reasoning":         json.RawMessage(`"私有思考"`),
				"reasoning_details": json.RawMessage(`[{"type":"reasoning.text","index":0,"text":"甲","format":"opaque-v1"},{"type":"reasoning.encrypted","index":1,"data":"加密数据","vendor_field":{"value":9007199254740993}}]`),
				"tool_calls":        json.RawMessage(`[{"index":0,"id":"call_upstream","function":{"name":"lookup","arguments":"{\"key\":"},"extra_content":{"google":{"thought_signature":"原始签名"}}}]`),
			}},
			{Text: "公开回答", Fields: map[string]json.RawMessage{
				"reasoning_details": json.RawMessage(`[{"type":"reasoning.summary","index":2,"summary":"乙"}]`),
				"tool_calls":        json.RawMessage(`[{"index":0,"function":{"arguments":"1}"}}]`),
			}},
			{Fields: map[string]json.RawMessage{"reasoning_details": json.RawMessage(`[{"type":"reasoning.summary","index":2,"summary":"丙"}]`)}},
		}, FinishReason: "tool_calls"},
		{Chunks: []fakemodel.Chunk{{Fields: map[string]json.RawMessage{"reasoning_text": json.RawMessage(`"补充思考"`)}, Text: "同模型后续"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "新模型后续"}}, FinishReason: "stop"},
		{Chunks: []fakemodel.Chunk{{Text: "回放补充思考"}}, FinishReason: "stop"},
	})
	first := fixture.register(t, "deepseek", `{"thinkingFormat":"openrouter","requiresReasoningContentOnAssistantMessages":false}`)
	second := &commonv1.ModelRef{ProviderId: first.GetProviderId(), ModelId: "deepseek-v4-pro"}
	start, finish, output, _ := fixture.chat(t, &modelsv1.ChatRequest{Model: first, ThinkingLevel: "high", MaxOutputTokens: 128})
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_TOOL_CALLS || len(output) != 3 ||
		!slices.Equal(start, []string{"thinking:私有思考", "text:公开回答"}) ||
		!proto.Equal(output[0].GetProviderData().GetModel(), first) || !proto.Equal(output[2].GetProviderData().GetModel(), first) ||
		output[2].GetToolCall().GetArguments().GetFields()["key"].GetNumberValue() != 1 {
		t.Fatalf("专有数据、分片工具调用或思考事件不符：%v，%v，%v", start, output, finish)
	}
	fixture.assertRequest(t, 0, `{"model":"deepseek-flash","messages":[],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128,"reasoning":{"effort":"high"}}`)
	localID := output[2].GetToolCall().GetCallId()
	toolResult := &commonv1.ConversationItem{Content: &commonv1.ConversationItem_ToolResult{ToolResult: &commonv1.ToolResultItem{
		CallId: localID, Content: chatContractMessage(commonv1.MessageRole_MESSAGE_ROLE_USER, "工具结果").GetMessage().GetContent(),
	}}}
	history := append(output, toolResult)
	_, finish, sameModelOutput, _ := fixture.chat(t, &modelsv1.ChatRequest{Model: first, Items: history, MaxOutputTokens: 128})
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("同模型回放失败：%v", finish)
	}
	fixture.assertRequest(t, 1, `{"model":"deepseek-flash","messages":[{"role":"assistant","content":"公开回答","reasoning_details":[{"type":"reasoning.text","index":0,"text":"甲","format":"opaque-v1"},{"type":"reasoning.encrypted","index":1,"data":"加密数据","vendor_field":{"value":9007199254740993}},{"type":"reasoning.summary","index":2,"summary":"乙丙"}],"tool_calls":[{"id":"call_upstream","type":"function","function":{"name":"lookup","arguments":"{\"key\":1}"},"extra_content":{"google":{"thought_signature":"原始签名"}}}]},{"role":"tool","tool_call_id":"call_upstream","content":"工具结果"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128}`)
	_, finish, _, _ = fixture.chat(t, &modelsv1.ChatRequest{Model: second, Items: history, MaxOutputTokens: 128})
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("跨模型回放失败：%v", finish)
	}
	fixture.assertRequest(t, 2, fmt.Sprintf(`{"model":"deepseek-v4-pro","messages":[{"role":"assistant","content":"公开回答","tool_calls":[{"id":%q,"type":"function","function":{"name":"lookup","arguments":"{\"key\":1}"}}]},{"role":"tool","tool_call_id":%q,"content":"工具结果"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128}`, localID, localID))
	_, finish, _, _ = fixture.chat(t, &modelsv1.ChatRequest{Model: first, Items: sameModelOutput, MaxOutputTokens: 128})
	if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
		t.Fatalf("回放非标准思考字段失败：%v", finish)
	}
	fixture.assertRequest(t, 3, `{"model":"deepseek-flash","messages":[{"role":"assistant","content":"同模型后续","reasoning_text":"补充思考"}],"stream":true,"stream_options":{"include_usage":true},"max_tokens":128}`)
}

func TestChatCompletionsThinkingFormatsAndPresetDefaults(t *testing.T) {
	tests := []struct {
		name, preset, compatibility, level, fields string
	}{
		{"Kimi 强度", "kimi", `{}`, "high", `"stream_options":{"include_usage":true},"max_completion_tokens":128,"reasoning_effort":"high"`},
		{"智谱保留思考", "zhipu", `{}`, "enabled", `"max_tokens":128,"thinking":{"type":"enabled","clear_thinking":false}`},
		{"智谱关闭", "zhipu", `{}`, "none", `"max_tokens":128,"thinking":{"type":"disabled"}`},
		{"通义开启", "qwen", `{}`, "enabled", `"stream_options":{"include_usage":true},"max_completion_tokens":128,"enable_thinking":true`},
		{"通义关闭", "qwen", `{}`, "none", `"stream_options":{"include_usage":true},"max_completion_tokens":128,"enable_thinking":false`},
		{"OpenRouter 强度", "openrouter", `{}`, "max", `"max_tokens":128,"reasoning":{"effort":"max"}`},
		{"OpenRouter 显式关闭", "openrouter", `{}`, "none", `"max_tokens":128,"reasoning":{"effort":"none"}`},
		{"旧版 Ant Ling 别名", "deepseek", `{"thinkingFormat":"ant-ling"}`, "low", `"stream_options":{"include_usage":true},"max_tokens":128,"thinking":{"type":"enabled"},"reasoning_effort":"low"`},
		{"Together", "deepseek", `{"thinkingFormat":"together"}`, "high", `"stream_options":{"include_usage":true},"max_tokens":128,"reasoning":{"enabled":true},"reasoning_effort":"high"`},
		{"字符串式关闭", "deepseek", `{"thinkingFormat":"string-thinking"}`, "none", `"stream_options":{"include_usage":true},"max_tokens":128,"thinking":"none"`},
		{"通义模板", "deepseek", `{"thinkingFormat":"qwen-chat-template"}`, "none", `"stream_options":{"include_usage":true},"max_tokens":128,"chat_template_kwargs":{"enable_thinking":false,"preserve_thinking":true}`},
		{"可配置模板", "deepseek", `{"thinkingFormat":"chat-template","chatTemplateKwargs":{"think":{"$var":"thinking.enabled"},"level":{"$var":"thinking.effort"},"fixed":true}}`, "high", `"stream_options":{"include_usage":true},"max_tokens":128,"chat_template_kwargs":{"think":true,"level":"high","fixed":true}`},
		{"Baseten 模板", "deepseek", `{"thinkingFormat":"baseten","chatTemplateArgs":{"think":{"$var":"thinking.enabled"}}}`, "max", `"stream_options":{"include_usage":true},"max_tokens":128,"chat_template_args":{"think":true},"reasoning_effort":"max"`},
	}
	fixture := newChatContract(t, slices.Repeat([]fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "回答"}}, FinishReason: "stop"}}, len(tests)))
	for index, example := range tests {
		t.Run(example.name, func(t *testing.T) {
			ref := fixture.register(t, example.preset, example.compatibility)
			_, finish, _, _ := fixture.chat(t, &modelsv1.ChatRequest{Model: ref, ThinkingLevel: example.level, MaxOutputTokens: 128})
			if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_STOP {
				t.Fatalf("请求失败：%v", finish)
			}
			fixture.assertRequest(t, index, fmt.Sprintf(`{"model":%q,"messages":[],"stream":true,%s}`, ref.GetModelId(), example.fields))
		})
	}
	for _, invalid := range []string{
		`{"thinkingFormat":"chat-template","chatTemplateKwargs":[]}`,
		`{"thinkingFormat":"chat-template","chatTemplateKwargs":{"think":{"omitWhenOff":true}}}`,
		`{"thinkingFormat":"baseten","chatTemplateArgs":{"think":{"$var":"invalid"}}}`,
		`{"thinkingFormat":"baseten","chatTemplateArgs":{"think":{"$var":"thinking.enabled","omitWhenOff":1}}}`,
		`{"thinkingFormat":"chat-template","chatTemplateKwargs":{"budget":{"$var":"thinking.budget"}}}`,
		`{"thinkingFormat":"baseten","chatTemplateArgs":{"budget":{"$var":"thinking.budget"}}}`,
	} {
		body := fmt.Sprintf(`{"preset":"deepseek","baseUrl":%q,"compatibility":%s}`, fixture.baseURL, invalid)
		fixture.settingsCall(t, http.MethodPost, modelProvidersAPI, body, http.StatusUnprocessableEntity)
	}
}

type chatContract struct {
	ctx      context.Context
	client   modelsv1.ModelServiceClient
	settings http.Handler
	server   *fakemodel.Server
	baseURL  string
}

func newChatContract(t *testing.T, responses []fakemodel.Response) chatContract {
	t.Helper()
	fake, err := fakemodel.New(fakemodel.Script{Models: []string{"deepseek-flash", "deepseek-v4-pro"}, Responses: responses}, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	t.Cleanup(upstream.Close)
	caller := &settingsProbe{}
	if err := plugintest.Start(t, plugintest.Options{ProfileConfig: storageConfig(t, t.TempDir())}, storage.New("test"), secrets.New("test"),
		egress.New("test"), llmapi.New("test"), models.New("test"), caller); err != nil {
		t.Fatal(err)
	}
	routes, err := caller.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := caller.host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	ctx := caller.host.WithRequester(t.Context(), &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
	for _, route := range routes {
		if route.PluginID == "models" {
			handler := httpx.RouteHandler(serverv1.NewRouteProviderClient(route.Conn), slog.New(slog.NewTextHandler(io.Discard, nil)))
			return chatContract{ctx: ctx, client: modelsv1.NewModelServiceClient(conn), settings: handler, server: fake, baseURL: upstream.URL}
		}
	}
	t.Fatal("模型设置 HTTP 入口缺失")
	return chatContract{}
}

func (fixture chatContract) settingsCall(t *testing.T, method, path, body string, status int) json.RawMessage {
	t.Helper()
	request := httptest.NewRequestWithContext(fixture.ctx, method, path, strings.NewReader(body))
	output := httptest.NewRecorder()
	fixture.settings.ServeHTTP(output, request)
	var envelope struct{ Data json.RawMessage }
	if output.Code != status || json.Unmarshal(output.Body.Bytes(), &envelope) != nil {
		t.Fatalf("%s %s 返回 %d：%s", method, path, output.Code, output.Body)
	}
	return envelope.Data
}

func (fixture chatContract) register(t *testing.T, preset, compatibility string) *commonv1.ModelRef {
	t.Helper()
	body := fmt.Sprintf(`{"preset":%q,"baseUrl":%q,"compatibility":%s}`, preset, fixture.baseURL, compatibility)
	var registered modelsv1.CreateProviderResponse
	if err := protojson.Unmarshal(fixture.settingsCall(t, http.MethodPost, modelProvidersAPI, body, http.StatusCreated), &registered); err != nil {
		t.Fatal(err)
	}
	return registered.GetModel().GetRef()
}

func (fixture chatContract) update(t *testing.T, ref *commonv1.ModelRef, compatibility string) {
	t.Helper()
	path := modelProvidersAPI + "/" + ref.GetProviderId() + "/models?modelId=" + url.QueryEscape(ref.GetModelId())
	fixture.settingsCall(t, http.MethodPut, path, `{"name":"已设置模型","isEnabled":true,"compatibility":`+compatibility+`}`, http.StatusOK)
}

func (fixture chatContract) chat(t *testing.T, request *modelsv1.ChatRequest) ([]string, *commonv1.RunFinished, []*commonv1.ConversationItem, *commonv1.TokenUsage) {
	t.Helper()
	stream, err := fixture.client.Chat(fixture.ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	var deltas []string
	var items []*commonv1.ConversationItem
	var usage *commonv1.TokenUsage
	thinkingStarted := make(map[string]bool)
	for {
		response, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		event := response.GetEvent()
		switch {
		case event.GetItemStarted().GetThinking() != nil:
			thinkingStarted[event.GetItemStarted().GetId()] = true
		case event.GetItemDelta().GetThinking() != "":
			deltas = append(deltas, "thinking:"+event.GetItemDelta().GetThinking())
		case event.GetItemDelta().GetText() != "":
			deltas = append(deltas, "text:"+event.GetItemDelta().GetText())
		case event.GetItemCompleted() != nil:
			item := event.GetItemCompleted()
			if item.GetThinking() != nil {
				if !thinkingStarted[item.GetId()] {
					t.Fatalf("思考条目 %q 在完成前未发送同 ID 的开始事件", item.GetId())
				}
				delete(thinkingStarted, item.GetId())
			}
			items = append(items, item)
		case event.GetUsage() != nil:
			usage = event.GetUsage()
		case event.GetRunFinished() != nil:
			if _, err := stream.Recv(); err != io.EOF {
				t.Fatalf("终态之后应结束契约流：%v", err)
			}
			return deltas, event.GetRunFinished(), items, usage
		}
	}
}

func (fixture chatContract) assertRequest(t *testing.T, index int, expected string) {
	t.Helper()
	requests := fixture.server.Requests()
	if len(requests) != index+1 {
		t.Fatalf("假模型收到 %d 次请求，预期 %d", len(requests), index+1)
	}
	req := requests[index]
	readJSON := func(body string) any {
		decoder := json.NewDecoder(strings.NewReader(body))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if req.Method != http.MethodPost || req.Path != "/chat/completions" || !reflect.DeepEqual(readJSON(string(req.Body)), readJSON(expected)) {
		t.Fatalf("上游请求 %s %s\n得到 %s\n期望 %s", req.Method, req.Path, req.Body, expected)
	}
}

func chatContractMessage(role commonv1.MessageRole, value string) *commonv1.ConversationItem {
	return &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
		Role: role, Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: value}}}},
	}}}
}
