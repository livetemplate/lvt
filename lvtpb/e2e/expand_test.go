package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestExpand_ViewRuleHides: bob sees alice's task on the board, but her
// user record stays out of the page, the HTML and every WebSocket frame,
// because the users view rule lets each user view only themselves.
func TestExpand_ViewRuleHides(t *testing.T) {
	s := startServer(t, "PB_TASKS_LIST_RULE=@request.auth.id != ''", "PB_USERS_VIEW_RULE=id = @request.auth.id")
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	s.api(t, http.MethodPatch, "/api/collections/users/records/"+aliceID, aliceTok, map[string]any{"name": "Alice Zed"})
	s.addTask(t, aliceTok, aliceID, "alice-task")

	alloc := startChrome(t)
	ab, bb := newBrowser(t, alloc), newBrowser(t, alloc)
	openPage(t, ab, s, alice, alicePw, "board")
	openPage(t, bb, s, bob, bobPw, "board")
	if err := chromedp.Run(ab.ctx, e2etest.WaitForText(`#board`, "Alice Zed", 10*time.Second)); err != nil {
		t.Fatalf("alice does not see her own name: %v\n%s", err, bodyHTML(t, ab.ctx))
	}

	s.addTask(t, aliceTok, aliceID, "alice-live")
	if err := chromedp.Run(bb.ctx, e2etest.WaitForText(`#board`, "alice-live", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, bb.ctx); !strings.Contains(html, "alice-task") || strings.Contains(html, "Alice Zed") || strings.Contains(html, alice) {
		t.Errorf("bob's board:\n%s", html)
	}
	bb.assertNoFrame(t, "tab1", "Alice Zed")
	bb.assertNoFrame(t, "tab1", alice)
}

// TestExpand_RelatedChangeUpdatesRow: when the dashboard renames alice, the
// open board shows the new name on her task with no reload, though no task
// changed. Bob may view alice, but not her email, which she has not made
// visible.
func TestExpand_RelatedChangeUpdatesRow(t *testing.T) {
	s := startServer(t, "PB_TASKS_LIST_RULE=@request.auth.id != ''", "PB_USERS_VIEW_RULE=")
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/collections/users/records/"+aliceID, aliceTok, map[string]any{"name": "Alice Zed"})
	s.addTask(t, aliceTok, aliceID, "alice-task")

	b := newBrowser(t, startChrome(t))
	openPage(t, b, s, bob, bobPw, "board")
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#board`, "Alice Zed", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	s.api(t, http.MethodPatch, "/api/collections/users/records/"+aliceID, adminTok, map[string]any{"name": "Alice Renamed"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#board`, "Alice Renamed", 10*time.Second)); err != nil {
		t.Fatalf("the rename did not reach the board: %v\n%s", err, bodyHTML(t, b.ctx))
	}
	b.assertNoFrame(t, "tab1", alice)
	if html := bodyHTML(t, b.ctx); strings.Contains(html, alice) {
		t.Errorf("bob's board shows alice's hidden email:\n%s", html)
	}
}
