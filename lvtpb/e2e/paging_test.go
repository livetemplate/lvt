package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestPaging_ShowMore: a list with a page size of 20 shows 20 of 45 rows,
// then 40, then all 45 with no button. Each step sends only the new rows,
// not the ones already shown.
func TestPaging_ShowMore(t *testing.T) {
	s := startServer(t)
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
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}
