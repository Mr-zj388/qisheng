// Package storage 提供跨插件只读文件句柄的签发、转授、回收与完整读取。
package storage

import (
	"cmp"
	"context"
	"io"
	"log/slog"
	"time"

	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
)

// Client 通过存储服务操作只读文件句柄，可供多个 goroutine 共用。
type Client struct {
	rpc          storagev1.StorageServiceClient
	logger       *slog.Logger
	timeout      time.Duration
	delegateCode func(error) uint32
}

// Option 配置新建的客户端。
type Option func(*Client)

// WithDelegateCode 供需要向上游报告转授状态的插件提取 gRPC 数字状态码。
// 提取函数不得记录或保留原始错误。客户端只把数字写入 DelegateError。
func WithDelegateCode(code func(error) uint32) Option {
	return func(c *Client) { c.delegateCode = code }
}

// WithTimeout 设置单次签发、单次转授和整批吊销的超时，非正值沿用默认值。
// 文件读取的时限由调用方通过上下文控制。
func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) {
		if timeout > 0 {
			c.timeout = timeout
		}
	}
}

// NewClient 使用插件的存储服务连接和日志器创建客户端，句柄管理操作默认超时 5 秒。
func NewClient(rpc storagev1.StorageServiceClient, logger *slog.Logger, options ...Option) *Client {
	c := &Client{rpc: rpc, logger: cmp.Or(logger, slog.Default()), timeout: 5 * time.Second}
	for _, option := range options {
		option(c)
	}
	return c
}

// ReadBytes 仅在服务端正常结束并通过校验后返回完整内容。超过 maxBytes 返回 ErrTooLarge。
func (c *Client) ReadBytes(ctx context.Context, handle string, maxBytes int64) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, err := c.open(ctx, handle, maxBytes)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, cmp.Or(ctx.Err(), err)
	}
	return data, nil
}

// BlobPutStore 将内容按哈希写入本地存储。Put 须读到正常 EOF 才发布文件，读取失败则丢弃临时文件。
// Put 只接收内容流，本地错误不得包含句柄。
type BlobPutStore interface {
	Put(io.Reader) (string, error)
}

// ReadToStore 按需读取并写入 store，成功后返回内容哈希和实读字节数。超过 maxBytes 返回 ErrTooLarge。
// 远端读流失败只返回脱敏后的读取错误，本地存储自身的错误原样返回。
func (c *Client) ReadToStore(ctx context.Context, handle string, store BlobPutStore, maxBytes int64) (string, int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	reader, err := c.open(ctx, handle, maxBytes)
	if err != nil {
		return "", 0, err
	}
	hash, err := store.Put(reader)
	if reader.err != nil && reader.err != io.EOF {
		return "", 0, cmp.Or(ctx.Err(), reader.err)
	}
	if err != nil {
		return "", 0, err
	}
	if reader.err != io.EOF {
		return "", 0, io.ErrUnexpectedEOF
	}
	return hash, reader.size, nil
}

func (c *Client) open(ctx context.Context, handle string, maxBytes int64) (*blobReader, error) {
	if maxBytes < 0 {
		return nil, ErrTooLarge
	}
	stream, err := c.rpc.ReadBlob(ctx, &storagev1.ReadBlobRequest{Handle: handle})
	if err != nil {
		return nil, cmp.Or(ctx.Err(), errRead)
	}
	return &blobReader{stream: stream, limit: maxBytes}, nil
}

type blobReader struct {
	stream      storagev1.StorageService_ReadBlobClient
	data        []byte
	size, limit int64
	err         error
}

func (r *blobReader) Read(p []byte) (int, error) {
	if r.err != nil || len(p) == 0 {
		return 0, r.err
	}
	for len(r.data) == 0 {
		frame, err := r.stream.Recv()
		if err != nil {
			r.err = errRead
			if err == io.EOF {
				r.err = io.EOF
			}
			return 0, r.err
		}
		if int64(len(frame.GetData())) > r.limit-r.size {
			r.err = ErrTooLarge
			return 0, r.err
		}
		r.data = frame.GetData()
	}
	n := copy(p, r.data)
	r.size += int64(n)
	r.data = r.data[n:]
	return n, nil
}
