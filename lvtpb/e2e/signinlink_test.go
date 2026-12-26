package e2e_test

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// codeLink waits for the first code email to to and returns its sign-in
// link (as Chrome reaches it), its path and its code.
func codeLink(t *testing.T, s *server, to string) (link, path, code string) {
	t.Helper()
	link = strings.ReplaceAll(codeMail(t, s, to, 0, `href="([^"]*/signin/code\?[^"]+)"`), "&amp;", "&")
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return link, u.RequestURI(), u.Query().Get("code")
}

// openCodeLink opens link and waits for the button that signs in.
func openCodeLink(link string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Navigate(link),
		e2etest.WaitForText(`body`, "Sign in to the account of", 10*time.Second),
	}
}

func clickSignIn() chromedp.Action {
	return chromedp.Click(`button[name="sign-in-code"]`, chromedp.ByQuery)
}

// TestSignInLink_OpensOnce: the link in the code email opens a page that
// names the account, its button signs in, and the used link is refused.
// For an account that was not verified, the sign-in gives it a new
// password and so a new tokenKey: the used link then names no account.
func TestSignInLink_OpensOnce(t *testing.T) {
	for _, verified := range []bool{false, true} {
		t.Run(fmt.Sprint("verified=", verified), func(t *testing.T) {
			s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true", fmt.Sprint("SEED_VERIFIED=", verified))
			alloc := startChrome(t)
			b := newBrowser(t, alloc)
			if err := chromedp.Run(b.ctx, askCode(s, alice)); err != nil {
				t.Fatal(err)
			}
			link, _, _ := codeLink(t, s, alice)
			var html string
			if err := chromedp.Run(b.ctx, openCodeLink(link),
				chromedp.OuterHTML(`article`, &html, chromedp.ByQuery)); err != nil {
				t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
			}
			if !strings.Contains(html, alice) || strings.Contains(html, `name="code"`) {
				t.Errorf("the page does not name the account with one button:\n%s", html)
			}
			if err := chromedp.Run(b.ctx, clickSignIn(),
				e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second)); err != nil {
				t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
			}

			again := newBrowser(t, alloc)
			used := chromedp.Tasks{chromedp.Navigate(link), chromedp.WaitVisible(`input[name="code"]`, chromedp.ByQuery)}
			if verified {
				used = chromedp.Tasks{openCodeLink(link), clickSignIn(),
					e2etest.WaitForText(`body`, "That code is wrong or has expired.", 10*time.Second),
					chromedp.WaitVisible(`input[name="code"]`, chromedp.ByQuery)}
			}
			if err := chromedp.Run(again.ctx, used); err != nil {
				t.Fatalf("a used link was not refused: %v\n%s", err, bodyHTML(t, again.ctx))
			}
			if html := bodyHTML(t, again.ctx); strings.Contains(html, `data-testid="auth-email"`) || strings.Contains(html, "Sign in to the account of") {
				t.Errorf("a used link signed in or names the account:\n%s", html)
			}
		})
	}
}

// TestSignInLink_GetChangesNothing: opening the link, as a mail scanner
// does, neither uses the code nor keeps it in the address.
func TestSignInLink_GetChangesNothing(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	alloc := startChrome(t)
	b := newBrowser(t, alloc)
	if err := chromedp.Run(b.ctx, askCode(s, alice)); err != nil {
		t.Fatal(err)
	}
	link, path, code := codeLink(t, s, alice)

	// A plain GET, as a scanner sends it, changes nothing.
	if status, to := openOnly(t, s, path); status != http.StatusSeeOther || to != "/signin/code" {
		t.Errorf("the link answered %d to %q, want 303 to /signin/code", status, to)
	}

	scanner := newBrowser(t, alloc)
	var at string
	if err := chromedp.Run(scanner.ctx, openCodeLink(link), chromedp.Location(&at)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, scanner.ctx))
	}
	if strings.Contains(at, code) || strings.Contains(at, "?") {
		t.Errorf("the address keeps the link's query: %s", at)
	}
	if html := bodyHTML(t, scanner.ctx); strings.Contains(html, code) || strings.Contains(html, `data-testid="auth-email"`) {
		t.Errorf("opening the link signed in or shows the code:\n%s", html)
	}

	if err := chromedp.Run(b.ctx, enterCode(code),
		e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second)); err != nil {
		t.Fatalf("opening the link used the code: %v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestSignInLink_OtherBrowser: the link signs in a browser that did not
// ask for the code, as when the email is read on another device.
func TestSignInLink_OtherBrowser(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	alloc := startChrome(t)
	asker := newBrowser(t, alloc)
	if err := chromedp.Run(asker.ctx, askCode(s, bob)); err != nil {
		t.Fatal(err)
	}
	other := newBrowser(t, alloc)
	link, _, _ := codeLink(t, s, bob)
	if err := chromedp.Run(other.ctx, openCodeLink(link), clickSignIn(),
		e2etest.WaitForText(`[data-testid="auth-email"]`, bob, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, other.ctx))
	}
}

// TestSignInLink_OnlyOwnLinkNamesAccount: only a link from the server
// names an account. A link that someone built, for an email without an
// account or with another email in it, and a forged cookie, show the code
// field. The page checks no code, so none of them uses up the right one.
func TestSignInLink_OnlyOwnLinkNamesAccount(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	alloc := startChrome(t)
	b := newBrowser(t, alloc)
	if err := chromedp.Run(b.ctx, askCode(s, alice)); err != nil {
		t.Fatal(err)
	}
	link, path, _ := codeLink(t, s, alice)
	q, _ := url.ParseQuery(path[strings.Index(path, "?")+1:])
	unknown := s.api(t, http.MethodPost, "/api/collections/users/request-otp", "", map[string]string{"email": "nobody@example.com"})

	built := func(otp, email, sig string) string {
		return "/signin/code?" + url.Values{"otp": {otp}, "code": {"12345678"}, "for": {email}, "sig": {sig}}.Encode()
	}
	for name, p := range map[string]string{
		"unknown email": built(unknown["otpId"].(string), "nobody@example.com", q.Get("sig")),
		"other email":   built(q.Get("otp"), bob, q.Get("sig")),
		"no signature":  built(q.Get("otp"), alice, ""),
	} {
		other := newBrowser(t, alloc)
		if err := chromedp.Run(other.ctx, chromedp.Navigate(chromeURL(s, p)),
			chromedp.WaitEnabled(`input[name="code"]`, chromedp.ByQuery)); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, bodyHTML(t, other.ctx))
		}
		if html := bodyHTML(t, other.ctx); strings.Contains(html, "Sign in to the account of") {
			t.Errorf("%s: a built link names an account:\n%s", name, html)
		}
	}

	req, _ := http.NewRequest(http.MethodGet, s.url("/signin/code"), nil)
	req.AddCookie(&http.Cookie{Name: "lvtpb_signin", Value: url.Values{"otp": {q.Get("otp")}, "code": {"1"}, "for": {alice}, "sig": {"00"}}.Encode()})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(page), alice) {
		t.Errorf("a forged cookie names the account:\n%s", page)
	}

	if err := chromedp.Run(b.ctx, openCodeLink(link), clickSignIn(),
		e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second)); err != nil {
		t.Fatalf("the right link stopped working: %v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestSignInLink_CustomTemplate: a code email with its own template keeps
// its text and gets no link added. A link to /signin/code in it gets the
// signature and signs in.
func TestSignInLink_CustomTemplate(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	token, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	setBody := func(body string) {
		s.api(t, http.MethodPatch, "/api/collections/users", token, map[string]any{
			"otp": map[string]any{"emailTemplate": map[string]string{"subject": "OTP for you", "body": body}},
		})
	}

	setBody("<p>Dein Code: <b>{OTP}</b></p>")
	s.api(t, http.MethodPost, "/api/collections/users/request-otp", "", map[string]string{"email": alice})
	if body := codeMail(t, s, alice, 0, `<body>(.*?)</body>`); strings.Contains(body, "/signin/code") ||
		!regexp.MustCompile(`^\s*<p>Dein Code: <b>\d+</b></p>\s*$`).MatchString(body) {
		t.Errorf("a custom template changed: %s", body)
	}

	setBody(`<p><a href="{APP_URL}/signin/code?otp={OTP_ID}&code={OTP}">Anmelden</a></p>`)
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, askCode(s, bob)); err != nil {
		t.Fatal(err)
	}
	link, _, _ := codeLink(t, s, bob)
	if !strings.Contains(link, "sig=") {
		t.Fatalf("the custom link got no signature: %s", link)
	}
	if err := chromedp.Run(b.ctx, openCodeLink(link), clickSignIn(),
		e2etest.WaitForText(`[data-testid="auth-email"]`, bob, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestSignInLink_NotInLog: the request log of PocketBase keeps neither the
// sign-in link's code nor the token of a reset link.
func TestSignInLink_NotInLog(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, askCode(s, alice)); err != nil {
		t.Fatal(err)
	}
	link, _, code := codeLink(t, s, alice)
	resetToken := "reset-token-that-must-not-be-logged"
	if err := chromedp.Run(b.ctx, openCodeLink(link),
		chromedp.Navigate(chromeURL(s, "/reset-password?token="+resetToken)), waitReady()); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	token, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	var urls []string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(250 * time.Millisecond) {
		res := s.api(t, http.MethodGet, "/api/logs?perPage=500&filter="+`data.url~"/signin/code"||data.url~"/reset-password"`, token, nil)
		items, _ := res["items"].([]any)
		urls = urls[:0]
		for _, it := range items {
			data, _ := it.(map[string]any)["data"].(map[string]any)
			urls = append(urls, data["url"].(string))
		}
		if len(urls) >= 2 {
			break
		}
	}
	if len(urls) < 2 {
		t.Fatalf("the request log holds %d of the 2 link requests: %v", len(urls), urls)
	}
	for _, u := range urls {
		if strings.Contains(u, code) || strings.Contains(u, resetToken) {
			t.Errorf("the request log keeps a secret: %s", u)
		}
	}
}
