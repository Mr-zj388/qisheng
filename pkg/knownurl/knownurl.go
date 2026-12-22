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
const delimiters = "\\s\\v\\x{85}\\p{Z}<>\"\x60，。、；：！？（）【】《》“”‘’「」『』〈〉〔〕…—．［］｛｝＂＇"

// 有起始引号时先在下一个引号处停下，避免把相邻的网址反复扫入同一匹配。
var urlText = regexp.MustCompile("(?i)'https?://[^'" + delimiters + "]+|https?://[^" + delimiters + "]+")

// 兼容成对单引号内含一个撇号的路径，如 'https://example.org/O'Reilly_Media'。
var quotedSuffix = regexp.MustCompile("^('[^':" + delimiters + "]+)'(?:$|[" + delimiters + "])")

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
		open := 0
		for rest := entry.Text; rest != ""; {
			match := urlText.FindStringIndex(rest)
			if match == nil {
				break
			}
			prefix := rest[:match[0]]
			for _, ch := range prefix {
				switch ch {
				case '\n', '\r':
					open = 0
				case '(':
					open++
				case ')':
					open = max(0, open-1)
				}
			}
			start, end := match[0], match[1]
			if rest[start] == '\'' {
				start++
				if suffix := quotedSuffix.FindStringSubmatch(rest[end:]); suffix != nil {
					end += len(suffix[1])
				}
			}
			raw := rest[start:end]
			if open > 0 && strings.HasSuffix(raw, ")") {
				extra := strings.Count(raw, ")") - strings.Count(raw, "(")
				for range min(open, extra) {
					raw = strings.TrimSuffix(raw, ")")
				}
			}
			// 从网址实际结尾继续，保留外侧括号和紧邻的下一条网址。
			rest = rest[start+len(raw):]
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
