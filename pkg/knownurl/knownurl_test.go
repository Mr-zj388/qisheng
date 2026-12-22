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
	const encoded = "https://example.org/wiki/语言%EF%BC%88专题%EF%BC%89"
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"网页\n" + book + "\r\n" + goWiki + "\n" + trailing + "\n摘要", []string{book, goWiki, trailing}},
		{"查看 " + book + " 和 " + trailing + "。", []string{book, trailing}},
		{"链接 '" + book + "' 或 [编程语言](" + goWiki + ")。", []string{book, goWiki}},
		{"请打开'" + book + "'看看", []string{book}},
		{"'" + book + "', '" + goWiki + "'", []string{book, goWiki}},
		{"'" + book + "'和'" + goWiki + "'", []string{book, goWiki}},
		{"(see '" + book + "')", []string{book}},
		{"'" + book + "'.", []string{book}},
		{"'https://example.org/rock'n'roll'", []string{"https://example.org/rock'n'roll"}},
		{"(" + trailing + ") 和 (" + goWiki + ")", []string{trailing, goWiki}},
		{"标题\n" + encoded + "\r\n摘要", []string{encoded}},
	} {
		got := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.ToolResult, Text: tc.text, Completed: true, Committed: true}})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s 提取为 %v，期望 %v", tc.text, got, tc.want)
		}
	}
}

func TestQuotedAndParenthesizedURLs(t *testing.T) {
	const a, b = "https://a.com/x", "https://b.com/y"
	const paper = "https://arxiv.org/abs/1234.5678"
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"请打开'https://a.com/x'看看", []string{a}},
		{"'https://a.com/x', 'https://b.com/y'", []string{a, b}},
		{"'https://a.com/x'和'https://b.com/y'", []string{a, b}},
		{"'https://a.com/x''https://b.com/y'", []string{a, b}},
		{"'https://a.com/x'和'https://b.com/y'，请打开", []string{a, b}},
		{"(参见 (详情) https://a.com/x)", []string{a}},
		{"(see https://a.com/x)", []string{a}},
		{"the paper (available at https://arxiv.org/abs/1234.5678) shows", []string{paper}},
		{"(见上文) https://a.com/x)", []string{a + ")"}},
		{"(上一行\nhttps://a.com/x)", []string{a + ")"}},
		{"(see https://a.com/x(y))", []string{a + "(y)"}},
		{"(see https://a.com/x) https://b.com/y)", []string{a, b + ")"}},
	} {
		got := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.User, Text: tc.text, Completed: true, Committed: true}})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s 提取为 %v，期望 %v", tc.text, got, tc.want)
		}
	}
}

func TestChineseURLBoundaries(t *testing.T) {
	const article = "http://127.0.0.1:8080/article"
	const a, b = "http://127.0.0.1:8080/a", "http://127.0.0.1:8080/b"
	for _, tc := range []struct {
		text string
		want []string
	}{
		{article + "，请总结。", []string{article}},
		{a + "，" + b, []string{a, b}},
		{"标题\nhttps://example.org/wiki/语言（专题）\r\n摘要", []string{"https://example.org/wiki/语言"}},
	} {
		got := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.User, Text: tc.text, Completed: true, Committed: true}})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s 提取为 %v，期望 %v", tc.text, got, tc.want)
		}
	}
	for _, sep := range "，。、；：！？（）【】《》“”‘’「」『』〈〉〔〕…—．［］｛｝＂＇ \t\r\n\v\u0085　" {
		got := knownurl.Extract(nil, []knownurl.Entry{{Source: knownurl.ToolResult, Text: "查看 " + a + string(sep) + b, Completed: true, Committed: true}})
		if !slices.Equal(got, []string{a, b}) {
			t.Errorf("分隔符 %U 未正确切分网址 %v", sep, got)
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
