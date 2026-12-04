package models

import (
	"context"
	"io"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/protobuf/proto"
)

type handler struct {
	modelsv1.UnimplementedModelServiceServer
	service *service
}

func (h *handler) GetDefaultModel(ctx context.Context, _ *modelsv1.GetDefaultModelRequest) (*modelsv1.GetDefaultModelResponse, error) {
	model, err := readDefaultModel(ctx, h.service.db.Read)
	if err != nil {
		return nil, err
	}
	return &modelsv1.GetDefaultModelResponse{Model: model}, nil
}

func (h *handler) GetModel(ctx context.Context, request *modelsv1.GetModelRequest) (*modelsv1.GetModelResponse, error) {
	model, err := readModel(ctx, h.service.db.Read, request.GetRef())
	if err != nil {
		return nil, err
	}
	return &modelsv1.GetModelResponse{Model: model}, nil
}

func (h *handler) Chat(request *modelsv1.ChatRequest, stream modelsv1.ModelService_ChatServer) error {
	upstream, err := h.service.chat(stream.Context(), request)
	if err != nil {
		return sendChatError(stream, err, false)
	}
	hasOutput := false
	for {
		response, err := upstream.Recv()
		if err != nil {
			if err == io.EOF {
				err = errProviderUnavailable
			}
			return sendChatError(stream, err, hasOutput)
		}
		event := response.GetEvent()
		if event.GetEvent() == nil {
			return sendChatError(stream, errProviderUnavailable, hasOutput)
		}
		hasOutput = hasOutput || event.GetItemDelta() != nil
		if err := stream.Send(&modelsv1.ChatResponse{Event: event}); err != nil {
			return err
		}
		if event.GetRunFinished() != nil {
			return nil
		}
	}
}

func sendChatError(stream modelsv1.ModelService_ChatServer, err error, hasOutput bool) error {
	if stream.Context().Err() != nil {
		return stream.Context().Err()
	}
	appErr, ok := errs.FromGRPC(err)
	if !ok {
		return err
	}
	if _, ok := commonv1.ModelErrorCode_value[appErr.Code]; !ok {
		return err
	}
	failure := &commonv1.RunError{
		Code: appErr.Code, Message: appErr.Message, HasOutput: hasOutput, Retryable: appErr.Code == errProviderUnavailable.Code,
	}
	return stream.Send(&modelsv1.ChatResponse{Event: &commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{
		RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_FAILED, Error: failure},
	}}})
}

func filterItems(request *modelsv1.ChatRequest) []*commonv1.ConversationItem {
	items := make([]*commonv1.ConversationItem, 0, len(request.GetItems()))
	for _, item := range request.GetItems() {
		if item.GetThinking() != nil && !proto.Equal(item.GetModel(), request.GetModel()) {
			continue
		}
		if data := item.GetProviderData(); data != nil && !proto.Equal(data.GetModel(), request.GetModel()) {
			item = proto.CloneOf(item)
			item.ProviderData = nil
		}
		items = append(items, item)
	}
	return items
}
