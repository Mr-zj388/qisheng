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
	"strconv"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

func TestConsoleConversationCompactsAtThreshold(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		path := api.create()
		recentAnswer := strings.Repeat("a", 18_000)
		question := strings.Repeat("b", 44_000)
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: compactionLogPath(t, dataDir, path),
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "旧回答"}}, FinishReason: "stop", Usage: &fakemodel.Usage{InputTokens: 1000}},
				{Chunks: []fakemodel.Chunk{
					{Fields: map[string]json.RawMessage{
						"reasoning":         json.RawMessage(`"保留回答的思考"`),
						"reasoning_details": json.RawMessage(`[{"type":"reasoning.encrypted","index":0,"data":"保留回答的密文"}]`),
					}},
					{Text: recentAnswer},
				}, FinishReason: "stop", Usage: &fakemodel.Usage{InputTokens: 26_000}},
				{Chunks: []fakemodel.Chunk{{Text: "压缩后回答", BeforeGate: "answer"}}, FinishReason: "stop"},
			},
			CompactionResponses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Reasoning: "摘要思考不公开"}, {Text: "阈值摘要", BeforeGate: "summary"}}},
			},
		})
		registerCompactionModel(api, upstream, "large", 100_000)
		api.ask(path, "旧提问")
		api.waitForAnswer(path, "旧回答")
		api.ask(path, "近期回答所属的提问")
		api.waitForAnswer(path, recentAnswer)

		stream := api.subscribe(path)
		defer stream.close()
		runID := api.ask(path, question)
		sent, records := api.waitForCompactionRequest(upstream)
		if len(sent) != 5 || !slices.Equal(sent[1:4], []string{"user:旧提问", "assistant:旧回答", "user:近期回答所属的提问"}) ||
			!strings.Contains(sent[4], "关键背景") {
			t.Fatal("摘要请求未按原顺序回放待压缩前缀并附带摘要指令")
		}
		plan := assertPersistedCompactionInput(t, records, sent, runID, "large")
		var prefixIDs []string
		for _, record := range records {
			if item := record.GetQuestion().GetItem(); item != nil && record.GetRunId() != runID {
				prefixIDs = append(prefixIDs, item.GetId())
			}
			item := record.GetRun().GetItemCompleted()
			if parts := item.GetMessage().GetContent(); item.GetThinking() != nil ||
				(len(parts) > 0 && parts[0].GetText().GetText() == "旧回答") {
				prefixIDs = append(prefixIDs, item.GetId())
			}
		}
		if !slices.Equal(plan.GetItemIds(), prefixIDs) {
			t.Fatalf("摘要请求落盘的原文范围不符：%v，期望 %v", plan.GetItemIds(), prefixIDs)
		}
		for _, event := range records {
			if event.GetRun().GetContextCompacted() != nil {
				t.Fatal("摘要生成之前就写入了压缩快照")
			}
		}
		api.releaseGate(upstream, "summary")
		assertCompactedModelRequest(t, api, upstream, 3, runID, "阈值摘要", "assistant:"+recentAnswer, "user:"+question)
		raw := readFakeModelRequests(t, api, upstream, "")
		for _, private := range []string{"保留回答的思考", "保留回答的密文", "摘要思考不公开", "reasoning_details"} {
			if bytes.Contains(raw[2], []byte(private)) {
				t.Fatalf("向同一模型回放了压缩前的专有数据或摘要思考：%q", private)
			}
		}
		if snapshot := stream.until("context_compacted"); snapshot.GetRunId() != runID ||
			snapshot.GetRun().GetContextCompacted().GetSummary() != "阈值摘要" {
			t.Fatalf("会话流没有收到持久的压缩事件：%v", snapshot)
		}
		api.releaseGate(upstream, "answer")
		api.waitForAnswer(path, "压缩后回答")
	})
}

func TestConsoleConversationCompactsAfterOverflow(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		path := api.create()
		upstream := startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: compactionLogPath(t, dataDir, path),
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "旧回答"}}, FinishReason: "stop"},
				{Fault: &fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}},
				{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusInternalServerError}},
				{Chunks: []fakemodel.Chunk{{Text: "重试成功", BeforeGate: "answer"}}, FinishReason: "stop"},
			},
			CompactionResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "超长后的摘要", BeforeGate: "summary"}}}},
		})
		ref := registerCompactionModel(api, upstream, "overflow", 200_000)
		api.json(http.MethodPut, modelProvidersAPI+"/"+ref.GetProviderId(), fmt.Sprintf(
			`{"name":"超长测试","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q,"retryPolicy":{"maxAttemptsBeforeOutput":1}}`, upstream),
			http.StatusOK, nil)
		api.ask(path, "旧提问")
		api.waitForAnswer(path, "旧回答")
		stream := api.subscribe(path)
		defer stream.close()
		runID := api.ask(path, "当前提问")
		api.waitForCompactionRequest(upstream)
		raw := readFakeModelRequests(t, api, upstream, "")
		sent := conversationModelMessages(t, raw[1])
		if len(sent) != 4 || !slices.Equal(sent[1:], []string{"user:旧提问", "assistant:旧回答", "user:当前提问"}) {
			t.Fatalf("收到超长错误前的请求不完整：%v", sent)
		}
		api.releaseGate(upstream, "summary")
		assertCompactedModelRequest(t, api, upstream, 4, runID, "超长后的摘要", "user:当前提问")
		raw = readFakeModelRequests(t, api, upstream, "")
		if !slices.Equal(conversationModelMessages(t, raw[2]), conversationModelMessages(t, raw[3])) {
			t.Fatal("超长以后的一次补发与后续网络重试没有使用同一份压缩上下文")
		}
		retry := stream.until("retry_scheduled").GetRun().GetRetryScheduled()
		if retry.GetAttempt() != 1 || retry.GetMaxAttempts() != 1 || retry.GetError().GetCode() != "MODEL_SERVER_ERROR" {
			t.Fatalf("超长恢复占用了已有的重试次数：%v", retry)
		}
		api.releaseGate(upstream, "answer")
		api.waitForAnswer(path, "重试成功")
	})
}

func TestConsoleConversationCompactsBeforeSmallerModel(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		path := api.create()
		logPath := compactionLogPath(t, dataDir, path)
		answer, question, summary := strings.Repeat("a", 41_000), strings.Repeat("b", 52_000), strings.Repeat("s", 2_800)
		large := startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: logPath,
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: answer}}, FinishReason: "stop"},
			},
			CompactionResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: summary, BeforeGate: "summary"}}}},
		})
		small := startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: logPath, ChatContextWindowTokens: 18_000,
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "较小模型回答", BeforeGate: "answer"}}, FinishReason: "stop"},
			},
		})
		registerCompactionModel(api, large, "large", 200_000)
		smallRef := registerCompactionModel(api, small, "small", 18_000)
		api.ask(path, "从大窗口开始")
		api.waitForAnswer(path, answer)
		api.json(http.MethodPut, path+"/model", fmt.Sprintf(`{"model":{"providerId":%q,"modelId":"small"}}`, smallRef.GetProviderId()), http.StatusOK, nil)
		runID := api.ask(path, question)
		sent, records := api.waitForCompactionRequest(large)
		if len(sent) != 4 || sent[1] != "user:从大窗口开始" || sent[2] != "assistant:"+answer || !strings.Contains(sent[3], "关键背景") {
			t.Fatal("较小窗口的摘要调用没有交给上次回答的模型")
		}
		plan := assertPersistedCompactionInput(t, records, sent, runID, "large")
		var summaryRequest struct {
			MaxTokens           int32 `json:"max_tokens"`
			MaxCompletionTokens int32 `json:"max_completion_tokens"`
		}
		raw := readFakeModelRequests(t, api, large, "compaction")
		if err := json.Unmarshal(raw[0], &summaryRequest); err != nil {
			t.Fatal(err)
		}
		limit := max(summaryRequest.MaxTokens, summaryRequest.MaxCompletionTokens)
		if limit != plan.GetMaxOutputTokens() || limit < 700 || limit >= 900 {
			t.Fatalf("摘要输出上限未按较小窗口和最近原文计算：%d", limit)
		}
		if requests := readFakeModelRequests(t, api, small, ""); len(requests) != 0 {
			t.Fatal("摘要生成结束前就请求了较小窗口模型")
		}
		api.releaseGate(large, "summary")
		assertCompactedModelRequest(t, api, small, 1, runID, summary, "user:"+question)
		api.releaseGate(small, "answer")
		api.waitForAnswer(path, "较小模型回答")
	})
}

func TestConsoleConversationRetriesOverflowOnlyOnce(t *testing.T) {
	for _, test := range []struct {
		name   string
		second fakemodel.Response
		status commonv1.RunStatus
		code   string
	}{
		{"压缩后直接成功", fakemodel.Response{Chunks: []fakemodel.Chunk{{Text: "补发后的回答"}}, FinishReason: "stop"},
			commonv1.RunStatus_RUN_STATUS_COMPLETED, ""},
		{"再次超长则结束", fakemodel.Response{Fault: &fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}},
			commonv1.RunStatus_RUN_STATUS_FAILED, "MODEL_CONTEXT_OVERFLOW"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dataDir := filepath.Join(testpath.TempDir(t), "data")
			serveCompactionConversation(t, dataDir, func(api conversationRequests) {
				path := api.create()
				upstream := startFakeModelWithScript(t, fakemodel.Script{
					SnapshotFile: compactionLogPath(t, dataDir, path),
					Responses: []fakemodel.Response{
						{Chunks: []fakemodel.Chunk{{Text: "旧回答"}}, FinishReason: "stop"},
						{Fault: &fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}},
						test.second,
					},
					CompactionResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "超长恢复摘要"}}}},
				})
				registerCompactionModel(api, upstream, "overflow", 200_000)
				api.ask(path, "旧问题")
				api.waitForAnswer(path, "旧回答")
				stream := api.subscribe(path)
				defer stream.close()
				runID := api.ask(path, "新的问题")
				final := stream.until("run_finished")
				finished := final.GetRun().GetRunFinished()
				if final.GetRunId() != runID || finished.GetStatus() != test.status || finished.GetError().GetCode() != test.code {
					t.Fatalf("超长后的补发结果不符：%v", final)
				}
				assertCompactedModelRequest(t, api, upstream, 3, runID, "超长恢复摘要", "user:新的问题")
				if requests := readFakeModelRequests(t, api, upstream, "compaction"); len(requests) != 1 {
					t.Fatalf("超长恢复生成了 %d 次摘要，期望一次", len(requests))
				}
			})
		})
	}
}

func TestConsoleCompactionUsesTargetWhenPreviousModelUnavailable(t *testing.T) {
	for _, action := range []string{"停用模型", "移除模型", "删除服务"} {
		t.Run(action, func(t *testing.T) {
			dataDir := filepath.Join(testpath.TempDir(t), "data")
			serveCompactionConversation(t, dataDir, func(api conversationRequests) {
				path := api.create()
				logPath := compactionLogPath(t, dataDir, path)
				large := startFakeModelWithScript(t, fakemodel.Script{
					SnapshotFile: logPath,
					Responses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{
						{Fields: map[string]json.RawMessage{
							"reasoning":         json.RawMessage(`"旧模型的思考"`),
							"reasoning_details": json.RawMessage(`[{"type":"reasoning.encrypted","index":0,"data":"旧模型的密文"}]`),
						}},
						{Text: "旧模型回答"},
					}, FinishReason: "stop"}},
				})
				small := startFakeModelWithScript(t, fakemodel.Script{
					SnapshotFile: logPath, ChatContextWindowTokens: 20_000,
					CompactionResponses: []fakemodel.Response{
						{Chunks: []fakemodel.Chunk{{Text: "由新模型生成的摘要", BeforeGate: "summary"}}},
					},
					Responses: []fakemodel.Response{
						{Chunks: []fakemodel.Chunk{{Text: "由新模型生成的回答", BeforeGate: "answer"}}, FinishReason: "stop"},
					},
				})
				old := registerCompactionModel(api, large, "large", 200_000)
				selected := registerCompactionModel(api, small, "small", 20_000)
				api.ask(path, "较早的提问")
				api.waitForAnswer(path, "旧模型回答")
				provider := modelProvidersAPI + "/" + old.GetProviderId()
				switch action {
				case "停用模型":
					api.json(http.MethodPut, provider+"/models?modelId=large", `{"name":"large","isEnabled":false}`, http.StatusOK, nil)
				case "移除模型":
					api.json(http.MethodDelete, provider+"/models?modelId=large", "", http.StatusOK, nil)
				case "删除服务":
					api.json(http.MethodDelete, provider, "", http.StatusOK, nil)
				}
				api.json(http.MethodPut, path+"/model", fmt.Sprintf(`{"model":{"providerId":%q,"modelId":"small"}}`,
					selected.GetProviderId()), http.StatusOK, nil)
				question := strings.Repeat("x", 11_000)
				runID := api.ask(path, question)
				sent, records := api.waitForCompactionRequest(small)
				assertPersistedCompactionInput(t, records, sent, runID, "small")
				raw := readFakeModelRequests(t, api, small, "compaction")
				if !slices.Equal(sent[1:len(sent)-1], []string{"user:较早的提问", "assistant:旧模型回答"}) ||
					bytes.Contains(raw[0], []byte("旧模型的思考")) || bytes.Contains(raw[0], []byte("旧模型的密文")) ||
					len(readFakeModelRequests(t, api, large, "compaction")) != 0 ||
					len(readFakeModelRequests(t, api, large, "")) != 1 {
					t.Fatal("切换后的摘要请求未使用新模型的公开历史")
				}
				api.releaseGate(small, "summary")
				assertCompactedModelRequest(t, api, small, 1, runID, "由新模型生成的摘要", "user:"+question)
				api.releaseGate(small, "answer")
				api.waitForAnswer(path, "由新模型生成的回答")
			})
		})
	}
}

func TestConsoleContinueAfterCompactingStoppedAnswer(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var path, upstream, compactID string
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		path = api.create()
		upstream = startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: compactionLogPath(t, dataDir, path),
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "未完成的原文"}, {Text: "停止后不得出现", BeforeGate: "stop-tail"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "从原文接着回答", BeforeGate: "answer"}}, FinishReason: "stop"},
			},
			CompactionResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "旧内容摘要", BeforeGate: "summary"}}}},
			TitleResponses:      []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "首次完成后的标题", BeforeGate: "title"}}}},
		})
		registerCompactionModel(api, upstream, "stopped", 200_000)
		stream := api.subscribe(path)
		defer stream.close()
		runID := api.ask(path, "压缩前的原始提问")
		waitForConversationDelta(t, stream, runID, "未完成的原文")
		api.json(http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
		stream.until("run_finished")
		var compact conversationsv1.CompactResponse
		api.json(http.MethodPost, path+"/compact", "", http.StatusAccepted, &compact)
		compactID = compact.GetRunId()
		sent, records := api.waitForCompactionRequest(upstream)
		plan := assertPersistedCompactionInput(t, records, sent, compactID, "stopped")
		if len(sent) != 3 || sent[1] != "user:压缩前的原始提问" || len(plan.GetRetainedItemIds()) != 2 {
			t.Fatalf("手动压缩没有同时保留未完成原文和停止标记：%v，%v", sent, plan)
		}
		api.releaseGate(upstream, "summary")
		stream.until("context_compacted")
		stream.until("run_finished")
	})
	if err := os.Remove(filepath.Join(dataDir, "plugins", "conversations", "conversations.db")); err != nil {
		t.Fatal(err)
	}
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		var before conversationsv1.GetConversationResponse
		api.json(http.MethodGet, path, "", http.StatusOK, &before)
		if before.GetConversation().GetTitle() != "" || len(readFakeModelRequests(t, api, upstream, "title")) != 0 {
			t.Fatal("手动压缩被当作首次完成的回答，提前生成了标题")
		}
		continued := api.continueRun(path, "")
		assertCompactedModelRequest(t, api, upstream, 2, compactID, "旧内容摘要",
			"assistant:未完成的原文", stoppedContext, "user:从中断处接着写")
		api.releaseGate(upstream, "answer")
		api.waitForAnswer(path, "从原文接着回答")
		sent, records := api.waitForModelRequestSnapshot(upstream, "?snapshot=1&purpose=title", 1)
		request := records[len(records)-1].GetTitleRequested()
		finished := records[len(records)-2]
		if request == nil || finished.GetRunId() != continued ||
			finished.GetRun().GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED ||
			!slices.Equal(sent, []string{"system:" + request.GetSystemPrompt(), "user:压缩前的原始提问"}) {
			t.Fatalf("首次完成回答后，标题请求未根据原始提问先落盘再发出：%v", sent)
		}
		api.releaseGate(upstream, "title")
		api.waitForTitle(path, "首次完成后的标题")
	})
}

func TestConsoleConversationManualCompactionSurvivesRebuild(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var path, upstream, runID string
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		path = api.create()
		upstream = startFakeModelWithScript(t, fakemodel.Script{
			SnapshotFile: compactionLogPath(t, dataDir, path),
			Responses: []fakemodel.Response{
				{Chunks: []fakemodel.Chunk{{Text: "原分支回答"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "新分支回答"}}, FinishReason: "stop"},
				{Chunks: []fakemodel.Chunk{{Text: "重建后回答", BeforeGate: "answer"}}, FinishReason: "stop"},
			},
			CompactionResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "手动摘要", BeforeGate: "summary"}}}},
		})
		registerCompactionModel(api, upstream, "manual", 200_000)
		api.ask(path, "原分支提问")
		api.waitForAnswer(path, "原分支回答")
		old := assertBranchContents(t, api, path, "原分支提问", "原分支回答")
		api.json(http.MethodPost, path+"/edit", fmt.Sprintf(`{"itemId":%q,"text":"新分支提问"}`, old.GetItems()[0].GetId()), http.StatusAccepted, nil)
		api.waitForAnswer(path, "新分支回答")
		current := assertBranchContents(t, api, path, "新分支提问", "新分支回答")
		api.json(http.MethodPost, path+"/compact", fmt.Sprintf(`{"viewRevision":%q}`, old.GetViewRevision()), http.StatusConflict, nil)
		api.json(http.MethodPost, path+"/compact", `{"requester":{"kind":"REQUESTER_KIND_SYSTEM"}}`, http.StatusBadRequest, nil)

		stream := api.subscribe(path)
		defer stream.close()
		var compact conversationsv1.CompactResponse
		api.json(http.MethodPost, path+"/compact", fmt.Sprintf(`{"viewRevision":%q}`, current.GetViewRevision()), http.StatusAccepted, &compact)
		runID = compact.GetRunId()
		started := stream.until("run_started")
		requester := started.GetRun().GetRunStarted().GetRequester()
		if requester.GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER ||
			requester.GetClient() != commonv1.ClientKind_CLIENT_KIND_BROWSER {
			t.Fatalf("受理手动压缩时没有记录可信请求者：%v", requester)
		}
		sent, records := api.waitForCompactionRequest(upstream)
		assertPersistedCompactionInput(t, records, sent, runID, "manual")
		if len(sent) != 3 || sent[1] != "user:新分支提问" || !strings.Contains(sent[2], "关键背景") {
			t.Fatalf("手动压缩的输入越过当前分支或覆盖了最近条目：%v", sent)
		}
		api.json(http.MethodPost, path+"/compact", "", http.StatusConflict, nil)
		api.json(http.MethodPost, path+"/ask", `{"text":"压缩期间提问"}`, http.StatusConflict, nil)
		api.releaseGate(upstream, "summary")
		snapshot := stream.until("context_compacted")
		final := stream.until("run_finished")
		if snapshot.GetRunId() != runID || final.GetRunId() != runID ||
			final.GetRun().GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("手动压缩没有正常提交：%v，%v", snapshot, final)
		}
		resumed := api.openEvents(path+"/events", strconv.FormatInt(started.GetSequence(), 10))
		defer resumed.close()
		if replay := resumed.until("context_compacted"); replay.GetId() != snapshot.GetId() {
			t.Fatalf("断线续传未补发同一条压缩快照：%v", replay)
		}
		current = assertBranchContents(t, api, path, "新分支提问", "新分支回答")
		if len(current.GetItems()) != 3 || current.GetItems()[2].GetId() != snapshot.GetId() ||
			current.GetItems()[2].GetCompaction().GetSummary() != "手动摘要" {
			t.Fatalf("手动摘要没有出现在会话历史中：%v", current.GetItems())
		}
		api.json(http.MethodPut, path+"/branch", fmt.Sprintf(`{"leafEventId":%q}`, old.GetConversation().GetBranchLeafEventId()), http.StatusOK, nil)
		if other := assertBranchContents(t, api, path, "原分支提问", "原分支回答"); len(other.GetItems()) != 2 {
			t.Fatalf("手动压缩影响了另一个分支：%v", other.GetItems())
		}
		api.json(http.MethodDelete, path, "", http.StatusOK, nil)
		api.json(http.MethodPost, path+"/compact", "", http.StatusNotFound, nil)
	})
	if err := os.Remove(filepath.Join(dataDir, "plugins", "conversations", "conversations.db")); err != nil {
		t.Fatal(err)
	}
	serveCompactionConversation(t, dataDir, func(api conversationRequests) {
		api.json(http.MethodGet, path, "", http.StatusNotFound, nil)
		api.json(http.MethodPost, path+"/restore", "", http.StatusOK, nil)
		detail := assertBranchContents(t, api, path, "新分支提问", "新分支回答")
		if len(detail.GetItems()) != 3 || detail.GetItems()[2].GetCompaction().GetSummary() != "手动摘要" ||
			detail.GetLastRun().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("索引重建后没有还原最近快照和回答终态：%v", detail)
		}
		api.ask(path, "索引重建后继续")
		assertCompactedModelRequest(t, api, upstream, 3, runID, "手动摘要", "assistant:新分支回答", "user:索引重建后继续")
		api.releaseGate(upstream, "answer")
		api.waitForAnswer(path, "重建后回答")
	})
}

func serveCompactionConversation(t *testing.T, dataDir string, verify func(conversationRequests)) {
	t.Helper()
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		verify(api)
	})
}

func compactionLogPath(t *testing.T, dataDir, conversationPath string) string {
	t.Helper()
	return conversationLogPath(t, dataDir, strings.TrimPrefix(conversationPath, conversationsAPI+"/"))
}

func registerCompactionModel(api conversationRequests, upstream, modelID string, window int) *commonv1.ModelRef {
	api.t.Helper()
	var provider modelsv1.CreateProviderResponse
	api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(
		`{"name":%q,"modelId":%q,"protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q,"compatibility":{"thinkingFormat":"openrouter"}}`,
		modelID, modelID, upstream), http.StatusCreated, &provider)
	ref := provider.GetModel().GetRef()
	api.json(http.MethodPut, modelProvidersAPI+"/"+ref.GetProviderId()+"/models?modelId="+modelID, fmt.Sprintf(
		`{"name":%q,"isEnabled":true,"confirmCapabilities":true,"capabilityOverrides":{"contextWindowTokens":%d,"maxOutputTokens":4096}}`,
		modelID, window), http.StatusOK, nil)
	return ref
}

func (a conversationRequests) waitForCompactionRequest(upstream string) ([]string, []*conversationsv1.ConversationEvent) {
	a.t.Helper()
	return a.waitForModelRequestSnapshot(upstream, "?snapshot=1&purpose=compaction", 1)
}

func readFakeModelRequests(t *testing.T, api conversationRequests, upstream, purpose string) []json.RawMessage {
	t.Helper()
	target := upstream + "/__fakemodel/requests"
	if purpose != "" {
		target += "?purpose=" + purpose
	}
	status, data, err := request(api.ctx, api.client, http.MethodGet, target)
	var requests []json.RawMessage
	if err != nil || status != http.StatusOK || json.Unmarshal(data, &requests) != nil {
		t.Fatalf("读取假模型请求失败：HTTP %d，%v", status, err)
	}
	return requests
}

func assertPersistedCompactionInput(t *testing.T, records []*conversationsv1.ConversationEvent, sent []string,
	runID, model string) *commonv1.CompactionInput {
	t.Helper()
	for _, record := range records {
		if input := record.GetRun().GetCompactionRequested(); input != nil && record.GetRunId() == runID {
			if input.GetModel().GetModelId() != model || len(input.GetItemIds()) == 0 ||
				len(sent) < 2 || sent[len(sent)-1] != "user:"+input.GetInstruction() ||
				(input.GetSystemPrompt() != "" && sent[0] != "system:"+input.GetSystemPrompt()) {
				t.Fatalf("摘要请求与入口时已落盘的压缩输入不符：%v", input)
			}
			return input
		}
	}
	t.Fatal("假模型收到摘要请求前没有压缩输入记录")
	return nil
}

func assertCompactedModelRequest(t *testing.T, api conversationRequests, upstream string, count int, runID, summary string, retained ...string) {
	t.Helper()
	sent, records := api.waitForModelRequest(upstream, count)
	if len(sent) != len(retained)+2 || !strings.HasPrefix(sent[0], "system:") ||
		!strings.HasPrefix(sent[1], "user:") || !strings.Contains(sent[1], "<compacted-summary>\n"+summary+"\n</compacted-summary>") ||
		!slices.Equal(sent[2:], retained) {
		t.Fatalf("请求没有只包含摘要与保留原文，共收到 %d 条消息", len(sent))
	}
	var snapshots int
	for _, record := range records {
		if item := record.GetRun().GetContextCompacted(); item != nil {
			if (runID != "" && record.GetRunId() != runID) || item.GetSummary() != summary {
				t.Fatalf("发出回答请求时日志中的压缩快照不符：%v", item)
			}
			snapshots++
		}
	}
	if snapshots != 1 {
		t.Fatalf("发出回答请求时日志中的压缩快照数量为 %d，期望 1", snapshots)
	}
}
