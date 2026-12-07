//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	agentsv1 "github.com/Mr-zj388/qisheng/gen/go/agents/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
)

func TestDefaultAgentPromptInConversation(t *testing.T) {
	const (
		settingsPath = "/api/agents/default"
		custom       = " 请用简明的中文回答。\n给一个例子。 "
		afterRestart = "先给出结论，再解释原因。"
		answer       = "完成"
	)
	tests := []struct {
		prompt  string
		changed bool
	}{
		{}, // 首次运行使用内置提示词。
		{prompt: custom, changed: true},
		{prompt: afterRestart, changed: true},
		{prompt: afterRestart},
		{changed: true},
		{},
	}
	responses := make([]fakemodel.Response, len(tests))
	for i := range responses {
		responses[i] = fakemodel.Response{
			Chunks:       []fakemodel.Chunk{{Text: answer, BeforeGate: fmt.Sprintf("prompt-%d", i)}},
			FinishReason: "stop",
		}
	}
	responses = slices.Insert(responses, 1, fakemodel.Response{Chunks: []fakemodel.Chunk{{Text: "提示词测试会话"}}, FinishReason: "stop"})
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var upstream string
	var conversationPath string
	var agentID string

	for _, restart := range []bool{false, true} {
		testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
			api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
			api.json(http.MethodPut, settingsPath, `{"systemPrompt":"未登录"}`, http.StatusUnauthorized, nil)
			loginWithProbe(t, ctx, client, origin)
			api.waitReady(settingsPath, http.StatusOK)
			var settings agentsv1.GetDefaultAgentResponse
			api.json(http.MethodGet, settingsPath, "", http.StatusOK, &settings)
			if settings.GetAgent().GetId() == "" || settings.GetAgent().GetName() != "通用助手" {
				t.Fatalf("默认智能体不符：%v", settings.GetAgent())
			}

			var turns []int
			api.waitReady(conversationsAPI, http.StatusOK)
			if !restart {
				conversationPath = api.create()
				upstream = startFakeModelWithScript(t, fakemodel.Script{
					Models:       []string{"e2e-model"},
					SnapshotFile: conversationLogPath(t, dataDir, path.Base(conversationPath)),
					Responses:    responses,
				})
				api.registerModel(upstream)
				agentID = settings.GetAgent().GetId()
				tests[0].prompt = settings.GetAgent().GetSystemPrompt()
				if !strings.Contains(tests[0].prompt, "通用助手") {
					t.Fatalf("未读到内置系统提示词：%q", tests[0].prompt)
				}
				api.json(http.MethodPut, settingsPath, `{}`, http.StatusUnprocessableEntity, nil)
				api.json(http.MethodPut, settingsPath, `{"systemPrompt":null}`, http.StatusUnprocessableEntity, nil)
				api.json(http.MethodPut, settingsPath, `{"systemPrompt":7}`, http.StatusBadRequest, nil)
				turns = []int{0, 1}
			} else {
				if settings.GetAgent().GetId() != agentID || settings.GetAgent().GetSystemPrompt() != custom {
					t.Fatalf("重启后未读到同一智能体的已保存提示词：%v", settings.GetAgent())
				}
				api.waitForAdapter()
				api.json(http.MethodPut, settingsPath, fmt.Sprintf(`{"systemPrompt":%q}`, afterRestart), http.StatusOK, nil)
				turns = []int{2, 3, 4, 5}
			}
			for _, i := range turns {
				if i == 4 {
					api.json(http.MethodPut, settingsPath, `{"systemPrompt":""}`, http.StatusOK, nil)
				}
				runID := api.ask(conversationPath, fmt.Sprintf("第 %d 问", i+1))
				count := i + 1
				if i != 0 {
					count++
				}
				sent, records := api.waitForModelRequest(upstream, count)
				var wantSystem []string
				if tests[i].prompt != "" {
					wantSystem = []string{"system:" + tests[i].prompt}
				}
				system := slices.DeleteFunc(sent, func(message string) bool { return !strings.HasPrefix(message, "system:") })
				if !slices.Equal(system, wantSystem) {
					t.Fatalf("第 %d 次请求的系统消息为 %q，期望 %q", i+1, system, wantSystem)
				}
				var start, change *conversationsv1.ConversationEvent
				for _, record := range records {
					if record.GetRunId() != runID {
						continue
					}
					switch record.GetType() {
					case "run_started":
						start = record
					case "system_prompt_changed":
						if change != nil {
							t.Fatalf("第 %d 次运行重复写入系统提示词变化：%v", i+1, records)
						}
						change = record
					}
				}
				started := start.GetRun().GetRunStarted()
				if started.GetAgentId() != agentID || started.GetSystemPrompt() != tests[i].prompt {
					t.Fatalf("第 %d 次请求抵达模型时缺少对应的运行开始快照：%v", i+1, start)
				}
				if (change != nil) != tests[i].changed ||
					(change != nil && (change.GetSystemPromptChanged().GetAgentId() != agentID ||
						change.GetSystemPromptChanged().GetSystemPrompt() != tests[i].prompt ||
						change.GetSequence()+1 != start.GetSequence() || start.GetParentId() != change.GetId())) {
					t.Fatalf("第 %d 次请求抵达模型时，提示词变化记录或顺序不符：%v，运行开始 %v", i+1, change, start)
				}
				if i == 0 {
					// 首轮上游仍在闸门等待时保存，第二轮才使用新快照。
					api.json(http.MethodPut, settingsPath, fmt.Sprintf(`{"systemPrompt":%q}`, custom), http.StatusOK, nil)
				}
				api.releaseGate(upstream, fmt.Sprintf("prompt-%d", i))
				api.waitForAnswer(conversationPath, answer)
				if i == 0 {
					api.waitForTitle(conversationPath, "提示词测试会话")
				}
			}
		})
	}
}
