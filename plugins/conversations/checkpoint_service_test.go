package conversations

import (
	"bytes"
	"database/sql"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/sqlite"
)

func TestRunCheckpointCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, err := sql.Open("sqlite", ":memory:")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = db.Close() }()
		schema, err := migrations.ReadFile("migrations/0002_create_run_checkpoints.sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(t.Context(), string(schema)); err != nil {
			t.Fatal(err)
		}
		var log checkpointTestLog
		s := &service{db: &sqlite.DB{Write: db}, logger: slog.New(slog.NewTextHandler(&log, nil))}
		current := &session{}
		pending := &pendingItem{item: userMessage("item", "")}
		pending.text.WriteString("第一段")
		output := &runOutput{items: []*pendingItem{pending}, dirty: true}
		writer := s.startRunCheckpoints(t.Context(), current, &activeRun{id: "test-run"}, output)
		defer func() {
			writer.stop()
			s.runs.Wait()
		}()

		for want := 1; want <= 2; want++ {
			time.Sleep(1499 * time.Millisecond)
			synctest.Wait()
			if count := strings.Count(log.String(), "event=run_checkpoint_saved"); count != want-1 {
				t.Fatalf("未满 1.5 秒时已提交 %d 次，期望 %d 次", count, want-1)
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
			if logText := log.String(); strings.Count(logText, "event=run_checkpoint_saved") != want {
				t.Fatalf("满 1.5 秒时应已提交 %d 次，日志为 %s", want, logText)
			}

			current.mu.Lock()
			pending.text.WriteString("后续内容")
			output.dirty = true
			current.mu.Unlock()
		}

		writer.stop()
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		if logText := log.String(); strings.Count(logText, "event=run_checkpoint_saved") != 2 {
			t.Fatalf("停止后仍提交了旧快照，日志为 %s", logText)
		}
	})
}

type checkpointTestLog struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (log *checkpointTestLog) Write(p []byte) (int, error) {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.buffer.Write(p)
}

func (log *checkpointTestLog) String() string {
	log.mu.Lock()
	defer log.mu.Unlock()
	return log.buffer.String()
}
