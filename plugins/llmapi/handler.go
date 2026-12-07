package llmapi

import (
	"context"
	"net/http"

	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

type handler struct {
	modelsv1.UnimplementedProviderServer
	client *http.Client
}

func (*handler) Describe(context.Context, *modelsv1.DescribeRequest) (*modelsv1.DescribeResponse, error) {
	return &modelsv1.DescribeResponse{Protocols: []modelsv1.ModelProtocol{
		modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS,
		modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES,
		modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES,
		modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI,
	}, OptionsSchema: anthropicOptionsSchema}, nil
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
	var finished *commonv1.RunFinished
	var err error
	switch request.GetProvider().GetConfig().GetProtocol() {
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS:
		finished, err = h.chatCompletions(ctx, request, send)
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES:
		finished, err = h.chatResponses(ctx, request, send)
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI:
		finished, err = h.chatGemini(ctx, request, send)
	case modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES:
		finished, err = h.anthropicMessages(ctx, request, send)
	default:
		finished = modelFailure(commonv1.ModelErrorCode_MODEL_INVALID_REQUEST, false)
	}
	if err != nil {
		return err
	}
	return send(&commonv1.RunEvent{Event: &commonv1.RunEvent_RunFinished{RunFinished: finished}})
}
