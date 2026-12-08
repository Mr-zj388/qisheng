package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/shared"
)

type pluginServer struct {
	broker  *plugin.GRPCBroker
	logger  hclog.Logger
	mu      sync.Mutex
	conns   []*grpc.ClientConn
	clients []shared.HostCallbackClient
}

func (s *pluginServer) SetupBrokers(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	cfg, err := shared.DecodeBrokerConfig(req.GetValue())
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
	s.clients = nil
	for _, id := range cfg.BrokerIDs {
		conn, err := s.broker.Dial(id)
		if err != nil {
			return nil, fmt.Errorf("broker.Dial(%d): %w", id, err)
		}
		s.conns = append(s.conns, conn)
		s.clients = append(s.clients, shared.NewHostCallbackClient(conn))
	}
	s.logger.Info("brokers connected", "count", len(s.clients))
	return wrapperspb.String(fmt.Sprintf("dialed:%d", len(s.clients))), nil
}

func (s *pluginServer) UnaryCall(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	// Emit structured hclog + raw stderr + raw stdout to verify log capture behavior
	s.logger.Info("plugin handling unary", "payload", req.GetValue())
	fmt.Fprintln(os.Stderr, "RAW_STDERR_LINE:"+req.GetValue())
	// Note: writing to stdout after handshake is captured by SyncStdout or logged as unexpected
	fmt.Fprintln(os.Stdout, "RAW_STDOUT_LINE:"+req.GetValue())

	s.mu.Lock()
	clients := append([]shared.HostCallbackClient(nil), s.clients...)
	s.mu.Unlock()

	// Forward incoming qisheng-identity-* metadata to outgoing Broker callbacks
	outMD := metadata.MD{}
	if inMD, ok := metadata.FromIncomingContext(ctx); ok {
		for k, vals := range inMD {
			outMD[k] = append([]string(nil), vals...)
		}
	}
	cbCtx := metadata.NewOutgoingContext(ctx, outMD)

	results := make(map[string]any)
	results["pid"] = os.Getpid()
	results["echo"] = req.GetValue()

	// Call every broker channel (unary + bidi)
	for i, cl := range clients {
		resp, err := cl.EchoMetadata(cbCtx, wrapperspb.String(fmt.Sprintf("cb-%d:%s", i, req.GetValue())))
		if err != nil {
			return nil, fmt.Errorf("broker[%d] EchoMetadata: %w", i, err)
		}
		results[fmt.Sprintf("cb_unary_%d", i)] = resp.GetValue()

		// Also test bidi stream with client half-close on callback channel
		stream, err := cl.BidiCallback(cbCtx)
		if err != nil {
			return nil, fmt.Errorf("broker[%d] BidiCallback: %w", i, err)
		}
		if err := stream.Send(wrapperspb.Bytes([]byte("cb-req-1"))); err != nil {
			return nil, err
		}
		if err := stream.Send(wrapperspb.Bytes([]byte("cb-req-2"))); err != nil {
			return nil, err
		}
		if err := stream.CloseSend(); err != nil {
			return nil, err
		}
		var chunks []string
		for {
			msg, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("broker[%d] BidiCallback recv: %w", i, err)
			}
			chunks = append(chunks, string(msg.GetValue()))
		}
		results[fmt.Sprintf("cb_bidi_%d", i)] = chunks
	}

	b, _ := json.Marshal(results)
	return wrapperspb.String(string(b)), nil
}

func (s *pluginServer) BidiTunnel(stream grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error {
	return shared.DrainBidiAndReply(stream, "plugin-tunnel")
}

func (s *pluginServer) Crash(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	mode := req.GetValue()
	if mode == "exit1" {
		go func() {
			time.Sleep(20 * time.Millisecond)
			os.Exit(1)
		}()
		// Hold RPC open so caller sees transport failure on crash
		<-ctx.Done()
		return nil, ctx.Err()
	}
	// Hold open for external taskkill test
	<-ctx.Done()
	return nil, ctx.Err()
}

func (s *pluginServer) SpawnGrandchild(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "-mode=grandchild")
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	resp := map[string]int{
		"plugin_pid":     os.Getpid(),
		"grandchild_pid": cmd.Process.Pid,
	}
	b, _ := json.Marshal(resp)
	return wrapperspb.String(string(b)), nil
}

func main() {
	mode := flag.String("mode", "plugin", "run mode: plugin or grandchild")
	flag.Parse()

	if *mode == "grandchild" {
		// Sleep indefinitely until killed by Job Object
		time.Sleep(10 * time.Minute)
		return
	}

	logger := hclog.New(&hclog.LoggerOptions{
		Name:       "m2plugin",
		Level:      hclog.Debug,
		JSONFormat: true,
		Output:     os.Stderr,
	})

	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: shared.Handshake,
		Plugins: map[string]plugin.Plugin{
			shared.PluginName: &shared.GRPCPlugin{
				ServerFactory: func(broker *plugin.GRPCBroker) shared.PluginSvcServer {
					return &pluginServer{broker: broker, logger: logger}
				},
			},
		},
		GRPCServer: plugin.DefaultGRPCServer,
		Logger:     logger,
	})
}
