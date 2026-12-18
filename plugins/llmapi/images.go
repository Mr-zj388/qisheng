package llmapi

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/url"

	"github.com/Mr-zj388/qisheng/pkg/modelcontext"
	commonv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
	modelsv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/models/v1"
	storagev1 "github.com/Mr-zj388/qisheng/sdk/gen/go/storage/v1"
)

type chatInput struct {
	*modelsv1.ProviderChatRequest
	images map[string]imageData
}

type imageData struct {
	MIME string `json:"mimeType"`
	Data string `json:"data"`
}

func (image imageData) dataURL() string {
	return "data:" + image.MIME + ";base64," + image.Data
}

func inputFailure(input *modelcontext.InputError) *commonv1.RunFinished {
	return &commonv1.RunFinished{Status: commonv1.RunStatus_RUN_STATUS_FAILED, Error: &commonv1.RunError{Code: input.Code, Message: input.Message}}
}

const geminiInlineLimit = 20_000_000

func imageReferences(req *modelsv1.ProviderChatRequest) (map[string]imageData, *modelcontext.InputError) {
	chat, config := req.GetChat(), req.GetProvider().GetConfig()
	images := make(map[string]imageData)
	var total modelcontext.ImageBudget
	var encoded int64
	// 先检查所有引用，避免后面的图片超限时已经读取前面的内容。
	for _, item := range chat.GetItems() {
		parts := item.GetMessage().GetContent()
		if result := item.GetToolResult(); result != nil {
			parts = result.GetContent()
		}
		for _, part := range parts {
			if part.GetImage() == nil {
				continue
			}
			id := part.GetImage().GetAttachmentId()
			image := chat.GetImageHandles()[id]
			if id == "" || image.GetHandle() == "" {
				return nil, modelcontext.InvalidAttachment
			}
			if failure := total.Add(image.GetSizeBytes(), image.GetMimeType()); failure != nil {
				return nil, failure
			}
			size := base64.StdEncoding.EncodedLen(int(image.SizeBytes))
			encoded += int64(size)
			// Claude 直连允许 10 MB Base64；兼容入口采用较严格的 5 MB 限制。
			if config.GetProtocol() == modelsv1.ModelProtocol_MODEL_PROTOCOL_ANTHROPIC_MESSAGES && size > 5_000_000 {
				base, err := url.Parse(config.GetBaseUrl())
				if err != nil || base.Hostname() != "api.anthropic.com" {
					return nil, &modelcontext.InputError{Code: "MODEL_IMAGE_TOO_LARGE", Message: "Anthropic 兼容服务的单张图片经 Base64 编码后不能超过 5 MB"}
				}
			}
			images[id] = imageData{MIME: image.GetMimeType()}
		}
	}
	if config.GetProtocol() == modelsv1.ModelProtocol_MODEL_PROTOCOL_GEMINI && encoded > geminiInlineLimit {
		return nil, errGeminiInline
	}
	return images, nil
}

func (h *handler) readImages(ctx context.Context, req *modelsv1.ProviderChatRequest) (map[string]imageData, *modelcontext.InputError) {
	images, failure := imageReferences(req)
	if failure != nil {
		return nil, failure
	}
	for id, image := range images {
		handle := req.GetChat().GetImageHandles()[id]
		stream, err := h.storage.ReadBlob(ctx, &storagev1.ReadBlobRequest{Handle: handle.Handle})
		if err != nil {
			return nil, modelcontext.InvalidAttachment
		}
		data := make([]byte, 0, handle.SizeBytes)
		for {
			chunk, err := stream.Recv()
			if err == io.EOF {
				break
			}
			if err != nil || len(data)+len(chunk.GetData()) > cap(data) {
				return nil, modelcontext.InvalidAttachment
			}
			data = append(data, chunk.GetData()...)
		}
		if int64(len(data)) != handle.SizeBytes || http.DetectContentType(data) != image.MIME {
			return nil, modelcontext.InvalidAttachment
		}
		image.Data = base64.StdEncoding.EncodeToString(data)
		images[id] = image
	}
	return images, nil
}

var errGeminiInline = &modelcontext.InputError{Code: "MODEL_IMAGES_TOTAL_TOO_LARGE", Message: "Gemini 内联图片和文字的请求体不能超过 20 MB"}

// openAIContent 保留纯文字请求的字符串形式，带图时按原次序生成内容块。
func openAIContent(parts []*commonv1.MessageContent, images map[string]imageData, responses bool) (any, error) {
	var blocks []any
	hasImage := false
	for _, part := range parts {
		if part.GetImage() != nil {
			hasImage = true
			url := images[part.GetImage().GetAttachmentId()].dataURL()
			if responses {
				blocks = append(blocks, map[string]string{"type": "input_image", "image_url": url})
			} else {
				blocks = append(blocks, map[string]any{"type": "image_url", "image_url": map[string]string{"url": url}})
			}
		} else if part.GetText() != nil {
			kind := "text"
			if responses {
				kind = "input_text"
			}
			blocks = append(blocks, map[string]string{"type": kind, "text": part.GetText().GetText()})
		} else {
			return nil, modelcontext.InvalidAttachment
		}
	}
	if !hasImage {
		return chatText(parts)
	}
	return blocks, nil
}

// 不支持工具结果内联图片的协议必须先回完一整批结果，才能追加用户图片。
func separateToolImages(items []*commonv1.ConversationItem) []*commonv1.ConversationItem {
	var history []*commonv1.ConversationItem
	var pictures []*commonv1.MessageContent
	for i, item := range items {
		result := item.GetToolResult()
		if result == nil {
			history = append(history, item)
			continue
		}
		var text []*commonv1.MessageContent
		for _, part := range result.GetContent() {
			if part.GetImage() != nil {
				pictures = append(pictures, part)
			} else {
				text = append(text, part)
			}
		}
		if len(text) != len(result.GetContent()) {
			if len(text) == 0 {
				text = []*commonv1.MessageContent{{Content: &commonv1.MessageContent_Text{Text: &commonv1.TextContent{Text: "[图片见下条消息]"}}}}
			}
			item = &commonv1.ConversationItem{Content: &commonv1.ConversationItem_ToolResult{ToolResult: &commonv1.ToolResultItem{CallId: result.GetCallId(), Content: text, IsError: result.GetIsError()}}}
		}
		history = append(history, item)
		if len(pictures) > 0 && (i+1 == len(items) || items[i+1].GetToolResult() == nil) {
			history = append(history, &commonv1.ConversationItem{Content: &commonv1.ConversationItem_Message{Message: &commonv1.MessageItem{Role: commonv1.MessageRole_MESSAGE_ROLE_USER, Content: pictures}}})
			pictures = nil
		}
	}
	return history
}
