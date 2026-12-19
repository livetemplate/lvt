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

// TestPaging_ShowMoreInTwoTabs: "Show more" in one tab shows as many rows in
// the visitor's other tab, with no reload.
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
	if err := chromedp.Run(second, count(25)); err != nil {
		t.Fatalf("the second tab did not follow: %v\n%s", err, bodyHTML(t, second))
	}
	// The second tab's list is still live after it followed.
	s.api(t, http.MethodPost, "/api/collections/tasks/records", tok, map[string]any{"title": "t26", "owner": id})
	for _, tab := range []context.Context{b.ctx, second} {
		if err := chromedp.Run(tab, count(26)); err != nil {
			t.Fatalf("a new row did not arrive: %v\n%s", err, bodyHTML(t, tab))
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
		// The session keeps the rows shown: a reload shows them all again.
		chromedp.Reload(),
		count(25),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}
