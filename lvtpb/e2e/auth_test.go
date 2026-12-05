package e2e_test

import (
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestAuth_SignUpSignInOut: a new account signs up, signs out, fails with a
// wrong password, and signs in again (S4).
func TestAuth_SignUpSignInOut(t *testing.T) {
	s := startServer(t)
	b := newBrowser(t, startChrome(t))
	const carol, carolPw = "carol@example.com", "carol-password"

	err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/signup")),
		chromedp.WaitVisible(`input[name="email"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="email"]`, carol, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, carolPw, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="passwordConfirm"]`, carolPw, chromedp.ByQuery),
		chromedp.Click(`button[name="sign-up"]`, chromedp.ByQuery),
		e2etest.WaitForText(`[data-testid="auth-email"]`, carol, 10*time.Second),
		chromedp.Click(`form[action="/signout"] button`, chromedp.ByQuery),
		chromedp.WaitVisible(`button[name="sign-in"]`, chromedp.ByQuery),
	)
	if err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
		t.Fatalf("still signed in after sign-out:\n%s", html)
	}

	err = chromedp.Run(b.ctx, fillSignIn(s, carol, "wrong-password"),
		e2etest.WaitForText(`body`, "Wrong email or password.", 10*time.Second))
	if err != nil {
		t.Fatal(err)
	}

	if err := signIn(b.ctx, s, carol, carolPw); err != nil {
		t.Fatal(err)
	}
}

// TestAuth_AuthRuleRefusesSignIn: the collection's auth rule applies to the
// sign-in page as it does to the REST API.
func TestAuth_AuthRuleRefusesSignIn(t *testing.T) {
	s := startServer(t, "PB_AUTH_RULE=verified = true")
	b := newBrowser(t, startChrome(t))
	err := chromedp.Run(b.ctx, fillSignIn(s, alice, alicePw),
		e2etest.WaitForText(`body`, "This account cannot sign in.", 10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
}

// TestAuth_MFACollectionRefused: lvtpb cannot ask for a second factor, so
// it refuses sign-in to a collection with MFA on (R4).
func TestAuth_MFACollectionRefused(t *testing.T) {
	s := startServer(t, "PB_MFA=true")
	b := newBrowser(t, startChrome(t))
	err := chromedp.Run(b.ctx, fillSignIn(s, alice, alicePw),
		e2etest.WaitForText(`body`, "second sign-in step", 10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
		t.Fatalf("signed in to an MFA collection:\n%s", html)
	}
}
