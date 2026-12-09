package childrace

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestEnvIsolatesChildRaceReports(t *testing.T) {
	t.Parallel()
	if !raceEnabled {
		t.Skip("需要启用竞态检测")
	}
	parentEnv := os.Getenv("GORACE")
	dirs := make(map[string]bool)
	for range 2 {
		env := Env(t)
		if len(env) != 1 {
			t.Fatalf("预期每个子进程只配置一个 GORACE，实际为 %q", env)
		}
		path, err := strconv.Unquote(strings.TrimPrefix(env[0], "GORACE=log_path="))
		if err != nil || dirs[path] {
			t.Fatalf("子进程竞态报告路径无效或复用：%q，错误 %v", path, err)
		}
		dirs[path] = true
		// 相同文件名在各自目录中独立检查。
		if err := os.WriteFile(path+".123", []byte(pluginStderrRace), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := os.Getenv("GORACE"); got != parentEnv {
		t.Fatalf("父进程的 GORACE 被修改：%q", got)
	}
}

const pluginStderrRace = `==================
WARNING: DATA RACE
Read at 0x1234 by goroutine 10:
  github.com/hashicorp/yamux.DefaultConfig()
      /go/pkg/mod/github.com/hashicorp/yamux@v0.1.2/mux.go:71 +0x494
  github.com/hashicorp/go-plugin/internal/grpcmux.(*GRPCServerMuxer).acceptSession()
      /go/pkg/mod/github.com/hashicorp/go-plugin@v1.8.0/internal/grpcmux/grpc_server_muxer.go:77 +0x37a
  github.com/hashicorp/go-plugin/internal/grpcmux.NewGRPCServerMuxer.gowrap1()
      /go/pkg/mod/github.com/hashicorp/go-plugin@v1.8.0/internal/grpcmux/grpc_server_muxer.go:59 +0x46

Previous write at 0x1234 by goroutine 9:
  github.com/hashicorp/go-plugin.Serve()
      /go/pkg/mod/github.com/hashicorp/go-plugin@v1.8.0/server.go:493 +0x21fe
  github.com/Mr-zj388/qisheng/sdk/kernel.ServePlugin()
      /src/sdk/kernel/process_server.go:44 +0xbc6

Goroutine 10 (running) created at:
  github.com/hashicorp/go-plugin/internal/grpcmux.NewGRPCServerMuxer()
      /go/pkg/mod/github.com/hashicorp/go-plugin@v1.8.0/internal/grpcmux/grpc_server_muxer.go:59 +0x2a6
  github.com/hashicorp/go-plugin.Serve()
      /go/pkg/mod/github.com/hashicorp/go-plugin@v1.8.0/server.go:393 +0x1024
==================
`

func TestCheckChildRaceLog(t *testing.T) {
	selfRace := strings.Replace(pluginStderrRace, "github.com/hashicorp/go-plugin.Serve()", "github.com/Mr-zj388/qisheng/sdk/kernel.ServePlugin()", 1)
	otherRace := strings.Replace(pluginStderrRace, "server.go:493", "server.go:492", 1)
	otherVersion := strings.ReplaceAll(pluginStderrRace, "go-plugin@v1.8.0", "go-plugin@v1.8.1")
	mainRace := strings.Replace(pluginStderrRace, "by goroutine 9:", "by main goroutine:", 1)
	for _, test := range []struct {
		name, log string
		allowed   bool
	}{
		{name: "已知竞态", log: pluginStderrRace, allowed: true},
		{name: "TestMain 中的已知竞态", log: mainRace, allowed: true},
		{name: "TestMain 中的其他竞态", log: strings.Replace(mainRace, "server.go:493", "server.go:492", 1)},
		{name: "退出时附带匹配的报告计数", log: mainRace + "Found 1 data race(s)\n", allowed: true},
		{name: "退出时报告计数不匹配", log: mainRace + "Found 2 data race(s)\n"},
		{name: "Windows 路径及换行", log: strings.ReplaceAll(strings.ReplaceAll(pluginStderrRace, "/go/pkg/", "C:/go/pkg/"), "\n", "\r\n"), allowed: true},
		{name: "同一写方中的其他竞态", log: otherRace},
		{name: "同一读方与自研代码竞态", log: selfRace},
		{name: "已知与自研竞态混合", log: pluginStderrRace + selfRace},
		{name: "已知与其他上游竞态混合", log: otherRace + pluginStderrRace},
		{name: "升级后须重新复核", log: otherVersion},
		{name: "报告截断", log: strings.TrimSuffix(pluginStderrRace, "==================\n")},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := checkChildRaceLog(test.log); (err == nil) != test.allowed {
				t.Fatalf("放行期望 %t，实际错误 %v", test.allowed, err)
			}
		})
	}
}
