// Package modelcontext 提供模型上下文的公共文本表示。
package modelcontext

// FrameSummary 将摘要标为后续模型可以接续的会话背景。
func FrameSummary(summary string) string {
	return "以下摘要记录了先前的会话背景。请根据后续原文继续。\n\n<compacted-summary>\n" +
		summary + "\n</compacted-summary>"
}
