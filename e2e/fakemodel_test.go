//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/fakemodel"
)

var fakeModelPath = flag.String("fakemodel-bin", "../bin/fakemodel-e2e.exe", "假模型服务路径")

func TestFakeModelProcess(t *testing.T) {
	script := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(script, []byte(`{
		"models": ["e2e-model"],
		"responses": [{"chunks": [{"text": "来自脚本"}], "finishReason": "stop"}]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	baseURL := startFakeModel(t, script)

	client := &http.Client{Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	status, body, err := request(ctx, client, http.MethodGet, baseURL+"/models")
	var modelList struct {
		Data []struct{ ID string }
	}
	if status != http.StatusOK || err != nil || json.Unmarshal(body, &modelList) != nil ||
		len(modelList.Data) != 1 || modelList.Data[0].ID != "e2e-model" {
		t.Fatalf("假模型未返回文件中的模型列表：HTTP %d，%s，%v", status, body, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", strings.NewReader(`{"model":"e2e-model","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err = io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" || err != nil ||
		!strings.Contains(string(body), `"content":"来自脚本"`) || !strings.HasSuffix(string(body), "data: [DONE]\n\n") {
		t.Fatalf("假模型未回放文件中的聊天剧本：HTTP %d，%s，%v", response.StatusCode, body, err)
	}
}

func startFakeModelWithScript(t *testing.T, script fakemodel.Script) string {
	t.Helper()
	data, err := json.Marshal(script)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return startFakeModel(t, file)
}

func startFakeModel(t *testing.T, script string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	binary, err := filepath.Abs(*fakeModelPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd, stop := consoleCommand(ctx, t, binary, "--script", script, "--control")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := startConsole(cmd); err != nil {
		t.Fatalf("启动假模型服务：%v", err)
	}
	t.Cleanup(func() {
		stop()
		if err := cmd.Wait(); t.Failed() {
			t.Logf("假模型进程退出结果为 %v，标准错误为 %s", err, stderr.String())
		}
	})
	type firstLine struct {
		address string
		err     error
	}
	line := make(chan firstLine, 1)
	go func() {
		output := bufio.NewScanner(stdout)
		if output.Scan() {
			line <- firstLine{address: output.Text()}
			return
		}
		err := output.Err()
		if err == nil {
			err = errors.New("标准输出提前关闭")
		}
		line <- firstLine{err: err}
	}()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	var address string
	select {
	case result := <-line:
		if result.err != nil {
			t.Fatalf("未从标准输出读到假模型监听地址：%v", result.err)
		}
		address = result.address
	case <-timer.C:
		stop()
		t.Fatal("假模型未在 5 秒内公布监听地址")
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("假模型监听地址为 %q：%v", address, err)
	}
	if number, err := strconv.ParseUint(port, 10, 16); err != nil || number == 0 {
		t.Fatalf("假模型端口为 %q：%v", port, err)
	}

	return "http://" + address
}
