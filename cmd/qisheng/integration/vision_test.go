package integration_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/modeltest"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestVisionToolRoundTrip(t *testing.T) {
	caller := &modeltest.Caller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "egress", "models", "llmapi", "server"}}
	if err := plugintest.Start(t, options, plugintest.WithHelper("plugintest/storage", t.TempDir()), plugintest.NewSecrets(), plugintest.NewEgress(), plugintest.WithHelper("models", nil), plugintest.WithHelper("llmapi", nil), caller); err != nil {
		t.Fatal(err)
	}
	// 用未压缩的灰度 PNG 跨过 256 KiB 分帧边界，验证正常读到 EOF 后才发送。
	var data bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&data, image.NewGray(image.Rect(0, 0, 512, 512))); err != nil {
		t.Fatal(err)
	}
	encoded := base64.StdEncoding.EncodeToString(data.Bytes())
	handle := caller.Image(t, data.Bytes())
	gemini := []string{
		`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"read","args":{}},"thoughtSignature":"abc="}]},"finishReason":"STOP"}]}`}
	chat := []string{
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"up","function":{"name":"read","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`, "[DONE]"}
	for _, tc := range []struct {
		protocol, model, compat, history string
		frames                           []string
		count                            int
		marker                           string
	}{
		{"CHAT_COMPLETIONS", "demo", "{}", "messages", chat, 4, `"role":"user"`},
		{"RESPONSES", "demo", "{}", "input", []string{
			`{"type":"response.output_item.added","item":{"type":"function_call","name":"read","call_id":"up","id":"fc_1"}}`,
			`{"type":"response.output_item.done","item":{"type":"function_call","id":"fc_1","arguments":"{}"}}`,
			`{"type":"response.completed","response":{}}`}, 3, `"type":"function_call_output"`},
		{"ANTHROPIC_MESSAGES", "demo", "{}", "messages", []string{
			`{"type":"message_start"}`, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"up","name":"read","input":{}}}`,
			`{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"tool_use"}}`, `{"type":"message_stop"}`}, 3, `"type":"tool_result"`},
		{"GEMINI", "gemini-3.1-pro", "{}", "contents", gemini, 3, `"functionResponse"`},
		{"CHAT_COMPLETIONS", "demo", `{"supportsToolResultImages":true}`, "messages", chat, 3, `"role":"tool"`},
		{"GEMINI", "google/gemini-10-flash", "{}", "contents", gemini, 3, `"functionResponse"`},
		{"GEMINI", "gemini-2.5-pro", "{}", "contents", gemini, 4, `"inlineData"`},
		{"GEMINI", "models/gemini-10-flash", `{"supportsToolResultImages":false,"supportsStrictMode":false}`, "contents", gemini, 4, `"inlineData"`},
		{"GEMINI", "alias", `{"supportsToolResultImages":true,"supportsStrictMode":true}`, "contents", gemini, 3, `"functionResponse"`},
	} {
		t.Run(tc.protocol+"/"+tc.model, func(t *testing.T) {
			requests := make(chan map[string]json.RawMessage, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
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
			payload := fmt.Sprintf(`{"name":"看图","modelId":%q,"protocol":"MODEL_PROTOCOL_%s","baseUrl":%q}`, tc.model, tc.protocol, upstream.URL)
			var created modelsv1.CreateProviderResponse
			postConversation(t, caller, caller.Route(t, "models"), "/api/models/providers", payload, http.StatusCreated, &created)
			ref := created.GetModel().GetRef()
			caller.SetCapabilities(t, ref, true, true, tc.compat)
			req := &modelsv1.ChatRequest{}
			if err := protojson.Unmarshal([]byte(`{
				"newUserItemId":"q",
				"items":[{"id":"q","message":{"role":"MESSAGE_ROLE_USER","content":[
					{"text":{"text":"看图"}},{"text":{"text":" \t"}},{"image":{"attachmentId":"p"}},
					{"text":{"text":""}},{"text":{"text":"\n "}}
				]}}],
				"tools":[{"name":"read","inputSchema":{"type":"object"}}]
			}`), req); err != nil {
				t.Fatal(err)
			}
			req.Model = ref
			req.ImageHandles = map[string]*modelsv1.ImageHandle{"p": handle}
			finish, items := caller.Chat(t, req)
			if finish.GetFinishReason() != commonv1.FinishReason_FINISH_REASON_TOOL_CALLS || len(items) != 1 || items[0].GetToolCall().GetRawArguments() != "{}" {
				t.Fatalf("单工具调用异常 %v %v", finish, items)
			}
			result := &commonv1.ToolResultItem{CallId: items[0].GetToolCall().GetCallId(), Content: []*commonv1.MessageContent{
				{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: "结果"}}},
				{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: "p"}}},
			}}
			req.NewUserItemId = ""
			req.Tools[0].Strict = true
			req.Items = append(req.Items, items[0], &commonv1.ConversationItem{Content: &commonv1.ConversationItem_ToolResult{ToolResult: result}})
			if finished, _ := caller.Chat(t, req); finished.GetError() != nil {
				t.Fatalf("回放工具结果失败 %v", finished)
			}
			first, second := <-requests, <-requests
			if !strings.Contains(string(first[tc.history]), encoded) || len(first["tools"]) == 0 {
				t.Fatal("用户图片或工具定义丢失")
			}
			if tc.protocol == "ANTHROPIC_MESSAGES" {
				var messages []struct {
					Content []struct{ Type, Text string }
				}
				if err := json.Unmarshal(first["messages"], &messages); err != nil || len(messages) != 1 {
					t.Fatalf("无法读取用户消息：%v", err)
				}
				parts := messages[0].Content
				if len(parts) != 2 || parts[0].Type != "text" || parts[0].Text != "看图 \t" || parts[1].Type != "image" {
					t.Fatalf("图片前的空白应并入原文，图片后的孤立空白应省略：%v", parts)
				}
			}
			var history []json.RawMessage
			if err := json.Unmarshal(second[tc.history], &history); err != nil {
				t.Fatal(err)
			}
			body := string(second[tc.history])
			if len(history) != tc.count || !strings.Contains(string(history[tc.count-1]), tc.marker) || !strings.Contains(string(history[tc.count-1]), encoded) || !strings.Contains(string(history[2]), "结果") || strings.Count(body, encoded) != 2 || strings.Contains(body, handle.Handle) {
				t.Fatalf("图片位置或结果错误，共 %d 条消息、%d 处图片", len(history), strings.Count(body, encoded))
			}
			if tc.protocol == "GEMINI" {
				if !strings.Contains(string(first["toolConfig"]), `"mode":"AUTO"`) || strings.Contains(string(second["toolConfig"]), `"mode":"VALIDATED"`) != (tc.model == "gemini-3.1-pro" || tc.model == "google/gemini-10-flash" || tc.model == "alias") {
					t.Errorf("严格模式错误 %s %s", first["toolConfig"], second["toolConfig"])
				}
			}
			if tc.protocol == "GEMINI" && !strings.Contains(string(history[1]), `"thoughtSignature":"abc="`) {
				t.Fatal("签名未随工具调用回放")
			}
		})
	}
}

func TestCompactImageHistoryWithVisionModel(t *testing.T) {
	// 从已有 JSONL 恢复会话，末条回答保留原文，其余条目参与压缩。
	const history = `{"version":1,"id":"meta","sequence":"1","type":"metadata","metadata":{"id":"photos","type":"CONVERSATION_TYPE_GENERAL"}}
{"version":1,"id":"q","parentId":"meta","sequence":"2","type":"question","runId":"old","question":{"item":{"id":"question","message":{"role":"MESSAGE_ROLE_USER","content":[{"text":{"text":"查看"}},{"image":{"attachmentId":"user-photo"}}]}}}}
{"version":1,"id":"x","parentId":"q","sequence":"3","type":"item_completed","runId":"old","run":{"itemCompleted":{"id":"cut","status":"ITEM_STATUS_INCOMPLETE","incompleteReason":"INCOMPLETE_REASON_OUTPUT_LIMIT","toolCall":{"callId":"x","name":"lookupX","rawArguments":"{\"partial\":"}}}}
{"version":1,"id":"c","parentId":"x","sequence":"4","type":"item_completed","runId":"old","run":{"itemCompleted":{"id":"call","toolCall":{"callId":"a","name":"lookup","rawArguments":"{}"}}}}
{"version":1,"id":"r","parentId":"c","sequence":"5","type":"item_completed","runId":"old","run":{"itemCompleted":{"id":"result","toolResult":{"callId":"a","content":[{"image":{"attachmentId":"tool-photo"}},{"text":{"text":"完成"}}]}}}}
{"version":1,"id":"a","parentId":"r","sequence":"6","type":"item_completed","runId":"old","run":{"itemCompleted":{"id":"answer","message":{"role":"MESSAGE_ROLE_ASSISTANT","content":[{"text":{"text":"原回答"}}]}}}}
{"version":1,"id":"end","parentId":"a","sequence":"7","type":"run_finished","runId":"old","run":{"runFinished":{"status":"RUN_STATUS_COMPLETED"}}}
`
	dir := t.TempDir()
	sessions := filepath.Join(dir, "plugins", "conversations", "files", "sessions")
	if err := os.MkdirAll(sessions, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessions, "photos.jsonl"), []byte(history), 0600); err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct{ Messages json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		requests <- string(payload.Messages)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"图片摘要"},"finish_reason":"stop"}]}

data: [DONE]

`)
	}))
	defer upstream.Close()
	caller := &modeltest.Caller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "egress", "agents", "conversations", "models", "llmapi", "projects", "server"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(dir), plugintest.NewSecrets(), plugintest.NewEgress(),
		plugintest.WithHelper("tools", nil), plugintest.WithHelper("agents", nil), plugintest.WithHelper("conversations", nil), plugintest.WithHelper("models", nil),
		plugintest.WithHelper("llmapi", nil), plugintest.WithHelper("projects", nil), caller); err != nil {
		t.Fatal(err)
	}
	ref := caller.Register(t, upstream.URL)
	caller.SetCapabilities(t, ref, true, true, "{}")
	route := caller.Route(t, "conversations")
	const path = "/api/conversations/photos"
	var run conversationsv1.CompactResponse
	postConversation(t, caller, route, path+"/compact", "{}", http.StatusAccepted, &run)
	deadline := time.Now().Add(10 * time.Second)
	for {
		w := httptest.NewRecorder()
		route.ServeHTTP(w, httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodGet, path+"/export", nil))
		log := w.Body.String()
		if w.Code != http.StatusOK || !strings.HasPrefix(log, history) {
			t.Fatalf("原始日志被改写或导出失败：HTTP %d", w.Code)
		}
		if strings.Count(log, `"run_finished"`) == 2 {
			if !strings.Contains(log, `"summary":"图片摘要"`) || strings.Count(log, `"RUN_STATUS_COMPLETED"`) != 2 {
				t.Fatalf("摘要失败：%s", log[len(history):])
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("未收到压缩终态")
		}
		time.Sleep(10 * time.Millisecond)
	}
	sent := <-requests
	if !strings.Contains(sent, "[工具调用：lookupX]") || strings.Contains(sent, "partial") || !strings.Contains(sent, `"tool_call_id":"a"`) {
		t.Fatalf("摘要应替换截断调用并保留完整工具结果：%s", sent)
	}
	if !strings.Contains(sent, "查看[图片]") || !strings.Contains(sent, "[图片]完成") || strings.Contains(sent, "image_url") || strings.Contains(sent, "-photo") {
		t.Fatalf("摘要请求未按原顺序仅发送文字占位：%s", sent)
	}
}
