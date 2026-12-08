package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"tmp-m2-proto/v2proxy"
)

type runtimeServer struct {
	pluginID    string
	serviceName string
	broker      *plugin.GRPCBroker
	localTarget *v2proxy.InprocTarget
	logger      hclog.Logger

	mu          sync.Mutex
	closing     bool
	activeRPCs  sync.WaitGroup
	instanceCtx context.Context
	cancelInst  context.CancelFunc
	brokerConn  *grpc.ClientConn
	storagePath string
}

func (r *runtimeServer) newLocalChannel() *inprocgrpc.Channel {
	ch := &inprocgrpc.Channel{}
	ch.WithCloner(v2proxy.RawOrProtoCloner{})
	ch.WithServerUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		r.mu.Lock()
		if r.closing {
			r.mu.Unlock()
			return nil, status.Error(codes.Canceled, "plugin is stopping")
		}
		r.activeRPCs.Add(1)
		r.mu.Unlock()
		defer r.activeRPCs.Done()
		return handler(ctx, req)
	})
	ch.WithServerStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		r.mu.Lock()
		if r.closing {
			r.mu.Unlock()
			return status.Error(codes.Canceled, "plugin is stopping")
		}
		r.activeRPCs.Add(1)
		r.mu.Unlock()
		defer r.activeRPCs.Done()
		return handler(srv, ss)
	})
	return ch
}

func (r *runtimeServer) Start(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	// 1. Dial 唯一的 Broker 回调通道（ID=1）
	conn, err := r.broker.Dial(1)
	if err != nil {
		return nil, fmt.Errorf("broker.Dial(1): %w", err)
	}
	r.mu.Lock()
	r.brokerConn = conn
	r.instanceCtx, r.cancelInst = context.WithCancel(context.Background())
	r.closing = false
	r.mu.Unlock()

	// 2. 验证在 Start 期间即可经 Broker 回调调用宿主侧模拟 storage 服务
	stClient := v2proxy.NewStorageClient(conn)
	stResp, err := stClient.GetPaths(ctx, wrapperspb.String(r.pluginID))
	if err != nil {
		return nil, fmt.Errorf("Start -> StorageService.GetPaths: %w", err)
	}
	r.mu.Lock()
	r.storagePath = stResp.GetValue()
	r.mu.Unlock()

	// 3. 在 Serve() 之后动态注册业务服务到本地 InprocTarget（不碰 grpc.Server）
	desc := v2proxy.NewPluginBizServiceDesc(r.serviceName)
	r.localTarget.RegisterService(&desc, &bizServer{rt: r})

	r.logger.Info("plugin started dynamically", "plugin_id", r.pluginID, "storage", r.storagePath, "service", r.serviceName)
	return wrapperspb.String(r.storagePath), nil
}

func (r *runtimeServer) Stop(ctx context.Context, _ *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	r.mu.Lock()
	r.closing = true
	cancel := r.cancelInst
	conn := r.brokerConn
	r.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	// 等待在途业务 RPC 排空
	done := make(chan struct{})
	go func() {
		r.activeRPCs.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if conn != nil {
		_ = conn.Close()
	}
	return wrapperspb.String("stopped-cleanly"), nil
}

type bizServer struct {
	rt *runtimeServer
}

func forwardIncomingMetadata(ctx context.Context) context.Context {
	inMD, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return ctx
	}
	outMD := metadata.MD{}
	for _, k := range []string{
		"qisheng-identity-requester-handle",
		"qisheng-request-id",
	} {
		if vals := inMD.Get(k); len(vals) > 0 {
			outMD.Set(k, vals...)
		}
	}
	return metadata.NewOutgoingContext(ctx, outMD)
}

func inspectMD(ctx context.Context) map[string]any {
	md, _ := metadata.FromIncomingContext(ctx)
	reqBinHex := ""
	if vals := md.Get("qisheng-identity-requester-bin"); len(vals) > 0 {
		reqBinHex = hex.EncodeToString([]byte(vals[0]))
	}
	return map[string]any{
		"caller_id":   md.Get("qisheng-identity-caller-id"),
		"handle":      md.Get("qisheng-identity-requester-handle"),
		"req_bin_hex": reqBinHex,
		"request_id":  md.Get("qisheng-request-id"),
	}
}

func (b *bizServer) CallUnary(ctx context.Context, req *wrapperspb.StringValue) (*wrapperspb.StringValue, error) {
	cmd := req.GetValue()
	switch cmd {
	case "echo":
		res := map[string]any{
			"plugin_id":    b.rt.pluginID,
			"storage_path": b.rt.storagePath,
			"md":           inspectMD(ctx),
		}
		raw, _ := json.Marshal(res)
		return wrapperspb.String(string(raw)), nil

	case "err_detail":
		st := status.New(codes.InvalidArgument, "业务校验失败")
		st, err := st.WithDetails(&errdetails.ErrorInfo{
			Reason:   "TEST_ERR",
			Domain:   "qisheng.test",
			Metadata: map[string]string{"http_status": "422", "from": b.rt.pluginID},
		})
		if err != nil {
			return nil, err
		}
		return nil, st.Err()

	case "slow_inflight":
		// 模拟耗时在途 RPC，验证 Stop 会等待排空
		time.Sleep(180 * time.Millisecond)
		return wrapperspb.String("slow-finished:" + b.rt.pluginID), nil

	case "call_inproc_b", "call_remote_c":
		targetSvc := "qisheng.pluginb.v1.BizService"
		if cmd == "call_remote_c" {
			targetSvc = "qisheng.pluginc.v1.BizService"
		}
		outCtx := forwardIncomingMetadata(ctx)
		client := v2proxy.NewPluginBizClient(b.rt.brokerConn, targetSvc)

		// 1) Unary echo
		uResp, err := client.CallUnary(outCtx, wrapperspb.String("echo"))
		if err != nil {
			return nil, fmt.Errorf("%s unary echo: %w", targetSvc, err)
		}
		// 2) Bidi tunnel with client half-close
		st, err := client.ServeTunnel(outCtx)
		if err != nil {
			return nil, fmt.Errorf("%s bidi open: %w", targetSvc, err)
		}
		for i := 0; i < 3; i++ {
			if err := st.Send(wrapperspb.Bytes([]byte(fmt.Sprintf("frame-%d", i)))); err != nil {
				return nil, fmt.Errorf("%s bidi send: %w", targetSvc, err)
			}
		}
		if err := st.CloseSend(); err != nil {
			return nil, fmt.Errorf("%s bidi CloseSend: %w", targetSvc, err)
		}
		var chunks []string
		for {
			m, err := st.Recv()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("%s bidi recv: %w", targetSvc, err)
			}
			chunks = append(chunks, string(m.GetValue()))
		}
		// 3) ErrorInfo propagation check
		_, errDetail := client.CallUnary(outCtx, wrapperspb.String("err_detail"))
		stErr, _ := status.FromError(errDetail)
		var reason, httpStatus, from string
		for _, d := range stErr.Details() {
			if ei, ok := d.(*errdetails.ErrorInfo); ok {
				reason = ei.GetReason()
				httpStatus = ei.GetMetadata()["http_status"]
				from = ei.GetMetadata()["from"]
			}
		}

		res := map[string]any{
			"via":         b.rt.pluginID,
			"target_svc":  targetSvc,
			"unary_echo":  json.RawMessage(uResp.GetValue()),
			"bidi_chunks": chunks,
			"err_code":    stErr.Code().String(),
			"err_reason":  reason,
			"err_http":    httpStatus,
			"err_from":    from,
		}
		raw, _ := json.Marshal(res)
		return wrapperspb.String(string(raw)), nil

	case "spawn_grandchild":
		exe, err := os.Executable()
		if err != nil {
			return nil, err
		}
		c := exec.Command(exe, "-mode=grandchild")
		if err := c.Start(); err != nil {
			return nil, err
		}
		raw, _ := json.Marshal(map[string]int{
			"plugin_pid":     os.Getpid(),
			"grandchild_pid": c.Process.Pid,
		})
		return wrapperspb.String(string(raw)), nil

	default:
		return nil, status.Errorf(codes.InvalidArgument, "unknown cmd: %s", cmd)
	}
}

func (b *bizServer) ServeTunnel(stream grpc.BidiStreamingServer[wrapperspb.BytesValue, wrapperspb.BytesValue]) error {
	var count int
	for {
		_, err := stream.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		count++
	}
	for i := 0; i < 2; i++ {
		msg := fmt.Sprintf("tunnel:%s:chunk=%d:reqCount=%d", b.rt.pluginID, i, count)
		if err := stream.Send(wrapperspb.Bytes([]byte(msg))); err != nil {
			return err
		}
	}
	return nil
}

func main() {
	mode := flag.String("mode", "plugin", "plugin or grandchild")
	flag.Parse()

	if *mode == "grandchild" {
		time.Sleep(10 * time.Minute)
		return
	}

	pluginID := os.Getenv("PLUGIN_ID")
	if pluginID == "" {
		pluginID = "plugina"
	}
	svcName := fmt.Sprintf("qisheng.%s.v1.BizService", pluginID)

	logger := hclog.New(&hclog.LoggerOptions{
		Name:       pluginID,
		Level:      hclog.Debug,
		JSONFormat: true,
		Output:     os.Stderr,
	})

	rt := &runtimeServer{
		pluginID:    pluginID,
		serviceName: svcName,
		logger:      logger,
	}
	rt.localTarget = v2proxy.NewInprocTarget(rt.newLocalChannel())
	dispatcher := v2proxy.NewLocalServiceDispatcher(rt.localTarget)

	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: v2proxy.Handshake,
		Plugins: map[string]plugin.Plugin{
			v2proxy.PluginName: &v2proxy.GRPCPlugin{
				RegisterRuntime: func(broker *plugin.GRPCBroker, s *grpc.Server) {
					rt.broker = broker
					s.RegisterService(&v2proxy.PluginRuntimeServiceDesc, rt)
				},
			},
		},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			opts = append(opts,
				grpc.ForceServerCodecV2(v2proxy.RawOrProtoCodec{}),
				grpc.UnknownServiceHandler(dispatcher.UnknownServiceHandler()),
			)
			return grpc.NewServer(opts...)
		},
		Logger: logger,
	})
}
