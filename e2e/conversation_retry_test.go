//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	kernelv1 "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	serverv1 "github.com/Mr-zj388/qisheng/gen/go/server/v1"
	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/plugins/conversations"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/Mr-zj388/qisheng/sdk/httpx"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestConversationWaitsForRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &reliabilityProvider{respond: func(attempt int32, stream modelsv1.Provider_ChatServer) error {
			if attempt == 1 {
				return sendModelResult(stream, &commonv1.RunError{
					Code: "MODEL_RATE_LIMITED", Message: "模型服务请求过于频繁", Retryable: true, RetryAfterMs: 3000,
				})
			}
			return sendModelResult(stream, nil)
		}}
		api := startReliabilityPlugins(t, upstream)
		for _, policy := range []string{`"maxAttemptsBeforeOutput":-1`, `"maxAttemptsAfterOutput":6`} {
			api.json(t, http.MethodPost, modelProvidersAPI, providerPayload(policy), http.StatusUnprocessableEntity, nil)
		}
		api.register(t, "")
		path, _ := api.ask(t)
		synctest.Wait()
		retry := api.get(t, path).GetActiveRetry()
		if retry.GetDelayMs() != 3000 || retry.GetAttempt() != 1 || retry.GetMaxAttempts() != 4 {
			t.Fatalf("限流重试计划错误：%v", retry)
		}

		time.Sleep(3*time.Second - time.Nanosecond)
		synctest.Wait()
		if got := upstream.requests.Load(); got != 1 {
			t.Fatalf("等待不足 3 秒时已有 %d 次请求", got)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if got := upstream.requests.Load(); got != 2 {
			t.Fatalf("等待满 3 秒后共有 %d 次请求，期望 2 次", got)
		}
		if got := api.get(t, path).GetLastRun().GetStatus(); got != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("重试未成功结束：%v", got)
		}
	})
}

func TestConversationRetriesIdleTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		upstream := &reliabilityProvider{respond: func(attempt int32, stream modelsv1.Provider_ChatServer) error {
			if attempt == 1 {
				// 使用提供方流的错误契约。llmapi 的假时钟测试覆盖实际 300 秒空闲检测。
				time.Sleep(300 * time.Second)
				return sendModelResult(stream, &commonv1.RunError{
					Code: "MODEL_TIMEOUT", Message: "等待模型服务响应超时", Retryable: true,
				})
			}
			return sendModelResult(stream, nil)
		}}
		api := startReliabilityPlugins(t, upstream)
		api.register(t, "")
		path, _ := api.ask(t)
		synctest.Wait()
		time.Sleep(300*time.Second - time.Nanosecond)
		if retry := api.get(t, path).GetActiveRetry(); retry != nil {
			t.Fatalf("流尚未空闲 300 秒，已经安排重试：%v", retry)
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		retry := api.get(t, path).GetActiveRetry()
		if retry.GetError().GetCode() != "MODEL_TIMEOUT" || retry.GetAttempt() != 1 {
			t.Fatalf("超时未进入重试：%v", retry)
		}
		time.Sleep(time.Duration(retry.GetDelayMs()) * time.Millisecond)
		synctest.Wait()
		if got := api.get(t, path).GetLastRun().GetStatus(); got != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("重试未成功结束：%v", got)
		}
	})
}

func TestConversationRetryLimitsAndStop(t *testing.T) {
	for _, example := range []struct {
		name, policy string
		hasOutput    bool
		stop         bool
		requests     int32
	}{
		{name: "输出前默认四次重试", requests: 5},
		{name: "输出后默认五次重试", hasOutput: true, requests: 6},
		{name: "服务降低上限", policy: `"maxAttemptsBeforeOutput":1`, requests: 2},
		{name: "服务关闭重试", policy: `"maxAttemptsBeforeOutput":0`, requests: 1},
		{name: "等待期间停止", stop: true, requests: 1},
	} {
		t.Run(example.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				upstream := &reliabilityProvider{respond: func(attempt int32, stream modelsv1.Provider_ChatServer) error {
					if example.hasOutput {
						if err := sendPartialAnswer(stream, fmt.Sprint(attempt)); err != nil {
							return err
						}
					}
					return sendModelResult(stream, &commonv1.RunError{
						Code: "MODEL_TRANSPORT_ERROR", Message: "连接失败", Retryable: true, HasOutput: example.hasOutput,
					})
				}}
				api := startReliabilityPlugins(t, upstream)
				api.register(t, example.policy)
				path, runID := api.ask(t)
				synctest.Wait()
				want := commonv1.RunStatus_RUN_STATUS_FAILED
				if example.stop {
					if api.get(t, path).GetActiveRetry() == nil {
						t.Fatal("尚未安排重试")
					}
					api.json(t, http.MethodPost, path+"/runs/"+runID+"/stop", "", http.StatusOK, nil)
					want = commonv1.RunStatus_RUN_STATUS_STOPPED
				}
				time.Sleep(20 * time.Second)
				synctest.Wait()
				if got := upstream.requests.Load(); got != example.requests {
					t.Fatalf("共 %d 次请求，期望 %d 次", got, example.requests)
				}
				if got := api.get(t, path).GetLastRun().GetStatus(); got != want {
					t.Fatalf("运行状态 %v，期望 %v", got, want)
				}
			})
		})
	}
}

func TestConversationRecoverySkipsInvalidatedCheckpoint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		disconnect := make(chan struct{})
		upstream := &reliabilityProvider{respond: func(_ int32, stream modelsv1.Provider_ChatServer) error {
			if err := sendPartialAnswer(stream, "unsaved-answer"); err != nil {
				return err
			}
			select {
			case <-disconnect:
			case <-stream.Context().Done():
				return stream.Context().Err()
			}
			return sendModelResult(stream, &commonv1.RunError{
				Code: "MODEL_TRANSPORT_ERROR", Retryable: true, HasOutput: true, RetryAfterMs: 3000,
			})
		}}
		dataDir := t.TempDir()
		api, stop := launchReliabilityPlugins(t, upstream, dataDir)
		api.register(t, "")
		path, _ := api.ask(t)
		synctest.Wait()
		time.Sleep(1500 * time.Millisecond)
		synctest.Wait()
		close(disconnect)
		synctest.Wait()
		if retry := api.get(t, path).GetActiveRetry(); retry.GetAttempt() != 1 {
			t.Fatalf("断流后未进入重试等待：%v", retry)
		}
		if err := stop(); err != nil {
			t.Fatal(err)
		}
		restarted, _ := launchReliabilityPlugins(t, &reliabilityProvider{}, dataDir)
		snapshot := restarted.get(t, path)
		if snapshot.GetLastRun().GetStatus() != commonv1.RunStatus_RUN_STATUS_INTERRUPTED ||
			len(snapshot.GetItems()) != 1 || snapshot.GetItems()[0].GetMessage().GetRole() != commonv1.MessageRole_MESSAGE_ROLE_USER {
			t.Fatalf("恢复时应保留提问和中断终态：%v", snapshot)
		}
	})
}

func TestModelCircuitAdmitsOneProbeAndOnlyBlocksSystem(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		releaseProbe := make(chan struct{})
		upstream := &reliabilityProvider{respond: func(attempt int32, stream modelsv1.Provider_ChatServer) error {
			switch attempt {
			case 7:
				select {
				case <-releaseProbe:
					return sendModelResult(stream, nil)
				case <-stream.Context().Done():
					return stream.Context().Err()
				}
			case 6, 8, 9:
				return sendModelResult(stream, nil)
			}
			return sendModelResult(stream, &commonv1.RunError{Code: "MODEL_SERVER_ERROR", Retryable: true})
		}}
		api := startReliabilityPlugins(t, upstream)
		model := api.register(t, "")
		assertStatus := func(want modelsv1.CircuitState) {
			t.Helper()
			var snapshot modelsv1.ListProvidersResponse
			api.json(t, http.MethodGet, modelProvidersAPI, "", http.StatusOK, &snapshot)
			if len(snapshot.Items) != 1 || snapshot.Items[0].GetCircuitState() != want {
				t.Fatalf("服务状态应为 %v，实际 %v", want, &snapshot)
			}
		}
		assertChat := func(ctx context.Context, want string, requests int32) {
			t.Helper()
			finished := api.chat(ctx, model)
			if finished == nil || finished.GetError().GetCode() != want || upstream.requests.Load() != requests {
				t.Fatalf("结果 %v、共 %d 次上游请求，期望原因 %q、%d 次", finished, upstream.requests.Load(), want, requests)
			}
		}
		system, user := t.Context(), api.user(t.Context())
		for i := int32(1); i <= 5; i++ {
			assertStatus(modelsv1.CircuitState_CIRCUIT_STATE_CLOSED)
			assertChat(system, "MODEL_SERVER_ERROR", i)
		}
		assertStatus(modelsv1.CircuitState_CIRCUIT_STATE_OPEN)
		assertChat(system, "MODEL_CIRCUIT_OPEN", 5)
		assertChat(user, "", 6)
		time.Sleep(30*time.Second - time.Nanosecond)
		assertChat(system, "MODEL_CIRCUIT_OPEN", 6)
		time.Sleep(time.Nanosecond)
		assertStatus(modelsv1.CircuitState_CIRCUIT_STATE_PROBE_READY)
		probe := make(chan *commonv1.RunFinished, 1)
		go func() { probe <- api.chat(system, model) }()
		synctest.Wait()
		assertStatus(modelsv1.CircuitState_CIRCUIT_STATE_PROBING)
		assertChat(system, "MODEL_CIRCUIT_OPEN", 7)
		assertChat(user, "", 8)
		close(releaseProbe)
		if result := <-probe; result.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
			t.Fatalf("试探请求未成功：%v", result)
		}
		assertStatus(modelsv1.CircuitState_CIRCUIT_STATE_CLOSED)
		assertChat(system, "", 9)
	})
}

type reliabilityProvider struct {
	modelsv1.UnimplementedProviderServer
	requests atomic.Int32
	respond  func(int32, modelsv1.Provider_ChatServer) error
}

func (*reliabilityProvider) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{Id: "retryprobe", Provides: []*kernelv1.ServiceProvision{
		{ServiceName: modelsv1.Provider_ServiceDesc.ServiceName},
	}}
}

func (p *reliabilityProvider) Start(_ context.Context, host sdk.Host) error {
	modelsv1.RegisterProviderServer(host, p)
	return nil
}

func (*reliabilityProvider) Describe(context.Context, *modelsv1.DescribeRequest) (*modelsv1.DescribeResponse, error) {
	return &modelsv1.DescribeResponse{Protocols: []modelsv1.ModelProtocol{modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS}}, nil
}

func (p *reliabilityProvider) Chat(_ *modelsv1.ProviderChatRequest, stream modelsv1.Provider_ChatServer) error {
	return p.respond(p.requests.Add(1), stream)
}

func sendModelResult(stream modelsv1.Provider_ChatServer, failure *commonv1.RunError) error {
	finished := &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_COMPLETED}
	if failure != nil {
		finished.Status, finished.Error = commonv1.RunStatus_RUN_STATUS_FAILED, failure
	}
	return stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_RunFinished{RunFinished: finished},
	}})
}

func sendPartialAnswer(stream modelsv1.Provider_ChatServer, id string) error {
	item := &commonv1.ConversationItem{Id: id, Content: &commonv1.ConversationItem_Message{
		Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_ASSISTANT},
	}}
	if err := stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_ItemStarted{ItemStarted: item},
	}}); err != nil {
		return err
	}
	return stream.Send(&modelsv1.ProviderChatResponse{Event: &commonv1.RunEvent{
		Event: &commonv1.RunEvent_ItemDelta{ItemDelta: &commonv1.ItemDelta{ItemId: id, Text: "部分回答"}},
	}})
}

// 以 server 身份经原有 HTTP 隧道发请求，保留真实鉴权和请求者传递，避免用实际套接字阻塞假时钟。
type reliabilityAPI struct {
	host   sdk.Host
	models modelsv1.ModelServiceClient
}

func (*reliabilityAPI) Manifest() *kernelv1.Manifest {
	return &kernelv1.Manifest{
		Id: "server", Permissions: &kernelv1.Permissions{SetRequester: true},
		Dependencies: []*kernelv1.ServiceDependency{
			{ServiceName: modelsv1.ModelService_ServiceDesc.ServiceName},
			{ServiceName: serverv1.RouteProvider_ServiceDesc.ServiceName},
		},
	}
}

func (api *reliabilityAPI) Start(_ context.Context, host sdk.Host) error {
	conn, err := host.Dependency(modelsv1.ModelService_ServiceDesc.ServiceName)
	if err != nil {
		return err
	}
	api.host = host
	api.models = modelsv1.NewModelServiceClient(conn)
	return nil
}

func startReliabilityPlugins(t *testing.T, upstream *reliabilityProvider) *reliabilityAPI {
	t.Helper()
	api, _ := launchReliabilityPlugins(t, upstream, t.TempDir())
	return api
}

func launchReliabilityPlugins(t *testing.T, upstream *reliabilityProvider, dataDir string) (*reliabilityAPI, func() error) {
	t.Helper()
	api := &reliabilityAPI{}
	plugins := []sdk.Plugin{
		storage.New("test", dataDir), secrets.New("test"), models.New("test"),
		agents.New("test"), conversations.New("test"), upstream, api,
	}
	options := plugintest.Options{CriticalPluginIDs: []string{"storage", "secrets", "models", "agents", "conversations", "retryprobe", "server"}}
	stop, err := plugintest.Launch(t, options, plugins...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	return api, stop
}

func (api *reliabilityAPI) user(ctx context.Context) context.Context {
	return api.host.WithRequester(ctx, &commonv1.Requester{
		Kind: commonv1.RequesterKind_REQUESTER_KIND_USER, Client: commonv1.ClientKind_CLIENT_KIND_BROWSER,
	})
}

func (api *reliabilityAPI) json(t *testing.T, method, path, body string, want int, result proto.Message) {
	t.Helper()
	pluginID := "models"
	if path == conversationsAPI || strings.HasPrefix(path, conversationsAPI+"/") {
		pluginID = "conversations"
	}
	providers, err := api.host.Providers(serverv1.RouteProvider_ServiceDesc.ServiceName)
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range providers {
		if provider.PluginID != pluginID {
			continue
		}
		handler := httpx.RouteHandler(serverv1.NewRouteProviderClient(provider.Conn), api.host.Logger())
		request := httptest.NewRequestWithContext(api.user(t.Context()), method, path, bytes.NewBufferString(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s %s 返回 %d，期望 %d：%s", method, path, response.Code, want, response.Body)
		}
		if result != nil {
			var envelope struct{ Data json.RawMessage }
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if err := protojson.Unmarshal(envelope.Data, result); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	t.Fatalf("HTTP 隧道未发现 %s", pluginID)
}

func (api *reliabilityAPI) register(t *testing.T, policy string) *commonv1.ModelRef {
	t.Helper()
	var result modelsv1.CreateProviderResponse
	api.json(t, http.MethodPost, modelProvidersAPI, providerPayload(policy), http.StatusCreated, &result)
	return result.GetModel().GetRef()
}

func providerPayload(policy string) string {
	return fmt.Sprintf(`{
		"name":"可靠性假模型","modelId":"demo","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS",
		"baseUrl":"http://model.test","retryPolicy":{%s}
	}`, policy)
}

func (api *reliabilityAPI) ask(t *testing.T) (path, runID string) {
	t.Helper()
	var created conversationsv1.CreateConversationResponse
	api.json(t, http.MethodPost, conversationsAPI, "", http.StatusCreated, &created)
	path = conversationsAPI + "/" + created.GetConversation().GetMetadata().GetId()
	var asked conversationsv1.AskResponse
	api.json(t, http.MethodPost, path+"/ask", `{"text":"验证重试"}`, http.StatusAccepted, &asked)
	return path, asked.GetRunId()
}

func (api *reliabilityAPI) get(t *testing.T, path string) *conversationsv1.GetConversationResponse {
	t.Helper()
	var result conversationsv1.GetConversationResponse
	api.json(t, http.MethodGet, path, "", http.StatusOK, &result)
	return &result
}

func (api *reliabilityAPI) chat(ctx context.Context, model *commonv1.ModelRef) *commonv1.RunFinished {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := api.models.Chat(ctx, &modelsv1.ChatRequest{Model: model})
	if err != nil {
		return nil
	}
	var finished *commonv1.RunFinished
	for {
		response, err := stream.Recv()
		// 读到 EOF 后隧道会清理调用。不能把假时钟内的流留给区外的终结器取消。
		if err == io.EOF {
			return finished
		}
		if err != nil {
			return nil
		}
		if result := response.GetEvent().GetRunFinished(); result != nil {
			finished = result
		}
	}
}
