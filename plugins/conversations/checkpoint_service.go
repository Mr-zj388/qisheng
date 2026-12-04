package conversations

import (
	"context"
	"sync"
	"time"
)

const checkpointInterval = 1500 * time.Millisecond

type checkpointWriter struct {
	ctx       context.Context
	cancel    context.CancelFunc
	commitMu  sync.Mutex
	committed int
}

func (writer *checkpointWriter) stop() int {
	// 终态写入前取消后续提交，只等已经开始的提交完成。
	writer.commitMu.Lock()
	defer writer.commitMu.Unlock()
	writer.cancel()
	return writer.committed
}

func (s *service) startRunCheckpoints(ctx context.Context, current *session, run *activeRun, output *runOutput) *checkpointWriter {
	ctx, cancel := context.WithCancel(ctx)
	writer := &checkpointWriter{ctx: ctx, cancel: cancel, committed: run.checkpoints}
	ticker := time.NewTicker(checkpointInterval)
	s.runs.Go(func() {
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				current.mu.Lock()
				if !output.dirty || ctx.Err() != nil {
					current.mu.Unlock()
					continue
				}
				// 写入期间增量继续累积，下个周期只读取此时最新的条目。
				items := output.snapshots()
				output.dirty = false
				current.mu.Unlock()

				if err := writer.save(s.db, run.id, items); err != nil {
					if ctx.Err() == nil {
						current.mu.Lock()
						output.dirty = true
						current.mu.Unlock()
						s.logger.ErrorContext(ctx, "保存运行检查点失败", "run_id", run.id, "error", err)
					}
					continue
				}
				s.logger.InfoContext(ctx, "运行检查点已提交", "event", "run_checkpoint_saved", "run_id", run.id, "checkpoint", writer.committed)
			}
		}
	})
	return writer
}
