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

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
	"tmp-m2-proto/v2proxy"
)

type stubStorage struct{}

func (stubStorage) GetPaths(_ context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	return wrapperspb.String("/stub/" + req.GetValue()), nil
}

func main() {
	pluginBin := flag.String("plugin", "", "path to proxyplugin.exe")
	flag.Parse()

	storageCh := &inprocgrpc.Channel{}
	storageCh.WithCloner(v2proxy.RawOrProtoCloner{})
	storageTarget := v2proxy.NewInprocTarget(storageCh)
	storageTarget.RegisterService(&v2proxy.StorageServiceDesc, stubStorage{})

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	client := plugin.NewClient(&plugin.ClientConfig{
		HandshakeConfig: v2proxy.Handshake,
		Plugins: map[string]plugin.Plugin{
			v2proxy.PluginName: &v2proxy.GRPCPlugin{},
		},
		RunnerFunc: func(l hclog.Logger, specCmd *exec.Cmd, _ string) (runner.Runner, error) {
			return v2proxy.NewJobRunner(l, *pluginBin, nil, []string{"PLUGIN_ID=jobplug"}, specCmd)
		},
		AllowedProtocols:    []plugin.Protocol{plugin.ProtocolGRPC},
		AutoMTLS:            true,
		GRPCBrokerMultiplex: true,
		Logger:              shared.NewSlogHCLogger(logger, "jobparent"),
	})

	rpcClient, err := client.Client()
	if err != nil {
		fmt.Fprintf(os.Stderr, "client.Client: %v\n", err)
		os.Exit(2)
	}
	raw, err := rpcClient.Dispense(v2proxy.PluginName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Dispense: %v\n", err)
		os.Exit(3)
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

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := bundle.Runtime.Start(ctx, wrapperspb.String("1")); err != nil {
		fmt.Fprintf(os.Stderr, "Runtime.Start: %v\n", err)
		os.Exit(4)
	}

	biz := v2proxy.NewPluginBizClient(bundle.Conn, "qisheng.jobplug.v1.BizService")
	resp, err := biz.CallUnary(ctx, wrapperspb.String("spawn_grandchild"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "spawn_grandchild: %v\n", err)
		os.Exit(5)
	}

	var pids map[string]int
	_ = json.Unmarshal([]byte(resp.GetValue()), &pids)
	pids["parent_pid"] = os.Getpid()
	out, _ := json.Marshal(pids)
	fmt.Println(string(out))

	// 阻塞等待外部 taskkill /F /PID 强杀
	time.Sleep(10 * time.Minute)
}
