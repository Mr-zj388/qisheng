package v2proxy

import (
	"bytes"
	"fmt"

	"github.com/fullstorydev/grpchan/inprocgrpc"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/protobuf/proto"
)

// RawFrame 表示未反序列化的原始 Protobuf 字节帧。
type RawFrame struct {
	Data []byte
}

// RawOrProtoCodec 是支持 *RawFrame 零拷贝透传、同时兼容标准 proto.Message 的 gRPC CodecV2。
// 使用 grpc.ForceServerCodecV2 / grpc.ForceCallOption(grpc.ForceCodecV2(...)) 局部生效，不覆盖全局 proto codec。
type RawOrProtoCodec struct{}

func (RawOrProtoCodec) Name() string { return "proto" }

func (RawOrProtoCodec) Marshal(v any) (mem.BufferSlice, error) {
	switch m := v.(type) {
	case *RawFrame:
		return mem.BufferSlice{mem.SliceBuffer(m.Data)}, nil
	case proto.Message:
		b, err := proto.Marshal(m)
		if err != nil {
			return nil, err
		}
		return mem.BufferSlice{mem.SliceBuffer(b)}, nil
	default:
		return nil, fmt.Errorf("RawOrProtoCodec.Marshal: unsupported type %T", v)
	}
}

func (RawOrProtoCodec) Unmarshal(data mem.BufferSlice, v any) error {
	raw := data.Materialize()
	switch m := v.(type) {
	case *RawFrame:
		m.Data = bytes.Clone(raw)
		return nil
	case proto.Message:
		return proto.Unmarshal(raw, m)
	default:
		return fmt.Errorf("RawOrProtoCodec.Unmarshal: unsupported type %T", v)
	}
}

var _ encoding.CodecV2 = RawOrProtoCodec{}

// RawOrProtoCloner 使 inprocgrpc.Channel 同时支持 *RawFrame 与具体 proto.Message 互转。
type RawOrProtoCloner struct{}

func (RawOrProtoCloner) Copy(out, in any) error {
	switch src := in.(type) {
	case *RawFrame:
		switch dst := out.(type) {
		case *RawFrame:
			dst.Data = bytes.Clone(src.Data)
			return nil
		case proto.Message:
			return proto.Unmarshal(src.Data, dst)
		default:
			return fmt.Errorf("RawOrProtoCloner.Copy: unsupported dst %T for *RawFrame", out)
		}
	case proto.Message:
		switch dst := out.(type) {
		case *RawFrame:
			b, err := proto.Marshal(src)
			if err != nil {
				return err
			}
			dst.Data = b
			return nil
		case proto.Message:
			return inprocgrpc.ProtoCloner{}.Copy(dst, src)
		default:
			return fmt.Errorf("RawOrProtoCloner.Copy: unsupported dst %T for proto.Message", out)
		}
	default:
		return inprocgrpc.ProtoCloner{}.Copy(out, in)
	}
}

func (RawOrProtoCloner) Clone(in any) (any, error) {
	if src, ok := in.(*RawFrame); ok {
		return &RawFrame{Data: bytes.Clone(src.Data)}, nil
	}
	return inprocgrpc.ProtoCloner{}.Clone(in)
}

var _ inprocgrpc.Cloner = RawOrProtoCloner{}
