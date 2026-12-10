package models_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/modeltest"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/sdk"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestMain(m *testing.M) {
	plugintest.RunHelperMain(m, map[string]plugintest.HelperFactory{
		"models":  func(json.RawMessage) (sdk.Plugin, error) { return models.New("0.0.0"), nil },
		"capture": func(json.RawMessage) (sdk.Plugin, error) { return &modelCaptureProvider{}, nil },
	})
}

type modelCaptureProvider struct {
	modelsv1.UnimplementedProviderServer
}

func (*modelCaptureProvider) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "capture", Version: "0.0.0",
		Provides: []*kernelv1.ServiceProvision{{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName}},
	}
}

func (p *modelCaptureProvider) Start(_ context.Context, host sdk.Host) error {
	modelsv1.RegisterProviderServer(host, p)
	return nil
}

func (*modelCaptureProvider) Describe(context.Context, *modelsv1.DescribeRequest) (*modelsv1.DescribeResponse, error) {
	return &modelsv1.DescribeResponse{Protocols: []modelsv1.ModelProtocol{modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS}}, nil
}

func (*modelCaptureProvider) Chat(request *modelsv1.ProviderChatRequest, stream modelsv1.Provider_ChatServer) error {
	items := request.GetChat().GetItems()
	if len(items) == 0 {
		model := request.GetChat().GetModel()
		item := &commonv1.ConversationItem{Id: "same-thinking", Model: model,
			ProviderData: &commonv1.ProviderData{Model: model, Data: []byte("当前模型签名")},
			Content:      &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: "当前模型思考"}},
		}
		if err := stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
			Event: &commonv1.RunEvent_ItemCompleted{ItemCompleted: item},
		}}); err != nil {
			return err
		}
	} else if len(items) != 2 || items[0].GetId() != "old-message" || items[0].GetProviderData() != nil ||
		items[1].GetId() != "same-thinking" || string(items[1].GetProviderData().GetData()) != "当前模型签名" {
		return status.Errorf(codes.InvalidArgument, "提供方收到的上下文没有按生成模型过滤思考与专有数据：%v", items)
	}
	return stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_RunFinished{RunFinished: &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}},
	}})
}

func TestModelChatFiltersOtherModelsPrivateData(t *testing.T) {
	caller := &modeltest.Caller{}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "models", "server", "capture"}}
	if err := plugintest.Start(t, options, plugintest.NewStorage(t.TempDir()), plugintest.NewSecrets(),
		plugintest.WithHelper("models", nil), caller, plugintest.WithHelper("capture", nil)); err != nil {
		t.Fatal(err)
	}
	ref := caller.Register(t, "http://127.0.0.1:1")
	result, output := caller.Chat(t, &modelsv1.ChatRequest{Model: ref})
	if result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED || len(output) != 1 {
		t.Fatalf("生成当前模型的历史失败：%v，%v", result, output)
	}
	same := output[0]
	revision := same.GetProviderData().GetProviderRevision()
	if revision <= 0 {
		t.Fatal("生成的历史未标记服务修订号")
	}
	other := &commonv1.ModelRef{ProviderId: "other-service", ModelId: ref.GetModelId()}
	legacy := proto.CloneOf(same)
	legacy.Id = "unbound-thinking"
	legacy.ProviderData.ProviderRevision = 0
	request := &modelsv1.ChatRequest{Model: ref, Items: []*commonv1.ConversationItem{
		{Id: "old-thinking", Model: other, ProviderData: &commonv1.ProviderData{Model: other, ProviderRevision: revision},
			Content: &commonv1.ConversationItem_Thinking{Thinking: &commonv1.ThinkingItem{Text: "私有思考"}}},
		{Id: "old-message", Model: other, ProviderData: &commonv1.ProviderData{Model: other, Data: []byte("前一个模型签名"), ProviderRevision: revision},
			Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT}}},
		legacy,
		same,
	}}
	if result, items := caller.Chat(t, request); result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED || len(items) != 0 {
		t.Fatalf("提供方应接受过滤后的历史并直接结束：%v，%v", result, items)
	}
}
