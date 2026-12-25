package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/modeltest"
	"github.com/Mr-zj388/qisheng/sdk"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
)

type compactionCaller struct {
	modeltest.Caller
	agents agentsv1.AgentServiceClient
}

func (c *compactionCaller) Manifest() *kernelv1.Manifest {
	m := c.Caller.Manifest()
	m.Dependencies = append(m.Dependencies, &kernelv1.ServiceDependency{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName})
	return m
}

func (c *compactionCaller) Start(ctx context.Context, host sdk.Host) error {
	conn, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	c.agents = agentsv1.NewAgentServiceClient(conn)
	return c.Caller.Start(ctx, host)
}

func TestCompactionKeepsToolBatches(t *testing.T) {
	caller := &compactionCaller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "egress", "models", "agents", "llmapi", "server"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(), plugintest.NewEgress(),
		plugintest.WithHelper("tools", nil), plugintest.WithHelper("agents", nil), plugintest.WithHelper("models", nil), plugintest.WithHelper("llmapi", nil), caller); err != nil {
		t.Fatal(err)
	}
	route := caller.Route(t, "models")
	text := func(value string) []*commonv1.MessageContent {
		return []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: value}}}}
	}
	message := func(id string, role commonv1.MessageRole, n int) *commonv1.ConversationItem {
		return &commonv1.ConversationItem{Id: id, Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: role, Content: text(strings.Repeat("x", n))}}}
	}
	call := func(id string) *commonv1.ConversationItem {
		return &commonv1.ConversationItem{Id: "call" + id, Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{CallId: id, Name: "lookup" + id, RawArguments: "{}"}}}
	}
	result := func(id string) *commonv1.ConversationItem {
		return &commonv1.ConversationItem{Id: "result" + id, Content: &commonv1.ConversationItem_ToolResult{ToolResult: &commonv1.ToolResultItem{CallId: id, Content: text(strings.Repeat("y", 1000))}}}
	}
	const user = commonv1.MessageRole_MESSAGE_ROLE_USER
	const assistant = commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT
	for _, protocol := range []string{"ANTHROPIC_MESSAGES", "GEMINI", "CHAT_COMPLETIONS", "RESPONSES"} {
		t.Run(protocol, func(t *testing.T) {
			upstreamRequests := make(chan string, 12)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				upstreamRequests <- string(body)
				w.Header().Set("Content-Type", "text/event-stream")
				if protocol == "CHAT_COMPLETIONS" {
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"摘要\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
					return
				}
				if protocol == "RESPONSES" {
					for _, frame := range []string{`{"type":"response.output_item.added","output_index":0,"item":{"id":"m","type":"message","role":"assistant"}}`, `{"type":"response.output_text.delta","item_id":"m","delta":"摘要"}`, `{"type":"response.output_item.done","item":{"id":"m","type":"message","role":"assistant","content":[{"type":"output_text","text":"摘要"}]}}`, `{"type":"response.completed","response":{}}`} {
						_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
					}
					return
				}
				if protocol == "GEMINI" {
					_, _ = io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"摘要\"}]},\"finishReason\":\"STOP\"}]}\n\n")
					return
				}
				for _, frame := range []string{`{"type":"message_start"}`, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"摘要"}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`} {
					_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
				}
			}))
			defer upstream.Close()
			var created modelsv1.CreateProviderResponse
			postConversation(t, &caller.Caller, route, "/api/models/providers", fmt.Sprintf(`{"name":"压缩","modelId":"demo","protocol":"MODEL_PROTOCOL_%s","baseUrl":%q}`, protocol, upstream.URL), http.StatusCreated, &created)
			ref := created.GetModel().GetRef()
			path := "/api/models/providers/" + ref.GetProviderId() + "/models?modelId=demo"
			w := httptest.NewRecorder()
			route.ServeHTTP(w, httptest.NewRequestWithContext(caller.UserContext(t.Context()), http.MethodPut, path, strings.NewReader(`{"name":"压缩","isEnabled":true,"capabilityOverrides":{"contextWindowTokens":128000,"maxOutputTokens":4096,"supportsTools":true}}`)))
			if w.Code != http.StatusOK {
				t.Fatal(w.Body.String())
			}
			callKey, resultKey := `"type":"tool_use"`, `"type":"tool_result"`
			if protocol == "GEMINI" {
				callKey, resultKey = `"functionCall"`, `"functionResponse"`
			}
			if protocol == "CHAT_COMPLETIONS" {
				callKey, resultKey = `"type":"function"`, `"role":"tool"`
			}
			if protocol == "RESPONSES" {
				callKey, resultKey = `"type":"function_call"`, `"type":"function_call_output"`
			}
			compact := func(t *testing.T, input *commonv1.CompactionInput, items []*commonv1.ConversationItem) *commonv1.CompactionItem {
				t.Helper()
				stream, err := caller.agents.CompactContext(t.Context(), &agentsv1.CompactContextRequest{RunId: "run", Input: input, Items: items[:len(input.ItemIds)]})
				if err != nil {
					t.Fatal(err)
				}
				response, err := stream.Recv()
				summary := response.GetEvent().GetContextCompacted()
				if err != nil || summary.GetSummary() != "摘要" {
					t.Fatalf("生成摘要失败：%v", err)
				}
				return summary
			}
			truncated := call("X")
			truncated.Status = commonv1.ItemStatus_ITEM_STATUS_INCOMPLETE
			truncated.IncompleteReason = commonv1.IncompleteReason_INCOMPLETE_REASON_OUTPUT_LIMIT
			items := []*commonv1.ConversationItem{
				{Id: "summary", Content: &commonv1.ConversationItem_Compaction{Compaction: &commonv1.CompactionItem{Summary: "旧摘要"}}},
				truncated,
				message("q1", user, 20), message("a1", assistant, 16),
				message("q2", user, 20), message("a2", assistant, 16),
				message("q3", user, 20), message("intro", assistant, 16),
				call("A"), call("B"), result("B"), result("A"),
				message("answer", assistant, 16), message("next", user, 78_400),
			}
			for _, tc := range []struct {
				trigger  agentsv1.CompactionTrigger
				retained []string
			}{
				{agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE, []string{"intro", "callA", "callB", "resultB", "resultA", "answer", "next"}},
				{agentsv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL, []string{"next"}},
				{agentsv1.CompactionTrigger_COMPACTION_TRIGGER_OVERFLOW, []string{"next"}},
			} {
				t.Run("旧调用截断无结果/"+tc.trigger.String(), func(t *testing.T) {
					plan, err := caller.agents.PlanCompaction(t.Context(), &agentsv1.PlanCompactionRequest{
						Model: ref, Trigger: tc.trigger, Items: items, LastAnswer: &commonv1.RunStarted{Model: ref},
						LastInputItemCount: int32(len(items) - 1), LastUsage: &commonv1.TokenUsage{InputTokens: 50_000},
					})
					if err != nil || plan.GetInput() == nil {
						t.Fatalf("旧截断调用不应阻止压缩：%v", err)
					}
					input := plan.GetInput()
					if !slices.Equal(input.RetainedItemIds, tc.retained) || len(input.ItemIds) != len(items)-len(tc.retained) {
						t.Fatalf("压缩边界错误，摘要 %v，保留 %v", input.ItemIds, input.RetainedItemIds)
					}
					compact(t, input, items)
					body := <-upstreamRequests
					if !strings.Contains(body, "[工具调用：lookupX]") || strings.Contains(body, `"name":"lookupX"`) {
						t.Error("无结果的截断调用 X 应仅作为助手文本占位")
					}
					// 压力压缩保留 A/B 原文，手动和溢出压缩则应将两对调用和结果一起送去摘要。
					want := 2
					if tc.trigger == agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE {
						want = 0
					}
					if strings.Count(body, callKey) != want || strings.Count(body, resultKey) != want {
						t.Errorf("摘要请求期望 %d 对工具调用，实际调用 %d、结果 %d", want, strings.Count(body, callKey), strings.Count(body, resultKey))
					}
				})
			}
			for _, tc := range []struct {
				name  string
				batch []*commonv1.ConversationItem
				next  int
				count int
			}{
				{"单次调用", []*commonv1.ConversationItem{call("A"), result("A")}, 78_400, 1},
				{"并行调用逆序返回", []*commonv1.ConversationItem{
					message("intro", assistant, 16), call("A"), message("more", assistant, 8), call("B"), result("B"), result("A"),
				}, 78_400, 2},
				{"切点落在连续助手文字中", []*commonv1.ConversationItem{
					message("intro", assistant, 16), message("more", assistant, 8), call("A"), result("A"),
				}, 78_120, 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					// 保留预算为 19,824。调整末条消息长度，使按条目扣减的切点落入结果或助手文字。
					items := []*commonv1.ConversationItem{message("q", user, 20), call("Old"), result("Old")}
					items = append(items, tc.batch...)
					items = append(items, message("answer", assistant, 16), message("next", user, tc.next))
					plan, err := caller.agents.PlanCompaction(t.Context(), &agentsv1.PlanCompactionRequest{
						Model: ref, Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE, Items: items,
						LastAnswer: &commonv1.RunStarted{Model: ref}, LastInputItemCount: 1, LastUsage: &commonv1.TokenUsage{InputTokens: 50_000},
					})
					if err != nil || plan.GetInput() == nil {
						t.Fatalf("压力压缩未触发：%v", err)
					}
					input := plan.GetInput()
					if !slices.Equal(input.ItemIds, []string{"q", "callOld", "resultOld"}) {
						t.Fatalf("摘要应仅包含上一完整批次，实际为 %v，保留 %v", input.ItemIds, input.RetainedItemIds)
					}
					if len(input.RetainedItemIds) != len(items)-3 || input.RetainedItemIds[0] != tc.batch[0].Id {
						t.Fatalf("保留区应从本批开头开始：%v", input.RetainedItemIds)
					}
					summary := compact(t, input, items)
					history := []*commonv1.ConversationItem{{Id: "summary", Content: &commonv1.ConversationItem_Compaction{Compaction: summary}}}
					for _, item := range items {
						if slices.Contains(summary.RetainedItemIds, item.Id) {
							history = append(history, item)
						}
					}
					finished, _ := caller.Chat(t, &modelsv1.ChatRequest{Model: ref, Items: history})
					if failure := finished.GetError(); failure != nil {
						t.Fatalf("保留区回放失败：%v", failure)
					}
					for _, count := range []int{1, tc.count} {
						body := <-upstreamRequests
						if !json.Valid([]byte(body)) || strings.Count(body, callKey) != count || strings.Count(body, resultKey) != count {
							t.Errorf("期望 %d 对工具调用，实际调用 %d、结果 %d", count, strings.Count(body, callKey), strings.Count(body, resultKey))
						}
					}
				})
			}
		})
	}
}
