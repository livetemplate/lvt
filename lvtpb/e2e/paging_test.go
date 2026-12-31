package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestPaging_ShowMore: a list with a page size of 20 shows 20 of 45 rows,
// then 40, then all 45 with no button. Each step sends only the new rows,
// not the ones already shown.
func TestPaging_ShowMore(t *testing.T) {
	s := startServer(t, "PB_TEST_ROUTES=true")
	tok, id := s.signInAPI(t, "users", alice, alicePw)
	for i := 1; i <= 45; i++ {
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok,
			map[string]any{"title": fmt.Sprintf("t%02d", i), "owner": id})
	}
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	count := func(want int) chromedp.Action {
		return e2etest.WaitFor(fmt.Sprintf(`document.querySelectorAll("#paged li").length === %d`, want), 10*time.Second)
	}
	more := `button[name="show-more"]`
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/paged")),
		waitReady(),
		count(20),
		e2etest.WaitForText(`#paged li:last-child`, "t20", 5*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	subscribers := brokerClients(t, s)
	before := len(b.framesReceived("tab1"))
	if err := chromedp.Run(b.ctx, chromedp.Click(more, chromedp.ByQuery), count(40)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	for _, f := range b.framesReceived("tab1")[before:] {
		if strings.Contains(f, `"t01"`) || strings.Contains(f, `>t01<`) {
			t.Errorf("show more resent a row already shown: %s", f)
		}
	}
	if err := chromedp.Run(b.ctx, chromedp.Click(more, chromedp.ByQuery), count(45),
		e2etest.WaitFor(`!document.querySelector('button[name="show-more"]')`, 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	// Each "Show more" replaces the list's subscriber; none is left behind.
	for deadline := time.Now().Add(5 * time.Second); brokerClients(t, s) != subscribers && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
	}
	if got := brokerClients(t, s); got != subscribers {
		t.Errorf("realtime subscribers: %d after two clicks, want %d as before", got, subscribers)
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}

// TestPaging_ShowMoreInTwoTabs: "Show more" in one tab changes nothing in the
// visitor's other tab. Both lists stay live.
func TestPaging_ShowMoreInTwoTabs(t *testing.T) {
	s := startServer(t)
	tok, id := s.signInAPI(t, "users", alice, alicePw)
	for i := 1; i <= 25; i++ {
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok,
			map[string]any{"title": fmt.Sprintf("t%02d", i), "owner": id})
	}
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	second, cancel := chromedp.NewContext(b.ctx)
	defer cancel()
	b.listen(second, "tab2")
	count := func(want int) chromedp.Action {
		return e2etest.WaitFor(fmt.Sprintf(`document.querySelectorAll("#paged li").length === %d`, want), 10*time.Second)
	}
	for _, tab := range []context.Context{b.ctx, second} {
		if err := chromedp.Run(tab, network.Enable(), chromedp.Navigate(chromeURL(s, "/paged")), waitReady(), count(20)); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, tab))
		}
	}
	if err := chromedp.Run(b.ctx, chromedp.Click(`button[name="show-more"]`, chromedp.ByQuery), count(25)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	// The new row is the first one of both lists.
	s.api(t, http.MethodPost, "/api/collections/tasks/records", tok, map[string]any{"title": "t00", "owner": id})
	for tab, want := range map[context.Context]int{b.ctx: 26, second: 20} {
		if err := chromedp.Run(tab, e2etest.WaitForText("#paged li:first-child", "t00", 10*time.Second), count(want)); err != nil {
			t.Fatalf("want t00 and %d rows: %v\n%s", want, err, bodyHTML(t, tab))
		}
	}
}

// brokerClients is the app's number of realtime subscribers.
func brokerClients(t *testing.T, s *server) int {
	t.Helper()
	res, err := http.Get(s.url("/test/broker-clients"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var n int
	if _, err := fmt.Fscan(res.Body, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPaging_ShowMoreWithJavaScriptOff: with JavaScript off, "Show more"
// is a plain form post, and the page it redirects to shows the next page.
func TestPaging_ShowMoreWithJavaScriptOff(t *testing.T) {
	s := startServer(t)
	tok, id := s.signInAPI(t, "users", alice, alicePw)
	for i := 1; i <= 25; i++ {
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok,
			map[string]any{"title": fmt.Sprintf("t%02d", i), "owner": id})
	}
	b := newBrowser(t, startChrome(t))
	count := func(want int) chromedp.Action {
		return e2etest.WaitFor(fmt.Sprintf(`document.querySelectorAll("#paged li").length === %d`, want), 10*time.Second)
	}
	if err := chromedp.Run(b.ctx,
		emulation.SetScriptExecutionDisabled(true),
		fillSignIn(s, alice, alicePw),
		chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
		chromedp.Navigate(chromeURL(s, "/paged")),
		count(20),
		chromedp.Click(`button[name="show-more"]`, chromedp.ByQuery),
		count(25),
		// The address has the rows shown: a reload shows them all again.
		chromedp.Reload(),
		count(25),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestMoreInTheAddress: the address holds how many rows each list shows. So
// they stay after a reload, a break and Back, with and without JavaScript.
func TestMoreInTheAddress(t *testing.T) {
	const tasks = 60
	seed := func(t *testing.T, s *server) {
		tok, id := s.signInAPI(t, "users", alice, alicePw)
		for i := 1; i <= tasks; i++ {
			s.api(t, http.MethodPost, "/api/collections/tasks/records", tok,
				map[string]any{"title": fmt.Sprintf("t%02d", i), "owner": id})
		}
	}
	shows := func(paged, latest int, search string) chromedp.Action {
		return e2etest.WaitFor(fmt.Sprintf(`document.querySelectorAll("#paged li").length === %d &&
			document.querySelectorAll("#latest li").length === %d && location.search === %q`, paged, latest, search), 10*time.Second)
	}
	run := func(t *testing.T, b *browser, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(b.ctx, actions...); err != nil {
			var at string
			_ = chromedp.Run(b.ctx, chromedp.Location(&at))
			t.Fatalf("%v at %s\n%s", err, at, bodyHTML(t, b.ctx))
		}
	}
	// otherForm posts a form that has nothing to do with the lists.
	otherForm := func(t *testing.T, s *server, b *browser, after, then chromedp.Action) {
		t.Helper()
		tok, id := s.signInAPI(t, "users", alice, alicePw)
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok, map[string]any{"title": "s99", "owner": id, "done": true})
		run(t, b, chromedp.Reload(), e2etest.WaitForText("#paged li:first-child", "s99", 10*time.Second), after,
			chromedp.Click(`button[name="clear-done"]`, chromedp.ByQuery),
			e2etest.WaitForText("body", "Cleared 1 tasks", 10*time.Second),
			e2etest.WaitForText("#paged li:first-child", "t01", 10*time.Second), then, chromedp.Reload(), then)
	}
	click := func(id string) chromedp.Action { return chromedp.Click(id, chromedp.ByQuery) }
	reload := chromedp.Reload()

	t.Run("live", func(t *testing.T) {
		s := startServer(t, "PB_TEST_ROUTES=true")
		seed(t, s)
		b := newBrowser(t, startChrome(t))
		if err := signIn(b.ctx, s, alice, alicePw); err != nil {
			t.Fatal(err)
		}
		// The test closes the page's WebSocket through this list.
		run(t, b, chromedp.ActionFunc(func(ctx context.Context) error {
			_, err := page.AddScriptToEvaluateOnNewDocument(`window.sockets = []; window.WebSocket = class extends WebSocket {
				constructor(...args) { super(...args); window.sockets.push(this); }
			}`).Do(ctx)
			return err
		}))
		run(t, b, chromedp.Navigate(chromeURL(s, "/more")), waitReady(), shows(20, 10, ""))
		// A link sends only the new rows, and loads no page.
		before := len(b.framesReceived("tab1"))
		run(t, b, chromedp.Evaluate(`window.same = true`, nil),
			click("#paged-more"), shows(40, 10, "?shown.paged=40"),
			click("#latest-more"), shows(40, 20, "?shown.latest=20&shown.paged=40"),
			e2etest.WaitFor(`window.same === true`, time.Second))
		for _, f := range b.framesReceived("tab1")[before:] {
			if strings.Contains(f, `"t01"`) {
				t.Errorf("the link sent a row that the page has: %s", f)
			}
		}
		run(t, b, reload, waitReady(), shows(40, 20, "?shown.latest=20&shown.paged=40"))

		// A break: the page connects again, and its list is live. The
		// client sees this break at its next heartbeat, after up to 20 s.
		run(t, b, chromedp.Evaluate(`window.sockets.at(-1).close()`, nil),
			e2etest.WaitFor(`window.sockets.length === 2 && window.sockets[1].readyState === 1`, 40*time.Second))
		tok, id := s.signInAPI(t, "users", alice, alicePw)
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok, map[string]any{"title": "t00", "owner": id})
		run(t, b, e2etest.WaitForText("#paged li:first-child", "t00", 10*time.Second),
			shows(40, 20, "?shown.latest=20&shown.paged=40"))

		// Back and Forward between two such addresses load the page.
		run(t, b, chromedp.Evaluate(`window.same = true`, nil),
			chromedp.NavigateBack(), shows(40, 10, "?shown.paged=40"),
			chromedp.NavigateBack(), shows(20, 10, ""), waitReady(),
			chromedp.NavigateForward(), shows(40, 10, "?shown.paged=40"), waitReady(),
			e2etest.WaitFor(`window.same === undefined`, time.Second))

		// The other parameters stay. A link without a number starts again.
		run(t, b, click("#milk"), shows(20, 10, "?q=milk+%26+tea"),
			click("#paged-more"), shows(40, 10, "?q=milk+%26+tea&shown.paged=40"),
			e2etest.WaitForText("#q", "milk & tea", 5*time.Second),
			click("#first"), shows(20, 10, ""))

		// On a WebSocket, the button leaves the address as it is. Remount
		// keeps its rows, and the next link has them.
		run(t, b, click(`button[name="show-more"]`), shows(40, 10, ""))
		if res, err := http.Post(s.url("/test/remount/more"), "", nil); err != nil {
			t.Fatal(err)
		} else {
			_ = res.Body.Close()
		}
		s.api(t, http.MethodPost, "/api/collections/tasks/records", tok, map[string]any{"title": "s99", "owner": id})
		run(t, b, e2etest.WaitForText("#paged li:first-child", "s99", 10*time.Second), shows(40, 10, ""),
			click("#latest-more"), shows(40, 20, "?shown.latest=20&shown.paged=40"))
	})

	t.Run("without a WebSocket", func(t *testing.T) {
		s := startServer(t, "LVT_WEBSOCKET_DISABLED=true")
		seed(t, s)
		b := newBrowser(t, startChrome(t))
		ready := e2etest.WaitFor(`window.liveTemplateClient?.isReady()`, 10*time.Second)
		run(t, b, fillSignIn(s, alice, alicePw), chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
			chromedp.Navigate(chromeURL(s, "/more")), shows(20, 10, ""),
			ready, click("#paged-more"), shows(40, 10, "?shown.paged=40"),
			click(`button[name="show-more"]`), shows(60, 10, "?shown.paged=60"),
			click("#latest-more"), shows(60, 20, "?shown.latest=20&shown.paged=60"),
			reload, shows(60, 20, "?shown.latest=20&shown.paged=60"), ready,
			chromedp.NavigateBack(), shows(60, 10, "?shown.paged=60"),
			click("#first"), shows(20, 10, ""), click("#paged-more"), shows(40, 10, "?shown.paged=40"))
		otherForm(t, s, b, ready, shows(40, 10, "?shown.paged=40"))
	})

	t.Run("without JavaScript", func(t *testing.T) {
		s := startServer(t)
		seed(t, s)
		b := newBrowser(t, startChrome(t))
		run(t, b, emulation.SetScriptExecutionDisabled(true), fillSignIn(s, alice, alicePw),
			chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
			chromedp.Navigate(chromeURL(s, "/more?q=milk")), shows(20, 10, "?q=milk"),
			click("#paged-more"), shows(40, 10, "?q=milk&shown.paged=40"),
			click("#latest-more"), shows(40, 20, "?q=milk&shown.latest=20&shown.paged=40"),
			click(`button[name="show-more"]`), shows(60, 20, "?q=milk&shown.latest=20&shown.paged=60"),
			reload, shows(60, 20, "?q=milk&shown.latest=20&shown.paged=60"),
			chromedp.NavigateBack(), shows(40, 20, "?q=milk&shown.latest=20&shown.paged=40"))
		otherForm(t, s, b, chromedp.Tasks{}, shows(40, 20, "?q=milk&shown.latest=20&shown.paged=40"))

		// A number that is no number, and a list that is not on the page.
		for query, paged := range map[string]int{
			"?shown.paged=abc": 20, "?shown.paged=-5": 20, "?shown.paged=1": 20, "?shown.other=40": 20,
			"?shown.paged=99999999999999999999999": tasks,
		} {
			run(t, b, chromedp.Navigate(chromeURL(s, "/more"+query)), shows(paged, 10, query))
		}
	})

	t.Run("no more than MaxRows", func(t *testing.T) {
		s := startServer(t, "PB_MAX_ROWS=30")
		seed(t, s)
		b := newBrowser(t, startChrome(t))
		if err := signIn(b.ctx, s, alice, alicePw); err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{"?shown.paged=60", "?shown.paged=99999999999999999999999"} {
			run(t, b, chromedp.Navigate(chromeURL(s, "/more"+query)), waitReady(), shows(30, 10, query),
				e2etest.WaitFor(`!document.querySelector("#paged-more")`, 5*time.Second))
		}
	})
}
