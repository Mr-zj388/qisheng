package agents

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type handler struct {
	agentsv1.UnimplementedAgentServiceServer
	tools   toolsv1.ToolServiceClient
	storage *storage.Client
	db      *sqlite.DB
	models  modelsv1.ModelServiceClient
	logger  *slog.Logger
}

func (h *handler) GetDefaultAgent(ctx context.Context, _ *agentsv1.GetDefaultAgentRequest) (*agentsv1.GetDefaultAgentResponse, error) {
	agent, err := getDefaultAgent(ctx, h.db)
	if err != nil {
		return nil, err
	}
	return &agentsv1.GetDefaultAgentResponse{Agent: agent}, nil
}

func (h *handler) AdvanceRun(request *agentsv1.AdvanceRunRequest, stream agentsv1.AgentService_AdvanceRunServer) error {
	if request.GetRunId() == "" || request.GetAgent().GetId() != defaultAgentID || request.GetModel() == nil {
		return status.Error(codes.InvalidArgument, "推进运行需要运行 ID、默认智能体快照和模型")
	}
	start := &commonv1.RunEvent{RunId: request.GetRunId(), Event: &commonv1.RunEvent_RunStarted{RunStarted: &commonv1.RunStarted{
		Model: request.GetModel(), AgentId: request.GetAgent().GetId(), SystemPrompt: request.GetAgent().GetSystemPrompt(),
		ThinkingLevel: request.GetThinkingLevel(),
	}}}
	if err := stream.Send(&agentsv1.AdvanceRunResponse{Event: start}); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	chat := &modelsv1.ChatRequest{
		Model: request.GetModel(), Items: request.GetItems(), SystemPrompt: request.GetAgent().GetSystemPrompt(),
		ThinkingLevel: request.GetThinkingLevel(), MaxOutputTokens: request.GetMaxOutputTokens(),
		Purpose: modelsv1.ChatPurpose_CHAT_PURPOSE_CONVERSATION, NewUserItemId: request.GetNewUserItemId(),
	}
	started := time.Now()
	if request.StartedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, request.StartedAt)
		if err != nil {
			return status.Error(codes.InvalidArgument, "运行开始时间无效")
		}
		started = parsed.Local()
	}
	hint := "当前本地日期与时区：" + started.Format("2006-01-02 MST (UTC-07:00)")
	n := request.GetConsecutiveCalls()
	for _, word := range strings.Split(strings.ToLower(request.GetRepeatedToolName()), "_") {
		switch word {
		case "wait", "poll", "sleep", "waiting", "polling":
			n = 0
		}
	}
	switch n {
	case 3, 5, 8:
		hint += fmt.Sprintf("\n已连续以相同参数调用工具 %s %d 次，请检查进展，必要时换一种方法。", request.GetRepeatedToolName(), n)
	}
	// 日期属于本次运行。单独放在历史之前，不改变模板，也不拆开工具调用与结果。
	item := &commonv1.ConversationItem{Status: commonv1.ItemStatus_ITEM_STATUS_COMPLETED, Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
		Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: hint}}}},
	}}}
	chat.Items = append([]*commonv1.ConversationItem{item}, chat.Items...)
	catalog, err := h.tools.ListTools(ctx, &toolsv1.ListToolsRequest{})
	if err != nil {
		return err
	}
	for _, d := range catalog.GetTools() {
		chat.Tools = append(chat.Tools, &modelsv1.ToolDefinition{Name: d.GetName(), Description: d.GetDescription(), InputSchema: d.GetInputSchema()})
	}
	scope := h.storage.NewScope()
	defer scope.RevokeAll()
	chat.ImageHandles = make(map[string]*modelsv1.ImageHandle)
	for id, image := range request.GetImageHandles() {
		grant, err := scope.Delegate(ctx, image.GetHandle(), "models", 0)
		if err != nil {
			return err
		}
		chat.ImageHandles[id] = &modelsv1.ImageHandle{Handle: grant.Handle, SizeBytes: image.GetSizeBytes(), MimeType: image.GetMimeType()}
	}
	upstream, err := h.models.Chat(ctx, chat)
	if err != nil {
		return fmt.Errorf("请求对话模型: %w", err)
	}
	for {
		response, err := upstream.Recv()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("接收对话模型事件: %w", err)
		}
		event := response.GetEvent()
		event.RunId = request.GetRunId()
		finished := event.GetRunFinished() != nil
		if finished {
			// 转发终态前先释放已结束的模型流。
			cancel()
			scope.RevokeAll()
		}
		if err := stream.Send(&agentsv1.AdvanceRunResponse{Event: event}); err != nil || finished {
			return err
		}
	}
}
