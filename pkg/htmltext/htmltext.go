// Package htmltext 从 HTML 中提取正文和标题，不发起网络请求。
package htmltext

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	markdown "github.com/JohannesKaufmann/html-to-markdown/v2"
	trafilatura "github.com/markusmobius/go-trafilatura/v2"
)

// MaxInputBytes 限制同步正文抽取的工作量。长文档的处理耗时可能随输入长度呈平方增长。
const MaxInputBytes = 2 << 20

// ErrTooLarge 表示 HTML 超过允许的抽取上限。
var ErrTooLarge = errors.New("网页 HTML 超过 2 MiB，无法提取正文")

// IsBinary 按实际内容识别二进制数据，包括未解压的 gzip 流。
func IsBinary(data []byte) bool {
	// trafilatura 只看前两个字节就尝试解压，不能依赖完整的 gzip 文件头。
	return bytes.HasPrefix(data, []byte{0x1f, 0x8b}) || bytes.IndexByte(data, 0) >= 0 ||
		!strings.HasPrefix(http.DetectContentType(data), "text/")
}

// Article 包含可选的页面标题和 Markdown 正文。
type Article struct {
	Title    string
	Markdown string
}

// Extract 从未压缩的 HTML 提取正文，用可选的 baseURL 解析相对链接。拒绝超过 2 MiB 的输入和二进制数据。
func Extract(input io.Reader, baseURL *url.URL) (Article, error) {
	if input == nil {
		return Article{}, errors.New("缺少网页输入")
	}
	data, err := io.ReadAll(io.LimitReader(input, MaxInputBytes+1))
	if err != nil {
		return Article{}, fmt.Errorf("读取网页正文: %w", err)
	}
	if len(data) > MaxInputBytes {
		return Article{}, ErrTooLarge
	}
	if IsBinary(data) {
		return Article{}, errors.New("无法从二进制数据提取网页正文")
	}
	// 短文也保留提取出的正文结构，避免退回整页纯文本。
	config := trafilatura.DefaultConfig()
	config.MinExtractedSize = 1
	result, err := trafilatura.Extract(bytes.NewReader(data), trafilatura.Options{
		Config: config, OriginalURL: baseURL, IncludeLinks: true, ExcludeComments: true,
	})
	if err != nil {
		return Article{}, fmt.Errorf("抽取网页正文: %w", err)
	}
	body, err := markdown.ConvertNode(result.ContentNode)
	if err != nil {
		return Article{}, fmt.Errorf("转换网页正文: %w", err)
	}
	return Article{Title: result.Metadata.Title, Markdown: strings.TrimSpace(string(body))}, nil
}
