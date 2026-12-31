package e2e_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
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
		chromedp.WaitEnabled(`input[name="email"]`, chromedp.ByQuery),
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

// TestAuth_SignOutReachesTheOtherTab: alice signs out in one tab, and bob signs
// in there. The second tab loads again each time, so it never keeps a task of
// the person before.
func TestAuth_SignOutReachesTheOtherTab(t *testing.T) {
	s := startServer(t)
	aliceTok, aliceID := s.signInAPI(t, "users", alice, alicePw)
	bobTok, bobID := s.signInAPI(t, "users", bob, bobPw)
	s.addTask(t, aliceTok, aliceID, "alice-task")
	s.addTask(t, bobTok, bobID, "bob-task")

	b := newBrowser(t, startChrome(t))
	openTasks(t, b, s, alice, alicePw)
	second, cancel := chromedp.NewContext(b.ctx)
	defer cancel()
	b.listen(second, "tab2")
	if err := chromedp.Run(second,
		network.Enable(),
		chromedp.Navigate(chromeURL(s, "/tasks")),
		e2etest.WaitForText(`#tasks`, "alice-task", 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatal(err)
	}

	if err := chromedp.Run(b.ctx,
		chromedp.Click(`form[action="/signout"] button`, chromedp.ByQuery),
		chromedp.WaitVisible(`button[name="sign-in"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(second,
		chromedp.WaitVisible(`a[href="/signin"]`, chromedp.ByQuery),
		waitNoText(`body`, "alice", 10*time.Second),
		waitReady(),
	); err != nil {
		t.Fatalf("tab 2 after the sign-out: %v\n%s", err, bodyHTML(t, second))
	}

	if err := signIn(b.ctx, s, bob, bobPw); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(second, e2etest.WaitForText(`#tasks`, "bob-task", 10*time.Second)); err != nil {
		t.Fatalf("tab 2 after bob signed in: %v\n%s", err, bodyHTML(t, second))
	}
	if html := bodyHTML(t, second); strings.Contains(html, "alice") {
		t.Errorf("tab 2 shows alice to bob:\n%s", html)
	}
}

// TestAuth_AuthRuleRefusesSignIn: the collection's auth rule applies to the
// sign-in page as it does to the REST API.
func TestAuth_AuthRuleRefusesSignIn(t *testing.T) {
	s := startServer(t, "PB_AUTH_RULE=id = ''")
	b := newBrowser(t, startChrome(t))
	err := chromedp.Run(b.ctx, fillSignIn(s, alice, alicePw),
		e2etest.WaitForText(`body`, "This account cannot sign in.", 10*time.Second))
	if err != nil {
		t.Fatal(err)
	}
}

// TestAuth_StaleMFAStepStartsOver: an MFA step cookie that PocketBase no
// longer knows does not refuse every later password: the first try says to
// start again, and the next one starts the steps afresh.
func TestAuth_StaleMFAStepStartsOver(t *testing.T) {
	s := startServer(t, "PB_MFA=true", "PB_OTP=true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/signin")),
		network.SetCookie("lvtpb_signin", "mfa=stale-mfa-id").WithDomain(chromeHost(s)).WithPath("/signin"),
		fillSignIn(s, alice, alicePw),
		e2etest.WaitForText(`body`, "Sign in again from the start", 10*time.Second),
		fillSignIn(s, alice, alicePw),
		e2etest.WaitForText(`body`, "Enter the code we emailed you", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// otpCode is the code in the last code email to email, from the server log.
func otpCode(t *testing.T, s *server, email string, after int) string {
	t.Helper()
	return codeMail(t, s, email, after, `<strong>(\d+)</strong>`)
}

// codeMail waits for the code email number after+1 to email, from the
// server log, and returns the first group of capture in its html.
func codeMail(t *testing.T, s *server, email string, after int, capture string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)MAIL to=` + regexp.QuoteMeta(email) + ` subject="OTP[^"]*" html=.*?` + capture)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if m := re.FindAllStringSubmatch(s.log.String(), -1); len(m) > after {
			return m[len(m)-1][1]
		}
	}
	t.Fatalf("no code email to %s with %s:\n%s", email, capture, s.log.String())
	return ""
}

// askCode asks for a sign-in code on the sign-in page.
func askCode(s *server, email string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Navigate(chromeURL(s, "/signin")),
		chromedp.WaitEnabled(`button[name="email-code"]`, chromedp.ByQuery),
		chromedp.SendKeys(`form:has(button[name="email-code"]) input[name="email"]`, email, chromedp.ByQuery),
		chromedp.Click(`button[name="email-code"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`input[name="code"]`, chromedp.ByQuery),
	}
}

// enterCode submits a code on the code page.
func enterCode(code string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.SendKeys(`input[name="code"]`, code, chromedp.ByQuery),
		chromedp.Click(`button[name="sign-in-code"]`, chromedp.ByQuery),
	}
}

// TestAuth_EmailCode: with sign-in codes on, a user signs in with the code
// from the email. A wrong code is refused, and an email with no account
// gets the same answer and no email.
func TestAuth_EmailCode(t *testing.T) {
	s := startServer(t, "PB_OTP=true", "PB_MAIL_LOG=true")
	b := newBrowser(t, startChrome(t))

	if err := chromedp.Run(b.ctx, askCode(s, "nobody@example.com"),
		e2etest.WaitForText(`body`, "If that email has an account", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if strings.Contains(s.log.String(), "MAIL to=nobody@example.com") {
		t.Error("an email with no account got a code")
	}

	if err := chromedp.Run(b.ctx, askCode(s, alice), enterCode("000000"),
		e2etest.WaitForText(`body`, "That code is wrong or has expired.", 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	code := otpCode(t, s, alice, 0)
	if err := chromedp.Run(b.ctx, enterCode(code),
		e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second)); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, code) {
		t.Errorf("the page shows the code:\n%s", html)
	}
}

// TestAuth_MFA: with MFA and codes on, a sign-in needs both the password
// and an emailed code, in either order.
func TestAuth_MFA(t *testing.T) {
	s := startServer(t, "PB_MFA=true", "PB_OTP=true", "PB_MAIL_LOG=true")
	alloc := startChrome(t)

	t.Run("password first", func(t *testing.T) {
		b := newBrowser(t, alloc)
		if err := chromedp.Run(b.ctx, fillSignIn(s, alice, alicePw),
			e2etest.WaitForText(`body`, "Enter the code we emailed you", 10*time.Second)); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
		if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
			t.Fatalf("signed in after one step:\n%s", html)
		}
		if err := chromedp.Run(b.ctx, enterCode(otpCode(t, s, alice, 0)),
			e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second)); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
	})

	t.Run("code first", func(t *testing.T) {
		b := newBrowser(t, alloc)
		before := len(regexp.MustCompile(`MAIL to=`+regexp.QuoteMeta(bob)+` subject="OTP`).FindAllString(s.log.String(), -1))
		if err := chromedp.Run(b.ctx, askCode(s, bob)); err != nil {
			t.Fatal(err)
		}
		if err := chromedp.Run(b.ctx, enterCode(otpCode(t, s, bob, before)),
			e2etest.WaitForText(`body`, "Now enter your password", 10*time.Second)); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
		if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
			t.Fatalf("signed in after one step:\n%s", html)
		}
		if err := chromedp.Run(b.ctx,
			chromedp.SendKeys(`input[name="email"]`, bob, chromedp.ByQuery),
			chromedp.SendKeys(`input[name="password"]`, bobPw, chromedp.ByQuery),
			chromedp.Click(`button[name="sign-in"]`, chromedp.ByQuery),
			e2etest.WaitForText(`[data-testid="auth-email"]`, bob, 10*time.Second)); err != nil {
			t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
		}
	})
}

func signUp(s *server, email, password string) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Navigate(chromeURL(s, "/signup")),
		chromedp.WaitEnabled(`input[name="email"]`, chromedp.ByQuery),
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
		s := startServer(t, "PB_AUTH_RULE=id = ''")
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
		if u := s.user(t, "erin@example.com"); u != nil {
			t.Fatalf("sign-up created an account that the create rule refuses: %v", u)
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

// TestAuth_RequestHooksFire: a page sign-in goes through PocketBase's own
// route, so the app's OnRecordAuthRequest hook runs and sees the visitor's
// address, not 127.0.0.1. The visitor's address comes from a trusted
// X-Forwarded-For, because Docker on a Mac hands the browser's own
// connection to the app from 127.0.0.1.
func TestAuth_RequestHooksFire(t *testing.T) {
	const visitor = "203.0.113.7"
	s := startServer(t, "PB_AUTH_HOOK=true")
	trustForwardedFor(t, s, nil)
	b := newBrowser(t, startChrome(t))
	asClient(t, b, visitor, "auth-hook")
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatal(err)
	}
	log := s.log.String()
	line := regexp.MustCompile(`AUTH_HOOK email=` + regexp.QuoteMeta(alice) + ` method=password ip=(\S+)`).FindStringSubmatch(log)
	if line == nil {
		t.Fatalf("the auth hook did not run for the page sign-in:\n%s", log)
	}
	if line[1] != visitor {
		t.Errorf("the hook saw %s, want the visitor's address %s", line[1], visitor)
	}
}

// TestAuth_RateLimitPerClient: PocketBase's rate limit on its password
// route counts each visitor apart, so one visitor's wrong passwords do not
// lock another visitor out.
func TestAuth_RateLimitPerClient(t *testing.T) {
	s := startServer(t)
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	s.api(t, http.MethodPatch, "/api/settings", adminTok, map[string]any{
		"trustedProxy": map[string]any{"headers": []string{"X-Forwarded-For"}},
		"rateLimits": map[string]any{"enabled": true, "rules": []map[string]any{
			{"label": "*:authWithPassword", "maxRequests": 3, "duration": 60},
		}},
	})
	// signInFrom posts the sign-in form as the visitor at ip and returns the
	// page that the post redirects to.
	signInFrom := func(ip, password string) string {
		t.Helper()
		jar, _ := cookiejar.New(nil)
		client := &http.Client{Jar: jar, Transport: forwardedFor(ip)}
		resp, err := client.PostForm(s.url("/signin"), url.Values{"email": {alice}, "password": {password}, "sign-in": {""}})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	for range 4 {
		signInFrom("203.0.113.1", "wrong")
	}
	if page := signInFrom("203.0.113.1", "wrong"); !strings.Contains(page, "Too many attempts") {
		t.Errorf("the guessing visitor is not rate limited:\n%s", page)
	}
	if page := signInFrom("203.0.113.2", "wrong"); !strings.Contains(page, "Wrong email or password.") {
		t.Errorf("another visitor is limited too:\n%s", page)
	}
	if page := signInFrom("203.0.113.2", alicePw); !strings.Contains(page, `data-testid="auth-email"`) {
		t.Errorf("another visitor cannot sign in:\n%s", page)
	}
}

// forwardedFor is a transport that sends every request as if a trusted
// proxy forwarded it from ip.
type forwardedFor string

func (ip forwardedFor) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Forwarded-For", string(ip))
	return http.DefaultTransport.RoundTrip(r)
}

// TestAuth_JavaScriptOff: sign-up, sign-out, sign-in and a reset request
// work with scripts disabled.
func TestAuth_JavaScriptOff(t *testing.T) {
	s := startServer(t)
	b := newBrowser(t, startChrome(t))
	const gus, gusPw = "gus@example.com", "gus-password-1"
	if err := chromedp.Run(b.ctx,
		emulation.SetScriptExecutionDisabled(true),
		signUp(s, gus, gusPw),
		e2etest.WaitForText(`[data-testid="auth-email"]`, gus, 10*time.Second),
		chromedp.Click(`form[action="/signout"] button`, chromedp.ByQuery),
		chromedp.WaitVisible(`button[name="sign-in"]`, chromedp.ByQuery),
		fillSignIn(s, gus, "wrong-password"),
		e2etest.WaitForText(`body`, "Wrong email or password.", 10*time.Second),
		fillSignIn(s, gus, gusPw),
		e2etest.WaitForText(`[data-testid="auth-email"]`, gus, 10*time.Second),
		chromedp.Navigate(chromeURL(s, "/forgot-password")),
		chromedp.WaitEnabled(`input[name="email"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="email"]`, gus, chromedp.ByQuery),
		chromedp.Click(`button[name="request-reset"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "a link to reset the password is on its way", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
}

// TestAuth_FieldErrorsStayWithJavaScript: a form post that fails
// validation shows its field error, and the error is still there after
// the page's client connects (livetemplate#594).
func TestAuth_FieldErrorsStayWithJavaScript(t *testing.T) {
	s := startServer(t)
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/signup")),
		chromedp.WaitEnabled(`input[name="email"]`, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="email"]`, "mia@example.com", chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, "mia-password-1", chromedp.ByQuery),
		chromedp.SendKeys(`input[name="passwordConfirm"]`, "mia-password-2", chromedp.ByQuery),
		chromedp.Click(`button[name="sign-up"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Passwords do not match.", 10*time.Second),
		waitReady(),
		chromedp.Sleep(500*time.Millisecond),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); !strings.Contains(html, "Passwords do not match.") {
		t.Errorf("the field error went away when the client connected:\n%s", html)
	}
}
