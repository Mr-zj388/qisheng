package llmapi_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/types/known/structpb"
)

func startProvider(t *testing.T) modelsv1.ProviderClient {
	t.Helper()
	caller := &providerCaller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "egress", "llmapi", "providercaller"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.NewEgress(), plugintest.WithHelper("llmapi", nil), caller); err != nil {
		t.Fatal(err)
	}
	providers, err := caller.host.Providers(modelsv1.Provider_ServiceDesc.ServiceName)
	if err != nil || len(providers) != 1 {
		t.Fatalf("发现模型协议提供方：%v，%v", providers, err)
	}
	return modelsv1.NewProviderClient(providers[0].Conn)
}

func providerEvents(t *testing.T, client modelsv1.ProviderClient, req *modelsv1.ProviderChatRequest) []*commonv1.RunEvent {
	t.Helper()
	stream, err := client.Chat(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	var events []*commonv1.RunEvent
	for {
		resp, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, resp.GetEvent())
	}
	if len(events) == 0 || events[len(events)-1].GetRunFinished() == nil {
		t.Fatal("缺少模型终态")
	}
	return events
}

func TestToolRoundTrip(t *testing.T) {
	client := startProvider(t)
	const exact = `{"n":9007199254740993}`
	const broken = `{"x":`
	for _, tc := range []struct {
		protocol                      modelsv1.ModelProtocol
		frames                        []string
		tools, choice, history, input string
	}{
		{
			modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS,
			[]string{
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"read","arguments":"{\"n\":"}},{"index":1,"id":"b","function":{"name":"read","arguments":"{\"x\""}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":":"}},{"index":0,"function":{"arguments":"9007199254740993}"}}]},"finish_reason":"tool_calls"}]}`,
				"[DONE]",
			},
			`[{"type":"function","function":{"name":"read","description":"读取","parameters":{"type":"object"}}}]`,
			`{"type":"function","function":{"name":"read"}}`,
			"messages",
			`[{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"read","arguments":"{\"n\":9007199254740993}"}},{"id":"b","type":"function","function":{"name":"read","arguments":"{\"x\":"}}]},{"role":"tool","tool_call_id":"a","content":"成功"},{"role":"tool","tool_call_id":"b","content":"参数错误"}]`,
		},
		{
			modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES,
			[]string{
				`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_a","type":"function_call","call_id":"a","name":"read","arguments":""}}`,
				`{"type":"response.output_item.added","output_index":1,"item":{"id":"fc_b","type":"function_call","call_id":"b","name":"read","arguments":""}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","delta":"{\"n\":"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_b","delta":"{\"x\":"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_a","delta":"9007199254740993}"}`,
				`{"type":"response.function_call_arguments.done","item_id":"fc_a","arguments":"{\"n\":9007199254740993}"}`,
				`{"type":"response.output_item.done","output_index":1,"item":{"id":"fc_b","type":"function_call","arguments":"{\"x\":"}}`,
				`{"type":"response.output_item.done","output_index":0,"item":{"id":"fc_a","type":"function_call","arguments":"{\"n\":9007199254740993}"}}`,
				`{"type":"response.completed","response":{}}`,
			},
			`[{"type":"function","name":"read","description":"读取","parameters":{"type":"object"},"strict":false}]`,
			`{"type":"function","name":"read"}`,
			"input",
			`[{"type":"function_call","call_id":"a","name":"read","arguments":"{\"n\":9007199254740993}"},{"type":"function_call","call_id":"b","name":"read","arguments":"{\"x\":"},{"type":"function_call_output","call_id":"a","output":"成功"},{"type":"function_call_output","call_id":"b","output":"参数错误"}]`,
		},
		{
			modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES,
			[]string{
				`{"type":"message_start","message":{}}`,
				`{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"a","name":"read","input":{}}}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"b","name":"read","input":{}}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"n\":"}}`,
				`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"x\":"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"9007199254740993}"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`,
				`{"type":"message_stop"}`,
			},
			`[{"name":"read","description":"读取","input_schema":{"type":"object"}}]`,
			`{"type":"tool","name":"read"}`,
			"messages",
			`[{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"read","input":{"n":9007199254740993}},{"type":"tool_use","id":"b","name":"read","input":{}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":[{"type":"text","text":"成功"}]},{"type":"tool_result","tool_use_id":"b","content":[{"type":"text","text":"参数错误"}],"is_error":true}]}]`,
		},
		{
			modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI,
			[]string{
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"a","name":"read","args":{"n":9007199254740993}},"thoughtSignature":"SGVsbG8="},{"functionCall":{"id":"b","name":"read","args":"{\"x\""}}]}}]}`,
				`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"b","args":":"}}]},"finishReason":"STOP"}]}`,
			},
			`[{"functionDeclarations":[{"name":"read","description":"读取","parametersJsonSchema":{"type":"object"}}]}]`,
			`{"functionCallingConfig":{"mode":"ANY","allowedFunctionNames":["read"]}}`,
			"contents",
			`[{"role":"model","parts":[{"functionCall":{"id":"a","name":"read","args":{"n":9007199254740993}},"thoughtSignature":"SGVsbG8="},{"functionCall":{"id":"b","name":"read","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"a","name":"read","response":{"output":"成功"}}},{"functionResponse":{"id":"b","name":"read","response":{"error":"参数错误"}}}]}]`,
		},
	} {
		t.Run(tc.protocol.String(), func(t *testing.T) {
			requests := make(chan map[string]any, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				decoder := json.NewDecoder(r.Body)
				decoder.UseNumber()
				if err := decoder.Decode(&body); err != nil {
					t.Error(err)
					return
				}
				requests <- body
				w.Header().Set("Content-Type", "text/event-stream")
				for _, frame := range tc.frames {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
				}
			}))
			defer upstream.Close()
			schema, err := structpb.NewStruct(map[string]any{"type": "object"})
			if err != nil {
				t.Fatal(err)
			}
			ref := &commonv1.ModelRef{ModelId: "gemini-3.1-pro"}
			chat := &modelsv1.ChatRequest{Model: ref, MaxOutputTokens: 100, Tools: []*modelsv1.ToolDefinition{{Name: "read", Description: "读取", InputSchema: schema}},
				ToolChoice: &modelsv1.ToolChoice{Mode: modelsv1.ToolChoiceMode_TOOL_CHOICE_MODE_NAMED, Name: "read"}}
			req := &modelsv1.ProviderChatRequest{Chat: chat, Model: &modelsv1.Model{Ref: ref, Capabilities: &modelsv1.ModelCapabilities{SupportsTools: true}}, Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{BaseUrl: upstream.URL, Protocol: tc.protocol}}}
			events := providerEvents(t, client, req)
			started := map[string]string{}
			deltas := map[string]string{}
			var calls []*commonv1.ConversationItem
			for _, e := range events {
				if item := e.GetItemStarted(); item.GetToolCall() != nil {
					started[item.Id] = item.GetToolCall().CallId
				}
				if d := e.GetItemDelta(); d.GetToolArgumentsDelta() != "" {
					if started[d.ItemId] == "" {
						t.Fatal("参数增量早于工具条目开始")
					}
					deltas[d.ItemId] += d.ToolArgumentsDelta
				}
				if item := e.GetItemCompleted(); item.GetToolCall() != nil {
					calls = append(calls, item)
				}
			}
			if len(calls) != 2 || events[len(events)-1].GetRunFinished().GetFinishReason() != commonv1.FinishReason_FINISH_REASON_TOOL_CALLS {
				t.Fatalf("并行调用失败：%v", events)
			}
			if calls[0].GetToolCall().CallId == calls[1].GetToolCall().CallId || calls[0].GetToolCall().Arguments == nil || calls[1].GetToolCall().Arguments != nil {
				t.Fatalf("调用标识或对象参数异常：%v", calls)
			}
			chat.Items = calls
			for i, want := range []string{exact, broken} {
				item := calls[i]
				call := item.GetToolCall()
				if item.GetStatus() != commonv1.ItemStatus_ITEM_STATUS_COMPLETED || call.Name != "read" || started[item.Id] != call.CallId || call.RawArguments != want || deltas[item.Id] != want {
					t.Fatalf("增量及原始参数应为 %s，得到 %v", want, events)
				}
				result := &commonv1.ToolResultItem{CallId: call.CallId, IsError: i == 1, Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: []string{"成功", "参数错误"}[i]}}}}}
				chat.Items = append(chat.Items, &commonv1.ConversationItem{Content: &commonv1.ConversationItem_ToolResult{ToolResult: result}})
			}
			events = providerEvents(t, client, req)
			if fail := events[len(events)-1].GetRunFinished().GetError(); fail != nil {
				t.Fatal(fail)
			}
			first, second := <-requests, <-requests
			checkJSON(t, first["tools"], tc.tools)
			if tc.protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI {
				checkJSON(t, first["toolConfig"], tc.choice)
			} else {
				checkJSON(t, first["tool_choice"], tc.choice)
			}
			checkJSON(t, second[tc.history], tc.input)
			middle := &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT, Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: "继续读取"}}}}}}}
			chat.Items = append([]*commonv1.ConversationItem{calls[0], middle}, chat.Items[1:]...)
			providerEvents(t, client, req)
			history := (<-requests)[tc.history]
			data, _ := json.Marshal(history)
			if !strings.Contains(string(data), "继续读取") {
				t.Fatalf("批内文字丢失 %s", data)
			}
			if tc.protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS {
				checkJSON(t, history, strings.Replace(tc.input, `"content":null`, `"content":"继续读取"`, 1))
			}
		})
	}
}

func checkJSON(t *testing.T, got any, want string) {
	t.Helper()
	var expected any
	decoder := json.NewDecoder(strings.NewReader(want))
	decoder.UseNumber()
	if err := decoder.Decode(&expected); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, expected) {
		data, _ := json.Marshal(got)
		t.Errorf("请求预期 %s，实际 %s", want, data)
	}
}

func TestProviderImageLimitsBeforeRead(t *testing.T) {
	client := startProvider(t)
	for _, protocol := range []modelsv1.ModelProtocol{modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES, modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES, modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI} {
		t.Run(protocol.String(), func(t *testing.T) {
			type imageCase struct {
				size    int64
				count   int
				code    string
				baseURL string
			}
			cases := []imageCase{
				{4<<20 + 1, 1, "MODEL_IMAGE_TOO_LARGE", ""}, {3 << 20, 7, "MODEL_IMAGES_TOTAL_TOO_LARGE", ""}, {1, 1, "MODEL_ATTACHMENT_INVALID", ""},
			}
			if protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES {
				for _, base := range []string{"https://api.anthropic.com", "https://compatible.test"} {
					// 3,750,000 字节编码后恰为 5 MB，应继续读取并报无效句柄。多一个字节须在读取前拒绝。
					cases = append(cases,
						imageCase{3_750_000, 1, "MODEL_ATTACHMENT_INVALID", base},
						imageCase{3_750_001, 1, "MODEL_IMAGE_TOO_LARGE", base},
						imageCase{4 << 20, 1, "MODEL_IMAGE_TOO_LARGE", base},
					)
				}
			}
			if protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI {
				cases[1].count = 5
			}
			for _, tc := range cases {
				msg := &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER}
				for range tc.count {
					msg.Content = append(msg.Content, &commonv1.MessageContent{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: "file"}}})
				}
				chat := &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}, Items: []*commonv1.ConversationItem{{Content: &commonv1.ConversationItem_Message{Message: msg}}}, ImageHandles: map[string]*modelsv1.ImageHandle{"file": {Handle: "无效", MimeType: "image/png", SizeBytes: tc.size}}}
				req := &modelsv1.ProviderChatRequest{Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{Protocol: protocol, BaseUrl: tc.baseURL}}, Chat: chat}
				events := providerEvents(t, client, req)
				if fail := events[len(events)-1].GetRunFinished().GetError(); fail.GetCode() != tc.code || fail.GetRetryable() {
					t.Errorf("%s 单张 %d 字节，预期 %s，实际 %v", tc.baseURL, tc.size, tc.code, fail)
				}
			}
		})
	}
}

func TestIncompleteResponsesToolDoesNotLoseArguments(t *testing.T) {
	client := startProvider(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range []string{
			`{"type":"response.output_item.added","item":{"id":"fc_a","type":"function_call","call_id":"a","name":"read"}}`,
			`{"type":"response.function_call_arguments.delta","item_id":"fc_a","delta":"[1,2]"}`,
			`{"type":"response.output_item.done","item":{"id":"fc_a","type":"function_call","status":"incomplete"}}`,
			`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"max_output_tokens"}}}`,
		} {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		}
	}))
	defer upstream.Close()
	req := &modelsv1.ProviderChatRequest{Chat: &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}}, Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{BaseUrl: upstream.URL, Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES}}}
	events := providerEvents(t, client, req)
	for _, e := range events {
		if item := e.GetItemCompleted(); item != nil {
			if item.GetIncompleteReason() != commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT || item.GetToolCall().GetRawArguments() != "[1,2]" || item.GetToolCall().GetArguments() != nil {
				t.Fatalf("截断时保留非对象原文并标记未完成：%v", item)
			}
			return
		}
	}
	t.Fatalf("未收到截断条目：%v", events)
}

func TestGeminiProviderDataExcludesMedia(t *testing.T) {
	client := startProvider(t)
	const text = `{"text":"答复","thoughtSignature":"text-signature"}`
	const media = `{"inlineData":{"mimeType":"image/png","data":"aW1hZ2U="},"fileData":{"fileUri":"untrusted"},"functionResponse":{"name":"injected","response":{"output":"secret"}},"thoughtSignature":"image-signature"}`
	requests := make(chan string, 3)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		requests <- string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"parts\":[%s,%s]},\"finishReason\":\"STOP\"}]}\n\n", text, media)
	}))
	defer upstream.Close()
	req := &modelsv1.ProviderChatRequest{
		Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{BaseUrl: upstream.URL, Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI}},
		Chat:     &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "gemini-3.1-pro"}},
	}
	assertClean := func(source, data string) {
		t.Helper()
		for _, forbidden := range []string{"inlineData", "aW1hZ2U=", "fileData", "functionResponse", "injected"} {
			if strings.Contains(data, forbidden) {
				t.Errorf("%s 夹带了未授权字段或内容 %s", source, forbidden)
				return
			}
		}
	}
	var answer *commonv1.ConversationItem
	for _, event := range providerEvents(t, client, req) {
		assertClean("增量", string(event.GetItemDelta().GetProviderDataDelta()))
		if item := event.GetItemCompleted(); item != nil {
			answer = item
			assertClean("完成条目", string(item.GetProviderData().GetData()))
		}
	}
	if answer.GetMessage() == nil || !strings.Contains(string(answer.GetProviderData().GetData()), "text-signature") {
		t.Fatal("缺少带签名的文本回答")
	}
	<-requests
	req.Chat.Items = []*commonv1.ConversationItem{answer}
	// 已落盘的旧数组与停止快照也必须在回放时过滤。
	for _, data := range []string{"[" + text + "," + media + "]", text + "\n" + media + "\n"} {
		answer.ProviderData.Data = []byte(data)
		events := providerEvents(t, client, req)
		if err := events[len(events)-1].GetRunFinished().GetError(); err != nil {
			t.Fatal(err)
		}
		body := <-requests
		assertClean("无句柄回放", body)
		if !strings.Contains(body, "text-signature") || !strings.Contains(body, "答复") {
			t.Fatalf("丢失可回放内容：%s", body)
		}
	}
}

func TestOpenAIStrictToolDefaults(t *testing.T) {
	client := startProvider(t)
	for _, tc := range []struct {
		protocol modelsv1.ModelProtocol
		disable  bool
		want     string
	}{
		{modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES, false, `[{"type":"function","name":"ping","description":"","strict":true,"parameters":{"type":"object","properties":{},"additionalProperties":false}}]`},
		{modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, false, `[{"type":"function","function":{"name":"ping","description":"","strict":true,"parameters":{"type":"object","properties":{},"additionalProperties":false}}}]`},
		{modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES, true, `[{"type":"function","name":"ping","description":"","parameters":{"type":"object","properties":{}}}]`},
	} {
		t.Run(tc.protocol.String(), func(t *testing.T) {
			got := make(chan []any, 1)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct{ Tools []any }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				got <- body.Tools
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.protocol == modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES {
					_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
				} else {
					_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\"}]}\n\n")
				}
			}))
			defer upstream.Close()
			req := &modelsv1.ProviderChatRequest{
				Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{Protocol: tc.protocol, BaseUrl: upstream.URL}},
				Model:    &modelsv1.Model{},
				Chat:     &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}, Tools: []*modelsv1.ToolDefinition{{Name: "ping", Strict: true}}},
			}
			if tc.disable {
				req.Model.Compatibility = &structpb.Struct{Fields: map[string]*structpb.Value{"supportsStrictMode": structpb.NewBoolValue(false)}}
			}
			events := providerEvents(t, client, req)
			if err := events[len(events)-1].GetRunFinished().GetError(); err != nil {
				t.Fatal(err)
			}
			checkJSON(t, <-got, tc.want)
		})
	}
}

func TestResponsesConflictingToolArguments(t *testing.T) {
	client := startProvider(t)
	const first = `{"amount":1}`
	const second = `{"amount":2}`
	for _, tc := range []struct {
		name, delta, done, item string
		valid                   bool
	}{
		{"参数完成帧冲突", first, second, second, false},
		{"条目完成帧冲突", first, first, second, false},
		{"条目显式清空参数", first, first, "", false},
		{"只补齐未收到的后缀", `{"amount":`, second, second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprintf(w, `data: {"type":"response.output_item.added","item":{"id":"fc_a","type":"function_call","call_id":"a","name":"pay"}}

data: {"type":"response.function_call_arguments.delta","item_id":"fc_a","delta":%q}

data: {"type":"response.function_call_arguments.done","item_id":"fc_a","arguments":%q}

data: {"type":"response.output_item.done","item":{"type":"function_call","id":"fc_a","arguments":%q}}

data: {"type":"response.completed","response":{}}

`, tc.delta, tc.done, tc.item)
			}))
			defer upstream.Close()
			req := &modelsv1.ProviderChatRequest{Chat: &modelsv1.ChatRequest{Model: &commonv1.ModelRef{ModelId: "demo"}}, Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{BaseUrl: upstream.URL, Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES}}}
			events := providerEvents(t, client, req)
			var args string
			var completed *commonv1.ToolCallItem
			for _, event := range events {
				args += event.GetItemDelta().GetToolArgumentsDelta()
				if call := event.GetItemCompleted().GetToolCall(); call != nil {
					completed = call
				}
			}
			finish := events[len(events)-1].GetRunFinished()
			if tc.valid {
				if args != second || completed.GetRawArguments() != second || finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_TOOL_CALLS {
					t.Fatalf("完成帧未正确补齐增量：%v", events)
				}
			} else if completed != nil || finish.GetError().GetCode() != "MODEL_TRANSPORT_ERROR" || !finish.GetError().GetHasOutput() {
				t.Fatalf("参数冲突必须中断模型流，不能提交已完成调用：%v %v", completed, finish)
			}
		})
	}
}

func TestResponsesPairsToolItemIDWithReasoning(t *testing.T) {
	client := startProvider(t)
	requests := make(chan []any, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input []any }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		requests <- body.Input
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"response.completed\",\"response\":{}}\n\n")
	}))
	defer upstream.Close()
	const reasoning = `{"type":"reasoning","id":"rs_1","summary":[],"encrypted_content":"ciphertext"}`
	const call = `"type":"function_call","call_id":"up","name":"lookup","arguments":"{}"`
	const completed = commonv1.ItemStatus_ITEM_STATUS_COMPLETED
	const incomplete = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE
	for _, tc := range []struct {
		name          string
		thought, tool commonv1.ItemStatus
		want          string
	}{
		{"同源完整配对", completed, completed, `[` + reasoning + `,{"id":"fc_1",` + call + `}]`},
		{"思考未完成", incomplete, completed, `[{` + call + `}]`},
		{"调用未完成", completed, incomplete, `[{` + call + `}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := &commonv1.ModelRef{ProviderId: "test", ModelId: "demo"}
			req := &modelsv1.ProviderChatRequest{
				Provider: &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{BaseUrl: upstream.URL, Protocol: modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES}},
				Chat: &modelsv1.ChatRequest{Model: ref, Items: []*commonv1.ConversationItem{
					{Model: ref, Status: tc.thought, ProviderData: &commonv1.ProviderData{Model: ref, Data: []byte(reasoning)}, Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{}}},
					{Model: ref, Status: tc.tool, ProviderData: &commonv1.ProviderData{Model: ref, Data: []byte(`{"tool_call_id":"up","item_id":"fc_1"}`)}, Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{CallId: "local", Name: "lookup", RawArguments: "{}"}}},
				}},
			}
			events := providerEvents(t, client, req)
			if failure := events[len(events)-1].GetRunFinished().GetError(); failure != nil {
				t.Fatal(failure)
			}
			checkJSON(t, <-requests, tc.want)
		})
	}
}
