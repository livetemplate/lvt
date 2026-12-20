package e2e_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// mountLayout shows what Config.Mount adds, above each page.
const mountLayout = `<!DOCTYPE html>
<html lang="{{.Lang}}"><head><meta charset="utf-8"><title>{{block "title" .}}App{{end}}</title>
<script defer src="{{lvtClientScriptURL}}"></script></head>
<body>{{range .Live.mount}}<p data-testid="mount">{{.path}}</p>{{end}}{{template "page" .}}</body></html>
`

// TestMountHook_EveryPage: what Config.Mount adds shows on an app page,
// on lvtpb's own sign-in pages and on the not-found page, in the layout of
// the app. A live page keeps it after its WebSocket connects, when Mount
// runs again.
func TestMountHook_EveryPage(t *testing.T) {
	pages := t.TempDir()
	if err := os.CopyFS(pages, os.DirFS(pagesDir)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pages, "layout.tmpl"), []byte(mountLayout), 0o644); err != nil {
		t.Fatal(err)
	}
	s := startServer(t, "PB_MOUNT_HOOK=true", "PB_OTP=true", "PAGES="+pages)
	b := newBrowser(t, startChrome(t))
	for _, c := range []struct {
		path string
		live bool
	}{{"/hello", true}, {"/signin", true}, {"/signin/code", true}, {"/nosuch", false}} {
		steps := chromedp.Tasks{
			chromedp.Navigate(chromeURL(s, c.path)),
			e2etest.WaitForText(`[data-testid="mount"]`, c.path, 10*time.Second),
		}
		if c.live {
			steps = append(steps, waitReady())
		}
		var got string
		steps = append(steps, chromedp.Text(`[data-testid="mount"]`, &got, chromedp.ByQuery))
		if err := chromedp.Run(b.ctx, steps); err != nil {
			t.Fatalf("%s: %v\n%s", c.path, err, bodyHTML(t, b.ctx))
		}
		if got != c.path {
			t.Errorf("%s: Mount added %q, want the page's path", c.path, got)
		}
	}
}
