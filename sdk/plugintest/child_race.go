package plugintest

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// CheckChildRaces 为测试启动的子进程收集并检查 race 报告。应在启动子进程前调用，
// 并在测试清理读取日志前等待子进程退出。普通测试无需设置 GORACE。
func CheckChildRaces(t testing.TB) {
	t.Helper()
	if !raceEnabled {
		return
	}
	dir := t.TempDir()
	t.Setenv("GORACE", fmt.Sprintf("log_path=%q", filepath.ToSlash(filepath.Join(dir, "race"))))
	t.Cleanup(func() {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Errorf("读取子进程竞态报告: %v", err)
			return
		}
		for _, file := range files {
			log, err := os.ReadFile(filepath.Join(dir, file.Name()))
			if err != nil {
				t.Errorf("读取子进程竞态报告 %s: %v", file.Name(), err)
				continue
			}
			if err := checkChildRaceLog(string(log)); err != nil {
				t.Errorf("子进程竞态报告 %s: %v", file.Name(), err)
				continue
			}
			t.Logf("报告 %s 仅含已知的 go-plugin/yamux 标准错误竞态", file.Name())
		}
	})
}

func checkChildRaceLog(log string) error {
	parts := strings.Split(strings.ReplaceAll(log, "\r\n", "\n"), "==================")
	if len(parts) < 3 || len(parts)%2 == 0 {
		return fmt.Errorf("竞态报告缺少完整分隔符:\n%s", log)
	}
	for i, part := range parts {
		report := strings.TrimSpace(part)
		if i%2 == 0 && report == "" || i%2 == 1 && isPluginStderrRace(report) {
			continue
		}
		return fmt.Errorf("发现未豁免的竞态报告:\n%s", report)
	}
	return nil
}

var raceAccess = regexp.MustCompile(`^(?:Previous )?([Rr]ead|[Ww]rite) at (0x[0-9a-fA-F]+) by goroutine ([0-9]+):$`)

const muxerFile = "/github.com/hashicorp/go-plugin@v1.8.0/internal/grpcmux/grpc_server_muxer.go:"
const pluginFile = "/github.com/hashicorp/go-plugin@v1.8.0/server.go:"

func isPluginStderrRace(report string) bool {
	body, ok := strings.CutPrefix(report, "WARNING: DATA RACE\n")
	if !ok || strings.Contains(body, "WARNING: DATA RACE") {
		return false
	}
	stacks := strings.Split(body, "\n\n")
	if len(stacks) < 3 {
		return false
	}
	first, second := strings.Split(stacks[0], "\n"), strings.Split(stacks[1], "\n")
	read, write := raceAccess.FindStringSubmatch(first[0]), raceAccess.FindStringSubmatch(second[0])
	if read == nil || write == nil || read[2] != write[2] || read[3] == write[3] {
		return false
	}
	if strings.EqualFold(read[1], "write") {
		read, write = write, read
		first, second = second, first
	}
	if !strings.EqualFold(read[1], "read") || !strings.EqualFold(write[1], "write") || len(first) != 7 ||
		!matchRaceFrame(first[1:], "github.com/hashicorp/yamux.DefaultConfig()", "/github.com/hashicorp/yamux@v0.1.2/mux.go:71") ||
		!matchRaceFrame(first[3:], "github.com/hashicorp/go-plugin/internal/grpcmux.(*GRPCServerMuxer).acceptSession()", muxerFile+"77") ||
		!matchRaceFrame(first[5:], "github.com/hashicorp/go-plugin/internal/grpcmux.NewGRPCServerMuxer.gowrap1()", muxerFile+"59") ||
		!matchRaceFrame(second[1:], "github.com/hashicorp/go-plugin.Serve()", pluginFile+"493") {
		return false
	}
	for _, stack := range stacks[2:] {
		lines := strings.Split(stack, "\n")
		if lines[0] == "Goroutine "+read[3]+" (running) created at:" || lines[0] == "Goroutine "+read[3]+" (finished) created at:" {
			return len(lines) >= 5 &&
				matchRaceFrame(lines[1:], "github.com/hashicorp/go-plugin/internal/grpcmux.NewGRPCServerMuxer()", muxerFile+"59") &&
				matchRaceFrame(lines[3:], "github.com/hashicorp/go-plugin.Serve()", pluginFile+"393")
		}
	}
	return false
}

func matchRaceFrame(lines []string, function, location string) bool {
	if len(lines) < 2 || strings.TrimSpace(lines[0]) != function {
		return false
	}
	path, _, _ := strings.Cut(strings.TrimSpace(lines[1]), " +0x")
	return strings.HasSuffix("/"+strings.ReplaceAll(path, "\\", "/"), location)
}
