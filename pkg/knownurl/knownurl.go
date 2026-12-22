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

// 行首和正文中的网址都在空白或中文标点处结束，避免把后续指令或另一个网址纳入放行范围。
// 不解码、拼接或补全 URL，查询串也逐字比较。
var urlText = regexp.MustCompile("(?i)https?://[^\\s\\v\\x{85}\\p{Z}<>\"\x60，。、；：！？（）【】《》“”‘’「」『』〈〉〔〕…—．［］｛｝＂＇]+")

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
		for _, match := range urlText.FindAllStringIndex(entry.Text, -1) {
			raw := entry.Text[match[0]:match[1]]
			// 单引号和右括号都是合法路径字符。仅在网址外有配对起始符时去掉结束符，
			// 避免把搜索结果中独占一行的网址截成另一个可直接访问的地址。
			if match[0] > 0 {
				switch entry.Text[match[0]-1] {
				case '\'':
					raw = strings.TrimSuffix(raw, "'")
				case '(':
					if strings.Count(raw, ")") > strings.Count(raw, "(") {
						raw = strings.TrimSuffix(raw, ")")
					}
				}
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
