package e2e_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

func openTasks(t *testing.T, b *browser, s *server, email, password string) {
	t.Helper()
	openPage(t, b, s, email, password, "tasks")
}

// openPage signs in and opens /<name>, whose list has the id name.
func openPage(t *testing.T, b *browser, s *server, email, password, name string) {
	t.Helper()
	if err := signIn(b.ctx, s, email, password); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/"+name)),
		chromedp.WaitVisible(`#`+name, chromedp.ByQuery),
		waitReady(),
	); err != nil {
		t.Fatal(err)
	}
}

func (s *server) addTask(t *testing.T, token, owner, title string) string {
	t.Helper()
	rec := s.api(t, http.MethodPost, "/api/collections/tasks/records", token,
		map[string]any{"title": title, "owner": owner})
	return rec["id"].(string)
}

// TestRules_ListRuleScopesLivePage: alice and bob each see only their own
// tasks, on load and live. No WebSocket frame to bob carries a task of
// alice (S5).
func TestRules_ListRuleScopesLivePage(t *testing.T) {
	s := startServer(t)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	bobTok, bobID := s.signInAPI(t, "users", bob, bobPw)
	s.addTask(t, aliceTok, aliceID, "alice-before")
	s.addTask(t, bobTok, bobID, "bob-before")

	alloc := startChrome(t)
	ab, bb := newBrowser(t, alloc), newBrowser(t, alloc)
	openTasks(t, ab, s, alice, alicePw)
	openTasks(t, bb, s, bob, bobPw)

	s.addTask(t, aliceTok, aliceID, "alice-live")
	s.addTask(t, bobTok, bobID, "bob-live")
	if err := chromedp.Run(ab.ctx, e2etest.WaitForText(`#tasks`, "alice-live", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(bb.ctx, e2etest.WaitForText(`#tasks`, "bob-live", 10*time.Second)); err != nil {
		t.Fatal(err)
	}

	aliceHTML, bobHTML := bodyHTML(t, ab.ctx), bodyHTML(t, bb.ctx)
	if !strings.Contains(aliceHTML, "alice-before") || strings.Contains(aliceHTML, "bob-") {
		t.Errorf("alice's page:\n%s", aliceHTML)
	}
	if !strings.Contains(bobHTML, "bob-before") || strings.Contains(bobHTML, "alice-") {
		t.Errorf("bob's page:\n%s", bobHTML)
	}
	bb.assertNoFrame(t, "tab1", "alice-")
}

// TestRules_ForgedSessionCookieSeesNothing: a signed-out browser that sets
// livetemplate-id to alice's ID (or her session group) gets none of her
// tasks.
func TestRules_ForgedSessionCookieSeesNothing(t *testing.T) {
	s := startServer(t)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	s.addTask(t, aliceTok, aliceID, "alice-secret")

	b := newBrowser(t, startChrome(t))
	for _, forged := range []string{aliceID, "user:" + aliceID} {
		err := chromedp.Run(b.ctx,
			network.SetCookie("livetemplate-id", forged).WithDomain("host.docker.internal").WithPath("/"),
			chromedp.Navigate(chromeURL(s, "/tasks")),
			chromedp.WaitVisible(`#tasks`, chromedp.ByQuery),
			waitReady(),
		)
		if err != nil {
			t.Fatal(err)
		}
		s.addTask(t, aliceTok, aliceID, "alice-live-"+forged)
		time.Sleep(500 * time.Millisecond)
		if html := bodyHTML(t, b.ctx); strings.Contains(html, "alice-") {
			t.Errorf("forged cookie %q sees alice's tasks:\n%s", forged, html)
		}
	}
	b.assertNoFrame(t, "tab1", "alice-")
}

// TestLive_DashboardEditPushes: a superuser edit through the REST API, which
// is what the dashboard calls, updates the open page with no reload (S6).
func TestLive_DashboardEditPushes(t *testing.T) {
	s := startServer(t)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	id := s.addTask(t, aliceTok, aliceID, "before-edit")

	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)
	s.api(t, http.MethodPatch, "/api/collections/tasks/records/"+id, adminTok, map[string]any{"title": "after-edit"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#tasks`, "after-edit", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	s.api(t, http.MethodDelete, "/api/collections/tasks/records/"+id, adminTok, nil)
	if err := chromedp.Run(b.ctx, waitNoText(`#tasks`, "after-edit", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
}

// TestLive_NewCollectionListed: a collection made in the dashboard has a
// live page at /<name> with no file or Go code (S2). On the users page,
// alice sees bob's row but not his hidden email, as the REST API would.
func TestLive_NewCollectionListed(t *testing.T) {
	s := startServer(t, "PB_USERS_LIST_RULE=@request.auth.id != ''")
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPost, "/api/collections", adminTok, map[string]any{
		"name": "notes", "type": "base", "listRule": "", "viewRule": "",
		"fields": []map[string]any{{"name": "body", "type": "text"}},
	})
	s.api(t, http.MethodPost, "/api/collections/notes/records", adminTok, map[string]any{"body": "first-note"})

	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/notes")),
		e2etest.WaitForText(`table`, "first-note", 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatal(err)
	}
	s.api(t, http.MethodPost, "/api/collections/notes/records", adminTok, map[string]any{"body": "second-note"})
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`table`, "second-note", 10*time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/users")),
		e2etest.WaitForCount(`tbody tr`, 2, 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	html := bodyHTML(t, b.ctx)
	for _, leak := range []string{bob, "tokenKey", "password", "$2a$"} {
		if strings.Contains(html, leak) {
			t.Errorf("users page shows %q:\n%s", leak, html)
		}
	}
}

// TestLive_TransactionRollbackShowsNothing: a batch that fails rolls back,
// and the open page never shows its rows, because the broker sends only
// committed changes.
func TestLive_TransactionRollbackShowsNothing(t *testing.T) {
	s := startServer(t)
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	s.api(t, http.MethodPatch, "/api/settings", adminTok, map[string]any{
		"batch": map[string]any{"enabled": true, "maxRequests": 10, "timeout": 3},
	})

	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)

	req, _ := http.NewRequest(http.MethodPost, s.url("/api/batch"), strings.NewReader(`{"requests":[
		{"method":"POST","url":"/api/collections/tasks/records","body":{"title":"rolled-back","owner":"`+aliceID+`"}},
		{"method":"POST","url":"/api/collections/tasks/records","body":{"title":"","owner":"`+aliceID+`"}}
	]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", aliceTok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Fatalf("batch status %d, want a failure", resp.StatusCode)
	}

	s.addTask(t, aliceTok, aliceID, "committed")
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#tasks`, "committed", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, "rolled-back") {
		t.Errorf("page shows a rolled-back row:\n%s", html)
	}
	b.assertNoFrame(t, "tab1", "rolled-back")
}

// TestLive_PasswordChangeEndsOtherSessions: a password change made
// elsewhere closes alice's open page at once. The client reconnects on its
// next heartbeat (every 20s), and the page then shows her signed out.
func TestLive_PasswordChangeEndsOtherSessions(t *testing.T) {
	s := startServer(t)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	s.addTask(t, aliceTok, aliceID, "alice-task")

	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#tasks`, "alice-task", 10*time.Second)); err != nil {
		t.Fatal(err)
	}

	const newPw = "alice-new-password"
	s.api(t, http.MethodPatch, "/api/collections/users/records/"+aliceID, aliceTok, map[string]any{
		"oldPassword": alicePw, "password": newPw, "passwordConfirm": newPw,
	})
	if !b.waitClosed("tab1", 5*time.Second) {
		t.Fatal("the page's WebSocket did not close after the password change")
	}
	if err := chromedp.Run(b.ctx,
		e2etest.WaitForText(`nav`, "Sign in", 30*time.Second),
		waitNoText(`#tasks`, "alice-task", 5*time.Second),
	); err != nil {
		t.Fatal(err)
	}
}

// TestLive_NewTokenSecretEndsSessions: a new token secret of the users
// collection ends every sign-in made under the old one. An open page
// closes at once, and when its client reconnects the page shows the user
// signed out, with none of their rows.
func TestLive_NewTokenSecretEndsSessions(t *testing.T) {
	s := startServer(t)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	s.addTask(t, aliceTok, aliceID, "alice-task")

	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)
	if err := chromedp.Run(b.ctx, e2etest.WaitForText(`#tasks`, "alice-task", 10*time.Second)); err != nil {
		t.Fatal(err)
	}

	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/collections/users", adminTok, map[string]any{
		"authToken": map[string]any{"secret": strings.Repeat("new-secret-", 5)},
	})
	if !b.waitClosed("tab1", 5*time.Second) {
		t.Fatal("the page's WebSocket did not close after the token secret changed")
	}
	if err := chromedp.Run(b.ctx,
		e2etest.WaitForText(`nav`, "Sign in", 30*time.Second),
		waitNoText(`#tasks`, "alice-task", 5*time.Second),
	); err != nil {
		t.Fatal(err)
	}
}

// TestAccounts_PasswordReset: the email link opens lvtpb's reset page, and
// the new password works. PocketBase's own link opens the dashboard, so
// the server has none here.
func TestAccounts_PasswordReset(t *testing.T) {
	s := startServer(t, "PB_DASHBOARD=false", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	requestReset := func() {
		t.Helper()
		if err := chromedp.Run(b.ctx,
			chromedp.Navigate(chromeURL(s, "/forgot-password")),
			chromedp.WaitVisible(`input[name="email"]`, chromedp.ByQuery),
			chromedp.SendKeys(`input[name="email"]`, alice, chromedp.ByQuery),
			chromedp.Click(`button[name="request-reset"]`, chromedp.ByQuery),
			e2etest.WaitForText(`body`, "a link to reset the password is on its way", 10*time.Second),
		); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second) // the email goes out in the background
	}
	emails := func() int { return strings.Count(s.log.String(), "MAIL to="+alice) }

	requestReset()
	link := emailedLink(t, s, alice, "reset-password")

	// A second request within 2 minutes sends no second email.
	requestReset()
	if n := emails(); n != 1 {
		t.Errorf("want 1 reset email within 2 minutes, got %d", n)
	}

	const newPw = "alice-reset-password"
	err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, link)),
		chromedp.WaitVisible(`button[name="reset-password"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, newPw, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="passwordConfirm"]`, newPw, chromedp.ByQuery),
		chromedp.Click(`button[name="reset-password"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Your password is saved", 10*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	// A reset never signs in by itself: the link may be for someone else's account.
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) || strings.Contains(html, "token=") {
		t.Errorf("after the reset:\n%s", html)
	}
	if err := signIn(b.ctx, s, alice, newPw); err != nil {
		t.Fatal(err)
	}

	// A finished reset clears the limit, as PocketBase's own confirm-reset
	// does, so the next request sends a new email.
	requestReset()
	if n := emails(); n != 2 {
		t.Errorf("want a new reset email after the reset, got %d emails in all", n)
	}
}

// TestRules_LockedCollectionHidden: a collection whose list rule is locked
// (superusers only) is a 404 at /<name>, like a missing one, so visitors
// cannot learn which collections exist.
func TestRules_LockedCollectionHidden(t *testing.T) {
	s := startServer(t)
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPost, "/api/collections", adminTok, map[string]any{
		"name": "secrets", "type": "base",
		"fields": []map[string]any{{"name": "title", "type": "text"}},
	})
	for path, want := range map[string]int{"/secrets": http.StatusNotFound, "/nosuch": http.StatusNotFound, "/tasks": http.StatusOK} {
		resp, err := http.Get(s.url(path))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}
