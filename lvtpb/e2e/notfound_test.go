package e2e_test

import (
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// notFoundPaths are the three ways a page is a 404: a path no page matches,
// a Required query that finds no row, and a Go Mount that returns
// ErrNotFound.
var notFoundPaths = []string{"/alpha/nosuch-page", "/nosuch", "/alpha/about?gone=1"}

// TestNotFoundPage_HTTP: a browser's page load of a page that does not
// exist gets not-found.tmpl in the layout, with status 404, in the
// visitor's language. A request for JSON still gets PocketBase's 404.
func TestNotFoundPage_HTTP(t *testing.T) {
	s := startNotFoundServer(t)
	s.addCodedTask(t, "alpha task", "alpha")
	token, _ := s.signInAPI(t, "users", alice, alicePw)
	for _, path := range notFoundPaths {
		for _, c := range []struct{ lang, accept, want string }{
			{"en", "text/html", "Page not found"},
			{"de", "text/html", "Seite nicht gefunden"},
		} {
			code, body := notFoundGet(t, s, path, token, c.accept, c.lang)
			if code != http.StatusNotFound || !strings.Contains(body, `data-testid="not-found"`) || !strings.Contains(body, c.want) {
				t.Errorf("%s (%s): %d, want 404 with %q in the layout\n%s", path, c.lang, code, c.want, body)
			}
			if !strings.Contains(body, `data-testid="auth-email"`) {
				t.Errorf("%s (%s): the layout does not show the signed-in user\n%s", path, c.lang, body)
			}
		}
		code, body := notFoundGet(t, s, path, token, "application/json", "en")
		if code != http.StatusNotFound || strings.Contains(body, "not-found") {
			t.Errorf("%s as JSON: %d %s, want the plain 404", path, code, body)
		}
	}
	// An API client sends */* or no Accept header; an /api/ address stays
	// PocketBase's, even when a browser opens it.
	for _, c := range []struct{ path, accept string }{
		{"/api/nosuch", "*/*"},
		{"/api/nosuch", "text/html"},
		{"/alpha/nosuch-page", "*/*"},
		{"/nosuch", ""},
		{"/alpha/about?gone=1", "*/*"},
	} {
		code, body := notFoundGet(t, s, c.path, token, c.accept, "en")
		if code != http.StatusNotFound || !strings.Contains(body, `"status":404`) {
			t.Errorf("%s with Accept %q: %d %s, want PocketBase's JSON 404", c.path, c.accept, code, body)
		}
	}
}

// TestNotFoundPage_NoPathPages: an app with no page for /{param} shows
// the same page, also for a path of more than one segment. The page names
// the signed-in user, so no cache may keep it.
func TestNotFoundPage_NoPathPages(t *testing.T) {
	s := startServer(t)
	token, _ := s.signInAPI(t, "users", alice, alicePw)
	for _, path := range []string{"/nosuch", "/tasks/nosuch", "/tasks/", "/a/b/c.css"} {
		code, header, body := notFoundResponse(t, s, path, token, "text/html", "en")
		if code != http.StatusNotFound || !strings.Contains(body, `data-testid="not-found"`) {
			t.Errorf("%s: %d, want 404 with not-found.tmpl\n%s", path, code, body)
		}
		if cc := header.Get("Cache-Control"); cc != "private, no-store" {
			t.Errorf("%s: Cache-Control %q, want private, no-store", path, cc)
		}
		code, header, body = notFoundResponse(t, s, path, token, "application/json", "en")
		if code != http.StatusNotFound || !strings.Contains(body, `"status":404`) {
			t.Errorf("%s as JSON: %d %s, want PocketBase's JSON 404", path, code, body)
		}
		if !slices.Contains(header.Values("Vary"), "Accept") {
			t.Errorf("%s as JSON: Vary %q, want Accept in it", path, header.Values("Vary"))
		}
	}
	for path, want := range map[string]int{"/api/health": http.StatusOK, "/_/": http.StatusOK, "/tasks": http.StatusOK} {
		if code, body := notFoundGet(t, s, path, token, "text/html", "en"); code != want {
			t.Errorf("%s: %d, want %d\n%s", path, code, want, body)
		}
	}
}

// TestNotFoundPage_Browser: the not-found page is static. The client opens
// no WebSocket for the missing address, shows no loading bar and logs no
// error, and the server logs no failed Mount.
func TestNotFoundPage_Browser(t *testing.T) {
	s := startNotFoundServer(t)
	s.addCodedTask(t, "alpha task", "alpha")
	b := newBrowser(t, startChrome(t))
	var sockets atomic.Int32
	chromedp.ListenTarget(b.ctx, func(ev interface{}) {
		if _, ok := ev.(*network.EventWebSocketCreated); ok {
			sockets.Add(1)
		}
	})
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	for _, path := range notFoundPaths {
		before := sockets.Load()
		var static bool
		if err := chromedp.Run(b.ctx,
			chromedp.Navigate(chromeURL(s, path)),
			chromedp.WaitVisible(`[data-testid="not-found"]`, chromedp.ByQuery),
			chromedp.Sleep(2*time.Second),
			chromedp.Evaluate(`!document.querySelector('[data-lvt-id]') && !document.querySelector('.lvt-loading-bar')`, &static),
		); err != nil {
			t.Fatalf("%s: %v\n%s", path, err, bodyHTML(t, b.ctx))
		}
		if !static {
			t.Errorf("%s: the page has the live wrapper or a loading bar\n%s", path, bodyHTML(t, b.ctx))
		}
		if n := sockets.Load() - before; n != 0 {
			t.Errorf("%s: the client opened %d WebSockets", path, n)
		}
	}
	b.mu.Lock()
	events := strings.Join(b.events, "\n")
	b.mu.Unlock()
	if strings.Contains(events, "console.error") {
		t.Errorf("console errors on the not-found page:\n%s", events)
	}
	if strings.Contains(s.log.String(), "Mount failed") {
		t.Errorf("the server logged a failed Mount:\n%s", s.log.String())
	}
}

// startNotFoundServer serves testapp/pathpages in English and German.
func startNotFoundServer(t *testing.T) *server {
	t.Helper()
	dir, err := filepath.Abs("testapp/pathpages")
	if err != nil {
		t.Fatal(err)
	}
	return startServer(t, "PAGES="+dir, "PB_PATH_PAGES=true", "PB_LANGUAGES=en,de")
}

func notFoundGet(t *testing.T, s *server, path, token, accept, lang string) (int, string) {
	t.Helper()
	code, _, body := notFoundResponse(t, s, path, token, accept, lang)
	return code, body
}

func notFoundResponse(t *testing.T, s *server, path, token, accept, lang string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", lang)
	req.AddCookie(&http.Cookie{Name: "pb_auth", Value: token})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(body)
}
