package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

// ticketCount is the number of tickets the page lists.
func ticketCount(t *testing.T, b *browser) int {
	t.Helper()
	var n int
	if err := chromedp.Run(b.ctx, chromedp.Evaluate(`document.querySelectorAll('#tickets li').length`, &n)); err != nil {
		t.Fatal(err)
	}
	return n
}

// waitTickets waits until the page lists n tickets.
func waitTickets(t *testing.T, b *browser, n int) {
	t.Helper()
	sel := fmt.Sprintf(`#tickets li:nth-child(%d)`, n)
	if n == 0 {
		if got := ticketCount(t, b); got != 0 {
			t.Fatalf("the page lists %d tickets, want none", got)
		}
		return
	}
	if err := chromedp.Run(b.ctx, chromedp.WaitVisible(sel, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if got := ticketCount(t, b); got != n {
		t.Fatalf("the page lists %d tickets, want %d", got, n)
	}
}

func takeNumber(t *testing.T, s *server, b *browser) {
	t.Helper()
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/tickets")),
		chromedp.WaitVisible(`#take`, chromedp.ByQuery),
		chromedp.Click(`#take`, chromedp.ByQuery),
		chromedp.WaitVisible(`#tickets li`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
}

func whoText(t *testing.T, b *browser) string {
	t.Helper()
	var who string
	if err := chromedp.Run(b.ctx, chromedp.Text(`#who`, &who, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(who)
}

// guestCount is the number of guest records, read as the superuser.
func guestCount(t *testing.T, s *server) int {
	t.Helper()
	token, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	res := s.api(t, http.MethodGet, "/api/collections/guests/records", token, nil)
	n, _ := res["totalItems"].(float64)
	return int(n)
}

// TestGuest_TakeNumber: a visitor with no account takes a number and is
// signed in as a guest; a second number keeps the same guest; another
// visitor sees only their own ticket; a reload keeps the sign-in.
func TestGuest_TakeNumber(t *testing.T) {
	s := startServer(t, "PB_GUESTS=true")
	alloc := startChrome(t)
	ana, ben := newBrowser(t, alloc), newBrowser(t, alloc)

	takeNumber(t, s, ana)
	waitTickets(t, ana, 1)
	if got := whoText(t, ana); got != "guests" {
		t.Fatalf("after taking a number the page is signed in as %q, want guests", got)
	}
	takeNumber(t, s, ana)
	waitTickets(t, ana, 2)

	takeNumber(t, s, ben)
	waitTickets(t, ben, 1)

	if err := chromedp.Run(ana.ctx, chromedp.Reload(), chromedp.WaitVisible(`#tickets li`, chromedp.ByQuery), waitReady()); err != nil {
		t.Fatal(err)
	}
	waitTickets(t, ana, 2)
	if got := guestCount(t, s); got != 2 {
		t.Errorf("%d guests, want 2: one per visitor", got)
	}
	// A guest shows as signed out in the layout: no email, a sign-in link.
	html := bodyHTML(t, ana.ctx)
	if strings.Contains(html, `data-testid="auth-email"`) || !strings.Contains(html, `href="/signin"`) {
		t.Error("the layout shows a guest as a signed-in user")
	}
}

// TestGuest_TakeNumberWithoutJS: the form posts and the cookie is set with
// JavaScript off too.
func TestGuest_TakeNumberWithoutJS(t *testing.T) {
	s := startServer(t, "PB_GUESTS=true")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
		t.Fatal(err)
	}
	takeNumber(t, s, b)
	waitTickets(t, b, 1)
	takeNumber(t, s, b)
	waitTickets(t, b, 2)
}

// TestGuest_CannotSeeStaffRows: a rule on @request.auth.collectionName
// keeps a guest out of rows meant for users.
func TestGuest_CannotSeeStaffRows(t *testing.T) {
	s := startServer(t, "PB_GUESTS=true", "PB_TASKS_LIST_RULE=@request.auth.collectionName = 'users'")
	token, id := s.signInAPI(t, "users", alice, alicePw)
	s.api(t, http.MethodPost, "/api/collections/tasks/records", token, map[string]any{"title": "staff only", "owner": id})

	alloc := startChrome(t)
	guest, staff := newBrowser(t, alloc), newBrowser(t, alloc)
	takeNumber(t, s, guest)
	if err := chromedp.Run(guest.ctx, chromedp.Navigate(chromeURL(s, "/tasks")), chromedp.WaitVisible(`#tasks`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bodyHTML(t, guest.ctx), "staff only") {
		t.Error("a guest sees a row that the list rule keeps for users")
	}
	if err := signIn(staff.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(staff.ctx, chromedp.Navigate(chromeURL(s, "/tasks")), chromedp.WaitVisible(`#tasks li`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
}

// TestGuest_SignInExpires: when the guest collection's token runs out, the
// next page load is signed out and shows none of the guest's tickets.
func TestGuest_SignInExpires(t *testing.T) {
	s := startServer(t, "PB_GUESTS=true", "PB_GUEST_TOKEN_SECONDS=10") // PocketBase's shortest
	b := newBrowser(t, startChrome(t))
	takeNumber(t, s, b)
	waitTickets(t, b, 1)
	time.Sleep(11 * time.Second)
	if err := chromedp.Run(b.ctx, chromedp.Reload(), chromedp.WaitVisible(`#who`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if got := whoText(t, b); got != "nobody" {
		t.Errorf("after the token ran out the page is signed in as %q", got)
	}
	waitTickets(t, b, 0)
}
