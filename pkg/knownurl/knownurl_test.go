package knownurl_test

import (
	"slices"
	"testing"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
)

func TestLiteralURLBoundaries(t *testing.T) {
	const book = "https://example.org/wiki/O'Reilly_Media"
	const goWiki = "https://example.org/wiki/Go_(programming_language)"
	const trailing = "https://example.org/foo)"
	const fullWidth = "https://example.org/wiki/语言（专题）"
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"网页\n" + book + "\r\n" + goWiki + "\n" + trailing + "\n摘要", []string{book, goWiki, trailing}},
		{"查看 " + book + " 和 " + trailing + "。", []string{book, trailing}},
		{"链接 '" + book + "' 或 [编程语言](" + goWiki + ")。", []string{book, goWiki}},
		{"(" + trailing + ") 和 (" + goWiki + ")", []string{trailing, goWiki}},
		{"标题\n" + fullWidth + "\r\n摘要", []string{fullWidth}},
	} {
		got := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.ToolResult, Text: tc.text, Completed: true, Committed: true}})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s 提取为 %v，期望 %v", tc.text, got, tc.want)
		}
	}
}

func TestExtractFromCommittedHistory(t *testing.T) {
	const unsafe = "https://example.test/private?q=sensitive"
	entries := []knownurl.Entry{
		{Source: knownurl.User, Text: "查看 https://A.test/%2f?q=1#abc 和 https://A.test/%2f?q=1#def。", Completed: true, Committed: true},
		{Source: knownurl.ToolResult, Text: "[链接](http://localhost:999/a(b)) 和 file:///tmp/a", Completed: true, Committed: true},
		{Source: knownurl.ToolResult, Text: unsafe, Completed: true, Committed: true, IsError: true},
		{Source: knownurl.ToolResult, Text: unsafe, Completed: true},
		{Source: knownurl.User, Text: unsafe, Committed: true},
	}
	for _, source := range []knownurl.Source{knownurl.Answer, knownurl.Thinking, knownurl.ToolArguments, knownurl.Summary, 0} {
		entries = append(entries, knownurl.Entry{Source: source, Text: unsafe, Completed: true, Committed: true})
	}
	first := knownurl.Extract(nil, entries)
	if !slices.Equal(first, []string{"https://A.test/%2f?q=1", "http://localhost:999/a(b)"}) {
		t.Fatal(first)
	}
	after := knownurl.Extract(first, []knownurl.Entry{{Source: knownurl.Summary, Text: unsafe, Completed: true, Committed: true}})
	if !slices.Equal(after, first) {
		t.Fatal(after)
	}
}
