package models

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/Mr-zj388/qisheng/pkg/modelcontext"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

const imageHandleTimeout = 5 * time.Second

type handler struct {
	modelsv1.UnimplementedModelServiceServer
	service *service
}

func (h *handler) GetDefaultModel(ctx context.Context, _ *modelsv1.GetDefaultModelRequest) (*modelsv1.GetDefaultModelResponse, error) {
	model, err := readDefaultModel(ctx, h.service.db.Read)
	if err != nil {
		return nil, err
	}
	provider, err := h.service.resolveModelForChat(ctx, model)
	if err != nil {
		return nil, err
	}
	return &modelsv1.GetDefaultModelResponse{Model: model, RetryPolicy: provider.GetRetryPolicy(), ProviderName: provider.GetName()}, nil
}

func (h *handler) GetModel(ctx context.Context, request *modelsv1.GetModelRequest) (*modelsv1.GetModelResponse, error) {
	model, err := readModel(ctx, h.service.db.Read, request.GetRef())
	if err != nil {
		return nil, err
	}
	provider, err := h.service.resolveModelForChat(ctx, model)
	if err != nil {
		return nil, err
	}
	return &modelsv1.GetModelResponse{Model: model, RetryPolicy: provider.GetRetryPolicy(), ProviderName: provider.GetName()}, nil
}

func (h *handler) ListEnabledModels(ctx context.Context, _ *modelsv1.ListEnabledModelsRequest) (*modelsv1.ListEnabledModelsResponse, error) {
	items, err := readEnabledModels(ctx, h.service.db.Read)
	if err != nil {
		return nil, err
	}
	return &modelsv1.ListEnabledModelsResponse{Items: items}, nil
}

func (h *handler) Chat(request *modelsv1.ChatRequest, stream modelsv1.ModelService_ChatServer) error {
	ctx := stream.Context()
	input, revision, err := h.service.prepareChat(ctx, request)
	if err != nil {
		return sendChatError(stream, err)
	}
	finish, err := h.service.circuit.begin(input.GetProvider().GetConfig().GetId(),
		sdk.Requester(ctx).GetKind() == commonv1.RequesterKind_REQUESTER_KIND_SYSTEM)
	if err != nil {
		return sendChatError(stream, err)
	}
	event, err := h.streamChat(stream, input, revision)
	if ctx.Err() != nil {
		finish(chatAbandoned)
		return ctx.Err()
	}
	if err != nil {
		finish(chatAbandoned)
		return err
	}
	switch {
	case event.GetRunFinished().GetStatus() == commonv1.RunStatus_RUN_STATUS_COMPLETED:
		finish(chatSucceeded)
	case event.GetRunFinished().GetError().GetRetryable():
		finish(chatRetryableFailure)
	default:
		finish(chatPermanentFailure)
	}
	return stream.Send(&modelsv1.ChatResponse{Event: event})
}

func (h *handler) streamChat(stream modelsv1.ModelService_ChatServer, input *modelsv1.ProviderChatRequest, revision int64) (*commonv1.RunEvent, error) {
	// 转发终态可能被下游阻塞，此时提供方流已经读完。
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	provider, err := h.service.resolveProvider(ctx, input.GetProvider().GetConfig().GetProtocol())
	if err != nil {
		return chatError(err, false)
	}
	if len(input.Chat.ImageHandles) > 0 {
		parents := input.Chat.ImageHandles
		children := make(map[string]*modelsv1.ImageHandle, len(parents))
		// 即使转授到一半失败或下游已取消，也在返回终态之前主动回收所有已签发的子句柄。
		defer h.service.revokeImages(children)
		for id, parent := range parents {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			// 签发与收到回执之间可能发生取消。先收齐本次回执，登记吊销后再结束。
			grantCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), imageHandleTimeout)
			child, err := h.service.storage.DelegateBlobHandle(grantCtx, &storagev1.DelegateBlobHandleRequest{
				Handle: parent.GetHandle(), ReaderPluginId: provider.pluginID,
			})
			stop()
			if err != nil {
				return chatError(modelcontext.InvalidAttachment, false)
			}
			children[id] = &modelsv1.ImageHandle{Handle: child.GetHandle(), SizeBytes: child.GetSizeBytes(), MimeType: parent.GetMimeType()}
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if child.GetSizeBytes() != parent.GetSizeBytes() {
				return chatError(modelcontext.InvalidAttachment, false)
			}
		}
		input.Chat.ImageHandles = children
	}
	upstream, err := provider.Chat(ctx, input)
	if status.Code(err) == codes.Unavailable {
		err = errProviderUnavailable
	}
	if err != nil {
		return chatError(err, false)
	}
	model := input.GetChat().GetModel()
	hasOutput := false
	for {
		response, err := upstream.Recv()
		if err != nil {
			if err == io.EOF || status.Code(err) == codes.Unavailable {
				err = errProviderUnavailable
			}
			return chatError(err, hasOutput)
		}
		event := response.GetEvent()
		if event.GetEvent() == nil {
			return chatError(errProviderUnavailable, hasOutput)
		}
		if event.GetRunFinished() != nil {
			if failure := event.GetRunFinished().GetError(); failure != nil {
				failure.HasOutput = failure.GetHasOutput() || hasOutput
			}
			return event, nil
		}
		item := event.GetItemStarted()
		if item == nil {
			item = event.GetItemCompleted()
		}
		if item.GetProviderData() != nil || item.GetThinking() != nil {
			if item.ProviderData == nil {
				item.ProviderData = &commonv1.ProviderData{}
			}
			item.ProviderData.Model = model
			item.ProviderData.ProviderRevision = revision
		}
		hasOutput = hasOutput || event.GetItemDelta() != nil || event.GetItemCompleted() != nil
		if err := stream.Send(&modelsv1.ChatResponse{Event: event}); err != nil {
			return nil, err
		}
	}
}

func (s *service) revokeImages(images map[string]*modelsv1.ImageHandle) {
	ctx, cancel := context.WithTimeout(context.Background(), imageHandleTimeout)
	defer cancel()
	for _, image := range images {
		if _, err := s.storage.RevokeBlobHandle(ctx, &storagev1.RevokeBlobHandleRequest{Handle: image.GetHandle()}); err != nil {
			s.host.Logger().WarnContext(ctx, "吊销提供方图片句柄失败", "status", status.Code(err))
		}
	}
}

func sendChatError(stream modelsv1.ModelService_ChatServer, err error) error {
	if ctxErr := stream.Context().Err(); ctxErr != nil {
		return ctxErr
	}
	event, err := chatError(err, false)
	if err != nil {
		return err
	}
	return stream.Send(&modelsv1.ChatResponse{Event: event})
}

func chatError(err error, hasOutput bool) (*commonv1.RunEvent, error) {
	if input, ok := errors.AsType[*modelcontext.InputError](err); ok {
		return &commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{
			Status: commonv1.RunStatus_RUN_STATUS_FAILED, Error: &commonv1.RunError{Code: input.Code, Message: input.Message},
		}}}, nil
	}
	appErr, ok := errs.FromGRPC(err)
	if !ok {
		return nil, err
	}
	if _, ok := commonv1.ModelErrorCode_value[appErr.Code]; !ok {
		return nil, err
	}
	failure := &commonv1.RunError{
		Code: appErr.Code, Message: appErr.Message, HasOutput: hasOutput, Retryable: appErr.Code == errProviderUnavailable.Code,
	}
	return &commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{
		RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_FAILED, Error: failure},
	}}, nil
}

func filterItems(request *modelsv1.ChatRequest, revision int64) []*commonv1.ConversationItem {
	items := make([]*commonv1.ConversationItem, 0, len(request.GetItems()))
	for _, item := range request.GetItems() {
		if summary := item.GetCompaction(); summary != nil {
			items = append(items, &commonv1.ConversationItem{
				Id: item.GetId(), Status: item.GetStatus(),
				Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{
					Role: commonv1.MessageRole_MESSAGE_ROLE_USER,
					Content: []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{
						Text: &commonv1.TextContent{Text: modelcontext.FrameSummary(summary.GetSummary())},
					}}},
				}},
			})
			continue
		}
		data := item.GetProviderData()
		sameSource := data.GetProviderRevision() > 0 && data.GetProviderRevision() == revision &&
			proto.Equal(data.GetModel(), request.GetModel())
		if item.GetThinking() != nil && (!sameSource || !proto.Equal(item.GetModel(), request.GetModel())) {
			continue
		}
		if data != nil && !sameSource {
			item = proto.CloneOf(item)
			item.ProviderData = nil
		}
		items = append(items, item)
	}
	return items
}
