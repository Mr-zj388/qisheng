package agents_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/sdk/filestore"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"github.com/Mr-zj388/qisheng/sdk/storage"

	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/sdk"
	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"agents": func(json.RawMessage) (sdk.Plugin, error) { return agents.New("0.0.0"), nil },
	})
}

type agentModel struct {
	dispatched chan string
	modelsv1.UnimplementedModelServiceServer
	toolsv1.UnimplementedToolServiceServer
	window   int32
	blobs    *storage.Client
	received chan string
}

func (*agentModel) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "models", Version: "0.0.0", Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}},
		Provides: []*kernelv1.ServiceProvision{{ServiceName: toolsv1.ToolService_ServiceDesc.ServiceName}, {ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName}},
	}
}

func (m *agentModel) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	m.blobs = storage.NewClient(storagev1.NewStorageServiceClient(conn), host.Logger())
	modelsv1.RegisterModelServiceServer(host, m)
	toolsv1.RegisterToolServiceServer(host, m)
	return nil
}

func (m *agentModel) GetModel(_ context.Context, req *modelsv1.GetModelRequest) (*modelsv1.GetModelResponse, error) {
	return &modelsv1.GetModelResponse{Model: &modelsv1.Model{
		Ref: req.GetRef(), IsEnabled: true,
		Capabilities: &modelsv1.ModelCapabilities{ContextWindowTokens: m.window, MaxOutputTokens: 4096, SupportsImageInput: true, SupportsTools: true},
	}}, nil
}

func (*agentModel) ListTools(context.Context, *toolsv1.ListToolsRequest) (*toolsv1.ListToolsResponse, error) {
	return &toolsv1.ListToolsResponse{Tools: []*toolsv1.ToolDefinition{{Name: "test_read"}}}, nil
}
func (m *agentModel) Chat(req *modelsv1.ChatRequest, stream modelsv1.ModelService_ChatServer) error {
	if m.received != nil {
		child := req.GetImageHandles()["photo"].GetHandle()
		data, err := m.blobs.ReadBytes(stream.Context(), child, 64)
		if err != nil || string(data) != "image" {
			return status.Error(codes.InvalidArgument, "模型无法读取图片")
		}
		m.received <- child
		switch req.NewUserItemId {
		case "failure":
			return status.Error(codes.Internal, "模拟模型失败")
		case "cancel":
			<-stream.Context().Done()
			return stream.Context().Err()
		}
	}
	if req.GetPurpose() == modelsv1.ChatPurpose_CHAT_PURPOSE_CONVERSATION && len(req.ImageHandles) == 0 {
		if req.GetSystemPrompt() != "会话已保存的提示词" || len(req.Items) != 1 {
			return status.Error(codes.InvalidArgument, "日期上下文污染了系统提示词")
		}
		text := req.Items[0].GetMessage().GetContent()[0].GetText().GetText()
		if !strings.Contains(text, "时区") || !strings.Contains(text, "test_read") {
			return status.Error(codes.InvalidArgument, "未附加日期与重复提醒")
		}
	}
	if req.GetPurpose() == modelsv1.ChatPurpose_CHAT_PURPOSE_CONVERSATION && (len(req.GetTools()) != 1 || req.GetTools()[0].GetName() != "test_read") {
		return status.Error(codes.InvalidArgument, "缺失工具目录")
	}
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
	client := startAgentClient(t, 350_000)
	defaultAgent, err := client.GetDefaultAgent(t.Context(), &agentsv1.GetDefaultAgentRequest{})
	agent := defaultAgent.GetAgent()
	if err != nil || agent.GetName() != "通用助手" || agent.GetSystemPrompt() == "" {
		t.Fatalf("读取默认智能体：%v，%v", defaultAgent, err)
	}
	const runID, prompt = "run-1", "会话已保存的提示词"
	agent.SystemPrompt = prompt
	ref := &commonv1.ModelRef{ProviderId: "demo", ModelId: "test-model"}
	stream, err := client.AdvanceRun(t.Context(), &agentsv1.AdvanceRunRequest{RunId: runID, Agent: agent, Model: ref, NewUserItemId: "question", RepeatedToolName: "test_read", ConsecutiveCalls: 3})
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

type agentObserver struct {
	client agentsv1.AgentServiceClient
	blobs  storagev1.StorageServiceClient
}

func (*agentObserver) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "agentobserver", Version: "0.0.0",
		Dependencies: []*kernelv1.ServiceDependency{{ServiceName: storagev1.StorageService_ServiceDesc.ServiceName}, {ServiceName: agentsv1.AgentService_ServiceDesc.ServiceName}},
	}
}

func (p *agentObserver) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(agentsv1.AgentService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.client = agentsv1.NewAgentServiceClient(conn)
	blobs, err := host.Dependency(storagev1.StorageService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	p.blobs = storagev1.NewStorageServiceClient(blobs)
	return nil
}

func startAgentClient(t *testing.T, window int32) agentsv1.AgentServiceClient {
	t.Helper()
	observer := &agentObserver{}
	options := plugintest.Options{CriticalPluginIDs: []string{"agents", "storage", "models", "agentobserver"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), &agentModel{window: window}, plugintest.WithHelper("agents", nil), observer); err != nil {
		t.Fatal(err)
	}
	return observer.client
}

func TestCompactionPressureIncludesToolContent(t *testing.T) {
	client := startAgentClient(t, 350_000)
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
			plan, err := client.PlanCompaction(t.Context(), req)
			if err != nil || (plan.GetInput() != nil) != tc.want {
				t.Fatalf("预期触发压缩=%v，实际计划=%v，错误=%v", tc.want, plan.GetInput() != nil, err)
			}
		})
	}
}

func TestActiveToolThinking(t *testing.T) {
	client := startAgentClient(t, 100000)
	ref := &commonv1.ModelRef{ProviderId: "demo", ModelId: "test"}
	plan, err := client.PlanCompaction(t.Context(), &agentsv1.PlanCompactionRequest{Model: ref, Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE, LastAnswer: &commonv1.RunStarted{Model: ref}, LastUsage: &commonv1.TokenUsage{InputTokens: 90000}, LastInputItemCount: 1, Items: []*commonv1.ConversationItem{
		{Id: "old", Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER}}},
		{Id: "think", Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: "想"}}},
		{Id: "call", Content: &commonv1.ConversationItem_ToolCall{ToolCall: &commonv1.ToolCallItem{CallId: "a"}}},
		{Id: "result", Content: &commonv1.ConversationItem_ToolResult{ToolResult: &commonv1.ToolResultItem{CallId: "a", Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: strings.Repeat("x", 150000)}}}}}}},
	}})
	if err != nil || !slices.Equal(plan.GetInput().GetRetainedItemIds(), []string{"think", "call", "result"}) {
		t.Fatalf("活跃工具批次缺失 %v %v", plan, err)
	}
}

func TestCompactionPressureCountsOnlyNewImages(t *testing.T) {
	client := startAgentClient(t, 100_000)
	ref := &commonv1.ModelRef{ProviderId: "test", ModelId: "vision"}
	photo := func(id string) *commonv1.MessageContent {
		return &commonv1.MessageContent{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: id}}}
	}
	message := func(id string, parts ...*commonv1.MessageContent) *commonv1.ConversationItem {
		return &commonv1.ConversationItem{Id: id, Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
			Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: parts,
		}}}
	}
	// 触发阈值 30,368，保留预算 15,344。前两条已计入用量，新消息两张图和结构开销共 3,212。
	recent := message("recent", &commonv1.MessageContent{Content: &commonv1.MessageContent_Text{
		Text: &commonv1.TextContent{Text: strings.Repeat("x", 49_600)},
	}})
	for _, tc := range []struct {
		name     string
		usage    int32
		wantPlan bool
	}{
		{"差一个 token，不重复计算旧图", 27_155, false},
		{"两张新图恰好达到阈值", 27_156, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := client.PlanCompaction(t.Context(), &agentsv1.PlanCompactionRequest{
				Model: ref, Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_PRESSURE,
				LastAnswer: &commonv1.RunStarted{Model: ref}, LastInputItemCount: 2, LastUsage: &commonv1.TokenUsage{InputTokens: tc.usage},
				Items: []*commonv1.ConversationItem{message("old", photo("a")), recent, message("new", photo("b"), photo("c"))},
			})
			if err != nil || (plan.GetInput() != nil) != tc.wantPlan {
				t.Fatalf("预期触发压缩=%v，实际计划=%v，错误=%v", tc.wantPlan, plan.GetInput() != nil, err)
			}
			if tc.wantPlan && !slices.Equal(plan.GetInput().GetRetainedItemIds(), []string{"recent", "new"}) {
				t.Fatalf("保留额度没有计入新图：%v", plan)
			}
		})
	}
}

func TestOverflowBudgetReservesRetainedToolImages(t *testing.T) {
	client := startAgentClient(t, 8192)
	photo := &commonv1.MessageContent{Content: &commonv1.MessageContent_Image{Image: &commonv1.ImageReference{AttachmentId: "photo"}}}
	// 待摘要的六张图会换成文字，若按原图计费，单是这部分就超过了摘要模型的窗口。
	old := &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER,
		Content: []*commonv1.MessageContent{photo, photo, photo, photo, photo, photo}}
	call := &commonv1.ToolCallItem{CallId: "a", Name: "lookup", RawArguments: "{}"}
	result := &commonv1.ToolResultItem{CallId: "a", Content: []*commonv1.MessageContent{
		{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: "结果"}}},
	}}
	req := &agentsv1.PlanCompactionRequest{
		Model:   &commonv1.ModelRef{ProviderId: "test", ModelId: "vision"},
		Trigger: agentsv1.CompactionTrigger_COMPACTION_TRIGGER_OVERFLOW,
		Items: []*commonv1.ConversationItem{
			{Id: "old", Content: &commonv1.ConversationItem_Message{Message: old}},
			{Id: "call", Content: &commonv1.ConversationItem_ToolCall{ToolCall: call}},
			{Id: "result", Content: &commonv1.ConversationItem_ToolResult{ToolResult: result}},
		},
	}
	plain, err := client.PlanCompaction(t.Context(), req)
	if err != nil || plain.GetInput() == nil {
		t.Fatalf("摘要里的图片应按占位文本估算：%v", err)
	}
	result.Content = append(result.Content, photo, photo)
	withImages, err := client.PlanCompaction(t.Context(), req)
	if err != nil || !slices.Equal(withImages.GetInput().GetRetainedItemIds(), []string{"call", "result"}) {
		t.Fatalf("保留区应包含完整工具批次：%v，%v", withImages, err)
	}
	// 两张保留图片各占 1,600 token，另有每块 4 token 的结构开销。
	if cost := plain.Input.MaxOutputTokens - withImages.Input.MaxOutputTokens; cost != 3208 {
		t.Errorf("保留两张图应从摘要输出预算中扣除 3208 token，实际扣除 %d", cost)
	}
	result.Content = append(result.Content, photo)
	if _, err := client.PlanCompaction(t.Context(), req); status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("保留三张图超过 4096 token 输入预算，应拒绝生成超额计划：%v", err)
	}
}

func TestAdvanceRunImageScope(t *testing.T) {
	observer := &agentObserver{}
	model := &agentModel{received: make(chan string, 1)}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"storage", "models", "agentobserver", "agents"}}, plugintest.NewStorage(t.TempDir()), model, plugintest.WithHelper("agents", nil), observer); err != nil {
		t.Fatal(err)
	}
	paths, err := observer.blobs.GetPaths(t.Context(), &storagev1.GetPathsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	files, err := filestore.Open(paths.FilesDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = files.Close() }()
	hash, err := files.Put(bytes.NewReader([]byte("image")))
	if err != nil {
		t.Fatal(err)
	}
	root, err := observer.blobs.IssueBlobHandle(t.Context(), &storagev1.IssueBlobHandleRequest{ReaderPluginId: "agents", Hash: hash})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := observer.client.GetDefaultAgent(t.Context(), &agentsv1.GetDefaultAgentRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"success", "failure", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			stream, err := observer.client.AdvanceRun(ctx, &agentsv1.AdvanceRunRequest{RunId: mode, NewUserItemId: mode, Agent: agent.Agent, Model: &commonv1.ModelRef{ModelId: "demo"}, ImageHandles: map[string]*modelsv1.ImageHandle{"photo": {Handle: root.Handle, MimeType: "image/png", SizeBytes: 5}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := stream.Recv(); err != nil {
				t.Fatal(err)
			}
			var child string
			select {
			case child = <-model.received:
			case <-ctx.Done():
				t.Fatal("模型没有读到子句柄")
			}
			if child == root.Handle {
				t.Fatal("泄露根句柄")
			}
			if mode == "cancel" {
				cancel()
			}
			for err == nil {
				_, err = stream.Recv()
			}
			if (mode == "success") != (err == io.EOF) {
				t.Fatal(err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := model.blobs.ReadBytes(t.Context(), child, 64); err != nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("步进结束后子句柄仍可读取")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func (*agentModel) EvaluateTools(_ context.Context, req *toolsv1.EvaluateToolsRequest) (*toolsv1.EvaluateToolsResponse, error) {
	return &toolsv1.EvaluateToolsResponse{Evaluations: []*toolsv1.ToolEvaluation{{CallId: req.Calls[0].CallId, Decision: toolsv1.ApprovalDecision_APPROVAL_DECISION_ALLOW, RiskLevel: toolsv1.ToolRiskLevel_TOOL_RISK_LEVEL_WRITE}}}, nil
}
func (m *agentModel) CallTool(_ context.Context, req *toolsv1.CallToolRequest) (*toolsv1.CallToolResponse, error) {
	m.dispatched <- req.Call.CallId
	return &toolsv1.CallToolResponse{Result: &commonv1.ToolResultItem{CallId: req.Call.CallId}}, nil
}

func (m *agentModel) CallToolScoped(stream toolsv1.ToolService_CallToolScopedServer) error {
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	response, err := m.CallTool(stream.Context(), frame.GetRequest())
	if err != nil {
		return err
	}
	return stream.Send(&toolsv1.CallToolScopedResponse{Response: response})
}

func TestDispatchRequiresDurableAckForSameCall(t *testing.T) {
	observer := &agentObserver{}
	model := &agentModel{dispatched: make(chan string, 2)}
	if err := plugintest.Start(t, plugintest.Options{CriticalPluginIDs: []string{"storage", "models", "agentobserver", "agents"}}, plugintest.NewStorage(t.TempDir()), model, plugintest.WithHelper("agents", nil), observer); err != nil {
		t.Fatal(err)
	}
	for _, ack := range []string{"other", "write"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		stream, err := observer.client.AdvanceTools(ctx)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		start := &agentsv1.ToolBatch{RunId: "run", Calls: []*toolsv1.ToolCall{{CallId: "write", Name: "web_write", RawArguments: "{}"}}}
		if err := stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_Start{Start: start}}); err != nil {
			cancel()
			t.Fatal(err)
		}
		event, err := stream.Recv()
		if err != nil || event.GetDispatch().GetCallId() != "write" || len(model.dispatched) != 0 {
			cancel()
			t.Fatal("调用早于派发确认", event, err)
		}
		if err := stream.Send(&agentsv1.AdvanceToolsRequest{Frame: &agentsv1.AdvanceToolsRequest_DispatchAck{DispatchAck: ack}}); err != nil {
			cancel()
			t.Fatal(err)
		}
		event, err = stream.Recv()
		cancel()
		if ack == "other" {
			if status.Code(err) != codes.InvalidArgument || len(model.dispatched) != 0 {
				t.Fatal("错误确认放行工具", err)
			}
		} else if err != nil || event.GetCompleted().GetResult().GetCallId() != ack || len(model.dispatched) != 1 {
			t.Fatal("确认后未执行工具", err)
		}
	}
}
