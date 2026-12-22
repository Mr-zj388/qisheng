//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mr-zj388/qisheng/internal/testpath"
	mcpv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/mcp/v1"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/windows"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// 使用真正的 MCP 服务，再派生一个不会响应关闭输入的孙进程。
func TestMCPProcessFixture(t *testing.T) {
	switch os.Getenv("MCP_TEST_ROLE") {
	case "grandchild":
		time.Sleep(90 * time.Second)
	case "server":
		child := exec.Command(os.Args[0], "-test.run=^TestMCPProcessFixture$")
		child.Env = append(os.Environ(), "MCP_TEST_ROLE=grandchild")
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("pids", []byte(fmt.Sprintf("%d %d", os.Getpid(), child.Process.Pid)), 0600); err != nil {
			t.Fatal(err)
		}
		server := mcp.NewServer(&mcp.Implementation{Name: "tree", Version: "1"}, nil)
		_ = server.Run(t.Context(), &mcp.StdioTransport{})
		// 验证超时回收，不靠测试程序自愿退出。
		time.Sleep(90 * time.Second)
	}
}

type controlTransport struct {
	token string
	base  http.RoundTripper
}

func (tr controlTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("X-Qisheng-Control-Token", tr.token)
	return tr.base.RoundTrip(r)
}

func TestMCPProcessTree(t *testing.T) {
	for _, mode := range []string{"in_process", "out_of_process"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			dir := testpath.TempDir(t)
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("plugins:\n  mcp: {mode: "+mode+"}\n"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd, _, origin := startDataConsoleBinary(t, ctx, dir, *probePath)
			base := &http.Transport{}
			defer base.CloseIdleConnections()
			client := &http.Client{Transport: base, Timeout: 8 * time.Second}
			token := loginClientWithProbe(t, ctx, client, origin, "browser")
			api := conversationRequests{t: t, ctx: ctx, client: client, origin: origin}
			const path = "/api/mcp/servers"
			api.waitReady(path, 200)
			if code, _ := api.send("POST", path, "{}"); code != 403 {
				t.Fatalf("缺少控制令牌时返回 %d", code)
			}
			client.Transport = controlTransport{token, base}
			if mode == "out_of_process" && pluginHostPID(readPluginHostStatus(t, ctx, dir), "mcp") == 0 {
				t.Fatal("MCP 插件未在进程外运行")
			}
			for _, action := range []string{"停用服务", "删除", "停用插件", "强杀主进程"} {
				work := t.TempDir()
				cfg := &mcpv1.ServerConfig{Name: "tree", Command: os.Args[0], Args: []string{"-test.run=^TestMCPProcessFixture$"}, Cwd: work, Env: map[string]string{"MCP_TEST_ROLE": "server"}}
				data, err := protojson.Marshal(&mcpv1.CreateServerRequest{Config: cfg})
				if err != nil {
					t.Fatal(err)
				}
				var saved mcpv1.Server
				api.json("POST", path, string(data), 201, &saved)
				var pid, grand uint32
				for {
					var list mcpv1.ListServersResponse
					api.json("GET", path, "", 200, &list)
					ready := false
					for _, s := range list.Items {
						if s.Id == saved.Id && s.State == mcpv1.ConnectionState_CONNECTION_STATE_CONNECTED {
							ready = true
						}
					}
					if ready {
						break
					}
					if ctx.Err() != nil {
						t.Fatal(&list)
					}
					time.Sleep(30 * time.Millisecond)
				}
				raw, err := os.ReadFile(filepath.Join(work, "pids"))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := fmt.Sscan(string(raw), &pid, &grand); err != nil {
					t.Fatal(err)
				}
				handles := []windows.Handle{observePluginHost(t, pid), observePluginHost(t, grand)}
				switch action {
				case "停用服务":
					cfg.Enabled = proto.Bool(false)
					update, err := protojson.Marshal(&mcpv1.UpdateServerRequest{Config: cfg})
					if err != nil {
						t.Fatal(err)
					}
					api.json("PUT", path+"/"+saved.Id, string(update), 200, nil)
				case "删除":
					api.json("DELETE", path+"/"+saved.Id, "", 200, nil)
				case "停用插件":
					api.json("POST", "/api/system/plugins/mcp/disable", "", 200, nil)
				case "强杀主进程":
					if err := cmd.Process.Kill(); err != nil {
						t.Fatal(err)
					}
				}
				for _, handle := range handles {
					if state, err := windows.WaitForSingleObject(handle, 5000); err != nil || state != windows.WAIT_OBJECT_0 {
						t.Fatalf("%s 后进程树未清空，PID %d、%d，等待结果 %d，%v", action, pid, grand, state, err)
					}
				}
				t.Logf("%s 后已回收 PID %d、%d", action, pid, grand)
				if action == "停用插件" {
					api.json("POST", "/api/system/plugins/mcp/enable", "", 200, nil)
					api.waitReady(path, 200)
					api.json("DELETE", path+"/"+saved.Id, "", 200, nil)
				}
			}
		})
	}
}
