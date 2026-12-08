package kernel

import (
	"bytes"
	"fmt"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"google.golang.org/grpc/encoding"
	_ "google.golang.org/grpc/encoding/proto" // 注册标准 Protobuf codec，代理在调用处局部覆写。
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/proto"
)

type rawFrame struct {
	data []byte
}

var proxyCodec encoding.CodecV2 = frameCodec{CodecV2: encoding.GetCodecV2("proto")}

// 静态 RPC 继续按标准 Protobuf 编解码，透明转发时才使用原始帧。
type frameCodec struct{ encoding.CodecV2 }

func (c frameCodec) Marshal(message any) (mem.BufferSlice, error) {
	if frame, ok := message.(*rawFrame); ok {
		return mem.BufferSlice{mem.SliceBuffer(frame.data)}, nil
	}
	return c.CodecV2.Marshal(message)
}

func (c frameCodec) Unmarshal(data mem.BufferSlice, message any) error {
	if frame, ok := message.(*rawFrame); ok {
		// gRPC 在解码返回后释放自己的缓冲区。
		frame.data = data.Materialize()
		return nil
	}
	return c.CodecV2.Unmarshal(data, message)
}

type frameCloner struct{ inprocgrpc.ProtoCloner }

func (c frameCloner) Copy(dst, src any) error {
	if frame, ok := src.(*rawFrame); ok {
		message, ok := dst.(proto.Message)
		if !ok {
			return fmt.Errorf("RPC 请求目标 %T 不是 Protobuf 消息", dst)
		}
		return proto.Unmarshal(frame.data, message)
	}
	if frame, ok := dst.(*rawFrame); ok {
		message, ok := src.(proto.Message)
		if !ok {
			return fmt.Errorf("RPC 响应 %T 不是 Protobuf 消息", src)
		}
		var err error
		frame.data, err = proto.Marshal(message)
		return err
	}
	return c.ProtoCloner.Copy(dst, src)
}

func (c frameCloner) Clone(message any) (any, error) {
	if frame, ok := message.(*rawFrame); ok {
		return &rawFrame{data: bytes.Clone(frame.data)}, nil
	}
	return c.ProtoCloner.Clone(message)
}
