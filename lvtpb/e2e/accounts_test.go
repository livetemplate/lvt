package e2e_test

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// emailedLink waits for the email to to with a link to page, from the
// server log, and returns the link's path and query.
func emailedLink(t *testing.T, s *server, to, page string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)MAIL to=` + regexp.QuoteMeta(to) + ` .*?href="[^"]*(/` + page + `\?token=[^"]+)"`)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if m := re.FindStringSubmatch(s.log.String()); m != nil {
			return strings.ReplaceAll(m[1], "&amp;", "&")
		}
	}
	t.Fatalf("no email to %s with a /%s link:\n%s", to, page, s.log.String())
	return ""
}

// user returns the users record with email, as a superuser sees it.
func (s *server) user(t *testing.T, email string) map[string]any {
	t.Helper()
	tok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	res := s.api(t, http.MethodGet, "/api/collections/users/records?filter="+url.QueryEscape("email='"+email+"'"), tok, nil)
	items, _ := res["items"].([]any)
	if len(items) != 1 {
		return nil
	}
	return items[0].(map[string]any)
}

// openOnly sends a plain GET for link, as a mail scanner does, follows no
// redirect, and returns the status and the Location header.
func openOnly(t *testing.T, s *server, link string) (int, string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Get(s.url(link))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Location")
}

// TestAccounts_VerifyBeforeFirstSignIn: with the auth rule
// "verified = true", sign-up sends the verification link, its button
// verifies the email without a sign-in, and then the user signs in. A
// wrong password sends no link. PocketBase's own link opens the dashboard,
// so the server has none here.
func TestAccounts_VerifyBeforeFirstSignIn(t *testing.T) {
	s := startServer(t, "PB_DASHBOARD=false", "PB_AUTH_RULE=verified = true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	const carol, carolPw = "carol@example.com", "carol-password"
	if err := chromedp.Run(b.ctx, signUp(s, carol, carolPw),
		e2etest.WaitForText(`body`, "Verify your email to sign in", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	link := emailedLink(t, s, carol, "confirm-verification")

	if err := chromedp.Run(b.ctx, fillSignIn(s, carol, "wrong-password"),
		e2etest.WaitForText(`body`, "Wrong email or password.", 10*time.Second),
	); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(s.log.String(), "MAIL to="+carol); n != 1 {
		t.Errorf("%d emails to carol, want 1: a wrong password must send none", n)
	}

	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, link)),
		chromedp.WaitVisible(`button[name="confirm-verification"]`, chromedp.ByQuery),
		chromedp.Click(`button[name="confirm-verification"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Your email is verified. Sign in.", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if err := signIn(b.ctx, s, carol, carolPw); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestAccounts_NoLinkAfterAHooksRefusal: a 403 from an app's own auth hook,
// which comes before PocketBase checks the password, sends no verification
// link, even with the right password of an unverified account.
func TestAccounts_NoLinkAfterAHooksRefusal(t *testing.T) {
	s := startServer(t, "PB_AUTH_RULE=verified = true", "PB_REFUSE_HOOK=true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	for _, pw := range []string{alicePw, "wrong-password"} {
		if err := chromedp.Run(b.ctx, fillSignIn(s, alice, pw),
			e2etest.WaitForText(`body`, "This account cannot sign in.", 10*time.Second),
		); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
	}
	if strings.Contains(s.log.String(), "MAIL to="+alice) {
		t.Errorf("a hook's refusal sent alice an email:\n%s", s.log.String())
	}
}

// TestAccounts_Verify: the account page sends a verification link, the link
// opens lvtpb's page, opening it alone changes nothing, and the button
// verifies the email.
func TestAccounts_Verify(t *testing.T) {
	s := startServer(t, "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Click(`[data-testid="auth-email"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`[data-testid="not-verified"]`, chromedp.ByQuery),
		chromedp.Click(`button[name="send-verification"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "A verification link is on its way", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	link := emailedLink(t, s, alice, "confirm-verification")

	openOnly(t, s, link)
	if s.user(t, alice)["verified"] == true {
		t.Fatal("opening the link verified the email without the button")
	}

	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, link)),
		chromedp.WaitVisible(`button[name="confirm-verification"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, "token=") {
		t.Errorf("the page shows the token:\n%s", html)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Click(`button[name="confirm-verification"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Your email is verified.", 10*time.Second),
		chromedp.WaitVisible(`[data-testid="account-email"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="not-verified"`) {
		t.Errorf("the account page still says not verified:\n%s", html)
	}
	if s.user(t, alice)["verified"] != true {
		t.Error("the email is not verified")
	}
}

// TestAccounts_ChangeEmail: the account page sends a link to the new
// address. Opening it alone changes nothing, a wrong password is refused,
// and the right one changes the email and signs the account out.
func TestAccounts_ChangeEmail(t *testing.T) {
	s := startServer(t, "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	const newEmail = "alice-new@example.com"
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/account")),
		chromedp.WaitVisible(`input[name="newEmail"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="newEmail"]`, newEmail, chromedp.ByQuery),
		chromedp.Click(`button[name="change-email"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "A link to confirm the change is on its way to "+newEmail, 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	link := emailedLink(t, s, newEmail, "confirm-email-change")

	openOnly(t, s, link)
	if s.user(t, alice) == nil {
		t.Fatal("opening the link changed the email without the password")
	}

	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, link)),
		chromedp.WaitVisible(`button[name="confirm-email-change"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, "wrong-password", chromedp.ByQuery),
		chromedp.Click(`button[name="confirm-email-change"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Wrong password.", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if s.user(t, alice) == nil {
		t.Fatal("a wrong password changed the email")
	}
	if err := chromedp.Run(b.ctx,
		chromedp.SendKeys(`input[name="password"]`, alicePw, chromedp.ByQuery),
		chromedp.Click(`button[name="confirm-email-change"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Your email is changed.", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
		t.Errorf("still signed in after the email change:\n%s", html)
	}
	if s.user(t, newEmail) == nil {
		t.Fatal("the email did not change")
	}
	if err := signIn(b.ctx, s, newEmail, alicePw); err != nil {
		t.Fatal(err)
	}
}
