//go:build windows

package proto_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
	"tmp-m2-proto/v2proxy"
)

func startPluginWithJobRunner(t *testing.T, bin, pluginID string, storageTarget *v2proxy.InprocTarget) (*plugin.Client, *v2proxy.ClientBundle, *v2proxy.JobRunner) {
	t.Helper()
	var jr *v2proxy.JobRunner
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig: v2proxy.Handshake,
		Plugins: map[string]plugin.Plugin{
			v2proxy.PluginName: &v2proxy.GRPCPlugin{},
		},
		RunnerFunc: func(l hclog.Logger, specCmd *exec.Cmd, _ string) (runner.Runner, error) {
			r, err := v2proxy.NewJobRunner(l, bin, nil, []string{"PLUGIN_ID=" + pluginID}, specCmd)
			if err != nil {
				return nil, err
			}
			jr = r
			return r, nil
		},
		AllowedProtocols:    []plugin.Protocol{plugin.ProtocolGRPC},
		AutoMTLS:            true,
		GRPCBrokerMultiplex: true,
		Logger:              shared.NewSlogHCLogger(logger, "jr-"+pluginID),
	})

	rpcClient, err := client.Client()
	if err != nil {
		client.Kill()
		t.Fatalf("[%s] client.Client(): %v", pluginID, err)
	}
	raw, err := rpcClient.Dispense(v2proxy.PluginName)
	if err != nil {
		client.Kill()
		t.Fatalf("[%s] Dispense: %v", pluginID, err)
	}
	bundle := raw.(*v2proxy.ClientBundle)

	go bundle.Broker.AcceptAndServe(1, func(opts []grpc.ServerOption) *grpc.Server {
		opts = append(opts,
			grpc.ForceServerCodecV2(v2proxy.RawOrProtoCodec{}),
			grpc.UnknownServiceHandler(func(_ any, stream grpc.ServerStream) error {
				fullMethod, _ := grpc.MethodFromServerStream(stream)
				return v2proxy.ProxyStream(stream, fullMethod, nil, storageTarget, nil)
			}),
		)
		return grpc.NewServer(opts...)
	})
	t.Cleanup(func() { client.Kill() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := bundle.Runtime.Start(ctx, wrapperspb.String("1")); err != nil {
		t.Fatalf("[%s] Runtime.Start: %v", pluginID, err)
	}
	return client, bundle, jr
}

func TestV2_JobRunner_PerPluginIsolation_And_ParentTaskkill(t *testing.T) {
	bin := buildProxyPluginBin(t)

	t.Run("TerminateJobObject_IsolatesSinglePluginTree", func(t *testing.T) {
		storageCh := &inprocgrpc.Channel{}
		storageCh.WithCloner(v2proxy.RawOrProtoCloner{})
		storageTarget := v2proxy.NewInprocTarget(storageCh)
		storageTarget.RegisterService(&v2proxy.StorageServiceDesc, hostStorageImpl{})

		t0 := time.Now()
		clientA, bundleA, runnerA := startPluginWithJobRunner(t, bin, "isoa", storageTarget)
		_, bundleB, _ := startPluginWithJobRunner(t, bin, "isob", storageTarget)
		t.Logf("Started 2 plugins via RunnerFunc+CREATE_SUSPENDED+NtResumeProcess in %v", time.Since(t0))

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		bizA := v2proxy.NewPluginBizClient(bundleA.Conn, "qisheng.isoa.v1.BizService")
		bizB := v2proxy.NewPluginBizClient(bundleB.Conn, "qisheng.isob.v1.BizService")

		// 让插件 A 启动长期存活的孙进程
		resp, err := bizA.CallUnary(ctx, wrapperspb.String("spawn_grandchild"))
		if err != nil {
			t.Fatalf("isoa spawn_grandchild: %v", err)
		}
		var pids map[string]int
		_ = json.Unmarshal([]byte(resp.GetValue()), &pids)
		pluginAPID := uint32(pids["plugin_pid"])
		grandchildAPID := uint32(pids["grandchild_pid"])
		if !shared.IsProcessAlive(pluginAPID) || !shared.IsProcessAlive(grandchildAPID) {
			t.Fatalf("expected pluginA (%d) & grandchildA (%d) alive", pluginAPID, grandchildAPID)
		}

		// 单独 TerminateJobObject 强杀插件 A 的 Job
		killStart := time.Now()
		if err := runnerA.TerminateJob(); err != nil {
			t.Fatalf("TerminateJob(isoa): %v", err)
		}

		deadline := time.Now().Add(3 * time.Second)
		for (shared.IsProcessAlive(pluginAPID) || shared.IsProcessAlive(grandchildAPID) || !clientA.Exited()) && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		killDur := time.Since(killStart)
		t.Logf("TerminateJob(isoa) completed in %v: pluginAAlive=%v, grandchildAAlive=%v, clientA.Exited()=%v",
			killDur, shared.IsProcessAlive(pluginAPID), shared.IsProcessAlive(grandchildAPID), clientA.Exited())

		if shared.IsProcessAlive(pluginAPID) || shared.IsProcessAlive(grandchildAPID) {
			t.Fatalf("isoa tree not terminated: pluginA=%v grandchildA=%v",
				shared.IsProcessAlive(pluginAPID), shared.IsProcessAlive(grandchildAPID))
		}

		// 验证独立插件 B 完全不受影响，仍可正常提供 RPC
		echoB, err := bizB.CallUnary(ctx, wrapperspb.String("echo"))
		if err != nil {
			t.Fatalf("isob should remain healthy after isoa TerminateJob, got err: %v", err)
		}
		t.Logf("Independent plugin isob unaffected after isoa TerminateJob: %s", echoB.GetValue())
	})

	t.Run("ParentTaskkill_KillsPluginAndGrandchildZeroOrphans", func(t *testing.T) {
		parentBin := filepath.Join(t.TempDir(), "jobparent.exe")
		buildCmd := exec.Command("go", "build", "-o", parentBin, "./cmd/jobparent")
		buildCmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("build jobparent: %v\n%s", err, string(out))
		}

		cmd := exec.Command(parentBin, "-plugin="+bin)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		var stderr lockedBuffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatalf("start jobparent: %v", err)
		}

		lineCh := make(chan string, 1)
		errCh := make(chan error, 1)
		go func() {
			sc := bufio.NewScanner(stdout)
			if sc.Scan() {
				lineCh <- sc.Text()
			} else {
				errCh <- fmt.Errorf("jobparent exited early; stderr=%s", stderr.String())
			}
		}()

		var line string
		select {
		case line = <-lineCh:
		case err := <-errCh:
			_ = cmd.Wait()
			t.Fatal(err)
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("timeout waiting for jobparent; stderr=%s", stderr.String())
		}

		var pids map[string]int
		_ = json.Unmarshal([]byte(line), &pids)
		parentPID := uint32(pids["parent_pid"])
		pluginPID := uint32(pids["plugin_pid"])
		grandchildPID := uint32(pids["grandchild_pid"])
		t.Logf("jobparent started: parent=%d, plugin=%d, grandchild=%d", parentPID, pluginPID, grandchildPID)

		if !shared.IsProcessAlive(parentPID) || !shared.IsProcessAlive(pluginPID) || !shared.IsProcessAlive(grandchildPID) {
			t.Fatalf("expected all 3 processes alive before kill")
		}

		t0 := time.Now()
		if out, err := exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", parentPID)).CombinedOutput(); err != nil {
			t.Fatalf("taskkill jobparent: %v (%s)", err, string(out))
		}
		_ = cmd.Wait()

		deadline := time.Now().Add(3 * time.Second)
		for (shared.IsProcessAlive(pluginPID) || shared.IsProcessAlive(grandchildPID)) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		elapsed := time.Since(t0)
		pluginAlive := shared.IsProcessAlive(pluginPID)
		grandchildAlive := shared.IsProcessAlive(grandchildPID)
		t.Logf("After taskkill jobparent (%v): pluginAlive=%v, grandchildAlive=%v", elapsed, pluginAlive, grandchildAlive)

		if pluginAlive || grandchildAlive {
			if pluginAlive {
				_ = exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", pluginPID)).Run()
			}
			if grandchildAlive {
				_ = exec.Command("taskkill", "/F", "/PID", fmt.Sprintf("%d", grandchildPID)).Run()
			}
			t.Fatalf("ORPHAN detected: pluginAlive=%v grandchildAlive=%v", pluginAlive, grandchildAlive)
		}
	})
}
