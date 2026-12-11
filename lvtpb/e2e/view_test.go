package e2e_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestView_SourceChangeUpdates: a page that shows a view collection
// updates when a record changes in the collection the view reads, here
// through the REST API, and never shows another user's rows.
func TestView_SourceChangeUpdates(t *testing.T) {
	s := startServer(t)
	tok, id := s.signInAPI(t, "users", alice, alicePw)
	s.addTask(t, tok, id, "first")
	b := newBrowser(t, startChrome(t))
	openPage(t, b, s, alice, alicePw, "titles")
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#titles`, "first", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}

	s.addTask(t, tok, id, "second")
	bobTok, bobID := s.signInAPI(t, "users", bob, bobPw)
	s.addTask(t, bobTok, bobID, "bobs")
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#titles`, "second", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, "bobs") {
		t.Errorf("alice's view shows bob's task:\n%s", html)
	}
	b.assertNoFrame(t, "tab1", "bobs")
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}
