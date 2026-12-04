package fakemodel

import (
	"context"
	"io"
	"time"
)

// replay 推进已开始的流。发送前的 HTTP 故障由协议处理器响应。
func (s *Server) replay(ctx context.Context, response Response, write func(int, Chunk)) error {
	chunks := response.Chunks
	if response.Fault != nil {
		chunks = chunks[:response.Fault.AfterChunks]
	}
	for i, chunk := range chunks {
		if delay := time.Duration(response.DelayMS) * time.Millisecond; i > 0 && delay > 0 {
			if err := s.wait(ctx, delay); err != nil {
				return err
			}
		}
		if g := s.gates[chunk.BeforeGate]; g != nil {
			select {
			case <-g.open:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		write(i, chunk)
	}
	if response.Fault == nil || response.Fault.Kind == FaultOverloaded {
		return nil
	}
	if response.Fault.Kind == FaultDisconnect {
		return io.ErrUnexpectedEOF
	}
	<-ctx.Done()
	return ctx.Err()
}
