package models

import (
	"context"
	"io"
	"net/http"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/errs"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"google.golang.org/protobuf/proto"
)

const providersPath = "/api/models/providers"
const maxProviderRequestBytes = 64 << 10

type handler struct {
	modelsv1.UnimplementedModelServiceServer
	service service
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	response, err := h.createProvider(w, r)
	if err == nil {
		err = httpx.WriteJSON(w, http.StatusCreated, response)
	}
	if err != nil {
		if _, ok := errs.FromGRPC(err); !ok {
			h.service.host.Logger().ErrorContext(r.Context(), "处理模型请求失败", "error", err)
		}
		if err := httpx.WriteError(w, r, err); err != nil {
			h.service.host.Logger().DebugContext(r.Context(), "写入模型错误响应失败", "error", err)
		}
	}
}

func (h *handler) createProvider(w http.ResponseWriter, r *http.Request) (*modelsv1.CreateProviderResponse, error) {
	if sdk.CallerID(r.Context()) != "server" || sdk.Requester(r.Context()).GetKind() != commonv1.RequesterKind_REQUESTER_KIND_USER {
		return nil, errForbidden
	}
	if r.URL.Path != providersPath {
		return nil, errRouteNotFound
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		return nil, errMethodNotAllowed
	}
	var request modelsv1.CreateProviderRequest
	if err := httpx.DecodeJSON(http.MaxBytesReader(w, r.Body, maxProviderRequestBytes), &request); err != nil {
		return nil, errInvalidJSON
	}
	return h.service.createProvider(r.Context(), &request)
}

func (h *handler) GetDefaultModel(ctx context.Context, _ *modelsv1.GetDefaultModelRequest) (*modelsv1.GetDefaultModelResponse, error) {
	model, err := readDefaultModel(ctx, h.service.db)
	if err != nil {
		return nil, err
	}
	return &modelsv1.GetDefaultModelResponse{Model: model}, nil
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
