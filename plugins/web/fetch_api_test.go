package web

import (
	"net/url"
	"testing"
)

func TestEffectivePort(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		same     bool
	}{
		{"http://example.com:080", "http://example.com:80", true},
		{"http://example.com:080", "http://example.com", true},
		{"https://example.com:0443", "https://example.com:443", true},
		{"https://example.com:0443", "https://example.com", true},
		{"https://example.com:08443", "https://example.com:8443", true},
		{"https://example.com:08443", "https://example.com:443", false},
		{"http://example.com:080", "http://example.com:81", false},
	} {
		from, err := url.Parse(tc.from)
		if err != nil {
			t.Fatal(err)
		}
		to, err := url.Parse(tc.to)
		if err != nil {
			t.Fatal(err)
		}
		if sameOrigin(from, to) != tc.same {
			t.Errorf("%s 和 %s 的同源判断应为 %t", tc.from, tc.to, tc.same)
		}
	}
}
