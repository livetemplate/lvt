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

// waitTickets waits until the page lists n tickets.
func waitTickets(t *testing.T, b *browser, n int) {
	t.Helper()
	if err := chromedp.Run(b.ctx, e2etest.WaitForCount(`#tickets li`, n, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// takeNumber opens the tickets page and takes a number, and waits until
// the post's redirect shows the visitor signed in as a guest.
func takeNumber(t *testing.T, s *server, b *browser) {
	t.Helper()
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/tickets")),
		chromedp.WaitVisible(`#take`, chromedp.ByQuery),
		chromedp.Click(`#take`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	waitWho(t, b, "guests")
}

// waitWho waits until the page says who is signed in: "guests", "users" or
// "nobody".
func waitWho(t *testing.T, b *browser, want string) {
	t.Helper()
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#who`, want, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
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
	takeNumber(t, s, ana)
	waitTickets(t, ana, 2)

	takeNumber(t, s, ben)
	waitTickets(t, ben, 1)

	if err := chromedp.Run(ana.ctx, chromedp.Reload(), waitReady()); err != nil {
		t.Fatal(err)
	}
	waitTickets(t, ana, 2)
	// The sign-in cookie outlives the tab: it lasts as long as the token.
	var cookies []*network.Cookie
	if err := chromedp.Run(ana.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = network.GetCookies().Do(ctx)
		return err
	})); err != nil {
		t.Fatal(err)
	}
	for _, c := range cookies {
		if c.Name == "pb_auth" && c.Session {
			t.Error("a guest's sign-in cookie ends with the browser session")
		}
	}
	if got := guestCount(t, s); got != 2 {
		t.Errorf("%d guests, want 2: one per visitor", got)
	}
	// A guest shows as signed out in the layout: no email, a sign-in link.
	html := bodyHTML(t, ana.ctx)
	if strings.Contains(html, `data-testid="auth-email"`) || !strings.Contains(html, `href="/signin"`) {
		t.Error("the layout shows a guest as a signed-in user")
	}
}

// TestGuest_SignInOnPageLoad: opening a link signs the visitor in from
// Mount, with no tap, and the redirect shows their ticket. Opening it again
// keeps the same guest and ticket. With JavaScript off it works the same,
// because the sign-in is part of the page load.
func TestGuest_SignInOnPageLoad(t *testing.T) {
	s := startServer(t, "PB_GUESTS=true")
	alloc := startChrome(t)
	for _, js := range []bool{true, false} {
		t.Run(fmt.Sprintf("js=%v", js), func(t *testing.T) { signInOnPageLoad(t, s, newBrowser(t, alloc), js) })
	}
	if got := guestCount(t, s); got != 2 {
		t.Errorf("%d guests, want 2: one per browser", got)
	}
}

func signInOnPageLoad(t *testing.T, s *server, b *browser, js bool) {
	t.Helper()
	if !js {
		if err := chromedp.Run(b.ctx, emulation.SetScriptExecutionDisabled(true)); err != nil {
			t.Fatal(err)
		}
	}
	var url string
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/tickets?welcome=1")),
		chromedp.WaitVisible(`#tickets`, chromedp.ByQuery),
		chromedp.Location(&url),
	); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(url, "welcome") {
		t.Errorf("js=%v: Mount did not redirect: at %s", js, url)
	}
	waitWho(t, b, "guests")
	waitTickets(t, b, 1)

	if err := chromedp.Run(b.ctx, chromedp.Navigate(chromeURL(s, "/tickets?welcome=1")), chromedp.WaitVisible(`#tickets`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	waitWho(t, b, "guests")
	waitTickets(t, b, 1)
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
	s.addTask(t, token, id, "staff only")

	alloc := startChrome(t)
	guest, staff := newBrowser(t, alloc), newBrowser(t, alloc)
	takeNumber(t, s, guest)
	if err := chromedp.Run(guest.ctx, chromedp.Navigate(chromeURL(s, "/tasks")), chromedp.WaitVisible(`#tasks`, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bodyHTML(t, guest.ctx), "staff only") {
		t.Error("a guest sees a row that the list rule keeps for users")
	}
	openTasks(t, staff, s, alice, alicePw)
	if err := chromedp.Run(staff.ctx, e2etest.WaitForCount(`#tasks li`, 1, 10*time.Second)); err != nil {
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
	if err := chromedp.Run(b.ctx, chromedp.Reload()); err != nil {
		t.Fatal(err)
	}
	waitWho(t, b, "nobody")
	waitTickets(t, b, 0)
}
