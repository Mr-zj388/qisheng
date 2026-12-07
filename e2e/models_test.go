//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	commonv1 "github.com/Mr-zj388/qisheng/gen/go/common/v1"
	conversationsv1 "github.com/Mr-zj388/qisheng/gen/go/conversations/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	"google.golang.org/protobuf/proto"
)

const defaultModelAPI = "/api/models/default"
const unknownModelID = "custom/unknown:latest"
const modelsKey = "模型设置测试-key-3c72"

func TestConsoleModelSettings(t *testing.T) {
	script := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(script, []byte(`{
		"models": ["deepseek-flash", "custom/unknown:latest"],
		"responses": [
			{"chunks":[{"text":"预设回答"}],"finishReason":"stop"},
			{"chunks":[{"text":"预设模型会话"}],"finishReason":"stop"},
			{"chunks":[{"text":"默认模型回答"}],"finishReason":"stop"},
			{"chunks":[{"text":"默认模型会话"}],"finishReason":"stop"}
		]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	upstream := startFakeModel(t, script)
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	var originalConversation, manualPath string
	var selected *commonv1.ModelRef
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()

		var catalog modelsv1.ListPresetsResponse
		api.json(http.MethodGet, "/api/models/presets", "", http.StatusOK, &catalog)
		assertModelCatalog(t, catalog.GetItems())
		var preset modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"preset":"deepseek","apiKey":%q,"baseUrl":%q}`, modelsKey, upstream), http.StatusCreated, &preset)
		first := preset.GetModel()
		if !preset.GetHasApiKey() || preset.GetProvider().GetName() != "DeepSeek" || preset.GetProvider().GetBaseUrl() != upstream ||
			preset.GetProvider().GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS ||
			first.GetRef().GetModelId() != "deepseek-flash" || !first.GetCapabilities().GetSupportsImageInput() || first.GetNeedsCapabilityConfirmation() {
			t.Fatalf("DeepSeek 预设没有完整填充：%v", &preset)
		}
		originalConversation = api.create()
		stream := api.subscribe(originalConversation)
		defer stream.close()
		api.ask(originalConversation, "验证预设对话")
		if item := stream.until("item_completed").GetRun().GetItemCompleted(); !proto.Equal(item.GetModel(), first.GetRef()) ||
			item.GetMessage().GetContent()[0].GetText().GetText() != "预设回答" {
			t.Fatalf("预设模型的回复不正确：%v", item)
		}
		stream.until("run_finished")
		stream.until("title_set")

		modelPath := modelProvidersAPI + "/" + first.GetRef().GetProviderId() + "/models?modelId=deepseek-flash"
		api.json(http.MethodPut, modelPath, `{"name":"DeepSeek Flash","isEnabled":true,"capabilityOverrides":{"maxOutputTokens":16,"thinking":{}}}`, http.StatusOK, nil)
		var current conversationsv1.GetConversationResponse
		api.json(http.MethodGet, originalConversation, "", http.StatusOK, &current)
		if len(current.GetThinkingLevels()) != 0 {
			t.Fatalf("已经关闭的思考档位仍会展示：%v", current.GetThinkingLevels())
		}
		journal := conversationLogPath(t, dataDir, current.GetConversation().GetMetadata().GetId())
		before, err := os.ReadFile(journal)
		if err != nil {
			t.Fatal(err)
		}
		api.json(http.MethodPost, originalConversation+"/ask", `{"text":"不能落盘","thinkingLevel":"high"}`, http.StatusUnprocessableEntity, nil)
		after, err := os.ReadFile(journal)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatalf("校验失败的提问改写了会话日志：%v", err)
		}
		manualPath, selected = addUnknownModel(t, api, upstream)
		api.json(http.MethodPut, defaultModelAPI, fmt.Sprintf(`{"ref":{"providerId":%q,"modelId":%q}}`, selected.GetProviderId(), selected.GetModelId()), http.StatusOK, nil)
		assertModelDefault(t, api, selected)
	})

	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(conversationsAPI, http.StatusOK)
		api.waitForAdapter()
		assertModelDefault(t, api, selected)
		var existing conversationsv1.GetConversationResponse
		api.json(http.MethodGet, originalConversation, "", http.StatusOK, &existing)
		if existing.GetConversation().GetMetadata().GetInitialModel().GetModelId() != "deepseek-flash" || len(existing.GetThinkingLevels()) != 0 {
			t.Fatalf("已有会话的模型或能力发生了意外变化：%v", &existing)
		}
		conversation := api.create()
		stream := api.subscribe(conversation)
		defer stream.close()
		api.ask(conversation, "验证新会话默认模型")
		if item := stream.until("item_completed").GetRun().GetItemCompleted(); !proto.Equal(item.GetModel(), selected) ||
			item.GetMessage().GetContent()[0].GetText().GetText() != "默认模型回答" {
			t.Fatalf("新会话没有使用新的默认模型：%v", item)
		}
		stream.until("run_finished")
		stream.until("title_set")
		modelPath := manualPath + "/models?modelId=" + url.QueryEscape(selected.GetModelId())
		api.json(http.MethodDelete, modelPath, "", http.StatusOK, nil)
		api.json(http.MethodGet, modelPath, "", http.StatusNotFound, nil)
		api.json(http.MethodDelete, manualPath, "", http.StatusOK, nil)
		api.json(http.MethodGet, manualPath, "", http.StatusNotFound, nil)
		var fallback modelsv1.GetDefaultModelResponse
		api.json(http.MethodGet, defaultModelAPI, "", http.StatusOK, &fallback)
		if fallback.GetModel().GetRef().GetModelId() != "deepseek-flash" {
			t.Fatalf("删除默认模型后没有选择仍然启用的模型：%v", &fallback)
		}
	})
	if err := filepath.WalkDir(dataDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if bytes.Contains(data, []byte(modelsKey)) {
			t.Errorf("API Key 明文写入了应用文件 %s", path)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func assertModelCatalog(t *testing.T, items []*modelsv1.ProviderPreset) {
	t.Helper()
	want := map[string]bool{"deepseek": true, "openai": true, "anthropic": true, "google": true, "kimi": true, "zhipu": true, "qwen": true, "openrouter": true}
	anthropicURLs := map[string]string{
		"anthropic-messages": "https://api.anthropic.com",
		"deepseek-anthropic": "https://api.deepseek.com/anthropic",
		"kimi-anthropic":     "https://api.moonshot.cn/anthropic",
		"zhipu-anthropic":    "https://open.bigmodel.cn/api/anthropic",
	}
	for id := range anthropicURLs {
		want[id] = true
	}
	for _, item := range items {
		config := item.GetProvider()
		id := config.GetId()
		compatibility := config.GetCompatibility().GetFields()
		if !want[id] || item.GetVerifiedOn() == "" || len(item.GetSources()) == 0 || len(item.GetModels()) == 0 ||
			config.GetBaseUrl() == "" || (id != "google" && len(compatibility) == 0) {
			t.Fatalf("厂商目录条目无效：%v", item)
		}
		if id == "google" && (config.GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI ||
			config.GetBaseUrl() != "https://generativelanguage.googleapis.com/v1beta" || len(compatibility) != 0) {
			t.Fatalf("Google Gemini 预设没有使用原生接口：%v", config)
		}
		if id == "deepseek" && config.GetBaseUrl() != "https://api.deepseek.com" {
			t.Fatalf("DeepSeek 预设地址错误：%v", config)
		}
		if address := anthropicURLs[id]; address != "" &&
			(config.GetBaseUrl() != address || config.GetProtocol() != modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES) {
			t.Fatalf("Anthropic Messages 预设协议或地址错误：%v", config)
		}
		delete(want, id)
	}
	if len(want) != 0 {
		t.Fatalf("缺少厂商：%v", want)
	}
}

func addUnknownModel(t *testing.T, api conversationRequests, baseURL string) (string, *commonv1.ModelRef) {
	t.Helper()
	var manual modelsv1.CreateProviderResponse
	api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"name":"手动服务","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q}`, baseURL), http.StatusCreated, &manual)
	path := modelProvidersAPI + "/" + manual.GetProvider().GetId()
	var remote modelsv1.ListModelsResponse
	api.json(http.MethodPost, path+"/remote-models", "", http.StatusOK, &remote)
	var ref *commonv1.ModelRef
	for _, item := range remote.GetItems() {
		if item.GetRef().GetModelId() == unknownModelID {
			caps := item.GetCapabilities()
			if !item.GetNeedsCapabilityConfirmation() || caps.GetContextWindowTokens() != 32768 || caps.GetMaxOutputTokens() != 4096 ||
				caps.GetSupportsImageInput() || caps.GetSupportsTools() || len(caps.GetThinkingLevels()) != 0 {
				t.Fatalf("远端未知模型的能力不是保守默认值：%v", item)
			}
			ref = item.GetRef()
		}
	}
	if ref == nil {
		t.Fatal("未拉取到远端模型")
	}
	api.json(http.MethodPost, path+"/models", `{"modelIds":["custom/unknown:latest"]}`, http.StatusCreated, nil)
	modelPath := path + "/models?modelId=" + url.QueryEscape(ref.GetModelId())
	api.json(http.MethodPut, modelPath, `{"name":"无效","isEnabled":true,"capabilityOverrides":{"contextWindowTokens":128}}`, http.StatusUnprocessableEntity, nil)
	api.json(http.MethodPut, modelPath, `{"name":"已确认模型","isEnabled":true,"confirmCapabilities":true,"capabilityOverrides":{"maxOutputTokens":512},"compatibility":{"supportsDeveloperRole":false}}`, http.StatusOK, nil)
	var model modelsv1.GetModelResponse
	api.json(http.MethodGet, modelPath, "", http.StatusOK, &model)
	if saved := model.GetModel(); saved.GetName() != "已确认模型" || saved.GetCapabilities().GetMaxOutputTokens() != 512 ||
		saved.GetCapabilities().GetContextWindowTokens() != 32768 || saved.GetNeedsCapabilityConfirmation() {
		t.Fatalf("模型覆盖或确认状态未保存：%v", saved)
	}
	return path, ref
}

func assertModelDefault(t *testing.T, api conversationRequests, ref *commonv1.ModelRef) {
	t.Helper()
	var result modelsv1.GetDefaultModelResponse
	api.json(http.MethodGet, defaultModelAPI, "", http.StatusOK, &result)
	if !proto.Equal(result.GetModel().GetRef(), ref) {
		t.Fatalf("默认模型不符：%v", &result)
	}
}

func TestConsoleModelConnectionDiagnostics(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/models" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+modelsKey || r.Header.Get("X-Test-Project") != "model-settings" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":{"code":"invalid_api_key","message":%q}}`, modelsKey)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"remote"}]}`))
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "model-diagnostics.test:443" {
			t.Errorf("代理收到意外的握手：%s %s", r.Method, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Proxy-Authenticate", `Basic realm="model-probe"`)
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()

	testConsoleServeInDataDir(t, *probePath, filepath.Join(testpath.TempDir(t), "data"), false, func(ctx context.Context, client *http.Client, origin string) {
		loginWithProbe(t, ctx, client, origin)
		api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
		api.waitReady(modelProvidersAPI, http.StatusOK)
		api.waitReady(networkSettings, http.StatusOK)
		api.waitForAdapter()
		var settings modelsv1.CreateProviderResponse
		api.json(http.MethodPost, modelProvidersAPI, fmt.Sprintf(`{"name":"诊断服务","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q}`, upstream.URL+"/wrong"), http.StatusCreated, &settings)
		path := modelProvidersAPI + "/" + settings.GetProvider().GetId()
		check := func(code, message string) {
			t.Helper()
			var result modelsv1.TestConnectionResponse
			status, body := api.send(http.MethodPost, path+"/test-connection", "")
			if status != http.StatusOK || bytes.Contains(body, []byte(modelsKey)) {
				t.Fatalf("连接测试返回 HTTP %d 或暴露了 API Key", status)
			}
			api.json(http.MethodPost, path+"/test-connection", "", http.StatusOK, &result)
			if result.GetError().GetCode() != code || !strings.Contains(result.GetError().GetMessage(), message) {
				t.Fatalf("连接测试期望 %q %q，实际 %v", code, message, &result)
			}
		}
		put := func(baseURL, rawKey string) {
			t.Helper()
			api.json(http.MethodPut, path, fmt.Sprintf(`{"name":"诊断服务","protocol":"MODEL_PROTOCOL_CHAT_COMPLETIONS","baseUrl":%q,"headers":{"x-test-project":"model-settings"}%s}`, baseURL, rawKey), http.StatusOK, nil)
		}
		check("MODEL_INVALID_REQUEST", "地址")
		put(upstream.URL, `,"apiKey":"invalid"`)
		check("MODEL_AUTH_FAILED", "API Key")
		put(upstream.URL, fmt.Sprintf(`,"apiKey":%q`, modelsKey))
		put(upstream.URL, "")
		var detail modelsv1.ProviderSettings
		api.json(http.MethodGet, path, "", http.StatusOK, &detail)
		if !detail.GetHasApiKey() || detail.GetProvider().GetHeaders()["X-Test-Project"] != "model-settings" {
			t.Fatalf("更新后缺少请求头或密钥状态：%v", &detail)
		}
		check("", "")
		put(upstream.URL, `,"apiKey":""`)
		api.json(http.MethodGet, path, "", http.StatusOK, &detail)
		if detail.GetHasApiKey() {
			t.Fatal("显式清除后仍然报告已设置 API Key")
		}
		api.json(http.MethodPut, networkSettings, fmt.Sprintf(`{"mode":"PROXY_MODE_MANUAL","proxyAddress":%q}`, proxy.URL), http.StatusOK, nil)
		put("https://model-diagnostics.test", "")
		check("MODEL_TRANSPORT_ERROR", "代理要求认证")
	})
}
