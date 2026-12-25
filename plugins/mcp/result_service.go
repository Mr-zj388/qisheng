package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"time"
	"unicode/utf8"

	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
	toolsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/tools/v1"
	"github.com/google/uuid"
	protocol "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	textFrameBytes = 256 << 10
	maxImages      = 10
	maxImageBytes  = 20 << 20
	handleTimeout  = 5 * time.Second
)

func (h *handler) sendResult(ctx context.Context, stream toolsv1.ToolProvider_ExecuteToolServer, result *protocol.CallToolResult) error {
	if len(result.Content) == 0 && result.StructuredContent != nil {
		data, err := json.Marshal(result.StructuredContent)
		if err != nil {
			return fmt.Errorf("序列化 MCP 结构化结果: %w", err)
		}
		result.Content = []protocol.Content{&protocol.TextContent{Text: string(data)}}
	}
	// 先校验整批内容，避免把不完整的混合结果交给调用方，或提前签发图片句柄。
	count := 0
	for _, item := range result.Content {
		if _, ok := item.(*protocol.TextContent); ok {
			continue
		}
		content, ok := item.(*protocol.ImageContent)
		if !ok {
			return stream.Send(&toolsv1.ExecuteToolResponse{IsError: true, Frame: &toolsv1.ExecuteToolResponse_Text{
				Text: "MCP 工具返回了暂不支持的内容（如音频、嵌入资源或资源链接），请改用文本或图片。",
			}})
		}
		count++
		media := http.DetectContentType(content.Data)
		if count > maxImages || len(content.Data) > maxImageBytes || media != content.MIMEType ||
			(media != "image/png" && media != "image/jpeg" && media != "image/webp" && media != "image/gif") {
			return stream.Send(&toolsv1.ExecuteToolResponse{IsError: true, Frame: &toolsv1.ExecuteToolResponse_Text{Text: "MCP 图片格式、大小或数量不符合要求"}})
		}
	}
	var granted []string
	defer func() {
		if len(granted) == 0 {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), handleTimeout)
		defer cancel()
		for _, handle := range granted {
			if _, err := h.storage.RevokeBlobHandle(cleanup, &storagev1.RevokeBlobHandleRequest{Handle: handle}); err != nil {
				h.logger.ErrorContext(ctx, "撤销 MCP 图片句柄失败", "error", err)
			}
		}
	}()
	sent := false
	for _, item := range result.Content {
		switch content := item.(type) {
		case *protocol.TextContent:
			for text := content.Text; len(text) > 0; {
				n := min(len(text), textFrameBytes)
				for n < len(text) && !utf8.RuneStart(text[n]) {
					n--
				}
				if err := stream.Send(&toolsv1.ExecuteToolResponse{IsError: result.IsError, Frame: &toolsv1.ExecuteToolResponse_Text{Text: text[:n]}}); err != nil {
					return err
				}
				sent = true
				text = text[n:]
			}
		case *protocol.ImageContent:
			img, err := h.issueImage(ctx, content)
			if err != nil {
				return err
			}
			granted = append(granted, img.Handle)
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := stream.Send(&toolsv1.ExecuteToolResponse{IsError: result.IsError, Frame: &toolsv1.ExecuteToolResponse_Image{Image: img}}); err != nil {
				return err
			}
			sent = true
		}
	}
	if !sent {
		return stream.Send(&toolsv1.ExecuteToolResponse{IsError: result.IsError, Frame: &toolsv1.ExecuteToolResponse_Text{}})
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// 成功交给 tools 后由接收方逐跳转授，提前吊销将使下游无法读取。
	granted = nil
	return nil
}

func (h *handler) issueImage(ctx context.Context, content *protocol.ImageContent) (*toolsv1.ToolImage, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("生成 MCP 附件 ID: %w", err)
	}
	h.imagesMu.Lock()
	defer h.imagesMu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	hash, err := h.files.Put(bytes.NewReader(content.Data))
	if err != nil {
		return nil, fmt.Errorf("保存 MCP 图片: %w", err)
	}
	// 同一哈希可能由多次并行调用复用，只在最后一次授权到期后删除。
	if _, exists := h.expires[hash]; !exists {
		h.expires[hash] = time.Time{}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 发起后必须收回签发结果，调用已取消时也要先登记再吊销。
	issueCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handleTimeout)
	defer cancel()
	grant, err := h.storage.IssueBlobHandle(issueCtx, &storagev1.IssueBlobHandleRequest{Hash: hash, ReaderPluginId: "tools"})
	if err != nil {
		return nil, fmt.Errorf("签发 MCP 图片句柄: %w", err)
	}
	h.expires[hash] = grant.GetExpiresAt().AsTime()
	return &toolsv1.ToolImage{AttachmentId: id.String(), MediaType: content.MIMEType, Handle: grant.GetHandle()}, nil
}

func (h *handler) cleanImages(ctx context.Context) error {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case now := <-tick.C:
			h.deleteExpiredImages(ctx, now)
		}
	}
}

func (h *handler) deleteExpiredImages(ctx context.Context, now time.Time) {
	h.imagesMu.Lock()
	defer h.imagesMu.Unlock()
	for hash, until := range h.expires {
		if now.Before(until) {
			continue
		}
		if err := h.files.Delete(hash); err != nil && !errors.Is(err, fs.ErrNotExist) {
			h.logger.WarnContext(ctx, "清理 MCP 临时图片失败", "error", err)
			continue
		}
		delete(h.expires, hash)
	}
}
