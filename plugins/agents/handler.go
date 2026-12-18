package agents

import (
	"context"
	"fmt"
	"io"
	"log/slog"

	agentsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/agents/v1"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/sqlite"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type handler struct {
	agentsv1.UnimplementedAgentServiceServer
	db     *sqlite.DB
	models modelsv1.ModelServiceClient
	logger *slog.Logger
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
	upstream, err := h.models.Chat(ctx, &modelsv1.ChatRequest{
		Model: request.GetModel(), Items: request.GetItems(), SystemPrompt: request.GetAgent().GetSystemPrompt(),
		ThinkingLevel: request.GetThinkingLevel(), MaxOutputTokens: request.GetMaxOutputTokens(),
		Purpose: modelsv1.ChatPurpose_CHAT_PURPOSE_CONVERSATION, NewUserItemId: request.GetNewUserItemId(),
	})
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
		}
		if err := stream.Send(&agentsv1.AdvanceRunResponse{Event: event}); err != nil || finished {
			return err
		}
	}
}
