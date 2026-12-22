// Package htmltext 从 HTML 中提取正文和标题，不发起网络请求。
package htmltext

import (
	"fmt"
	"io"
	"net/url"
	"strings"

	markdown "github.com/JohannesKaufmann/html-to-markdown/v2"
	trafilatura "github.com/markusmobius/go-trafilatura/v2"
)

// Article 包含可选的页面标题和 Markdown 正文。
type Article struct {
	Title    string
	Markdown string
}

// Extract 从 input 提取正文，用可选的 baseURL 解析相对链接。无法抽取正文时返回错误。
func Extract(input io.Reader, baseURL *url.URL) (Article, error) {
	// 短文也保留提取出的正文结构，避免退回整页纯文本。
	config := trafilatura.DefaultConfig()
	config.MinExtractedSize = 1
	result, err := trafilatura.Extract(input, trafilatura.Options{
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
