package htmltext_test

import (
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
