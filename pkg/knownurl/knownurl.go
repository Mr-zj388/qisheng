// Package knownurl 从会话分支已落盘的可信内容中提取动态目的地。
package knownurl

import (
	"net/url"
	"regexp"
	"strings"
)

// Source 标识文本原始来源，未知来源不参与提取。
type Source uint8

const (
	User Source = iota + 1
	ToolResult
	Answer
	Thinking
	ToolArguments
	Summary
)

// Entry 表示分支上的一个文本块，来源与状态取自会话日志，不能由模型指定。
type Entry struct {
	Source                        Source
	Text                          string
	Completed, Committed, IsError bool
}

// 只按文字边界切分，不解码、拼接或补全 URL；查询串也是逐字比较的一部分。
var urlText = regexp.MustCompile("(?i)https?://[^\\s\\p{Z}<>\"'\x60，。！？；、【】（）“”‘’]+")

// Extract 保留同一分支压缩前的集合 previous，追加新增条目中的地址并按首次出现去重。
// 换分支应从对应分支的日志重建，不能混入另一分支的地址。
func Extract(previous []string, entries []Entry) []string {
	var result []string
	seen := map[string]bool{}
	for _, s := range previous {
		if !seen[s] {
			result = append(result, s)
			seen[s] = true
		}
	}
	for _, entry := range entries {
		if !entry.Committed || !entry.Completed || entry.IsError || (entry.Source != User && entry.Source != ToolResult) {
			continue
		}
		for _, raw := range urlText.FindAllString(entry.Text, -1) {
			// Markdown 链接的右括号不是地址的一部分，保留地址中成对的括号。
			if strings.HasSuffix(raw, ")") && strings.Count(raw, ")") > strings.Count(raw, "(") {
				raw = strings.TrimSuffix(raw, ")")
			}
			target, _, _ := strings.Cut(raw, "#")

			parsed, err := url.Parse(target)
			if err == nil && parsed.Hostname() != "" && parsed.User == nil && !seen[target] {
				result = append(result, target)
				seen[target] = true
			}
		}
	}
	return result
}
