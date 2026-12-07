//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/internal/testpath"
)

const themePreferencePath = "/api/shell/theme-preference"

type themeExchange struct {
	method, payload, origin string
	status                  int
	data, errorCode         string
}

func TestConsolePersistsThemePreferenceByDataDir(t *testing.T) {
	dataDir := filepath.Join(testpath.TempDir(t), "data")
	system := themeExchange{method: http.MethodGet, status: http.StatusOK, data: `{"preference":"system","client":"CLIENT_KIND_BROWSER"}`}
	dark := themeExchange{method: http.MethodGet, status: http.StatusOK, data: `{"preference":"dark","client":"CLIENT_KIND_BROWSER"}`}
	var firstURL string
	var session http.CookieJar
	testConsoleServeInDataDir(t, *probePath, dataDir, false, func(ctx context.Context, client *http.Client, url string) {
		firstURL = url
		loginWithProbe(t, ctx, client, url)
		session = client.Jar
		for _, exchange := range []themeExchange{
			system,
			{method: http.MethodPut, payload: `{"preference":"dark"}`, origin: url, status: http.StatusOK, data: "null"},
			{method: http.MethodPut, payload: `{"preference":"light"}`, origin: "http://127.0.0.1:1", status: http.StatusForbidden, data: "null", errorCode: "CROSS_ORIGIN_REQUEST"},
			{method: http.MethodPut, payload: `{"preference":"invalid"}`, origin: url, status: http.StatusUnprocessableEntity, data: "null", errorCode: "VALIDATION_FAILED"},
			{method: http.MethodPut, payload: `{"preference":`, origin: url, status: http.StatusBadRequest, data: "null", errorCode: "INVALID_JSON"},
			{method: http.MethodPut, payload: strings.Repeat(" ", 2048), origin: url, status: http.StatusRequestEntityTooLarge, data: "null", errorCode: "REQUEST_TOO_LARGE"},
			dark,
		} {
			assertThemeResponse(t, ctx, client, url, exchange)
		}
	})

	// 占用旧端口，确保第二次启动一定选中不同端口。
	previousPort, err := net.Listen("tcp4", strings.TrimPrefix(firstURL, "http://"))
	if err != nil {
		t.Fatalf("保留旧端口失败：%v", err)
	}
	defer func() { _ = previousPort.Close() }()

	testConsoleServeInDataDir(t, *consolePath, dataDir, false, func(ctx context.Context, client *http.Client, url string) {
		if url == firstURL {
			t.Fatalf("重启后仍在原端口监听：%s", url)
		}
		client.Jar = session
		assertThemeResponse(t, ctx, client, url, dark)
	})
	testConsoleServe(t, *probePath, false, func(ctx context.Context, client *http.Client, url string) {
		loginWithProbe(t, ctx, client, url)
		assertThemeResponse(t, ctx, client, url, system)
	})
}

func assertThemeResponse(t *testing.T, ctx context.Context, client *http.Client, url string, want themeExchange) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, want.method, url+themePreferencePath, strings.NewReader(want.payload))
	if err != nil {
		t.Fatal(err)
	}
	if want.origin != "" {
		req.Header.Set("Origin", want.origin)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body struct {
		Code      int             `json:"code"`
		Data      json.RawMessage `json:"data"`
		ErrorCode string          `json:"errorCode"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want.status || body.Code != want.status || string(body.Data) != want.data || body.ErrorCode != want.errorCode {
		t.Fatalf("%s 返回 HTTP %d，data 为 %s，errorCode 为 %q，期望 HTTP %d、%s、%q",
			want.method, resp.StatusCode, body.Data, body.ErrorCode, want.status, want.data, want.errorCode)
	}
}
