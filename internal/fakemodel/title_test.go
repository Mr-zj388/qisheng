package fakemodel_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/modelcontext"
)

func TestTitleAndCompactionRequestsUseSeparateResponses(t *testing.T) {
	const prompt = "根据用户的提问生成一个便于识别会话的简短标题，使用提问的语言，不超过 30 个字。只输出单行标题。"
	instruction := modelcontext.CompactionInstruction
	for _, protocol := range []struct {
		name, path, title, compaction, ordinary, stopMarker string
	}{
		{
			name: "Chat Completions", path: "/chat/completions",
			title:      fmt.Sprintf(`{"model":"demo","messages":[{"role":"developer","content":%q}]}`, prompt),
			compaction: fmt.Sprintf(`{"model":"demo","messages":[{"role":"user","content":%q}]}`, instruction),
			ordinary:   fmt.Sprintf(`{"model":"demo","messages":[{"role":"user","content":%q}]}`, prompt),
			stopMarker: "data: [DONE]",
		},
		{
			name: "Responses", path: "/responses",
			title:      fmt.Sprintf(`{"model":"demo","instructions":%q}`, prompt),
			compaction: fmt.Sprintf(`{"model":"demo","input":[{"role":"user","content":%q}]}`, instruction),
			ordinary:   fmt.Sprintf(`{"model":"demo","input":[{"role":"user","content":%q}]}`, prompt),
			stopMarker: `"type":"response.completed"`,
		},
		{
			name: "Anthropic Messages", path: "/v1/messages",
			title:      fmt.Sprintf(`{"model":"demo","system":%q}`, prompt),
			compaction: fmt.Sprintf(`{"model":"demo","messages":[{"role":"user","content":[{"type":"text","text":"原文"},{"type":"text","text":%q}]}]}`, instruction),
			ordinary:   fmt.Sprintf(`{"model":"demo","messages":[{"role":"user","content":%q}]}`, prompt),
			stopMarker: `"type":"message_stop"`,
		},
		{
			name: "Gemini", path: "/v1beta/models/demo:streamGenerateContent?alt=sse",
			title:      fmt.Sprintf(`{"contents":[],"systemInstruction":{"parts":[{"text":%q}]}}`, prompt),
			compaction: fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, instruction),
			ordinary:   fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, prompt),
			stopMarker: `"finishReason":"STOP"`,
		},
	} {
		t.Run(protocol.name, func(t *testing.T) {
			fake, err := fakemodel.New(fakemodel.Script{
				Responses: []fakemodel.Response{
					{Chunks: []fakemodel.Chunk{{Text: "第一轮正文"}}, FinishReason: "stop"},
					{Chunks: []fakemodel.Chunk{{Text: "第二轮正文"}}, FinishReason: "stop"},
				},
				TitleResponses: []fakemodel.Response{
					{Chunks: []fakemodel.Chunk{{Text: "剧本标题"}}},
					{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusUnauthorized}},
				},
				CompactionResponses: []fakemodel.Response{
					{Chunks: []fakemodel.Chunk{{Text: "独立摘要"}}},
					{Fault: &fakemodel.Fault{Kind: fakemodel.FaultHTTP, Status: http.StatusUnauthorized}},
				},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range []struct {
				body, text string
				status     int
			}{
				{protocol.title, "剧本标题", http.StatusOK},
				{protocol.compaction, "独立摘要", http.StatusOK},
				{protocol.ordinary, "第一轮正文", http.StatusOK},
				{protocol.title, "", http.StatusUnauthorized},
				{protocol.compaction, "", http.StatusUnauthorized},
				{protocol.ordinary, "第二轮正文", http.StatusOK},
				{protocol.title, "测试会话标题", http.StatusOK},
				{protocol.compaction, "", http.StatusInternalServerError},
				{protocol.ordinary, "", http.StatusInternalServerError},
			} {
				w := httptest.NewRecorder()
				fake.ServeHTTP(w, httptest.NewRequest(http.MethodPost, protocol.path, strings.NewReader(step.body)))
				if w.Code != step.status || (step.status == http.StatusOK &&
					(!strings.Contains(w.Body.String(), step.text) || !strings.Contains(w.Body.String(), protocol.stopMarker))) {
					t.Fatalf("期望 HTTP %d 和 %q，收到 HTTP %d %s", step.status, step.text, w.Code, w.Body)
				}
			}
			for _, group := range []struct {
				requests []fakemodel.Request
				body     string
			}{{fake.Requests(), protocol.ordinary}, {fake.TitleRequests(), protocol.title}, {fake.CompactionRequests(), protocol.compaction}} {
				if len(group.requests) != 3 {
					t.Fatalf("请求记录应按用途各返回 3 条，实际 %d 条", len(group.requests))
				}
				for _, request := range group.requests {
					if string(request.Body) != group.body || request.Path != protocol.path {
						t.Fatalf("请求记录包含其他用途：%s %s", request.Path, request.Body)
					}
				}
			}
		})
	}
}
