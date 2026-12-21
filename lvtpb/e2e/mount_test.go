package e2e_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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

// TestRemount_RunsMountOnOpenPages: lvtpb.Remount runs Mount again on an
// open page and the page shows the new value with no reload. Its live
// list keeps one realtime subscriber however often it remounts, and a
// remount of another page does not reach it.
func TestRemount_RunsMountOnOpenPages(t *testing.T) {
	pages := t.TempDir()
	if err := os.CopyFS(pages, os.DirFS(pagesDir)); err != nil {
		t.Fatal(err)
	}
	// lvtpb's own layout, which the sign-in steps need, with the count.
	layout, err := os.ReadFile(filepath.Join("..", "templates", "layout.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	layout = bytes.Replace(layout, []byte("<body>"), []byte(`<body>{{range .Live.remounts}}<p data-testid="remounts">{{.n}}</p>{{end}}`), 1)
	if err := os.WriteFile(filepath.Join(pages, "layout.tmpl"), layout, 0o644); err != nil {
		t.Fatal(err)
	}
	s := startServer(t, "PB_MOUNT_HOOK=true", "PB_TEST_ROUTES=true", "PAGES="+pages)
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/tasks")), waitReady(),
		e2etest.WaitForText(`[data-testid="remounts"]`, "0", 10*time.Second)); err != nil {
		t.Fatalf("open /tasks: %v\n%s", err, bodyHTML(t, b.ctx))
	}
	clients := brokerClients(t, s)
	remount := func(page string) {
		t.Helper()
		res, err := http.Post(s.url("/test/remount/"+page), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			t.Fatalf("remount %s: status %d", page, res.StatusCode)
		}
	}
	remount("hello") // nobody has /hello open: no error, and /tasks stays
	time.Sleep(time.Second)
	var shown string
	if err := chromedp.Run(b.ctx, chromedp.Text(`[data-testid="remounts"]`, &shown, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if shown != "0" {
		t.Errorf("a remount of /hello reached /tasks: it shows %q", shown)
	}
	for n := 2; n <= 4; n++ {
		remount("tasks")
		if err := chromedp.Run(b.ctx, e2etest.WaitForText(`[data-testid="remounts"]`, strconv.Itoa(n), 10*time.Second)); err != nil {
			t.Fatalf("remount %d did not show: %v\n%s", n, err, bodyHTML(t, b.ctx))
		}
	}
	if got := brokerClients(t, s); got != clients {
		t.Errorf("realtime subscribers: %d before the remounts, %d after", clients, got)
	}
}
