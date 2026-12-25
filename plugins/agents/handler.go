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
	"github.com/Mr-zj388/qisheng/sdk/storage"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type handler struct {
	agentsv1.UnimplementedAgentServiceServer
	db      *sqlite.DB
	models  modelsv1.ModelServiceClient
	storage *storage.Client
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
	var delegated map[string]*modelsv1.ImageHandle
	if len(request.GetImageHandles()) > 0 {
		if h.storage == nil {
			cancel()
			return stream.Send(&agentsv1.AdvanceRunResponse{Event: &commonv1.RunEvent{
				RunId: request.GetRunId(),
				Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{
					Status: commonv1.RunStatus_RUN_STATUS_FAILED,
					Error:  &commonv1.RunError{Code: "MODEL_ATTACHMENT_INVALID", Message: "图片附件无效或已失效，请重新上传"},
				}},
			}})
		}
		scope := h.storage.NewScope()
		defer scope.RevokeAll()
		delegated = make(map[string]*modelsv1.ImageHandle, len(request.GetImageHandles()))
		for id, parent := range request.GetImageHandles() {
			if err := ctx.Err(); err != nil {
				cancel()
				return err
			}
			child, err := scope.Delegate(ctx, parent.GetHandle(), "models", 0)
			if err != nil || child.SizeBytes != parent.GetSizeBytes() {
				if ctx.Err() != nil {
					cancel()
					return ctx.Err()
				}
				h.logger.WarnContext(ctx, "转授会话图片只读句柄失败", "attachment_id", id, "status", status.Code(err))
				cancel()
				return stream.Send(&agentsv1.AdvanceRunResponse{Event: &commonv1.RunEvent{
					RunId: request.GetRunId(),
					Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{
						Status: commonv1.RunStatus_RUN_STATUS_FAILED,
						Error:  &commonv1.RunError{Code: "MODEL_ATTACHMENT_INVALID", Message: "图片附件无效或已失效，请重新上传"},
					}},
				}})
			}
			delegated[id] = &modelsv1.ImageHandle{Handle: child.Handle, MimeType: parent.GetMimeType(), SizeBytes: child.SizeBytes}
		}
	}
	defer cancel()
	upstream, err := h.models.Chat(ctx, &modelsv1.ChatRequest{
		Model: request.GetModel(), Items: request.GetItems(), SystemPrompt: request.GetAgent().GetSystemPrompt(),
		ThinkingLevel: request.GetThinkingLevel(), MaxOutputTokens: request.GetMaxOutputTokens(),
		Purpose: modelsv1.ChatPurpose_CHAT_PURPOSE_CONVERSATION, NewUserItemId: request.GetNewUserItemId(),
		ImageHandles: delegated,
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
