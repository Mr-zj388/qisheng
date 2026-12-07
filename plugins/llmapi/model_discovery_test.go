package llmapi

import (
	"io"
	"net/http"
	"strings"
	"testing"

	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
)

func TestOpenRouterConnectionChecksKey(t *testing.T) {
	for _, protocol := range []modelsv1.ModelProtocol{
		modelsv1.ModelProtocol_MODEL_PROTOCOL_CHAT_COMPLETIONS, modelsv1.ModelProtocol_MODEL_PROTOCOL_RESPONSES,
	} {
		t.Run(protocol.String(), func(t *testing.T) {
			var lastPath string
			target := &handler{client: &http.Client{Transport: testTransport(func(r *http.Request) (*http.Response, error) {
				lastPath = r.URL.Path
				status, body := http.StatusOK, `{"data":[{"id":"demo"}]}`
				if r.Method != http.MethodGet || r.URL.Host != "openrouter.ai" {
					t.Errorf("模型发现请求不符：%s %s", r.Method, r.URL)
				}
				if lastPath == "/api/v1/key" {
					status, body = http.StatusUnauthorized, `{"error":{"code":"invalid_api_key"}}`
					if r.Header.Get("Authorization") == "Bearer test-key" {
						status, body = http.StatusOK, `{"data":{"label":"test"}}`
					}
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}}
			provider := &modelsv1.ProviderCredentials{Config: &modelsv1.ProviderConfig{
				Protocol: protocol, BaseUrl: "https://openrouter.ai/api/v1",
			}}
			for _, tc := range []struct{ key, code string }{
				{"", "MODEL_AUTH_FAILED"}, {"invalid", "MODEL_AUTH_FAILED"}, {"test-key", ""},
			} {
				provider.ApiKey = tc.key
				result, err := target.TestConnection(t.Context(), &modelsv1.TestConnectionRequest{Provider: provider})
				if err != nil || lastPath != "/api/v1/key" || result.GetError().GetCode() != tc.code {
					t.Errorf("连接测试未按账号接口结果判断：路径 %s，结果 %v，错误 %v", lastPath, result, err)
				}
			}
			provider.ApiKey = ""
			models, err := target.ListRemoteModels(t.Context(), &modelsv1.ListRemoteModelsRequest{Provider: provider})
			if err != nil || lastPath != "/api/v1/models" || models.GetError() != nil ||
				len(models.GetModels()) != 1 || models.GetModels()[0].GetRef().GetModelId() != "demo" {
				t.Fatalf("模型发现未使用公开列表：路径 %s，结果 %v，错误 %v", lastPath, models, err)
			}
		})
	}
}
