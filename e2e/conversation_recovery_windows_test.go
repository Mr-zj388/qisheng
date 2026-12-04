//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
)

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
			{Chunks: []fakemodel.Chunk{{Text: "继续生成的回答", BeforeGate: "recovered-first"}}, FinishReason: "stop"},
		},
	})
	api.registerModel(upstream)
	stream := api.subscribe(path)
	defer stream.close()
	runID := api.ask(path, "请在重启后继续")
	waitForConversationDelta(t, stream, runID, "检查点")
	waitForCheckpointInterval(t, ctx)
	api.releaseGate(upstream, "checkpoint-tail")
	waitForConversationDelta(t, stream, runID, "里的半截回答")
	waitForCheckpointInterval(t, ctx)

	if output, err := exec.CommandContext(ctx, "taskkill", "/F", "/PID", strconv.Itoa(command.Process.Pid)).CombinedOutput(); err != nil {
		t.Fatalf("强制结束控制台进程失败：%v，%s", err, output)
	}
	select {
	case <-process.exited:
	case <-ctx.Done():
		t.Fatal("taskkill 后控制台进程仍未退出")
	}
	stream.close()

	// 连续启动两次，第二次读取同一份日志时也只能看到一个恢复条目和一个终态。
	for attempt := range 2 {
		testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
			loginWithProbe(t, ctx, client, origin)
			api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
			api.waitReady(conversationsAPI, http.StatusOK)
			assertConversationEnded(api, dataDir, path, runID, "检查点里的半截回答",
				commonv1.RunStatus_RUN_STATUS_INTERRUPTED, commonv1.IncompleteReason_INCOMPLETE_REASON_PROCESS_INTERRUPTED)
			if attempt == 0 {
				return
			}
			api.waitForAdapter()
			stream := api.subscribe(path)
			defer stream.close()
			continued := api.continueRun(path)
			question := stream.until("question").GetQuestion()
			if question.GetType() != conversationsv1.QuestionType_QUESTION_TYPE_CONTINUE {
				t.Fatalf("续写没有记录为继续提问：%v", question)
			}
			api.assertUpstreamContext(upstream, path, continued, 2,
				"user:请在重启后继续", "assistant:检查点里的半截回答", interruptedContext, "user:从中断处接着写")
			api.releaseGate(upstream, "recovered-first")
			api.waitForAnswer(path, "继续生成的回答")
		})
	}
}

func waitForCheckpointInterval(t *testing.T, ctx context.Context) {
	t.Helper()
	// 假模型由闸门暂停，留两个检查点周期供控制台将已收到的内容刷盘。
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("等待检查点刷盘超时")
	}
}
