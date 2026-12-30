package e2e_test

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// storeRows is the text of the three lists of storepages/store.tmpl: one
// without an element around it, one after a heading, and one in a ul.
const storeRows = `(() => {
	const texts = q => [...document.querySelectorAll(q)].map(e => e.textContent.replace("Finish", "").trim()).join(" ");
	return "open: " + texts("p.open") + "; finished: " + texts("h2 ~ p.finished") + "; all: " + texts("#store > li");
})()`

// TestStore_MountReads: a page whose Mount reads its lists with Go types
// starts empty, shows the writes of its user and of the API, and moves a row
// from one list to the other. Another user sees none of it.
func TestStore_MountReads(t *testing.T) {
	dir, err := filepath.Abs("testapp/storepages")
	if err != nil {
		t.Fatal(err)
	}
	s := startServer(t, "PAGES="+dir, "PB_STORE_PAGES=true")
	token, id := s.signInAPI(t, "users", alice, alicePw)
	alloc := startChrome(t)
	ab, bb := newBrowser(t, alloc), newBrowser(t, alloc)
	open := func(b *browser, email, password string) {
		t.Helper()
		if err := signIn(b.ctx, s, email, password); err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(b.ctx, chromedp.Navigate(chromeURL(s, "/store")), chromedp.WaitVisible("#add", chromedp.ByQuery), waitReady()); err != nil {
			t.Fatal(err)
		}
	}
	open(ab, alice, alicePw)
	open(bb, bob, bobPw)

	shows := func(b *browser, what, want string) {
		t.Helper()
		if err := chromedp.Run(b.ctx, e2etest.WaitFor(fmt.Sprintf("%s === %q", storeRows, want), 10*time.Second)); err != nil {
			var got string
			_ = chromedp.Run(b.ctx, chromedp.Evaluate(storeRows, &got))
			t.Fatalf("%s: the page shows %q, want %q: %v\n%s", what, got, want, err, bodyHTML(t, b.ctx))
		}
	}
	shows(ab, "the first load", "open: ; finished: ; all: ")
	if err := chromedp.Run(ab.ctx,
		chromedp.SendKeys("#add input", "a-form", chromedp.ByQuery),
		chromedp.Click("#add button", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	shows(ab, "a row of the form", "open: a-form; finished: ; all: a-form")
	first := s.addTask(t, token, id, "b-api")
	shows(ab, "a row of the API", "open: a-form b-api; finished: ; all: b-api a-form")
	if err := chromedp.Run(ab.ctx, chromedp.Click("#store > li:last-child button", chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	shows(ab, "a row that moves", "open: b-api; finished: a-form; all: b-api a-form")
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+first, token, map[string]any{"done": true})
	shows(ab, "the last row moves", "open: ; finished: a-form b-api; all: b-api a-form")
	s.api(t, http.MethodDelete, "/api/collections/tasks/records/"+first, token, nil)
	shows(ab, "a deleted row", "open: ; finished: a-form; all: a-form")
	if err := chromedp.Run(ab.ctx, chromedp.Reload(), waitReady()); err != nil {
		t.Fatal(err)
	}
	shows(ab, "a reload", "open: ; finished: a-form; all: a-form")

	shows(bb, "another user", "open: ; finished: ; all: ")
	for _, title := range []string{"a-form", "b-api"} {
		bb.assertNoFrame(t, "tab1", title)
	}
	if log := s.log.String(); strings.Contains(log, "lvtpb:") {
		t.Errorf("the server log has lvtpb warnings:\n%s", log)
	}
}
