//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
)

func TestConsoleConversationCheckpointDoesNotBlockStream(t *testing.T) {
	script := filepath.Join(t.TempDir(), "checkpoint-lock.json")
	if err := os.WriteFile(script, []byte(`{
		"models":["e2e-model"],
		"responses":[{"chunks":[{"text":"第一段"},{"text":"第二段","beforeGate":"next"},{"text":"未输出","beforeGate":"tail"}]}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := startFakeModel(t, script)
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.registerModel(upstream)
		path := api.create()

		db, err := sql.Open("sqlite", filepath.Join(dataDir, "plugins", "conversations", "conversations.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Fatal(err)
		}
		defer func() { _, _ = conn.ExecContext(ctx, "ROLLBACK") }()

		streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		streamAPI := api
		streamAPI.ctx = streamCtx
		stream := streamAPI.subscribe(path)
		defer stream.close()
		runID := api.ask(path, "在检查点写锁下继续输出")
		waitForConversationDelta(t, stream, runID, "第一段")

		// 闸门决定增量何时发送。锁跨过首个检查点周期，期间始终阻止 SQLite 写入。
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-streamCtx.Done():
			t.Fatal("等待首个检查点周期超时")
		}
		api.releaseGate(upstream, "next")
		waitForConversationDelta(t, stream, runID, "第二段")

		api.json(http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
		assertConversationEnded(api, dataDir, path, runID, "第一段第二段",
			commonv1.RunStatus_RUN_STATUS_STOPPED, commonv1.IncompleteReason_INCOMPLETE_REASON_USER_STOPPED)
	})
}
