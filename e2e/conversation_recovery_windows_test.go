//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
)

func TestConsoleConversationRegenerateBeforeCheckpoint(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	command, process, origin := startDataConsoleBinary(t, ctx, dataDir, *probePath)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	loginWithProbe(t, ctx, client, origin)
	api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
	api.waitReady(conversationsAPI, http.StatusOK)
	path := api.create()
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		SnapshotFile: conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/")),
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{{Text: "进程退出前不应出现", BeforeGate: "crash-first"}}, FinishReason: "stop"},
			{Chunks: []fakemodel.Chunk{{Text: "中断后重新生成", BeforeGate: "regenerate-first"}}, FinishReason: "stop"},
		},
	})
	api.registerModel(upstream)
	runID := api.ask(path, "尚未收到回答的提问")
	api.waitForModelRequest(upstream, 1)
	if output, err := exec.CommandContext(ctx, "taskkill", "/F", "/PID", strconv.Itoa(command.Process.Pid)).CombinedOutput(); err != nil {
		t.Fatalf("强制结束控制台进程失败：%v，%s", err, output)
	}
	select {
	case <-process.exited:
	case <-ctx.Done():
		t.Fatal("taskkill 后控制台进程仍未退出")
	}

	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(conversationsAPI, http.StatusOK)
		old := assertBranchContents(t, api, path, "尚未收到回答的提问")
		if old.GetLastRunId() != runID || old.GetLastRun().GetStatus() != commonv1.RunStatus_RUN_STATUS_INTERRUPTED {
			t.Fatalf("没有保留无回答运行的中断状态：%v", old)
		}
		api.json(http.MethodPost, path+"/regenerate", `{"runId":"unknown"}`, http.StatusNotFound, nil)
		api.json(http.MethodPost, path+"/regenerate", fmt.Sprintf(`{"runId":%q,"itemId":%q}`, runID, old.GetItems()[0].GetId()), http.StatusUnprocessableEntity, nil)
		var regen conversationsv1.AskResponse
		api.json(http.MethodPost, path+"/regenerate", fmt.Sprintf(`{"runId":%q}`, runID), http.StatusAccepted, &regen)
		sent, records := api.waitForModelRequest(upstream, 2)
		var question, regeneration *conversationsv1.ConversationEvent
		for _, record := range records {
			if record.GetRunId() == runID && record.GetQuestion() != nil {
				question = record
			}
			if record.GetRunId() == regen.GetRunId() && record.GetRegeneration() != nil {
				regeneration = record
			}
		}
		if len(sent) == 0 || !slices.Equal(sent[1:], []string{"user:尚未收到回答的提问"}) ||
			regeneration == nil || regeneration.GetParentId() != question.GetId() {
			t.Fatalf("重新生成没有复用中断运行的原提问：上游 %v，日志 %v", sent, regeneration)
		}
		api.releaseGate(upstream, "regenerate-first")
		api.waitForAnswer(path, "中断后重新生成")
		current := assertBranchContents(t, api, path, "尚未收到回答的提问", "中断后重新生成")
		if current.GetBranches().GetTotal() != 2 || current.GetItems()[0].GetId() != old.GetItems()[0].GetId() {
			t.Fatalf("中断运行重新生成后没有形成新分支：%v", current)
		}
	})
}

func TestConsoleConversationCrashRecovery(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	command, process, origin := startDataConsoleBinary(t, ctx, dataDir, *probePath)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	loginWithProbe(t, ctx, client, origin)
	api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
	api.waitReady(conversationsAPI, http.StatusOK)
	path := api.create()
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		Models:       []string{"e2e-model"},
		SnapshotFile: conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/")),
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{
				{Text: "检查点"},
				{Text: "里的半截回答", BeforeGate: "checkpoint-tail"},
				{Text: "未输出", BeforeGate: "crash-tail"},
			}},
			{Chunks: []fakemodel.Chunk{
				{Text: "写在只读日志的回答"},
				{Text: "未输出", BeforeGate: "readonly-tail"},
			}},
			{Chunks: []fakemodel.Chunk{{Text: "继续生成的回答", BeforeGate: "recovered-first"}}, FinishReason: "stop"},
		},
	})
	api.registerModel(upstream)
	stream := api.subscribe(path)
	defer stream.close()
	runID := api.ask(path, "请在重启后继续")
	waitForConversationDelta(t, stream, runID, "检查点")
	readOnly := api.create()
	readOnlyStream := api.subscribe(readOnly)
	defer readOnlyStream.close()
	readOnlyRunID := api.ask(readOnly, "请在只读日志中恢复")
	waitForConversationDelta(t, readOnlyStream, readOnlyRunID, "写在只读日志的回答")
	waitForCommittedCheckpoint(t, ctx, process.logPath, runID, 1)
	waitForCommittedCheckpoint(t, ctx, process.logPath, readOnlyRunID, 1)
	api.releaseGate(upstream, "checkpoint-tail")
	waitForConversationDelta(t, stream, runID, "里的半截回答")
	waitForCommittedCheckpoint(t, ctx, process.logPath, runID, 2)

	killConversationConsole(t, ctx, command, process)
	stream.close()
	readOnlyStream.close()
	readOnlyLog := conversationLogPath(t, dataDir, strings.TrimPrefix(readOnly, conversationsAPI+"/"))
	if err := os.Chmod(readOnlyLog, 0o400); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(readOnlyLog, 0o600) }()

	// 连续启动两次，第二次读取同一份日志时也只能看到一个恢复条目和一个终态。
	for attempt := range 2 {
		testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
			loginWithProbe(t, ctx, client, origin)
			api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
			api.waitReady(conversationsAPI, http.StatusOK)
			assertConversationEnded(api, dataDir, path, runID, "检查点里的半截回答",
				commonv1.RunStatus_RUN_STATUS_INTERRUPTED, commonv1.IncompleteReason_INCOMPLETE_REASON_PROCESS_INTERRUPTED)
			if attempt == 0 {
				status, body := api.send(http.MethodGet, readOnly, "")
				if status != http.StatusServiceUnavailable || !strings.Contains(string(body), "CONVERSATION_RECOVERY_FAILED") {
					t.Fatalf("只读会话应明确返回恢复失败：HTTP %d %s", status, body)
				}
				return
			}
			assertConversationEnded(api, dataDir, readOnly, readOnlyRunID, "写在只读日志的回答",
				commonv1.RunStatus_RUN_STATUS_INTERRUPTED, commonv1.IncompleteReason_INCOMPLETE_REASON_PROCESS_INTERRUPTED)
			api.waitForAdapter()
			const settingsPath = "/api/agents/default"
			const prompt = "请直接从上一段的末尾接着写。"
			api.waitReady(settingsPath, http.StatusOK)
			api.json(http.MethodPut, settingsPath, fmt.Sprintf(`{"systemPrompt":%q}`, prompt), http.StatusOK, nil)
			stream := api.subscribe(path)
			defer stream.close()
			continued := api.continueRun(path, "")
			question := stream.until("question").GetQuestion()
			if question.GetType() != conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE {
				t.Fatalf("续写没有记录为继续提问：%v", question)
			}
			records := api.assertUpstreamContext(upstream, path, continued, 3,
				"user:请在重启后继续", "assistant:检查点里的半截回答", interruptedContext, "user:从中断处接着写")
			var change, start *conversationsv1.ConversationEvent
			for _, record := range records {
				if record.GetRunId() != continued {
					continue
				}
				if record.GetSystemPromptChanged() != nil {
					if change != nil {
						t.Fatal("继续运行重复记录了系统提示变化")
					}
					change = record
				}
				if record.GetRun().GetRunStarted() != nil {
					start = record
				}
			}
			started := start.GetRun().GetRunStarted()
			if change.GetSystemPromptChanged().GetSystemPrompt() != prompt || started.GetSystemPrompt() != prompt ||
				change.GetSystemPromptChanged().GetAgentId() != started.GetAgentId() ||
				change.GetSequence()+1 != start.GetSequence() || change.GetId() != start.GetParentId() {
				t.Fatalf("继续请求进入假模型时，系统提示变化和运行开始快照不符：%v，%v", change, start)
			}
			api.releaseGate(upstream, "recovered-first")
			api.waitForAnswer(path, "继续生成的回答")
		})
		if attempt == 0 {
			if err := os.Chmod(readOnlyLog, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestConsoleConversationTitleCrashRecovery(t *testing.T) {
	const question = "甲乙丙丁戊己庚辛壬癸一二三四五六七八九十剩余文字"
	const fallback = "甲乙丙丁戊己庚辛壬癸一二三四五六七八九十"
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	command, process, origin := startDataConsoleBinary(t, ctx, dataDir, *probePath)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	loginWithProbe(t, ctx, client, origin)
	api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
	api.waitReady(conversationsAPI, http.StatusOK)
	path := api.create()
	journal := conversationLogPath(t, dataDir, strings.TrimPrefix(path, conversationsAPI+"/"))
	upstream := startFakeModelWithScript(t, fakemodel.Script{
		SnapshotFile: journal,
		Responses: []fakemodel.Response{
			{Chunks: []fakemodel.Chunk{{Text: "崩溃前已完成的回答"}}, FinishReason: "stop"},
		},
		TitleResponses: []fakemodel.Response{{Chunks: []fakemodel.Chunk{{Text: "尚未收到的标题", BeforeGate: "held-title"}}}},
	})
	api.registerModel(upstream)
	api.ask(path, question)
	_, records := api.waitForModelRequestSnapshot(upstream, "?snapshot=1&purpose=title", 1)
	if records[len(records)-1].GetTitleRequested() == nil {
		t.Fatal("强制退出前标题请求应已刷盘")
	}
	killConversationConsole(t, ctx, command, process)

	for range 2 {
		testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
			loginWithProbe(t, ctx, client, origin)
			api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
			api.waitReady(conversationsAPI, http.StatusOK)
			api.waitForTitle(path, fallback)
			api.waitForAnswer(path, "崩溃前已完成的回答")
			waitForUpstreamRequests(api, upstream, "?purpose=title", 1)
			var list conversationsv1.ListConversationsResponse
			api.json(http.MethodGet, conversationsAPI, "", http.StatusOK, &list)
			if len(list.GetItems()) != 1 || list.GetItems()[0].GetTitle() != fallback {
				t.Fatalf("列表索引未恢复回退标题：%v", &list)
			}
			if status, exported := api.send(http.MethodGet, path+"/export", ""); status != http.StatusOK ||
				strings.Count(string(exported), `"type":"title_set"`) != 1 || strings.Count(string(exported), `"type":"title_requested"`) != 1 {
				t.Fatalf("导出应保留原请求和唯一的恢复标题：HTTP %d %s", status, exported)
			}
		})
	}
}

func killConversationConsole(t *testing.T, ctx context.Context, command *exec.Cmd, process *consoleProcess) {
	t.Helper()
	if output, err := exec.CommandContext(ctx, "taskkill", "/F", "/PID", strconv.Itoa(command.Process.Pid)).CombinedOutput(); err != nil {
		t.Fatalf("强制结束控制台进程失败：%v，%s", err, output)
	}
	select {
	case <-process.exited:
	case <-ctx.Done():
		t.Fatal("taskkill 后控制台进程仍未退出")
	}
}

func waitForCommittedCheckpoint(t *testing.T, ctx context.Context, logPath, runID string, checkpoint int) {
	t.Helper()
	marker := fmt.Sprintf(" event=run_checkpoint_saved run_id=%s checkpoint=%d", runID, checkpoint)
	tick := time.NewTicker(30 * time.Millisecond)
	defer tick.Stop()
	for {
		for line := range strings.SplitSeq(readConsoleLog(t, logPath), "\n") {
			if strings.HasSuffix(strings.TrimSpace(line), marker) {
				return
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("运行 %s 的第 %d 个检查点未确认提交", runID, checkpoint)
		}
	}
}
