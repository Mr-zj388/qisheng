//go:build windows

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"time"

	"github.com/hashicorp/go-plugin"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
)

func main() {
	pluginBin := flag.String("plugin", "", "path to plugin binary")
	mode := flag.String("job-mode", "assign-child", "assign-child or assign-self")
	flag.Parse()

	job, err := shared.CreateKillOnCloseJob()
	if err != nil {
		fmt.Fprintf(os.Stderr, "CreateKillOnCloseJob failed: %v\n", err)
		os.Exit(2)
	}
	// Intentionally keep job handle open for the lifetime of this parent process.
	// When parent is killed via taskkill /F, Windows closes all handles -> Job closes -> kills all processes in Job.

	if *mode == "assign-self" {
		if err := shared.AssignCurrentProcessToJob(job); err != nil {
			fmt.Fprintf(os.Stderr, "AssignCurrentProcessToJob failed: %v\n", err)
			os.Exit(3)
		}
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig: shared.Handshake,
		Plugins: map[string]plugin.Plugin{
			shared.PluginName: &shared.GRPCPlugin{},
		},
		Cmd:                 exec.Command(*pluginBin),
		AllowedProtocols:    []plugin.Protocol{plugin.ProtocolGRPC},
		AutoMTLS:            true,
		GRPCBrokerMultiplex: true,
		Logger:              shared.NewSlogHCLogger(logger, "parent"),
	})

	rpcClient, err := client.Client()
	if err != nil {
		fmt.Fprintf(os.Stderr, "client.Client failed: %v\n", err)
		os.Exit(4)
	}

	pluginPID := client.ReattachConfig().Pid
	if *mode == "assign-child" {
		if err := shared.AssignPIDToJob(job, uint32(pluginPID)); err != nil {
			fmt.Fprintf(os.Stderr, "AssignPIDToJob failed: %v\n", err)
			os.Exit(5)
		}
	}

	raw, err := rpcClient.Dispense(shared.PluginName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Dispense failed: %v\n", err)
		os.Exit(6)
	}
	bundle := raw.(*shared.ClientBundle)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := bundle.Client.SpawnGrandchild(ctx, wrapperspb.String("go"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "SpawnGrandchild failed: %v\n", err)
		os.Exit(7)
	}

	var pids map[string]int
	_ = json.Unmarshal([]byte(resp.GetValue()), &pids)
	pids["parent_pid"] = os.Getpid()
	pids["reattach_pid"] = pluginPID

	out, _ := json.Marshal(pids)
	fmt.Println(string(out))

	// Wait forever until externally killed by taskkill /F
	time.Sleep(10 * time.Minute)
}
