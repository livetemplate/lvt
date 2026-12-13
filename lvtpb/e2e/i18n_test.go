package e2e_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// acceptLanguage makes the browser ask for lang first.
func acceptLanguage(lang string) chromedp.Action {
	return network.SetExtraHTTPHeaders(network.Headers{"Accept-Language": lang})
}

// TestI18n_AcceptLanguage: with German first in Config.Languages and in the
// browser, lvtpb's pages and the app's own text are German, and a refused
// sign-in says so in German.
func TestI18n_AcceptLanguage(t *testing.T) {
	s := startServer(t, "PB_LANGUAGES=de,en")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		acceptLanguage("de-DE,de;q=0.9"),
		chromedp.Navigate(chromeURL(s, "/signin")),
		e2etest.WaitForText(`h1`, "Anmelden", 10*time.Second),
		chromedp.SendKeys(`input[name="email"]`, alice, chromedp.ByQuery),
		chromedp.SendKeys(`input[name="password"]`, "not-the-password", chromedp.ByQuery),
		chromedp.Click(`button[name="sign-in"]`, chromedp.ByQuery),
		e2etest.WaitForText(`[data-flash="error"]`, "E-Mail oder Passwort falsch.", 10*time.Second),
		chromedp.Navigate(chromeURL(s, "/hello")),
		e2etest.WaitForText(`#hello`, "Hallo, Welt", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	var lang string
	if err := chromedp.Run(b.ctx, chromedp.Evaluate(`document.documentElement.lang`, &lang)); err != nil {
		t.Fatal(err)
	}
	if lang != "de" {
		t.Errorf("<html lang> = %q, want de", lang)
	}

	en := newBrowser(t, startChrome(t))
	if err := chromedp.Run(en.ctx,
		acceptLanguage("en-US,en;q=0.9"),
		chromedp.Navigate(chromeURL(s, "/hello")),
		e2etest.WaitForText(`#hello`, "Hello, world", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, en.ctx))
	}
}

// TestI18n_SwitchWithoutJS: the language switch is a plain form: with
// JavaScript off it sets the cookie, which then wins over Accept-Language,
// and sends the visitor back to the same page.
func TestI18n_SwitchWithoutJS(t *testing.T) {
	s := startServer(t, "PB_LANGUAGES=de,en")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		emulation.SetScriptExecutionDisabled(true),
		acceptLanguage("de-DE"),
		chromedp.Navigate(chromeURL(s, "/hello")),
		e2etest.WaitForText(`#hello`, "Hallo, Welt", 10*time.Second),
		chromedp.Click(`[data-testid="lang-en"]`, chromedp.ByQuery),
		e2etest.WaitForText(`[data-testid="lang-en"][aria-pressed="true"]`, "en", 10*time.Second),
		e2etest.WaitForText(`#hello`, "Hello, world", 10*time.Second),
		chromedp.Navigate(chromeURL(s, "/signin")),
		e2etest.WaitForText(`h1`, "Sign in", 10*time.Second),
		chromedp.Click(`[data-testid="lang-de"]`, chromedp.ByQuery),
		e2etest.WaitForText(`[data-testid="lang-de"][aria-pressed="true"]`, "de", 10*time.Second),
		e2etest.WaitForText(`h1`, "Anmelden", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	var loc string
	if err := chromedp.Run(b.ctx, chromedp.Location(&loc)); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(loc, "/signin") {
		t.Errorf("the switch sent the visitor to %s, want back to /signin", loc)
	}
}

// TestI18n_OneLanguageShowsNoSwitch: an app with lvtpb's default languages
// shows English and no switch, as before.
func TestI18n_OneLanguageShowsNoSwitch(t *testing.T) {
	s := startServer(t)
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		acceptLanguage("de-DE"),
		chromedp.Navigate(chromeURL(s, "/signin")),
		e2etest.WaitForText(`h1`, "Sign in", 10*time.Second),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="lang-`) {
		t.Error("a one-language app shows a language switch")
	}
}

// TestI18n_SwitchRefusesCrossSite: a form on another site cannot change a
// visitor's language, and the switch never sends anyone off the site.
func TestI18n_SwitchRefusesCrossSite(t *testing.T) {
	s := startServer(t, "PB_LANGUAGES=de,en")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct {
		name, origin, to, back string
		want                   int
		location               string
	}{
		{"other origin", "https://evil.example", "en", "/hello", http.StatusForbidden, ""},
		{"same site", "", "en", "/hello", http.StatusSeeOther, "/hello"},
		{"unknown language", "", "fr", "/hello", http.StatusBadRequest, ""},
		{"back to another site", "", "en", "//evil.example", http.StatusSeeOther, "/"},
		{"back with a backslash", "", "en", `/\evil.example`, http.StatusSeeOther, "/"},
	} {
		form := url.Values{"to": {tc.to}, "back": {tc.back}}
		req, _ := http.NewRequest(http.MethodPost, s.url("/lang"), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.want {
			t.Errorf("%s: status %d, want %d", tc.name, resp.StatusCode, tc.want)
		}
		if loc := resp.Header.Get("Location"); tc.location != "" && loc != tc.location {
			t.Errorf("%s: Location %q, want %q", tc.name, loc, tc.location)
		}
	}
}
