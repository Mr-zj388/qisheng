//go:build windows

package proto_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
)

func TestLoggingWithoutSyncStreams(t *testing.T) {
	bin := buildPluginBin(t)
	slogBuf := &lockedBuffer{}
	_, bundle, _ := startPluginClient(t, bin, slogBuf, nil, nil)

	_, err := bundle.Client.UnaryCall(t.Context(), wrapperspb.String("no-sync"))
	if err != nil {
		t.Fatalf("UnaryCall: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	s := slogBuf.String()
	t.Logf("Without SyncStdout/SyncStderr: hclogInSlog=%v, rawStderrInSlog=%v, rawStdoutInSlog=%v",
		strings.Contains(s, "plugin handling unary"),
		strings.Contains(s, "RAW_STDERR_LINE:no-sync"),
		strings.Contains(s, "RAW_STDOUT_LINE:no-sync"),
	)
}

func TestWindowsJobObject_KillOnJobClose(t *testing.T) {
	pluginBin := buildPluginBin(t)
	parentBin := filepath.Join(t.TempDir(), "parent.exe")
	buildCmd := exec.Command("go", "build", "-o", parentBin, "./cmd/parent")
	buildCmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build parent: %v\n%s", err, string(out))
	}

	for _, mode := range []string{"assign-child", "assign-self"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(parentBin, "-plugin="+pluginBin, "-job-mode="+mode)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			var stderr lockedBuffer
			cmd.Stderr = &stderr
			if err := cmd.Start(); err != nil {
				t.Fatalf("start parent: %v", err)
			}

			lineCh := make(chan string, 1)
			errCh := make(chan error, 1)
			go func() {
				scanner := bufio.NewScanner(stdout)
				if scanner.Scan() {
					lineCh <- scanner.Text()
				} else {
					errCh <- fmt.Errorf("parent exited before output; stderr=%s", stderr.String())
				}
			}()

			var line string
			select {
			case line = <-lineCh:
			case err := <-errCh:
				_ = cmd.Wait()
				t.Fatalf("[%s] %v", mode, err)
			case <-time.After(15 * time.Second):
				_ = cmd.Process.Kill()
				t.Fatalf("[%s] timeout waiting for parent output; stderr=%s", mode, stderr.String())
			}

			var pids map[string]int
			if err := json.Unmarshal([]byte(line), &pids); err != nil {
				_ = cmd.Process.Kill()
				t.Fatalf("unmarshal pids %q: %v", line, err)
			}
			parentPID := uint32(pids["parent_pid"])
			pluginPID := uint32(pids["plugin_pid"])
			grandchildPID := uint32(pids["grandchild_pid"])
			t.Logf("[%s] started: parent=%d, plugin=%d (reattach=%d), grandchild=%d",
				mode, parentPID, pluginPID, pids["reattach_pid"], grandchildPID)

			if !shared.IsProcessAlive(parentPID) || !shared.IsProcessAlive(pluginPID) || !shared.IsProcessAlive(grandchildPID) {
				t.Fatalf("[%s] expected all 3 processes alive before kill", mode)
			}

			// Hard-kill parent via taskkill /F /PID
			t0 := time.Now()
			out, err := exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", parentPID)).CombinedOutput()
			if err != nil {
				t.Fatalf("[%s] taskkill parent failed: %v (%s)", mode, err, string(out))
			}
			_ = cmd.Wait()

			// Wait up to 3s for plugin and grandchild to exit
			deadline := time.Now().Add(3 * time.Second)
			for (shared.IsProcessAlive(pluginPID) || shared.IsProcessAlive(grandchildPID)) && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			elapsed := time.Since(t0)
			pluginAlive := shared.IsProcessAlive(pluginPID)
			grandchildAlive := shared.IsProcessAlive(grandchildPID)
			t.Logf("[%s] after taskkill parent (%v): pluginAlive=%v, grandchildAlive=%v",
				mode, elapsed, pluginAlive, grandchildAlive)

			if pluginAlive {
				_ = exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", pluginPID)).Run()
				t.Errorf("[%s] ORPHAN: plugin pid %d still alive!", mode, pluginPID)
			}
			if grandchildAlive {
				_ = exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", grandchildPID)).Run()
				t.Errorf("[%s] ORPHAN: grandchild pid %d still alive!", mode, grandchildPID)
			}
		})
	}
}
