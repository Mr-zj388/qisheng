package agents_test

import (
	"context"
	"encoding/json"
	"io"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/sdk"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/proto"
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
