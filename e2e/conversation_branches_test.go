//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestConsoleConversationDamagedBranch(t *testing.T) {
	for _, tc := range []struct {
		name, eventType string
		readable        bool
	}{
		{"同一运行内的坏行保留可确认的历史", "item_completed", true},
		{"无法确认归属的断链明确报错", "question", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := filepath.Join(testpath.TempDir(t), "data")
			upstream := startFakeModelWithScript(t, fakemodel.Script{Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "已保存的旧回答"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "第二轮回答"}}, FinishReason: "stop"},
			}})
			var path, secondRun string
			testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
				loginWithProbe(t, ctx, client, origin)
				api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
				api.waitReady(conversationsAPI, http.StatusOK)
				api.registerModel(upstream)
				path = api.create()
				api.ask(path, "已保存的旧提问")
				api.waitForAnswer(path, "已保存的旧回答")
				api.waitForTitle(path, "测试会话标题")
				secondRun = api.ask(path, "第二轮提问")
				api.waitForAnswer(path, "第二轮回答")
			})
			logPath := conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/"))
			journal, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			lines := bytes.Split(bytes.TrimSpace(journal), []byte("\n"))
			damaged := false
			for i, line := range lines {
				var record conversationsv1.ConversationEvent
				if err := protojson.Unmarshal(line, &record); err != nil {
					t.Fatal(err)
				}
				if record.GetRunId() == secondRun && record.GetType() == tc.eventType {
					lines[i] = []byte(`{"invalid`)
					damaged = true
					break
				}
			}
			if !damaged {
				t.Fatal("找不到要损坏的中间记录")
			}
			before := append(bytes.Join(lines, []byte("\n")), '\n')
			if err := os.WriteFile(logPath, before, 0o600); err != nil {
				t.Fatal(err)
			}
			testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
				loginWithProbe(t, ctx, client, origin)
				api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
				api.waitReady(conversationsAPI, http.StatusOK)
				if tc.readable {
					detail := assertBranchContents(t, api, path, "已保存的旧提问", "已保存的旧回答", "第二轮提问")
					if !detail.GetBranchDamaged() {
						t.Fatal("恢复的历史没有标明日志损坏")
					}
				} else {
					api.json(http.MethodGet, path, "", http.StatusServiceUnavailable, nil)
				}
				code, body := api.send(http.MethodPost, path+"/ask", `{"text":"不应交给模型"}`)
				if code != http.StatusServiceUnavailable || !bytes.Contains(body, []byte("CONVERSATION_BRANCH_DAMAGED")) {
					t.Fatalf("损坏分支没有拒绝生成：HTTP %d %s", code, body)
				}
				code, body = api.send(http.MethodPost, path+"/compact", "")
				if code != http.StatusServiceUnavailable || !bytes.Contains(body, []byte("CONVERSATION_BRANCH_DAMAGED")) {
					t.Fatalf("损坏分支没有拒绝压缩：HTTP %d %s", code, body)
				}
				after, err := os.ReadFile(logPath)
				if err != nil || !bytes.Equal(after, before) {
					t.Fatalf("损坏分支的日志被改写：%v", err)
				}
				code, body, err = request(ctx, client, http.MethodGet, upstream+"/__fakemodel/requests")
				var requests []json.RawMessage
				if err != nil || code != http.StatusOK || json.Unmarshal(body, &requests) != nil || len(requests) != 2 {
					t.Fatalf("损坏分支向上游发送了请求：HTTP %d %s，%v", code, body, err)
				}
			})
		})
	}
}

func TestConsoleConversationBranches(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	serve := func(verify func(conversationRequests)) {
		testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
			loginWithProbe(t, ctx, client, origin)
			api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
			api.waitReady(conversationsAPI, http.StatusOK)
			verify(api)
		})
	}
	var path, oldLeaf, latestLeaf string
	serve(func(api conversationRequests) {
		path = api.create()
		logPath := conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/"))
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: logPath,
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "原回答"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "旧分支半截"}, {Text: "不应显示", BeforeGate: "stop-tail"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "编辑后的回答", BeforeGate: "edit-first"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "旧分支续写", BeforeGate: "continue-first"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "重新生成的回答", BeforeGate: "regenerate-first"}}, FinishReason: "stop"},
			},
		})
		api.registerModel(upstream)
		stream := api.subscribe(path)
		defer stream.close()
		first := api.ask(path, "原提问")
		api.waitForAnswer(path, "原回答")
		api.waitForTitle(path, "测试会话标题")
		stream.until("run_finished")
		second := api.ask(path, "原追问")
		waitForConversationDelta(t, stream, second, "旧分支半截")
		api.json(http.MethodPost, path+"/runs/"+second+"/stop", "", http.StatusOK, nil)
		original := assertBranchContents(t, api, path, "原提问", "原回答", "原追问", "旧分支半截")
		originalLeaf := original.GetConversation().GetBranchLeafEventId()
		question := original.GetItems()[0].GetId()
		api.json(http.MethodPost, path+"/edit", fmt.Sprintf(`{"itemId":%q,"text":" "}`, question), http.StatusUnprocessableEntity, nil)
		var edit conversationsv1.AskResponse
		api.json(http.MethodPost, path+"/edit", fmt.Sprintf(`{"itemId":%q,"text":"编辑后的提问","viewRevision":%q}`,
			question, original.GetViewRevision()), http.StatusAccepted, &edit)
		api.json(http.MethodPut, path+"/branch", fmt.Sprintf(`{"leafEventId":%q}`, originalLeaf), http.StatusConflict, nil)
		sent, records := api.waitForModelRequest(upstream, 3)
		var originalQuestion, editedQuestion *conversationsv1.ConversationEvent
		for _, event := range records {
			if event.GetQuestion() != nil {
				switch event.GetRunId() {
				case first:
					originalQuestion = event
				case edit.GetRunId():
					editedQuestion = event
				}
			}
		}
		if len(sent) == 0 || !slices.Equal(sent[1:], []string{"user:编辑后的提问"}) ||
			editedQuestion.GetQuestion().GetType() != conversationsv1.QuestionType_QUESTION_TYPE_EDIT ||
			editedQuestion.GetParentId() != originalQuestion.GetParentId() {
			t.Fatalf("编辑未从原提问之前分叉或在请求上游前落盘：请求 %v，原提问 %v，编辑 %v", sent, originalQuestion, editedQuestion)
		}
		api.releaseGate(upstream, "edit-first")
		api.waitForAnswer(path, "编辑后的回答")
		edited := assertBranchContents(t, api, path, "编辑后的提问", "编辑后的回答")
		if edited.GetBranches().GetPosition() != 2 || edited.GetBranches().GetTotal() != 2 ||
			edited.GetBranches().GetPreviousLeafEventId() != originalLeaf {
			t.Fatalf("编辑后的分支导航不符：%v", edited.GetBranches())
		}
		api.json(http.MethodPost, path+"/continue", "", http.StatusConflict, nil)
		api.json(http.MethodPost, path+"/edit", fmt.Sprintf(`{"itemId":%q,"text":"别的分支"}`, question), http.StatusNotFound, nil)

		before, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodPut, path+"/branch", fmt.Sprintf(`{"leafEventId":%q,"viewRevision":%q}`,
			originalLeaf, edited.GetViewRevision()), http.StatusOK, nil)
		api.json(http.MethodPost, path+"/continue", fmt.Sprintf(`{"viewRevision":%q}`, edited.GetViewRevision()), http.StatusConflict, nil)
		after, err := os.ReadFile(logPath)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("切换分支或拒绝旧视图请求时改写了日志：%v", err)
		}
		stopped := assertBranchContents(t, api, path, "原提问", "原回答", "原追问", "旧分支半截")
		if stopped.GetLastRun().GetStatus() != commonv1.RunStatus_RUN_STATUS_STOPPED {
			t.Fatalf("旧分支没有恢复自己的停止状态：%v", stopped.GetLastRun())
		}
		api.continueRun(path, "")
		sent, _ = api.waitForModelRequest(upstream, 4)
		want := []string{"user:原提问", "assistant:原回答", "user:原追问", "assistant:旧分支半截", stoppedContext, "user:从中断处接着写"}
		if len(sent) == 0 || !slices.Equal(sent[1:], want) {
			t.Fatalf("旧分支继续时的上下文不符：%v", sent)
		}
		api.releaseGate(upstream, "continue-first")
		api.waitForAnswer(path, "旧分支续写")
		old := assertBranchContents(t, api, path, "原提问", "原回答", "原追问", "旧分支半截", "从中断处接着写", "旧分支续写")
		oldLeaf = old.GetConversation().GetBranchLeafEventId()
		api.json(http.MethodPut, path+"/branch", fmt.Sprintf(`{"leafEventId":%q}`, old.GetBranches().GetNextLeafEventId()), http.StatusOK, nil)

		var regenerate conversationsv1.AskResponse
		api.json(http.MethodPost, path+"/regenerate", fmt.Sprintf(`{"itemId":%q}`, edited.GetItems()[1].GetId()), http.StatusAccepted, &regenerate)
		sent, records = api.waitForModelRequest(upstream, 5)
		var regeneration *conversationsv1.ConversationEvent
		for _, event := range records {
			if event.GetRunId() == regenerate.GetRunId() && event.GetRegeneration() != nil {
				regeneration = event
			}
		}
		if len(sent) == 0 || !slices.Equal(sent[1:], []string{"user:编辑后的提问"}) ||
			regeneration.GetParentId() != editedQuestion.GetId() {
			t.Fatalf("重新生成未复用已落盘的提问：请求 %v，重新生成事件 %v", sent, regeneration)
		}
		api.releaseGate(upstream, "regenerate-first")
		api.waitForAnswer(path, "重新生成的回答")
		latest := assertBranchContents(t, api, path, "编辑后的提问", "重新生成的回答")
		latestLeaf = latest.GetConversation().GetBranchLeafEventId()
		if latest.GetBranches().GetTotal() != 3 || latest.GetItems()[0].GetId() != edited.GetItems()[0].GetId() {
			t.Fatalf("重新生成后未保留同一提问与三条分支：%v", latest)
		}
		api.json(http.MethodPut, path+"/branch", fmt.Sprintf(`{"leafEventId":%q}`, oldLeaf), http.StatusOK, nil)
		// 改名是会话级事件。此时日志中新写入的事件指向正在查看的旧分支。
		api.json(http.MethodPatch, path, `{"title":"分支会话归档"}`, http.StatusOK, nil)
	})

	serve(func(api conversationRequests) {
		current := assertBranchContents(t, api, path, "原提问", "原回答", "原追问", "旧分支半截", "从中断处接着写", "旧分支续写")
		if current.GetConversation().GetBranchLeafEventId() != oldLeaf || current.GetConversation().GetTitle() != "分支会话归档" {
			t.Fatalf("重启后未恢复索引中的分支选择和标题：%v", current.GetConversation())
		}
		api.json(http.MethodDelete, path, "", http.StatusOK, nil)
		api.json(http.MethodGet, path, "", http.StatusNotFound, nil)
		api.json(http.MethodPut, path+"/branch", fmt.Sprintf(`{"leafEventId":%q}`, latestLeaf), http.StatusNotFound, nil)
		api.json(http.MethodPut, path+"/model", fmt.Sprintf(`{"model":{"providerId":%q,"modelId":%q}}`,
			current.GetModel().GetProviderId(), current.GetModel().GetModelId()), http.StatusNotFound, nil)
	})
	if err := os.Remove(filepath.Join(dataDir, "plugins", "conversations", "conversations.db")); err != nil {
		t.Fatal(err)
	}
	serve(func(api conversationRequests) {
		api.json(http.MethodGet, path, "", http.StatusNotFound, nil)
		api.json(http.MethodPost, path+"/restore", "", http.StatusOK, nil)
		current := assertBranchContents(t, api, path, "编辑后的提问", "重新生成的回答")
		if current.GetConversation().GetBranchLeafEventId() != latestLeaf || current.GetBranches().GetTotal() != 3 ||
			current.GetConversation().GetTitle() != "分支会话归档" {
			t.Fatalf("删除索引后没有从归档日志恢复标题和全部分支并显示最新分支：%v", current)
		}
	})
}

func TestConsoleConversationTitleUsesCompletedBranch(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		path := api.create()
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/")),
			Responses: []fakemodel.Response{
				{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusUnauthorized}},
				{Chunks: []fakemodel.Chunk{{Text: "新分支回答"}}, FinishReason: "stop"},
			},
			TitleResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "新分支标题", BeforeGate: "title"}}}},
		})
		api.registerModel(upstream)
		stream := api.subscribe(path)
		defer stream.close()
		api.ask(path, "失败分支的提问")
		stream.until("run_finished")
		old := assertBranchContents(t, api, path, "失败分支的提问")
		var edit conversationsv1.AskResponse
		api.json(http.MethodPost, path+"/edit", fmt.Sprintf(`{"itemId":%q,"text":"新分支的提问"}`,
			old.GetItems()[0].GetId()), http.StatusAccepted, &edit)
		sent, records := api.waitForModelRequestSnapshot(upstream, "?snapshot=1&purpose=title", 1)
		var questionID, titleSourceID string
		for _, record := range records {
			if record.GetQuestion() != nil && record.GetRunId() == edit.GetRunId() {
				questionID = record.GetId()
			}
			if title := record.GetTitleRequested(); title != nil {
				titleSourceID = title.GetQuestionEventId()
			}
		}
		if len(sent) == 0 || !slices.Equal(sent[1:], []string{"user:新分支的提问"}) ||
			questionID == "" || titleSourceID != questionID {
			t.Fatalf("标题请求没有复用成功分支的首问，已发送 %v，日志源 %q，期望 %q", sent, titleSourceID, questionID)
		}
		api.releaseGate(upstream, "title")
		api.waitForTitle(path, "新分支标题")
		detail := assertBranchContents(t, api, path, "新分支的提问", "新分支回答")
		if detail.GetBranches().GetTotal() != 2 {
			t.Fatalf("自动标题改变了分支数量：%v", detail.GetBranches())
		}
	})
}

func assertBranchContents(t *testing.T, api conversationRequests, path string, want ...string) *conversationsv1.GetConversationResponse {
	t.Helper()
	var detail conversationsv1.GetConversationResponse
	api.json(http.MethodGet, path, "", http.StatusOK, &detail)
	var texts []string
	for _, item := range detail.GetItems() {
		if item.GetMessage() != nil {
			for _, part := range item.GetMessage().GetContent() {
				texts = append(texts, part.GetText().GetText())
			}
		}
	}
	if !slices.Equal(texts, want) {
		t.Fatalf("分支内容为 %q，期望 %q", texts, want)
	}
	return &detail
}

func TestConsoleConversationModelSwitch(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var path string
	var finalModel *commonv1.ModelRef
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		upstreamA := startFakeModelWithScript(t, fakemodel.Script{Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{
				{Fields: map[string]json.RawMessage{
					"reasoning":         json.RawMessage(`"甲的思考"`),
					"reasoning_details": json.RawMessage(`[{"type":"reasoning.text","index":0,"text":"甲的思考"},{"type":"reasoning.encrypted","index":1,"data":"甲的密文"}]`),
				}},
				{Text: "甲的公开回答", BeforeGate: "first-tail"},
			}, FinishReason: "stop"},
			{Chunks: []fakemodel.Chunk{{Text: "回到甲的回答"}}, FinishReason: "stop"},
		}})
		upstreamB := startFakeModelWithScript(t, fakemodel.Script{Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{{Text: "乙的公开回答"}}, FinishReason: "stop"},
			{Chunks: []fakemodel.Chunk{{Text: "删除原服务后的回答"}}, FinishReason: "stop"},
		}})
		var first, second modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"name":"服务甲","preset":"deepseek","modelId":"deepseek-flash","baseUrl":%q,"compatibility":{"thinkingFormat":"openrouter","requiresReasoningContentOnAssistantMessages":false}}`, upstreamA), http.StatusCreated, &first)
		// 同一模型 ID 登记在另一个服务时，也必须过滤专有数据。
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"name":"服务乙","modelId":"deepseek-flash","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q}`, upstreamB), http.StatusCreated, &second)
		for i, provider := range []*modelsv1.CreateProviderResponse{&first, &second} {
			name := []string{"模型甲", "模型乙"}[i]
			path := modelProvidersAPI + "/" + provider.GetProvider().GetId() + "/models?modelId=deepseek-flash"
			api.json(http.MethodPut, path, fmt.Sprintf(`{"name":%q,"isEnabled":true,"confirmCapabilities":true}`, name), http.StatusOK, nil)
		}
		path = api.create()
		initial := assertBranchContents(t, api, path)
		if !proto.Equal(initial.GetModel(), first.GetModel().GetRef()) {
			t.Fatalf("初始绑定不是默认模型：%v", initial.GetModel())
		}
		api.json(http.MethodPut, path+"/model", "{}", http.StatusUnprocessableEntity, nil)
		switchModel := func(where *modelsv1.CreateProviderResponse) {
			api.json(http.MethodPut, path+"/model", fmt.Sprintf(`{"model":{"providerId":%q,"modelId":"deepseek-flash"}}`,
				where.GetProvider().GetId()), http.StatusOK, nil)
		}
		stream := api.subscribe(path)
		defer stream.close()
		var run conversationsv1.AskResponse
		api.json(http.MethodPost, path+"/ask", `{"text":"首问","thinkingLevel":"high"}`, http.StatusAccepted, &run)
		delta := stream.until("item_delta")
		if delta.GetRunId() != run.GetRunId() || delta.GetRun().GetItemDelta().GetThinking() != "甲的思考" {
			t.Fatalf("首轮模型没有发送思考：%v", delta)
		}
		switchModel(&second)
		var during conversationsv1.GetConversationResponse
		api.json(http.MethodGet, path, "", http.StatusOK, &during)
		if during.GetModelName() != "模型乙" || during.GetActiveModelName() != "模型甲" || during.GetActiveRunId() != run.GetRunId() {
			t.Fatalf("换模型修改了进行中的运行或没有改变后续选择：%v", &during)
		}
		api.releaseGate(upstreamA, "first-tail")
		api.waitForAnswer(path, "甲的公开回答")
		api.json(http.MethodPost, path+"/ask", `{"text":"旧窗口误发","thinkingLevel":"high"}`, http.StatusUnprocessableEntity, nil)
		api.ask(path, "问乙")
		api.waitForAnswer(path, "乙的公开回答")
		beforeSwitch := assertBranchContents(t, api, path, "首问", "甲的公开回答", "问乙", "乙的公开回答")
		other := api.create()
		switchModel(&first)
		afterSwitch := assertBranchContents(t, api, path, "首问", "甲的公开回答", "问乙", "乙的公开回答")
		var list conversationsv1.ListConversationsResponse
		api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
		if beforeSwitch.GetConversation().GetUpdatedAt() != afterSwitch.GetConversation().GetUpdatedAt() ||
			len(list.GetItems()) != 2 || conversationsAPI+"/"+list.GetItems()[0].GetMetadata().GetId() != other {
			t.Fatalf("只切换模型改变了会话活动时间或列表排序：%v", &list)
		}
		api.json(http.MethodPut, path+"/model", fmt.Sprintf(`{"model":{"providerId":%q,"modelId":"deepseek-flash"},"requester":{"kind":"REQUESTER_KIND_SYSTEM"}}`,
			second.GetProvider().GetId()), http.StatusBadRequest, nil)
		api.ask(path, "再问甲")
		api.waitForAnswer(path, "回到甲的回答")

		for _, check := range []struct {
			url        string
			index      int
			want       []string
			wantReplay bool
		}{
			{upstreamB, 0, []string{"user:首问", "assistant:甲的公开回答", "user:问乙"}, false},
			{upstreamA, 1, []string{"user:首问", "assistant:甲的公开回答", "user:问乙", "assistant:乙的公开回答", "user:再问甲"}, true},
		} {
			status, payload, err := request(ctx, client, http.MethodGet, check.url+"/__fakemodel/requests")
			var requests []json.RawMessage
			if err != nil || status != http.StatusOK || json.Unmarshal(payload, &requests) != nil || len(requests) != check.index+1 {
				t.Fatalf("假模型实际请求数量不符：HTTP %d，%s，%v", status, payload, err)
			}
			requestBody := requests[check.index]
			messages := conversationModelMessages(t, requestBody)
			if len(messages) == 0 || !slices.Equal(messages[1:], check.want) {
				t.Fatalf("切换模型后公开上下文不符：%v", messages)
			}
			for _, value := range []string{"甲的思考", "甲的密文", "reasoning_details"} {
				if bytes.Contains(requestBody, []byte(value)) != check.wantReplay {
					t.Fatalf("切换模型后 %q 的回放不符：%s", value, requestBody)
				}
			}
		}

		api.json(http.MethodDelete, modelProvidersAPI+"/"+first.GetProvider().GetId(), "", http.StatusOK, nil)
		var enabled conversationsv1.ListConversationModelsResponse
		api.json(http.MethodGet, conversationsAPI+"/models", "", http.StatusOK, &enabled)
		if len(enabled.GetItems()) != 1 || !proto.Equal(enabled.GetItems()[0].GetRef(), second.GetModel().GetRef()) {
			t.Fatalf("可选模型未排除已删除服务：%v", &enabled)
		}
		missing := assertBranchContents(t, api, path, "首问", "甲的公开回答", "问乙", "乙的公开回答", "再问甲", "回到甲的回答")
		if missing.GetModelName() != "" || !proto.Equal(missing.GetModel(), first.GetModel().GetRef()) {
			t.Fatalf("删除服务后旧会话被静默切换：%v", missing.GetModel())
		}
		failedRun := api.ask(path, "绑定已删除时提问")
		for {
			finished := stream.until("run_finished")
			if finished.GetRunId() == failedRun {
				if finished.GetRun().GetRunFinished().GetError().GetCode() != "MODEL_NOT_FOUND" {
					t.Fatalf("已删模型的请求没有明确失败：%v", finished)
				}
				break
			}
		}
		switchModel(&second)
		api.ask(path, "显式切换后提问")
		api.waitForAnswer(path, "删除原服务后的回答")
		detail := assertBranchContents(t, api, path, "首问", "甲的公开回答", "问乙", "乙的公开回答", "再问甲", "回到甲的回答",
			"绑定已删除时提问", "显式切换后提问", "删除原服务后的回答")
		var names []string
		for _, item := range detail.GetItems() {
			if item.GetMessage().GetRole() == commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT {
				names = append(names, detail.GetAnswerModelNames()[item.GetId()])
			}
		}
		if !slices.Equal(names, []string{"模型甲", "模型乙", "模型甲", "模型乙"}) {
			t.Fatalf("每条回答未保留生成时的模型名：%v", names)
		}
		journal, err := os.ReadFile(conversationLogPath(t, dataDir, detail.GetConversation().GetMetadata().GetId()))
		if err != nil {
			t.Fatal(err)
		}
		var changes int
		for line := range bytes.SplitSeq(bytes.TrimSpace(journal), []byte("\n")) {
			var record conversationsv1.ConversationEvent
			if err := protojson.Unmarshal(line, &record); err != nil {
				t.Fatal(err)
			}
			if change := record.GetModelChanged(); change != nil {
				changes++
				requester := change.GetRequester()
				if requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER ||
					requester.GetClient() != commonv1.ClientKind_CLIENT_KIND_BROWSER {
					t.Fatalf("模型切换未记录可信的浏览器请求者：%v", requester)
				}
			}
		}
		if changes != 3 {
			t.Fatalf("模型切换事件数为 %d，期望 3", changes)
		}
		finalModel = second.GetModel().GetRef()
	})
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		var detail conversationsv1.GetConversationResponse
		api.json(http.MethodGet, path, "", http.StatusOK, &detail)
		if !proto.Equal(detail.GetModel(), finalModel) || detail.GetModelName() != "模型乙" {
			t.Fatalf("重启后没有恢复显式切换的会话绑定：%v", &detail)
		}
	})
}
