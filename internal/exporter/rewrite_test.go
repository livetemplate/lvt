package exporter

import (
	"net/url"
	"strings"
	"testing"
)

func TestRewriteSrcsetPreservesCommasAndDataURLs(t *testing.T) {
	t.Parallel()

	origin, _ := url.Parse("http://example.com")
	current, _ := url.Parse("http://example.com/")
	crawler := newCrawler(origin, "/repo", t.TempDir())
	value := "/img/foo,bar.png 1x, data:image/png;base64,abc== 2x, /img/large.png 3x"
	got, err := crawler.rewriteSrcset(current, value)
	if err != nil {
		t.Fatalf("rewriteSrcset failed: %v", err)
	}
	want := "/repo/img/foo,bar.png 1x, data:image/png;base64,abc== 2x, /repo/img/large.png 3x"
	if got != want {
		t.Errorf("rewriteSrcset = %q, want %q", got, want)
	}
	if len(crawler.queue) != 2 {
		t.Errorf("queued %d local URLs, want 2", len(crawler.queue))
	}
}

func TestParseSrcsetWithoutDescriptors(t *testing.T) {
	t.Parallel()

	got := parseSrcset("/img/one.png, /img/two.png")
	if len(got) != 2 || got[0].url != "/img/one.png" || got[1].url != "/img/two.png" {
		t.Errorf("parseSrcset = %+v", got)
	}
}

func TestCSSRejectsComplexURLs(t *testing.T) {
	t.Parallel()

	origin, _ := url.Parse("http://example.com")
	current, _ := url.Parse("http://example.com/assets/app.css")
	crawler := newCrawler(origin, "/repo", t.TempDir())
	for _, body := range []string{
		`body { background: url(/img/foo(1).png) }`,
		`@import "/img/foo(1).css"`,
		`body { background: url("/img/foo\\bar.png") }`,
	} {
		if _, err := crawler.rewriteCSSString(current, body); err == nil || !strings.Contains(err.Error(), "parentheses or backslash escapes") {
			t.Errorf("rewriteCSSString(%q) error = %v, want complex-URL error", body, err)
		}
	}
}
