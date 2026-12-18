package agents_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/sdk"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"agents": func(json.RawMessage) (sdk.Plugin, error) { return agents.New("0.0.0"), nil },
	})
}

type agentModel struct {
	modelsv1.UnimplementedModelServiceServer
}

func (*agentModel) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "agentmodel", Version: "0.0.0",
		Provides: []*kernelv1.ServiceProvision{{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName}},
	}
}

func (m *agentModel) Start(_ context.Context, host sdk.Host) error {
	modelsv1.RegisterModelServiceServer(host, m)
	return nil
}

func (*agentModel) GetModel(_ context.Context, req *modelsv1.GetModelRequest) (*modelsv1.GetModelResponse, error) {
	return &modelsv1.GetModelResponse{Model: &modelsv1.Model{
		Ref: req.GetRef(), IsEnabled: true,
		Capabilities: &modelsv1.ModelCapabilities{ContextWindowTokens: 350_000, MaxOutputTokens: 4096},
	}}, nil
}

func (*agentModel) Chat(req *modelsv1.ChatRequest, stream modelsv1.ModelService_ChatServer) error {
	if err := stream.Send(&modelsv1.ChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_ItemDelta{ItemDelta: &commonv1.ItemDelta{ItemId: req.GetNewUserItemId(), Text: req.GetSystemPrompt()}},
	}}); err != nil {
		return err
	}
	return stream.Send(&modelsv1.ChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}},
	}})
}

func TestDefaultAgentAdvancesRunWithSnapshot(t *testing.T) {
	options := plugintest.Options{CriticalPluginIDs: []string{"agents", "storage", "agentmodel", "agentobserver"}}
	observer := &agentObserver{}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), &agentModel{}, plugintest.WithHelper("agents", nil), observer); err != nil {
		t.Fatal(err)
	}
	client := observer.client
	defaultAgent, err := client.GetDefaultAgent(t.Context(), &agentsv1.GetDefaultAgentRequest{})
	agent := defaultAgent.GetAgent()
	if err != nil || agent.GetName() != "通用助手" || agent.GetSystemPrompt() == "" {
		t.Fatalf("读取默认智能体：%v，%v", defaultAgent, err)
	}
	const runID, prompt = "run-1", "会话已保存的提示词"
	agent.SystemPrompt = prompt
	ref := &commonv1.ModelRef{ProviderId: "demo", ModelId: "test-model"}
	stream, err := client.AdvanceRun(t.Context(), &agentsv1.AdvanceRunRequest{RunId: runID, Agent: agent, Model: ref, NewUserItemId: "question"})
	if err != nil {
		t.Fatal(err)
	}
	start, err := stream.Recv()
	started := start.GetEvent().GetRunStarted()
	if err != nil || start.GetEvent().GetRunId() != runID || started.GetAgentId() != agent.GetId() ||
		started.GetSystemPrompt() != prompt || !proto.Equal(started.GetModel(), ref) {
		t.Fatalf("运行开始事件未采用智能体快照：%v，%v", start, err)
	}
	delta, err := stream.Recv()
	if err != nil || delta.GetEvent().GetRunId() != runID || delta.GetEvent().GetItemDelta().GetText() != prompt ||
		delta.GetEvent().GetItemDelta().GetItemId() != "question" {
		t.Fatalf("模型未收到快照提示词，或增量未归入此次运行：%v，%v", delta, err)
	}
	finish, err := stream.Recv()
	if err != nil || finish.GetEvent().GetRunId() != runID ||
		finish.GetEvent().GetRunFinished().GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
		t.Fatalf("运行结束事件不符：%v，%v", finish, err)
	}
	if _, err := stream.Recv(); err != io.EOF {
		t.Fatalf("运行结束后流应关闭：%v", err)
	}
}

type agentObserver struct{ client agentsv1.AgentServiceClient }

func (*agentObserver) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "agentobserver", Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName}},
	}
}

func (p *agentObserver) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.client = agentsv1.NewAgentServiceClient(conn)
	return nil
}

func TestCompactionPressureIncludesToolContent(t *testing.T) {
	observer := &agentObserver{}
	options := plugintest.Options{CriticalPluginIDs: []string{"agents", "storage", "agentmodel", "agentobserver"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), &agentModel{}, plugintest.WithHelper("agents", nil), observer); err != nil {
		t.Fatal(err)
	}
	ref := &commonv1.ModelRef{ProviderId: "test", ModelId: "demo"}
	big := strings.Repeat("a", 100_000)
	legacy, err := structpb.NewStruct(map[string]any{"q": big})
	if err != nil {
		t.Fatal(err)
	}
	// 80% 阈值为 280,000。上次已用 200,000，最近消息占 55,344，还差 24,656。
	// 大参数约 25,000 token，分别验证原文、旧结构和结果文本都会跨过阈值。
	content := func(text string) []*commonv1.MessageContent {
		return []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: text}}}}
	}
	message := func(id, text string) *commonv1.ConversationItem {
		return &commonv1.ConversationItem{Id: id, Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
			Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: content(text),
		}}}
	}
	for _, tc := range []struct {
		name, raw, result string
		args              *structpb.Struct
		want              bool
	}{
		{"短参数", "{}", "ok", nil, false},
		{"按原文估算", `{"q":"` + big + `"}`, "ok", nil, true},
		{"旧条目无原文", "", "ok", legacy, true},
		{"原文优先不重复计算", "{}", "ok", legacy, false},
		{"长工具输出", "{}", big, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := &commonv1.ToolCallItem{CallId: "a", Name: "lookup", RawArguments: tc.raw, Arguments: tc.args}
			result := &commonv1.ToolResultItem{CallId: "a", Content: content(tc.result)}
			req := &agentsv1.PlanCompactionRequest{
				Model: ref, LastAnswer: &commonv1.RunStarted{Model: ref}, LastUsage: &commonv1.TokenUsage{InputTokens: 200_000}, LastInputItemCount: 1,
				Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE,
				Items: []*commonv1.ConversationItem{
					message("q", "较早提问"),
					{Id: "call", Content: &commonv1.ConversationItem_ToolCall{ToolCall: call}},
					{Id: "result", Content: &commonv1.ConversationItem_ToolResult{ToolResult: result}},
					message("recent", strings.Repeat("x", 221_344)),
				},
			}
			plan, err := observer.client.PlanCompaction(t.Context(), req)
			if err != nil || (plan.GetInput() != nil) != tc.want {
				t.Fatalf("预期触发压缩=%v，实际计划=%v，错误=%v", tc.want, plan.GetInput() != nil, err)
			}
		})
	}
}
