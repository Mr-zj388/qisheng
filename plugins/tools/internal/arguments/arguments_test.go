package arguments_test

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/plugins/tools/internal/arguments"
)

func TestNumericBoundaries(t *testing.T) {
	schema, err := arguments.Compile(map[string]any{
		"type":       "object",
		"properties": map[string]any{"n": map[string]any{"type": "integer", "maximum": float64(9007199254740992), "multipleOf": 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"n":9007199254740992}`, true},
		{`{"n":9.007199254740992e15}`, true},
		{`{"n":9007199254740993}`, false},
		{`{"n":-9007199254740993}`, false},
		{`{"n":1.99999999999999999}`, false},
		{`{"n":1e-100000000}`, false},
		{`{"n":1,"n":2}`, false},
		{`{"n":"2"}`, false},
	} {
		args, err := arguments.Decode(tc.raw)
		if err == nil {
			err = schema.Validate(args)
		}
		if (err == nil) != tc.valid {
			t.Errorf("%s 期待通过=%v，错误 %v", tc.raw, tc.valid, err)
		}
	}
}

func TestNoExternalSchemaLoader(t *testing.T) {
	file := filepath.Join(t.TempDir(), "external.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	ref := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(file), "/")}
	if _, err := arguments.Compile(map[string]any{"$ref": ref.String()}); err == nil {
		t.Fatal("不能加载工具目录以外的资源")
	}
}
