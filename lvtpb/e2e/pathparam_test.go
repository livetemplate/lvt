package e2e_test

import (
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/gorilla/websocket"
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

// TestPathParam_QueryParamsByLink: a link that changes only the query of
// the page's own address updates .QueryParams. The client sends such a
// click as a navigate on the open WebSocket, not as a page load.
func TestPathParam_QueryParamsByLink(t *testing.T) {
	s := startPathServer(t)
	s.addCodedTask(t, "alpha task", "alpha")
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	var marker int
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/alpha/about?from=address")),
		e2etest.WaitForText(`#from`, "address", 10*time.Second),
		waitReady(),
		chromedp.Evaluate(`window.__marker = 1`, nil),
		chromedp.Click(`#to-link`, chromedp.ByQuery),
		e2etest.WaitForText(`#from`, "link", 10*time.Second),
		chromedp.Evaluate(`window.__marker || 0`, &marker),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if marker != 1 {
		t.Errorf("the link loaded the page again; want a navigate on the open socket")
	}
}

// touched counts the tasks the {code} page's Touch action made.
func (s *server) touched(t *testing.T, token string) int {
	t.Helper()
	res := s.api(t, http.MethodGet, "/api/collections/tasks/records?filter="+url.QueryEscape("title='touched'"), token, nil)
	n, _ := res["totalItems"].(float64)
	return int(n)
}

// TestRequired_GuardsActions: a Required query guards actions, not only
// page loads. A posted action and a WebSocket to a page whose Required
// query finds no row answer 404 and run nothing. On a page that was open
// when its row went away, the next action does not run, and the socket
// stays open. A Required query on a collection that does not exist makes
// its page a 404.
func TestRequired_GuardsActions(t *testing.T) {
	s := startPathServer(t)
	token, alpha := s.addCodedTask(t, "alpha task", "alpha")
	signedIn := &http.Cookie{Name: "pb_auth", Value: token}

	// A posted action to a page nobody can load.
	form := url.Values{"lvt-action": {"touch"}, "n": {"1"}}
	req, err := http.NewRequest(http.MethodPost, s.url("/nosuch"), strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", s.url(""))
	req.AddCookie(signedIn)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("POST /nosuch = %d, want 404", resp.StatusCode)
	}

	// A WebSocket to it.
	header := http.Header{}
	header.Add("Cookie", signedIn.String())
	header.Set("Origin", s.url(""))
	wsURL := "ws" + strings.TrimPrefix(s.url("/nosuch"), "http")
	if ws, wsResp, err := websocket.DefaultDialer.Dial(wsURL, header); err == nil {
		ws.Close()
		t.Error("the WebSocket to /nosuch opened")
	} else if wsResp == nil || wsResp.StatusCode != http.StatusNotFound {
		t.Errorf("the WebSocket to /nosuch: %v, want a 404", err)
	}
	if n := s.touched(t, token); n != 0 {
		t.Fatalf("the refused requests ran the action %d times", n)
	}

	// The open page acts while its row is there, and not once it is gone.
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	touch := func(n string) {
		t.Helper()
		if err := chromedp.Run(b.ctx,
			chromedp.SetValue(`#n`, n, chromedp.ByID),
			chromedp.Click(`#touch`, chromedp.ByID),
		); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/alpha")),
		e2etest.WaitForCount(`#coded li`, 1, 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	touch("1")
	deadline := time.Now().Add(10 * time.Second)
	for s.touched(t, token) != 1 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if n := s.touched(t, token); n != 1 {
		t.Fatalf("the open page's action ran %d times, want 1\n%s", n, bodyHTML(t, b.ctx))
	}
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+alpha, token, map[string]any{"code": "alpha-old"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForCount(`#coded li`, 0, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	// The refusal arrives as a frame with the general error; only then is
	// "the action did not run" a fact and not a race.
	before := len(b.framesReceived("tab1"))
	touch("2")
	refused := false
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end) && !refused; time.Sleep(100 * time.Millisecond) {
		for _, f := range b.framesReceived("tab1")[before:] {
			if strings.Contains(f, `"_general"`) {
				refused = true
			}
		}
	}
	if !refused {
		t.Fatalf("no refusal frame after an action on a page whose row is gone\n%s", bodyHTML(t, b.ctx))
	}
	if n := s.touched(t, token); n != 1 {
		t.Errorf("an action on a page whose row is gone ran: %d touched, want 1", n)
	}
	var ready bool
	if err := chromedp.Run(b.ctx, chromedp.Evaluate(`window.liveTemplateClient.isReady()`, &ready)); err != nil || !ready {
		t.Errorf("the socket closed after a refused action: %v", err)
	}

	if got := httpStatus(t, s, "/alpha-old/ghost", signedIn); got != http.StatusNotFound {
		t.Errorf("a page with a Required query on a missing collection = %d, want 404", got)
	}
}
