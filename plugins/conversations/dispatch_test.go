package conversations

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	cv "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"google.golang.org/grpc"
)

// 模拟步进流的对端。收到 ACK 就能调用工具，因而此刻必须已成功同步标记。
type dispatchProbe struct {
	agentsv1.AgentServiceClient
	agentsv1.AgentService_AdvanceToolsClient
	requested bool
	completed bool
	synced    bool
	acks      []string
}

func (p *dispatchProbe) AdvanceTools(context.Context, ...grpc.CallOption) (agentsv1.AgentService_AdvanceToolsClient, error) {
	return p, nil
}
func (p *dispatchProbe) Send(frame *agentsv1.AdvanceToolsRequest) error {
	if id := frame.GetDispatchAck(); id != "" {
		p.acks = append(p.acks, id)
		if !p.synced {
			return errors.New("在 Sync 成功前已收到派发确认")
		}
	}
	return nil
}
func (p *dispatchProbe) Recv() (*agentsv1.AdvanceToolsResponse, error) {
	if p.completed {
		return nil, io.EOF
	}
	if p.requested {
		p.completed = true
		return &agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_Completed{Completed: &toolsv1.CallToolResponse{Result: &commonv1.ToolResultItem{CallId: "write"}}}}, nil
	}
	p.requested = true
	return &agentsv1.AdvanceToolsResponse{Frame: &agentsv1.AdvanceToolsResponse_Dispatch{Dispatch: &toolsv1.ToolEvaluation{CallId: "write", RiskLevel: toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE}}}, nil
}
func TestDispatchRequiresSuccessfulJournalSync(t *testing.T) {
	failed := errors.New("模拟刷盘失败")
	for _, tc := range []struct {
		name string
		err  error
	}{{"同步成功", nil}, {"同步失败", failed}} {
		t.Run(tc.name, func(t *testing.T) {
			h, current := newEventTestSession(t, io.Discard)
			probe := &dispatchProbe{}
			h.service.agents = probe
			h.service.writeRecord = func(path string, record *cv.ConversationEvent, create bool) (journalPosition, error) {
				if record.GetToolDispatched() == nil {
					return appendRecord(path, record, create)
				}
				return appendRecordWithSync(path, record, create, func(file *os.File) error {
					data, err := os.ReadFile(file.Name())
					if err != nil || !strings.Contains(string(data), `"toolDispatched":{"callId":"write"`) {
						t.Fatalf("同步前未写入本次调用 %v %s", err, data)
					}
					if tc.err != nil {
						return tc.err
					}
					if err := file.Sync(); err != nil {
						return err
					}
					probe.synced = true
					return nil
				})
			}
			_, err := h.service.runTools(t.Context(), current, &agentsv1.ToolBatch{RunId: "run", Calls: []*toolsv1.ToolCall{{CallId: "write", Name: "web_write", RawArguments: "{}"}}})
			data, readErr := os.ReadFile(current.path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.err != nil {
				if !errors.Is(err, failed) || len(probe.acks) != 0 || strings.Contains(string(data), "tool_dispatched") {
					t.Fatalf("同步失败未回滚或已确认 %v %v", err, probe.acks)
				}
			} else if err != nil || !probe.synced || len(probe.acks) != 1 || probe.acks[0] != "write" {
				t.Fatalf("同步成功后未按调用确认 %v %v", err, probe.acks)
			}
		})
	}
}
