package htmltext_test

import (
	"bytes"
	"compress/gzip"
	"net/url"
	"strings"
	"testing"

	"github.com/Mr-zj388/qisheng/pkg/htmltext"
)

func TestExtract(t *testing.T) {
	base, _ := url.Parse("https://example.org/news/")
	article, err := htmltext.Extract(strings.NewReader(`<!doctype html><html><head><title>春季观测记录</title></head>
 <body><nav>网站导航</nav><article><h1>春季观测记录</h1>
 <p>这个春天，我们在山顶连续观测了三个月，记录每晚可见的恒星与行星。</p>
 <h2>观测方法</h2><p>每日入夜时校准设备，按<a href="/guide">使用说明</a>设定曝光时间，整理次日的数据。</p>
 </article><footer>备案信息</footer><script>不可执行</script></body></html>`), base)
	if err != nil {
		t.Fatal(err)
	}
	if article.Title != "春季观测记录" || !strings.Contains(article.Markdown, "## 观测方法") || !strings.Contains(article.Markdown, "[使用说明](https://example.org/guide)") || strings.ContainsAny(article.Markdown, "<>") {
		t.Fatalf("标题或 Markdown 错误 %+v", article)
	}
	for _, noise := range []string{"网站导航", "备案信息", "不可执行"} {
		if strings.Contains(article.Markdown, noise) {
			t.Fatalf("混入非正文 %s", article.Markdown)
		}
	}
}

func TestNoContent(t *testing.T) {
	if _, err := htmltext.Extract(strings.NewReader("<html><script>hello</script></html>"), nil); err == nil {
		t.Fatal("没有正文应返回错误")
	}
}

func TestHTMLInputLimit(t *testing.T) {
	const limit = 2 << 20
	const prefix, suffix = "<!doctype html><!--", "--><article><p>可提取的正文</p></article>"
	body := prefix + strings.Repeat("x", limit-len(prefix)-len(suffix)) + suffix
	article, err := htmltext.Extract(strings.NewReader(body), nil)
	if err != nil || !strings.Contains(article.Markdown, "可提取的正文") {
		t.Fatalf("2 MiB 的 HTML 应允许抽取，得到 %v，%v", article, err)
	}
	if _, err := htmltext.Extract(strings.NewReader(body+" "), nil); err == nil || !strings.Contains(err.Error(), "2 MiB") {
		t.Fatalf("超出 2 MiB 应拒绝，得到 %v", err)
	}
}

func TestRejectBinaryAndOversizedInput(t *testing.T) {
	// 大段注释压缩后很小，解压后超过网页上限，剩余正文仍然有效。
	page := "<!--" + strings.Repeat("x", 5<<20) + "--><article><p>不应提取这段正文。</p></article>"
	var zipped bytes.Buffer
	writer := gzip.NewWriter(&zipped)
	if _, err := writer.Write([]byte(page)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{
		"超限":         page,
		"压缩流":        zipped.String(),
		"伪装的 PNG":    "\x89PNG\r\n\x1a\n<p>伪装的正文</p>",
		"嗅探范围以外的空字节": strings.Repeat("x", 600) + "\x00<p>正文</p>",
	} {
		if _, err := htmltext.Extract(strings.NewReader(data), nil); err == nil {
			t.Errorf("错误地接受了%s", name)
		}
	}
}
