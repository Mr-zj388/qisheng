package kernel

import (
	"context"
	"errors"
	"io"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// 跨进程跳转携带目标服务名和可选的扩展点提供方 ID。
const targetServiceKey = "qisheng-target-service"
const targetProviderKey = "qisheng-target-provider"

// 进程内代理用一个只在本地通道可见的键表示显式发送的空响应头。
const proxyHeaderKey = "qisheng-proxy-header"

func proxyServer(options []grpc.ServerOption, handler grpc.StreamHandler, messageBytes int) *grpc.Server {
	return grpc.NewServer(append(options, grpc.ForceServerCodecV2(proxyCodec),
		grpc.MaxRecvMsgSize(messageBytes), grpc.MaxSendMsgSize(messageBytes), grpc.UnknownServiceHandler(handler))...)
}

func proxyMetadata(md metadata.MD) metadata.MD {
	// HTTP/2 transport 会自行建立这些字段，应用 metadata 则逐跳传递。
	md.Delete(":authority")
	md.Delete("content-type")
	md.Delete("user-agent")
	md.Delete(proxyHeaderKey)
	return md
}

func proxyRPC(ctx context.Context, downstream grpc.ServerStream, conn grpc.ClientConnInterface, method string) error {
	service, name, ok := splitRPCMethod(method)
	if !ok {
		return status.Error(codes.InvalidArgument, "RPC 方法名必须包含服务全名和方法名")
	}
	if isReservedPlatformService(service) {
		return status.Errorf(codes.PermissionDenied, "业务代理禁止调用平台服务 %q", service)
	}
	desc := &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}
	var options []grpc.CallOption
	if _, ok := conn.(*inprocgrpc.Channel); ok {
		contract := serviceDescriptor(service)
		if contract == nil {
			return status.Error(codes.Unimplemented, "未知 RPC 服务")
		}
		rpc := contract.Methods().ByName(protoreflect.Name(name))
		if rpc == nil {
			return status.Error(codes.Unimplemented, "未知 RPC 方法")
		}
		if !rpc.IsStreamingClient() && !rpc.IsStreamingServer() {
			return proxyUnary(ctx, downstream, conn, method)
		}
		// 代理需要读到最终状态和 trailer，服务端流向按多帧处理。
		desc.ClientStreams = rpc.IsStreamingClient()
		ctx = metadata.AppendToOutgoingContext(ctx, proxyHeaderKey, "1")
	} else {
		options = append(options, grpc.ForceCodecV2(proxyCodec),
			grpc.MaxCallRecvMsgSize(maxMessageBytes), grpc.MaxCallSendMsgSize(maxMessageBytes))
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	upstream, err := conn.NewStream(ctx, desc, method, options...)
	if err != nil {
		return err
	}
	return proxyStream(downstream, upstream, cancel)
}

func proxyUnary(ctx context.Context, downstream grpc.ServerStream, conn grpc.ClientConnInterface, method string) error {
	var request, response rawFrame
	if err := recvProxyRequest(downstream, &request); err != nil {
		if errors.Is(err, io.EOF) {
			return status.Error(codes.InvalidArgument, "一元调用缺少请求消息")
		}
		return err
	}
	var header, trailer metadata.MD
	err := conn.Invoke(ctx, method, &request, &response, grpc.Header(&header), grpc.Trailer(&trailer))
	downstream.SetTrailer(proxyMetadata(trailer))
	if len(proxyMetadata(header)) != 0 {
		if sendErr := downstream.SendHeader(header); sendErr != nil {
			return sendErr
		}
	}
	if err != nil {
		return err
	}
	return downstream.SendMsg(&response)
}

func proxyStream(downstream grpc.ServerStream, upstream grpc.ClientStream, cancel context.CancelFunc) error {
	requestError := make(chan error, 1)
	go func() {
		for {
			var frame rawFrame
			switch err := recvProxyRequest(downstream, &frame); {
			case errors.Is(err, io.EOF):
				_ = upstream.CloseSend()
				return
			case err != nil:
				requestError <- err
				cancel()
				return
			}
			if err := upstream.SendMsg(&frame); err != nil {
				// 下游终止发送时仍需由响应方向读取上游的最终状态。
				return
			}
		}
	}()
	// 不等待请求方向结束。上游可以先结束，此时 gRPC 会在 handler 返回后
	// 解除仍阻塞于 downstream.RecvMsg 的 goroutine。
	err := sendProxyResponses(downstream, upstream)
	select {
	case readErr := <-requestError:
		return readErr
	default:
		return err
	}
}

func recvProxyRequest(stream grpc.ServerStream, frame *rawFrame) error {
	if err := stream.RecvMsg(frame); err != nil {
		return err
	}
	// Broker 为静态事件 RPC 允许封套开销，透明代理仍限制业务请求为 4 MiB。
	if len(frame.data) > maxMessageBytes {
		return status.Error(codes.ResourceExhausted, "RPC 请求超过 4 MiB 上限")
	}
	return nil
}

func sendProxyResponses(downstream grpc.ServerStream, upstream grpc.ClientStream) error {
	if header, err := upstream.Header(); err == nil && header != nil {
		if err := downstream.SendHeader(proxyMetadata(header)); err != nil {
			return err
		}
	}
	for {
		var frame rawFrame
		if err := upstream.RecvMsg(&frame); err != nil {
			downstream.SetTrailer(proxyMetadata(upstream.Trailer()))
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := downstream.SendMsg(&frame); err != nil {
			return err
		}
	}
}

type proxyHeaderTransport struct{ grpc.ServerTransportStream }

func (t proxyHeaderTransport) SendHeader(md metadata.MD) error {
	// grpchan 丢弃空响应头，而 gRPC 客户端可以等待响应头后再发送下一帧。
	return t.ServerTransportStream.SendHeader(metadata.Join(md, metadata.Pairs(proxyHeaderKey, "1")))
}
