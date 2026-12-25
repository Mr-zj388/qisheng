//go:build e2e

package e2e

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/plugins/tools"
	"github.com/Mr-zj388/qisheng/sdk"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type compactionAgentCaller struct{ host sdk.Host }

func (*compactionAgentCaller) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "agentrunner", Dependencies: []*kernelv1.ServiceDependency{
		{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName},
	}}
}

func (p *compactionAgentCaller) Start(_ context.Context, host sdk.Host) error {
	p.host = host
	return nil
}

type compactionModelProbe struct {
	modelsv1.UnimplementedModelServiceServer
	calls chan *modelsv1.ChatRequest
}

func (*compactionModelProbe) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "modelprobe", Provides: []*kernelv1.ServiceProvision{
		{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
	}}
}

func (p *compactionModelProbe) Start(_ context.Context, host sdk.Host) error {
	modelsv1.RegisterModelServiceServer(host, p)
	return nil
}

func (*compactionModelProbe) GetModel(_ context.Context, request *modelsv1.GetModelRequest) (*modelsv1.GetModelResponse, error) {
	return &modelsv1.GetModelResponse{Model: &modelsv1.Model{Ref: request.GetRef(), IsEnabled: true, Capabilities: &modelsv1.ModelCapabilities{
		ContextWindowTokens: 350_000, MaxOutputTokens: 4096,
	}}}, nil
}

func (p *compactionModelProbe) Chat(request *modelsv1.ChatRequest, stream modelsv1.ModelService_ChatServer) error {
	select {
	case p.calls <- request:
	case <-stream.Context().Done():
		return stream.Context().Err()
	}
	item := compactionTestMessage("summary", "契约摘要", commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT)
	if err := stream.Send(&modelsv1.ChatResponse{Event: &commonv1.RunEvent{Event: &commonv1.RunEvent_ItemCompleted{
		ItemCompleted: item,
	}}}); err != nil {
		return err
	}
	return stream.Send(&modelsv1.ChatResponse{Event: &commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{
		RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED, FinishReason: commonv1.FinishReason_FINISH_REASON_STOP},
	}}})
}

func TestAgentCompactionAtEightyPercent(t *testing.T) {
	runner := &compactionAgentCaller{}
	models := &compactionModelProbe{calls: make(chan *modelsv1.ChatRequest, 3)}
	if err := plugintest.Start(t, plugintest.Options{ProfileConfig: storageConfig(t, t.TempDir())}, storage.New("test"), models, tools.New("test"), agents.New("test"), runner); err != nil {
		t.Fatal(err)
	}
	conn, err := runner.host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	client := agentsv1.NewAgentServiceClient(conn)
	ref := &commonv1.ModelRef{ProviderId: "service", ModelId: "model"}
	// 输出以外的可用窗口保留 55 344 token。新增原文正好占这么多，
	// 加上 224 656 的实际输入用量，刚好达到 350 000 的 80%。
	items := []*commonv1.ConversationItem{
		compactionTestMessage("old", "较早的提问", commonv1.MessageRole_MESSAGE_ROLE_USER),
		compactionTestMessage("recent", strings.Repeat("x", 221_344), commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT),
	}
	for _, tc := range []struct {
		name       string
		input      int32
		inputCount int32
		shouldPlan bool
		invalid    bool
	}{
		{"位置无效", 224_656, 3, false, true},
		{"低于阈值一个 token", 224_655, 1, false, false},
		{"恰好达到阈值", 224_656, 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := client.PlanCompaction(t.Context(), &agentsv1.PlanCompactionRequest{
				Model: ref, Items: items, LastInputItemCount: tc.inputCount,
				LastUsage:    &commonv1.TokenUsage{InputTokens: tc.input},
				LastAnswer:   &commonv1.RunStarted{Model: ref, SystemPrompt: "原系统提示"},
				SystemPrompt: "原系统提示", Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE,
			})
			wantCode := codes.OK
			if tc.invalid {
				wantCode = codes.InvalidArgument
			}
			if status.Code(err) != wantCode || (plan.GetInput() != nil) != tc.shouldPlan {
				t.Fatalf("压缩计划不符：%v，%v", plan, err)
			}
			select {
			case <-models.calls:
				t.Fatal("规划阶段调用了模型")
			default:
			}
			if !tc.shouldPlan {
				return
			}
			stream, err := client.CompactContext(t.Context(), &agentsv1.CompactContextRequest{
				RunId: "run", Items: items[:1], Input: plan.GetInput(),
			})
			if err != nil {
				t.Fatal(err)
			}
			response, err := stream.Recv()
			item := response.GetEvent().GetContextCompacted()
			if err != nil || item.GetSummary() != "契约摘要" || !slices.Equal(item.GetRetainedItemIds(), []string{"recent"}) {
				t.Fatalf("压缩契约返回的结果不符：%v，%v", response, err)
			}
			call := <-models.calls
			if call.GetPurpose() != modelsv1.ChatPurpose_CHAT_PURPOSE_COMPACTION ||
				call.GetSystemPrompt() != "原系统提示" || call.GetMaxOutputTokens() != 4096 ||
				len(call.GetItems()) != 2 || call.GetItems()[0].GetId() != "old" {
				t.Fatal("摘要模型没有收到压缩用途、历史系统提示、模型输出上限和待压缩前缀")
			}
		})
	}
}

func compactionTestMessage(id, text string, role commonv1.MessageRole) *commonv1.ConversationItem {
	return &commonv1.ConversationItem{Id: id, Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED,
		Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: role,
			Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}},
		}},
	}
}
