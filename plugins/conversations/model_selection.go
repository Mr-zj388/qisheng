package conversations

import (
	"context"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
