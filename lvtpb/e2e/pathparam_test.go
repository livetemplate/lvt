package e2e_test

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// startPathServer serves the pages in testapp/pathpages: pages/{code}/index
// and pages/{code}/about, which list the tasks whose code is the path's.
func startPathServer(t *testing.T) *server {
	t.Helper()
	dir, err := filepath.Abs("testapp/pathpages")
	if err != nil {
		t.Fatal(err)
	}
	return startServer(t, "PAGES="+dir, "PB_PATH_PAGES=true")
}

// addCodedTask adds a task with a code, as alice.
func (s *server) addCodedTask(t *testing.T, title, code string) (token, id string) {
	t.Helper()
	token, owner := s.signInAPI(t, "users", alice, alicePw)
	rec := s.api(t, http.MethodPost, "/api/collections/tasks/records", token,
		map[string]any{"title": title, "owner": owner, "code": code})
	return token, rec["id"].(string)
}

func httpStatus(t *testing.T, s *server, path string, cookies ...*http.Cookie) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestPathParam_Routes: a page in a {code} folder serves /<code> and
// /<code>/about, shows .Params.code, lists only the rows for that code, and
// keeps them live.
func TestPathParam_Routes(t *testing.T) {
	s := startPathServer(t)
	token, alpha := s.addCodedTask(t, "alpha task", "alpha")
	s.addCodedTask(t, "beta task", "beta")
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/alpha")),
		e2etest.WaitForText(`#code`, "alpha", 10*time.Second),
		e2etest.WaitForCount(`#coded li`, 1, 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); !strings.Contains(html, "alpha task") || strings.Contains(html, "beta task") {
		t.Fatalf("/alpha lists the wrong tasks:\n%s", html)
	}
	// Live: a change to the alpha task reaches the open page.
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+alpha, token, map[string]any{"title": "alpha renamed"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#coded`, "alpha renamed", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	// Live: a new task for alpha joins the open page through the broker,
	// and one for another code does not. The broker cannot bind {:code}, so
	// the page's own recheck applies the filter. Codes are unique, so the
	// old alpha task moves to another code first.
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+alpha, token, map[string]any{"code": "alpha-old"})
	// The page drops the moved task live; wait for that before adding.
	if err := chromedp.Run(b.ctx, e2etest.WaitForCount(`#coded li`, 0, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	s.addCodedTask(t, "gamma new", "gamma")
	s.addCodedTask(t, "alpha new", "alpha")
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#coded`, "alpha new", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, "gamma new") {
		t.Fatalf("/alpha shows the gamma task:\n%s", html)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Click(`#about`, chromedp.ByQuery),
		e2etest.WaitForText(`#about-code`, "About alpha", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	// PocketBase's own routes still answer beside the {code} folder.
	for _, p := range []string{"/api/health", "/_/"} {
		if got := httpStatus(t, s, p); got != http.StatusOK {
			t.Errorf("%s = %d, want 200", p, got)
		}
	}
}

// TestPathParam_NotFound: a Required query that finds no row makes the page
// a 404, for an unknown code and for a visitor who may not see the row. A
// path value that would widen the filter if it were pasted in, such as
// x' || code != 'x, is bound as a value and finds nothing too.
func TestPathParam_NotFound(t *testing.T) {
	s := startPathServer(t)
	s.addCodedTask(t, "alpha task", "alpha")
	token, _ := s.signInAPI(t, "users", alice, alicePw)
	signedIn := &http.Cookie{Name: "pb_auth", Value: token}
	for _, c := range []struct {
		path    string
		cookies []*http.Cookie
		want    int
	}{
		{"/alpha", []*http.Cookie{signedIn}, http.StatusOK},
		{"/alpha/about", []*http.Cookie{signedIn}, http.StatusOK},
		{"/nosuch", []*http.Cookie{signedIn}, http.StatusNotFound},
		{"/alpha", nil, http.StatusNotFound}, // the list rule hides alice's task
		{"/" + url.PathEscape("x' || code != 'x"), []*http.Cookie{signedIn}, http.StatusNotFound},
	} {
		if got := httpStatus(t, s, c.path, c.cookies...); got != c.want {
			t.Errorf("%s (signed in: %v) = %d, want %d", c.path, c.cookies != nil, got, c.want)
		}
	}
}

// TestPathParam_QueryParams: a page shows a query parameter of its address
// as .QueryParams.<name>, its first value only (even when empty), escaped. It keeps it after
// the WebSocket connects, because the client opens the socket on the page's
// own address with the query, and Mount reads it again there.
func TestPathParam_QueryParams(t *testing.T) {
	s := startPathServer(t)
	s.addCodedTask(t, "alpha task", "alpha")
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ query, want string }{
		{"?from=list&from=other", "list"},
		{"?from=&from=other", ""},
		{"?from=" + url.QueryEscape("<b>x</b>"), "<b>x</b>"},
		{"", ""},
	} {
		var bold int
		if err := chromedp.Run(b.ctx,
			chromedp.Navigate(chromeURL(s, "/alpha/about"+c.query)),
			e2etest.WaitForText(`#about-code`, "About alpha", 10*time.Second),
			waitReady(),
			chromedp.Evaluate(`document.querySelectorAll('#from b').length`, &bold),
		); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
		var got string
		if err := chromedp.Run(b.ctx, chromedp.Text(`#from`, &got, chromedp.ByQuery)); err != nil {
			t.Fatal(err)
		}
		if got != c.want || bold != 0 {
			t.Errorf("/alpha/about%s: #from = %q (%d <b>), want %q as text\n%s", c.query, got, bold, c.want, bodyHTML(t, b.ctx))
		}
	}
}
