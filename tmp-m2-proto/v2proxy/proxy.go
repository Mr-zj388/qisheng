package v2proxy

import (
	"context"
	"io"
	"sync"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// InprocTarget 封装 inprocgrpc.Channel 及其已注册方法的 Unary/Stream 索引。
// 关键发现：inprocgrpc.Channel.NewStream 仅查找 Streams 表，对 Unary 方法会返回 Unimplemented；
// 因此代理到 inprocgrpc 时必须按方法类型路由到 Invoke（Unary）或 NewStream（Stream）。
type InprocTarget struct {
	Channel *inprocgrpc.Channel
	mu      sync.RWMutex
	unary   map[string]bool
}

func NewInprocTarget(ch *inprocgrpc.Channel) *InprocTarget {
	return &InprocTarget{
		Channel: ch,
		unary:   make(map[string]bool),
	}
}

func (t *InprocTarget) RegisterService(desc *grpc.ServiceDesc, impl any) {
	t.Channel.RegisterService(desc, impl)
	t.mu.Lock()
	for _, m := range desc.Methods {
		t.unary["/"+desc.ServiceName+"/"+m.MethodName] = true
	}
	t.mu.Unlock()
}

func (t *InprocTarget) IsUnary(fullMethod string) bool {
	t.mu.RLock()
	ok := t.unary[fullMethod]
	t.mu.RUnlock()
	return ok
}

// ProxyStream 将 serverStream 上的任意 RPC（Unary / ServerStream / ClientStream / BidiStream）
// 透明代理到目标：
// - inproc != nil 时转发至进程内 InprocTarget（Unary 走 Invoke，Stream 走 NewStream，由 RawOrProtoCloner 编解码）；
// - inproc == nil 时转发至远端 *grpc.ClientConn（统一走 NewStream + grpc.ForceCodecV2(RawOrProtoCodec{}) 零反序列化）。
func ProxyStream(
	serverStream grpc.ServerStream,
	fullMethod string,
	remote grpc.ClientConnInterface,
	inproc *InprocTarget,
	rewriteMD func(ctx context.Context, inMD metadata.MD) (metadata.MD, func()),
) error {
	ctx := serverStream.Context()
	inMD, _ := metadata.FromIncomingContext(ctx)
	outMD := inMD.Copy()
	var cleanup func()
	if rewriteMD != nil {
		outMD, cleanup = rewriteMD(ctx, inMD)
		if cleanup != nil {
			defer cleanup()
		}
	}

	outCtx, cancel := context.WithCancel(metadata.NewOutgoingContext(ctx, outMD))
	defer cancel()

	// 分支 1：目标为进程内 inprocgrpc 且是 Unary 方法 -> 必须调用 Invoke
	if inproc != nil && inproc.IsUnary(fullMethod) {
		reqFrame := &RawFrame{}
		if err := serverStream.RecvMsg(reqFrame); err != nil {
			return err
		}
		respFrame := &RawFrame{}
		var hdr, tr metadata.MD
		err := inproc.Channel.Invoke(outCtx, fullMethod, reqFrame, respFrame, grpc.Header(&hdr), grpc.Trailer(&tr))
		if len(hdr) > 0 {
			_ = serverStream.SendHeader(hdr)
		}
		if len(tr) > 0 {
			serverStream.SetTrailer(tr)
		}
		if err != nil {
			return err
		}
		return serverStream.SendMsg(respFrame)
	}

	// 分支 2：远端 gRPC（Unary & Stream 统一）或进程内 Stream -> 走 NewStream 双向帧转发
	var target grpc.ClientConnInterface
	var callOpts []grpc.CallOption
	if inproc != nil {
		target = inproc.Channel
	} else {
		target = remote
		callOpts = append(callOpts, grpc.ForceCodecV2(RawOrProtoCodec{}))
	}

	desc := &grpc.StreamDesc{
		ClientStreams: true,
		ServerStreams: true,
	}
	clientStream, err := target.NewStream(outCtx, desc, fullMethod, callOpts...)
	if err != nil {
		return err
	}

	// s2c: downstream (serverStream) -> upstream (clientStream)
	s2cErrCh := make(chan error, 1)
	go func() {
		for {
			f := &RawFrame{}
			if err := serverStream.RecvMsg(f); err != nil {
				if err == io.EOF {
					_ = clientStream.CloseSend()
					s2cErrCh <- nil
					return
				}
				s2cErrCh <- err
				return
			}
			if err := clientStream.SendMsg(f); err != nil {
				s2cErrCh <- err
				return
			}
		}
	}()

	// c2s: upstream (clientStream) -> downstream (serverStream)
	headerSent := false
	for {
		f := &RawFrame{}
		err := clientStream.RecvMsg(f)
		if !headerSent {
			if hdr, hdrErr := clientStream.Header(); hdrErr == nil && len(hdr) > 0 {
				_ = serverStream.SendHeader(hdr)
			}
			headerSent = true
		}
		if err == io.EOF {
			// 转发上游 trailers 后正常结束
			if tr := clientStream.Trailer(); len(tr) > 0 {
				serverStream.SetTrailer(tr)
			}
			// 等待 s2c 协程收敛（若客户端未发 EOF，由 cancel 退出）
			cancel()
			<-s2cErrCh
			return nil
		}
		if err != nil {
			if tr := clientStream.Trailer(); len(tr) > 0 {
				serverStream.SetTrailer(tr)
			}
			cancel()
			<-s2cErrCh
			return err
		}
		if err := serverStream.SendMsg(f); err != nil {
			cancel()
			<-s2cErrCh
			return err
		}
	}
}

// LocalServiceDispatcher 是插件侧的本地动态服务表，支持 Serve() 之后安全注册服务。
type LocalServiceDispatcher struct {
	target *InprocTarget
}

func NewLocalServiceDispatcher(target *InprocTarget) *LocalServiceDispatcher {
	return &LocalServiceDispatcher{target: target}
}

func (d *LocalServiceDispatcher) UnknownServiceHandler() grpc.StreamHandler {
	return func(_ any, stream grpc.ServerStream) error {
		fullMethod, ok := grpc.MethodFromServerStream(stream)
		if !ok {
			return status.Error(codes.Internal, "missing method name in server stream")
		}
		return ProxyStream(stream, fullMethod, nil, d.target, nil)
	}
}
