// ????????? models ? llmapi ???????????
// ????????????? HTTP ?????????????
package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/modeltest"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	"github.com/Mr-zj388/qisheng/sdk/plugintest"
	"go.yaml.in/yaml/v4"
)

func TestModelChatReasons(t *testing.T) {
	cases := []struct {
		name   string
		fault  fakemodel.Fault
		code   commonv1.ModelErrorCode
		retry  bool
		after  int64
		output bool
	}{
		{"拒绝凭据", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 403}, commonv1.ModelErrorCode_MODEL_AUTH_FAILED, false, 0, false},
		{"模型不存在", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 404}, commonv1.ModelErrorCode_MODEL_NOT_FOUND, false, 0, false},
		{"限流", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 429, RetryAfter: "4"}, commonv1.ModelErrorCode_MODEL_RATE_LIMITED, true, 4000, false},
		{"服务错误", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 502}, commonv1.ModelErrorCode_MODEL_SERVER_ERROR, true, 0, false},
		{"服务暂不可用", fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: 503, RetryAfter: "7"}, commonv1.ModelErrorCode_MODEL_SERVER_ERROR, true, 7000, false},
		{"超出上下文", fakemodel.Fault{Kind: fakemodel.FaultContextOverflow}, commonv1.ModelErrorCode_MODEL_CONTEXT_OVERFLOW, false, 0, false},
		{"输出后断流", fakemodel.Fault{Kind: fakemodel.FaultDisconnect, AfterChunks: 1}, commonv1.ModelErrorCode_MODEL_TRANSPORT_ERROR, true, 0, true},
	}
	script := fakemodel.Script{Models: []string{"demo"}}
	for _, test := range cases {
		script.Responses = append(script.Responses, fakemodel.Response{
			Fault: &test.fault, Chunks: []fakemodel.Chunk{{Text: "输出片段"}},
		})
	}
	fake, err := fakemodel.New(script, nil)
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(fake)
	defer upstream.Close()
	caller := &modeltest.Caller{}
	var storageConfig yaml.Node
	if err := storageConfig.Encode(map[string]string{"dataDir": t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	options := plugintest.Options{ProfileConfig: map[string]yaml.Node{"storage": storageConfig}}
	if err := plugintest.Start(t, options, storage.New("0.0.0"),
		secrets.New("0.0.0"), egress.New("0.0.0"), models.New("0.0.0"), llmapi.New("0.0.0"), caller); err != nil {
		t.Fatal(err)
	}
	ref := caller.Register(t, upstream.URL)
	base := &modelsv1.ChatRequest{Model: ref, ThinkingLevel: "high"}
	if finished, _ := caller.Chat(t, base); finished.GetError().GetCode() != "MODEL_INVALID_REQUEST" {
		t.Fatalf("不支持的思考档位应在出网前被拒绝：%v", finished)
	}
	base.ThinkingLevel = ""
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			finished, _ := caller.Chat(t, base)
			reason := finished.GetError()
			if reason.GetCode() != test.code.String() || reason.GetRetryable() != test.retry ||
				reason.GetRetryAfterMs() != test.after || reason.GetHasOutput() != test.output {
				t.Fatalf("错误原因不符：%v", reason)
			}
		})
	}
	requests := fake.Requests()
	if len(requests) != len(cases) {
		t.Fatalf("每次模型调用只应出网一次，实际 %d 次", len(requests))
	}
	for _, request := range requests {
		if request.Header.Get("Authorization") != "Bearer test-only-key" ||
			request.Path != "/chat/completions" || (!strings.Contains(string(request.Body), `"include_usage":true`) || !strings.Contains(string(request.Body), `"max_completion_tokens":4096`)) {
			t.Fatal("上游没有收到登记的凭据、标准流式请求、用量选项及默认输出上限")
		}
	}
}
