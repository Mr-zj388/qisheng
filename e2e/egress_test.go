//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
	"github.com/Mr-zj388/qisheng/internal/testpath"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	"golang.org/x/net/dns/dnsmessage"
)

const networkSettings = "/api/egress/settings"

func TestConsoleConversationUsesManualProxy(t *testing.T) {
	const modelHost = "chat-egress.test"
	const answer = "假模型的流式回答"
	t.Setenv("QISHENG_E2E_DNS", startModelDNS(t, modelHost))
	for _, tc := range []struct {
		name              string
		exceptions        string
		wantProxyRequests int64
	}{
		{name: "未命中例外时经代理", wantProxyRequests: 1},
		{name: "命中例外时直连", exceptions: modelHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, err := fakemodel.New(fakemodel.Script{
				Models: []string{"e2e-model"},
				Responses: []fakemodel.Response{{
					Chunks: []fakemodel.Chunk{{Text: answer}}, FinishReason: "stop",
				}},
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			upstream := httptest.NewServer(fake)
			t.Cleanup(upstream.Close)
			target, err := url.Parse(upstream.URL)
			if err != nil {
				t.Fatal(err)
			}
			modelAddress := net.JoinHostPort(modelHost, target.Port())
			transport := &http.Transport{}
			t.Cleanup(transport.CloseIdleConnections)
			forward := httputil.NewSingleHostReverseProxy(target)
			forward.Transport = transport
			var proxyRequests atomic.Int64
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				proxyRequests.Add(1)
				if !r.URL.IsAbs() || r.URL.Host != modelAddress || r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
					http.Error(w, "期望发往假模型域名的代理聊天请求", http.StatusBadRequest)
					return
				}
				forward.ServeHTTP(w, r)
			}))
			t.Cleanup(proxy.Close)

			testConsoleServe(t, *probePath, false, func(ctx context.Context, client *http.Client, origin string) {
				loginWithProbe(t, ctx, client, origin)
				api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
				api.waitReady(networkSettings, http.StatusOK)
				settings := fmt.Sprintf(`{"mode":"PROXY_MODE_MANUAL","proxyAddress":%q,"exceptions":%q}`, proxy.URL, tc.exceptions)
				api.json(http.MethodPut, networkSettings, settings, http.StatusOK, nil)
				api.registerModel("http://" + modelAddress)
				path := api.create()
				api.json(http.MethodPatch, path, `{"title":"出网路由验收"}`, http.StatusOK, nil)
				stream := api.subscribe(path)
				defer stream.close()
				run := api.ask(path, tc.name)
				assertProxyTestRun(t, stream, run, answer)
				requests := fake.Requests()
				if len(requests) != 1 || !bytes.Contains(requests[0].Body, []byte(tc.name)) {
					t.Fatalf("假模型应恰好收到一次当前提问，实际请求：%v", requests)
				}
			})
			if count := proxyRequests.Load(); count != tc.wantProxyRequests {
				t.Fatalf("例外列表 %q 下代理收到 %d 次请求，期望 %d 次", tc.exceptions, count, tc.wantProxyRequests)
			}
		})
	}
}

func assertProxyTestRun(t *testing.T, stream *conversationStream, run, answer string) {
	t.Helper()
	var output strings.Builder
	for {
		event := stream.next()
		if event.GetRunId() != run {
			continue
		}
		switch event.GetType() {
		case "item_delta":
			output.WriteString(event.GetRun().GetItemDelta().GetText())
		case "run_finished":
			finished := event.GetRun().GetRunFinished()
			if finished.GetStatus() != commonv1.RunStatus_RUN_STATUS_COMPLETED {
				t.Fatalf("运行 %s 失败，终态 %s，原因：%v", run, finished.GetStatus(), finished.GetError())
			}
			if output.String() != answer {
				t.Fatalf("运行 %s 的流式回答为 %q，期望 %q", run, output.String(), answer)
			}
			return
		}
	}
}

// 测试域名解析到回环监听地址，出网策略仍会收到一个普通域名。
func startModelDNS(t *testing.T, host string) string {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = conn.Close()
		<-done
	})
	go func() {
		defer close(done)
		var packet [512]byte
		for {
			n, peer, err := conn.ReadFromUDP(packet[:])
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if err := query.Unpack(packet[:n]); err != nil {
				continue
			}
			reply := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: query.ID, Response: true, RecursionAvailable: true},
				Questions: query.Questions,
			}
			for _, question := range query.Questions {
				if question.Name.String() != host+"." {
					reply.RCode = dnsmessage.RCodeNameError
				} else if question.Type == dnsmessage.TypeA {
					reply.Answers = append(reply.Answers, dnsmessage.Resource{
						Header: dnsmessage.ResourceHeader{Name: question.Name, Class: dnsmessage.ClassINET},
						Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
					})
				}
			}
			data, err := reply.Pack()
			if err != nil {
				t.Errorf("编码测试 DNS 响应：%v", err)
				return
			}
			if _, err := conn.WriteToUDP(data, peer); err != nil {
				return
			}
		}
	}()
	return conn.LocalAddr().String()
}

func TestConsoleEgressSettingsAndPassword(t *testing.T) {
	const password = "egress-e2e-password-6e9da"
	const target = `{"url":"http://egress.test/"}`
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := &http.Request{Header: http.Header{}}
		want.SetBasicAuth("proxy-user", password)
		if r.URL.Host != "egress.test" || r.Header.Get("Proxy-Authorization") != want.Header.Get("Authorization") {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxy.Close()
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	for _, restart := range []bool{false, true} {
		testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, url string) {
			req := networkRequests{t: t, ctx: ctx, client: client, url: url, forbidden: password}
			req.check(http.MethodGet, networkSettings, "", http.StatusUnauthorized)
			loginWithProbe(t, ctx, client, url)
			if err := req.waitForEgress(); err != nil {
				t.Fatal(err)
			}
			if !restart {
				if got := req.check(http.MethodGet, networkSettings, "", http.StatusOK); got["mode"] != "PROXY_MODE_SYSTEM" {
					t.Fatalf("默认设置：%v", got)
				}
				for _, payload := range []string{
					`{"mode":"PROXY_MODE_MANUAL"}`,
					`{"mode":"PROXY_MODE_MANUAL","proxyAddress":"ftp://localhost:21"}`,
					`{"mode":"PROXY_MODE_MANUAL","proxyAddress":"http://localhost:65536"}`,
					fmt.Sprintf(`{"mode":"PROXY_MODE_MANUAL","proxyAddress":"http://user:%s@localhost:8080"}`, password),
					fmt.Sprintf(`{"mode":"PROXY_MODE_DIRECT","proxyPassword":"%s"}`, password),
				} {
					req.check(http.MethodPut, networkSettings, payload, http.StatusUnprocessableEntity)
				}
				req.check(http.MethodPost, networkSettings+"/test", `{"url":"file:///data"}`, http.StatusUnprocessableEntity)
				req.check(http.MethodPost, networkSettings+"/test",
					fmt.Sprintf(`{"url":"http://user:%s@localhost/"}`, password), http.StatusUnprocessableEntity)
				payload := fmt.Sprintf(`{"mode":"PROXY_MODE_MANUAL","proxyAddress":%q,"proxyUsername":"proxy-user","proxyPassword":%q,"exceptions":"bypass.test"}`, proxy.URL, password)
				req.check(http.MethodPut, networkSettings, payload, http.StatusOK)
			}
			settings := req.check(http.MethodGet, networkSettings, "", http.StatusOK)
			if settings["mode"] != "PROXY_MODE_MANUAL" || settings["proxyAddress"] != proxy.URL ||
				settings["proxyUsername"] != "proxy-user" || settings["hasProxyPassword"] != true ||
				settings["exceptions"] != "bypass.test" || settings["proxyPassword"] != nil {
				t.Fatalf("读取已保存的网络设置：%v", settings)
			}
			probed := req.check(http.MethodPost, networkSettings+"/test", target, http.StatusOK)
			if probed["proxyAddress"] != proxy.URL || probed["reachable"] != true || probed["statusCode"] != float64(http.StatusNoContent) {
				t.Fatalf("网络诊断应使用已保存的密码访问测试代理：%v", probed)
			}
		})
	}

	// 检查应用关停后的持久化产物，避免只检查 HTTP 响应而漏掉磁盘或日志泄漏。
	err := filepath.WalkDir(dataDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte(password)) {
			t.Errorf("代理密码明文进入了应用文件：%s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type networkRequests struct {
	t         *testing.T
	ctx       context.Context
	client    *http.Client
	url       string
	forbidden string
}

var errProxyPasswordExposed = errors.New("网络设置接口响应中包含代理密码")

func (n networkRequests) waitForEgress() error {
	_, err := waitForHTTPReady(n.ctx, n.client, n.url+networkSettings, http.StatusOK, n.checkPassword)
	return err
}

func (n networkRequests) checkPassword(body []byte) error {
	if bytes.Contains(body, []byte(n.forbidden)) {
		return errProxyPasswordExposed
	}
	return nil
}

func TestEgressReadinessRejectsPasswordInErrorResponse(t *testing.T) {
	const password = "egress-readiness-test-password"
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusBadGateway} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var attempts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if attempts.Add(1) == 1 {
					w.WriteHeader(code)
					_, _ = io.WriteString(w, password)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()
			req := networkRequests{ctx: t.Context(), client: server.Client(), url: server.URL, forbidden: password}
			if err := req.waitForEgress(); !errors.Is(err, errProxyPasswordExposed) {
				t.Fatalf("HTTP %d 响应中的密码未在诊断前被拦截", code)
			}
			if got := attempts.Load(); got != 1 {
				t.Fatalf("检测到密码后应立即失败，实际发出了 %d 次请求", got)
			}
		})
	}
}

func (n networkRequests) check(method, path, payload string, expected int) map[string]any {
	n.t.Helper()
	status, raw := n.send(method, path, payload)
	if status != expected {
		n.t.Fatalf("%s %s 返回 HTTP %d，期望 %d：%s", method, path, status, expected, raw)
	}
	var response struct {
		Code int
		Data map[string]any
	}
	if err := json.Unmarshal(raw, &response); err != nil || response.Code != status {
		n.t.Fatalf("网络设置接口响应格式不正确：%s，%v", raw, err)
	}
	return response.Data
}

func (n networkRequests) send(method, path, payload string) (int, []byte) {
	n.t.Helper()
	request, err := http.NewRequestWithContext(n.ctx, method, n.url+path, strings.NewReader(payload))
	if err != nil {
		n.t.Fatal(err)
	}
	if payload != "" {
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", n.url)
	}
	response, err := n.client.Do(request)
	if err != nil {
		n.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if passwordErr := n.checkPassword(data); passwordErr != nil {
		n.t.Fatal(passwordErr)
	}
	if err != nil {
		n.t.Fatal(err)
	}
	return response.StatusCode, data
}
