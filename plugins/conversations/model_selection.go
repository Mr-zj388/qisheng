package conversations

import (
	"context"

	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

// 未配置默认模型时仍可创建会话，第一次有模型的运行会把选择写入日志。
func (s *service) conversationModel(ctx context.Context, ref *commonv1.ModelRef) (*modelsv1.Model, error) {
	var model *modelsv1.Model
	var err error
	if ref == nil {
		result, lookupErr := s.models.GetDefaultModel(ctx, &modelsv1.GetDefaultModelRequest{})
		model, err = result.GetModel(), lookupErr
	} else {
		result, lookupErr := s.models.GetModel(ctx, &modelsv1.GetModelRequest{Ref: ref})
		model, err = result.GetModel(), lookupErr
	}
	if status.Code(err) == codes.NotFound || (err == nil && !model.GetIsEnabled()) {
		return nil, nil
	}
	return model, err
}

func (s *service) listModels(ctx context.Context) (*conversationsv1.ListConversationModelsResponse, error) {
	models, err := s.models.ListEnabledModels(ctx, &modelsv1.ListEnabledModelsRequest{})
	if err != nil {
		return nil, err
	}
	result := &conversationsv1.ListConversationModelsResponse{}
	for _, model := range models.GetItems() {
		result.Items = append(result.Items, &conversationsv1.ConversationModel{
			Ref: model.GetRef(), Name: model.GetName(), ProviderName: model.GetProviderName(),
		})
	}
	return result, nil
}

func (s *service) setModel(ctx context.Context, current *session, request *conversationsv1.SetModelRequest) error {
	ref := request.GetModel()
	if ref.GetProviderId() == "" || ref.GetModelId() == "" {
		return errInvalidModel
	}
	current.lockWrite()
	defer current.unlockWrite()
	if current.state.GetDeletedAt() != "" {
		return errNotFound
	}
	if revision := request.GetViewRevision(); revision != "" && revision != current.viewRevision {
		return errViewChanged
	}
	model, err := s.conversationModel(ctx, ref)
	if err != nil {
		return err
	}
	if model == nil {
		return errUnavailableModel
	}
	if proto.Equal(current.model, model.GetRef()) {
		return nil
	}
	// 运行在受理时已经取得本轮模型。新绑定从下一轮开始使用。
	return s.append(current, &conversationsv1.ConversationEvent{
		Type: "model_changed", Content: &conversationsv1.ConversationEvent_ModelChanged{
			ModelChanged: &conversationsv1.ModelChanged{Model: model.GetRef(), Requester: sdk.Requester(ctx)},
		},
	}, false)
}
