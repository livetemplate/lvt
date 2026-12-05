package e2e_test

import (
	"fmt"
	"net/http"
	"net/url"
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

func signUp(s *server, email, password string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Navigate(chromeURL(s, "/signup")),
		chromedp.WaitVisible(`input[name="email"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="email"]`, email, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, password, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="passwordConfirm"]`, password, chromedp.ByQuery),
		chromedp.Click(`button[name="sign-up"]`, chromedp.ByQuery),
	}
}

// TestAuth_SignUpChecksRules: sign-up gives no token that sign-in would
// refuse, and refuses a create rule that lvtpb cannot evaluate yet.
func TestAuth_SignUpChecksRules(t *testing.T) {
	t.Run("auth rule", func(t *testing.T) {
		s := startServer(t, "PB_AUTH_RULE=verified = true")
		b := newBrowser(t, startChrome(t))
		if err := chromedp.Run(b.ctx, signUp(s, "dave@example.com", "dave-password"),
			e2etest.WaitForText(`body`, "This account cannot sign in.", 10*time.Second),
		); err != nil {
			t.Fatal(err)
		}
		if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
			t.Fatalf("signed in although the auth rule refuses:\n%s", html)
		}
	})
	t.Run("create rule", func(t *testing.T) {
		s := startServer(t, "PB_USERS_CREATE_RULE=@request.body.email ~ '@example.org'")
		b := newBrowser(t, startChrome(t))
		if err := chromedp.Run(b.ctx, signUp(s, "erin@example.com", "erin-password"),
			e2etest.WaitForText(`body`, "This email cannot sign up here.", 10*time.Second),
		); err != nil {
			t.Fatal(err)
		}
		adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
		res := s.api(t, http.MethodGet, "/api/collections/users/records?filter="+url.QueryEscape("email='erin@example.com'"), adminTok, nil)
		if n, _ := res["totalItems"].(float64); n != 0 {
			t.Fatalf("sign-up created an account that the create rule refuses: %v", res)
		}
		// The rule is evaluated, not refused outright: a matching email signs up.
		if err := chromedp.Run(b.ctx, signUp(s, "frank@example.org", "frank-password"),
			chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
		); err != nil {
			t.Fatal(err)
		}
	})
}

// TestAuth_SignOutRefusesCrossSite: a form on another site cannot sign a
// user out. Core's origin check covers the page actions, not this route.
func TestAuth_SignOutRefusesCrossSite(t *testing.T) {
	s := startServer(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	self := fmt.Sprintf("http://localhost:%d", s.port)
	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"other origin", map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"sec-fetch cross-site", map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": self}, http.StatusForbidden},
		{"sec-fetch same-site from a sibling subdomain", map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://evil.localhost"}, http.StatusForbidden},
		{"same origin", map[string]string{"Origin": self}, http.StatusSeeOther},
		{"sec-fetch same-origin behind a host-rewriting proxy", map[string]string{"Sec-Fetch-Site": "same-origin", "Origin": "https://app.example"}, http.StatusSeeOther},
		{"no headers", nil, http.StatusSeeOther},
	} {
		req, _ := http.NewRequest(http.MethodPost, s.url("/signout"), nil)
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
	}
}

// TestAuth_RateLimitCoversSignIn: PocketBase's rate limiter is bound to the
// whole router, so a rule naming "POST /signin" throttles password guesses
// on the page, as doc.go says.
func TestAuth_RateLimitCoversSignIn(t *testing.T) {
	s := startServer(t)
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/settings", adminTok, map[string]any{
		"rateLimits": map[string]any{"enabled": true, "rules": []map[string]any{
			{"label": "POST /signin", "maxRequests": 2, "duration": 60},
		}},
	})
	form := url.Values{"email": {alice}, "password": {"wrong"}, "sign-in": {""}}
	var codes []int
	for i := 0; i < 4; i++ {
		resp, err := http.PostForm(s.url("/signin"), form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	if codes[len(codes)-1] != http.StatusTooManyRequests {
		t.Errorf("sign-in statuses = %v, want the last to be 429", codes)
	}
}
