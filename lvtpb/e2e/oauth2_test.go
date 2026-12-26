package e2e_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// continueWith clicks the sign-in page's button for the fake provider.
func continueWith(s *server) chromedp.Tasks {
	return chromedp.Tasks{
		chromedp.Navigate(chromeURL(s, "/signin")),
		chromedp.WaitVisible(`form[action="/signin/oauth2/oidc"] button`, chromedp.ByQuery),
		chromedp.Click(`form[action="/signin/oauth2/oidc"] button`, chromedp.ByQuery),
	}
}

// cookieNames returns the names of the browser's cookies for the app's
// OAuth2 return route, which every lvtpb cookie path covers.
func cookieNames(t *testing.T, b *browser, s *server) map[string]bool {
	t.Helper()
	var cookies []*network.Cookie
	if err := chromedp.Run(b.ctx, chromedp.ActionFunc(func(ctx context.Context) error {
		var err error
		cookies, err = network.GetCookies().WithURLs([]string{chromeURL(s, "/signin/oauth2/return")}).Do(ctx)
		return err
	})); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, c := range cookies {
		names[c.Name] = true
	}
	return names
}

// TestOAuth2_SignIn: a visitor signs in with another site. A new account is
// made for them, and the state cookie is gone afterwards.
func TestOAuth2_SignIn(t *testing.T) {
	const carol = "carol@example.com"
	s := startServer(t, "PB_OIDC=sub-carol:"+carol+":Carol")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, continueWith(s),
		e2etest.WaitForText(`[data-testid="auth-email"]`, carol, 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s\n%s", err, bodyHTML(t, b.ctx), s.log.String())
	}
	if names := cookieNames(t, b, s); !names["pb_auth"] || names["lvtpb_oauth2"] {
		t.Errorf("cookies after sign-in: %v", names)
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, "code-") || strings.Contains(html, "state=") {
		t.Errorf("the page shows the provider's code or state:\n%s", html)
	}
}

// TestOAuth2_ForgedStateRefused: a return link whose state is not the one
// this browser started with signs nobody in. An attacker who sends a
// visitor their own provider code cannot sign the visitor in as the
// attacker.
func TestOAuth2_ForgedStateRefused(t *testing.T) {
	s := startServer(t, "PB_OIDC=sub-mallory:mallory@example.com:Mallory")
	b := newBrowser(t, startChrome(t))
	for _, tc := range []struct{ name, cookie string }{
		{"no state cookie", ""},
		{"another state", "provider=oidc&state=the-real-state&verifier=v"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tasks := chromedp.Tasks{chromedp.Navigate(chromeURL(s, "/signin"))}
			if tc.cookie != "" {
				tasks = append(tasks, network.SetCookie("lvtpb_oauth2", tc.cookie).WithDomain(chromeHost(s)).WithPath("/signin/oauth2"))
			}
			tasks = append(tasks,
				chromedp.Navigate(chromeURL(s, "/signin/oauth2/return?code=code-1&state=forged")),
				e2etest.WaitForText(`body`, "did not start in this browser", 10*time.Second),
			)
			if err := chromedp.Run(b.ctx, tasks); err != nil {
				t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
			}
			if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
				t.Fatalf("signed in with a forged state:\n%s", html)
			}
			if names := cookieNames(t, b, s); names["pb_auth"] || names["lvtpb_oauth2"] {
				t.Errorf("cookies after a forged return: %v", names)
			}
		})
	}
}

// TestOAuth2_CancelledOrTurnedOff: a sign-in that the visitor cancels at
// the provider, and a provider that is not turned on, sign nobody in and
// say why on the sign-in page.
func TestOAuth2_CancelledOrTurnedOff(t *testing.T) {
	s := startServer(t, "PB_OIDC=sub-carol:carol@example.com:Carol")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/signin")),
		network.SetCookie("lvtpb_oauth2", "provider=oidc&state=s1&verifier=v").WithDomain(chromeHost(s)).WithPath("/signin/oauth2"),
		chromedp.Navigate(chromeURL(s, "/signin/oauth2/return?error=access_denied&state=s1")),
		e2etest.WaitForText(`body`, "did not finish", 10*time.Second),

		// The page's first update would put the form's own action back.
		waitReady(),
		chromedp.SetAttributeValue(`form[action="/signin/oauth2/oidc"]`, "action", "/signin/oauth2/github", chromedp.ByQuery),
		chromedp.Click(`form[action="/signin/oauth2/github"] button`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "Signing in with that site is turned off.", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if names := cookieNames(t, b, s); names["pb_auth"] || names["lvtpb_oauth2"] {
		t.Errorf("cookies after a refused sign-in: %v", names)
	}
}

// TestOAuth2_MFAPasswordThenSite: with MFA on and sign-in codes off, a
// password is the first step and the other site the second. Alice is
// verified: for an unverified account, the site's sign-in resets the
// password, which ends the step that the old password started.
func TestOAuth2_MFAPasswordThenSite(t *testing.T) {
	s := startServer(t, "PB_MFA=true", "SEED_VERIFIED=true", "PB_OIDC=sub-alice:"+alice+":Alice")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, fillSignIn(s, alice, alicePw),
		e2etest.WaitForText(`body`, "One more step", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="auth-email"`) {
		t.Fatalf("signed in with one step of two:\n%s", html)
	}
	if err := chromedp.Run(b.ctx,
		chromedp.Click(`form[action="/signin/oauth2/oidc"] button`, chromedp.ByQuery),
		e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s\n%s", err, bodyHTML(t, b.ctx), s.log.String())
	}
}

// TestOAuth2_MFASiteThenCode: with MFA on, the other site is the first step
// and an emailed code the second.
func TestOAuth2_MFASiteThenCode(t *testing.T) {
	s := startServer(t, "PB_MFA=true", "PB_OTP=true", "PB_MAIL_LOG=true", "PB_OIDC=sub-alice:"+alice+":Alice")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx, continueWith(s),
		e2etest.WaitForText(`body`, "One more step", 10*time.Second),
		chromedp.SendKeys(`form:has(button[name="email-code"]) input[name="email"]`, alice, chromedp.ByQuery),
		chromedp.Click(`button[name="email-code"]`, chromedp.ByQuery),
		e2etest.WaitForText(`body`, "to finish signing in", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s\n%s", err, bodyHTML(t, b.ctx), s.log.String())
	}
	if err := chromedp.Run(b.ctx, enterCode(otpCode(t, s, alice, 0)),
		e2etest.WaitForText(`[data-testid="auth-email"]`, alice, 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s\n%s", err, bodyHTML(t, b.ctx), s.log.String())
	}
}

// popupSignIn does what PocketBase's JavaScript SDK does for its popup
// sign-in, except that the test opens the popup: it subscribes to @oauth2,
// leaves the provider's address in window.popupURL, and swaps the code that
// arrives for a token, whose account it leaves in window.signedInAs.
const popupSignIn = `(() => {
	const users = "/api/collections/users/";
	const redirectURL = location.origin + "/api/oauth2-redirect";
	const post = (url, body) => fetch(url, {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify(body)});
	let provider;
	const events = new EventSource("/api/realtime");
	events.addEventListener("PB_CONNECT", async (e) => {
		const clientId = e.lastEventId;
		await post("/api/realtime", {clientId, subscriptions: ["@oauth2"]});
		provider = (await (await fetch(users + "auth-methods")).json()).oauth2.providers[0];
		const url = new URL(provider.authURL + redirectURL);
		url.searchParams.set("state", clientId);
		window.popupURL = url.href;
	});
	events.addEventListener("@oauth2", async (e) => {
		const {code} = JSON.parse(e.data);
		const res = await post(users + "auth-with-oauth2", {provider: provider.name, code, codeVerifier: provider.codeVerifier, redirectURL});
		const body = await res.json();
		window.signedInAs = body.token ? body.record.email : JSON.stringify(body);
	});
})()`

// TestOAuth2_PopupWithoutDashboard: PocketBase sends the popup of its
// JavaScript SDK to a page of the dashboard at the end. With the dashboard
// closed the popup ends on the not-found page, and the page that opened it
// is signed in.
func TestOAuth2_PopupWithoutDashboard(t *testing.T) {
	const carol = "carol@example.com"
	s := startServer(t, "PB_DASHBOARD=false", "PB_OIDC=sub-carol:"+carol+":Carol")
	b := newBrowser(t, startChrome(t))
	var popupURL string
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/signin")),
		chromedp.Evaluate(popupSignIn, nil),
		chromedp.Poll(`window.popupURL`, &popupURL, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("%v\n%s", err, s.log.String())
	}

	popup, closePopup := chromedp.NewContext(b.ctx)
	defer closePopup()
	var popupEnd string
	if err := chromedp.Run(popup,
		chromedp.Navigate(popupURL),
		chromedp.WaitVisible(`[data-testid="not-found"]`, chromedp.ByQuery),
		chromedp.Location(&popupEnd),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, popup))
	}
	if !strings.Contains(popupEnd, "/_/#/auth/oauth2-redirect-success") {
		t.Errorf("the popup ended at %s, want PocketBase's success page", popupEnd)
	}

	var signedInAs string
	if err := chromedp.Run(b.ctx,
		chromedp.Poll(`window.signedInAs`, &signedInAs, chromedp.WithPollingTimeout(10*time.Second)),
	); err != nil {
		t.Fatalf("%v\n%s", err, s.log.String())
	}
	if signedInAs != carol {
		t.Errorf("signed in as %s, want %s", signedInAs, carol)
	}
}
