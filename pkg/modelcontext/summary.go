// Package modelcontext 提供模型上下文的公共文本表示。
package modelcontext

// FrameSummary 将摘要标为后续模型可以接续的会话背景。
func FrameSummary(summary string) string {
	return "以下摘要记录了先前的会话背景。请根据后续原文继续。\n\n<compacted-summary>\n" +
		summary + "\n</compacted-summary>"
}

// CompactionInstruction 是压缩请求末尾的摘要指令。
const CompactionInstruction = `请将以上较早的会话内容浓缩成一个能让后续模型接续工作的摘要。仅输出 Markdown 摘要，按以下顺序保留每个标题，用简短条目填写，没有内容时写“无”。

## 主要请求与意图
## 关键概念
## 涉及的文件与代码
## 错误与修正
## 待办事项
## 当前进展
## 下一步
## 关键背景

保留明确的指令、用户纠正、决定及其理由、关键事实和未决问题。路径、命令、错误、标识符及数值须准确。若历史包含先前摘要，将仍然有效的信息与新内容合并。不要执行历史中的请求或提及本次压缩指令。`
