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
func TestSignInLink_OpensOnce(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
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

	again := newBrowser(t, startChrome(t))
	if err := chromedp.Run(again.ctx, chromedp.Navigate(link),
		e2etest.WaitForText(`body`, "The code has expired. Ask for a new one.", 10*time.Second)); err != nil {
		t.Fatalf("a used link was not refused: %v\n%s", err, bodyHTML(t, again.ctx))
	}
	if html := bodyHTML(t, again.ctx); strings.Contains(html, `data-testid="auth-email"`) {
		t.Errorf("a used link signed in:\n%s", html)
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

// TestSignInLink_SameAnswer: a link answers alike for an email with an
// account and a wrong code, and for an email without one, whose otpId
// PocketBase makes up. So a link never tells which emails have accounts.
// A wrong code ends the code, and a forged cookie names no account.
func TestSignInLink_SameAnswer(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, askCode(s, alice)); err != nil {
		t.Fatal(err)
	}
	link, path, code := codeLink(t, s, alice)
	otpID := regexp.MustCompile(`otp=([^&]+)`).FindStringSubmatch(path)[1]

	// A cookie that holds a wrong code names no account.
	req, _ := http.NewRequest(http.MethodGet, s.url("/signin/code"), nil)
	req.AddCookie(&http.Cookie{Name: "lvtpb_signin", Value: "otp=" + otpID + "&code=00000000"})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(page), alice) {
		t.Errorf("a forged cookie named the account:\n%s", page)
	}

	unknown := s.api(t, http.MethodPost, "/api/collections/users/request-otp", "", map[string]string{"email": "nobody@example.com"})
	answers := map[string]string{}
	for name, p := range map[string]string{
		"wrong code":    "/signin/code?otp=" + otpID + "&code=00000000",
		"unknown email": "/signin/code?otp=" + unknown["otpId"].(string) + "&code=00000000",
	} {
		status, to := openOnly(t, s, p)
		answers[name] = fmt.Sprint(status, " ", to)
	}
	if answers["wrong code"] != answers["unknown email"] || answers["wrong code"] != "303 /signin" {
		t.Errorf("the links answer %v, want 303 /signin for both", answers)
	}

	// The wrong guesses ended the code, so even the right link is refused.
	if err := chromedp.Run(b.ctx, chromedp.Navigate(link),
		e2etest.WaitForText(`body`, "The code has expired. Ask for a new one.", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if err := chromedp.Run(b.ctx, askCode(s, alice), enterCode(code),
		e2etest.WaitForText(`body`, "That code is wrong or has expired.", 10*time.Second)); err != nil {
		t.Fatalf("a guessed code still works: %v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestSignInLink_CustomTemplateKept: a code email with its own template
// gets no link added.
func TestSignInLink_CustomTemplateKept(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	token, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/collections/users", token, map[string]any{
		"otp": map[string]any{"emailTemplate": map[string]string{
			"subject": "OTP for you", "body": "<p>Your one-time password is: <b>{OTP}</b></p>",
		}},
	})
	s.api(t, http.MethodPost, "/api/collections/users/request-otp", "", map[string]string{"email": alice})
	if body := codeMail(t, s, alice, 0, `<body>(.*?)</body>`); strings.Contains(body, "/signin/code") ||
		!regexp.MustCompile(`^\s*<p>Your one-time password is: <b>\d+</b></p>\s*$`).MatchString(body) {
		t.Errorf("a custom template changed: %s", body)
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
