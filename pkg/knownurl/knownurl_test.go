package knownurl_test

import (
	"slices"
	"testing"

	"github.com/Mr-zj388/qisheng/pkg/knownurl"
)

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
