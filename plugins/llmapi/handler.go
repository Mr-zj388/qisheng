package llmapi

import (
	"context"
	"net/http"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
)

type handler struct {
	modelsv1.UnimplementedProviderServer
	client *http.Client
}

func (*handler) Describe(context.Context, *modelsv1.DescribeRequest) (*modelsv1.DescribeResponse, error) {
	return &modelsv1.DescribeResponse{Protocols: []modelsv1.ModelProtocol{modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS}}, nil
}

func (h *handler) Chat(request *modelsv1.ProviderChatRequest, stream modelsv1.Provider_ChatServer) error {
	ctx := stream.Context()
	send := func(event *commonv1.RunEvent) error {
		err := stream.Send(&modelsv1.ProviderChatResponse{Event: event})
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	finished, err := h.chatCompletions(ctx, request, send)
	if err != nil {
		return err
	}
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{RunFinished: finished}})
}
