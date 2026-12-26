//go:build browser

package e2e

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// TestLoginLimitInChrome loads the login page ten times, and then asks for 21
// magic links to one mailbox, over two WebSockets and over HTTP. The limit is
// one count for all of them.
func TestLoginLimitInChrome(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "limitapp", nil)
	require.NoError(t, runLvtCommand(t, appDir, "gen", "auth", "--no-email-confirm"))
	require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))
	port := allocateTestPort()
	_ = buildAndRunNative(t, appDir, port)
	mails := func(emails ...string) (n int) {
		log, err := os.ReadFile(filepath.Join(appDir, "server.log"))
		require.NoError(t, err)
		for _, email := range emails {
			n += strings.Count(string(log), "To: "+email+"\n")
		}
		return n
	}
	const tooMany = "Too many requests"

	t.Run("ten loads of the login page", func(t *testing.T) {
		tab := newRecordedTab(t, appDir)
		for i := range 10 {
			var body string
			tab.run(t, fmt.Sprintf("load %d", i+1),
				chromedp.Navigate(getTestURL(port)+"/auth"),
				waitForWebSocketReady(5*time.Second),
				chromedp.WaitVisible(`form[action="/auth/login"]`, chromedp.ByQuery),
				chromedp.Text("body", &body, chromedp.ByQuery),
			)
			require.NotContains(t, body, tooMany, "load %d%s", i+1, tab.dump())
		}
	})

	t.Run("21 magic links over the WebSocket and HTTP", func(t *testing.T) {
		const email, quoted = "both@example.com", `"both"@example.com` // one mailbox
		var tab *browserDiag
		for _, email := range []string{email, quoted} { // one connection may send only 10 at once
			tab = newRecordedTab(t, appDir)
			tab.run(t, "send 7",
				chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second),
				chromedp.Evaluate(fmt.Sprintf(`for (let i = 0; i < 7; i++) liveTemplateClient.send({action: "MagicLink", data: {email: %q}})`, email), nil))
			require.Eventually(t, func() bool { return tab.answers("MagicLink") == 7 }, 5*time.Second, 50*time.Millisecond, tab.dump())
		}
		for range 7 {
			resp, err := http.PostForm(fmt.Sprintf("http://localhost:%d/auth", port), url.Values{"lvt-action": {"MagicLink"}, "email": {email}})
			require.NoError(t, err)
			resp.Body.Close()
		}
		n := mails(email, quoted)
		t.Logf("21 requests sent %d mails", n)
		require.GreaterOrEqual(t, n, 5, tab.dump())
		require.LessOrEqual(t, n, 6, "5 at once, and one more after 10 seconds%s", tab.dump())
		tab.run(t, "see the refusal", waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, tooMany), 5*time.Second))
	})

	// The link is on a page of a different site, as in a web mail.
	t.Run("the link for a new password signs in", func(t *testing.T) {
		const email = "links@example.com"
		tab := newRecordedTab(t, appDir)
		action := func(name, sent string) {
			tab.run(t, name, network.ClearBrowserCookies(),
				chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second),
				chromedp.Evaluate(fmt.Sprintf(`liveTemplateClient.send({action: %q, data: {email: %q, password: "old-password"}})`, name, email), nil),
				waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, sent), 5*time.Second))
		}
		action("Register", "Account created")
		action("ForgotPassword", "password reset link")
		log, err := os.ReadFile(filepath.Join(appDir, "server.log"))
		require.NoError(t, err)
		links := regexp.MustCompile(`/auth/reset\?token=\S+`).FindAllString(string(log), -1)
		require.NotEmpty(t, links, tab.dump())
		tab.run(t, "click the link",
			chromedp.Navigate(`data:text/html,<a id="mail" href="`+getTestURL(port)+links[len(links)-1]+`">link</a>`),
			chromedp.Click("#mail", chromedp.ByQuery))
		tab.run(t, "set a new password",
			chromedp.WaitVisible(`input[name="password"]`, chromedp.ByQuery),
			chromedp.SetValue(`input[name="password"]`, "new-password", chromedp.ByQuery),
			chromedp.Click(`button[type="submit"]`, chromedp.ByQuery))
		signedIn := waitFor(fmt.Sprintf(`location.pathname === "/" && document.body.innerText.includes(%q)`, email), 5*time.Second)
		tab.run(t, "see the home page as "+email, signedIn)
		tab.run(t, "still signed in after a reload", chromedp.Reload(), waitForWebSocketReady(5*time.Second), signedIn)
		tab.run(t, "log in with the new password", network.ClearBrowserCookies(),
			chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second),
			chromedp.SetValue(`form[action="/auth/login"] input[name="email"]`, email, chromedp.ByQuery),
			chromedp.SetValue(`form[action="/auth/login"] input[name="password"]`, "new-password", chromedp.ByQuery),
			chromedp.Click(`form[action="/auth/login"] button[type="submit"]`, chromedp.ByQuery), signedIn)
	})

	t.Run("a refused login shows the login page", func(t *testing.T) {
		tab := newRecordedTab(t, appDir)
		tab.run(t, "open the login page", chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second))
		refused := func() int {
			log, err := os.ReadFile(filepath.Join(appDir, "server.log"))
			require.NoError(t, err)
			return strings.Count(string(log), "error=rate_limited")
		}
		for i := range 7 {
			tab.run(t, fmt.Sprintf("wrong password %d", i+1),
				chromedp.Evaluate(`window.beforeLogin = true`, nil),
				chromedp.SetValue(`form[action="/auth/login"] input[name="email"]`, "login@example.com", chromedp.ByQuery),
				chromedp.SetValue(`form[action="/auth/login"] input[name="password"]`, "wrong-password", chromedp.ByQuery),
				chromedp.Click(`form[action="/auth/login"] button[type="submit"]`, chromedp.ByQuery),
				waitFor(`!window.beforeLogin && document.body.innerText.includes("Sign in to your account")`, 5*time.Second),
				waitForWebSocketReady(5*time.Second),
			)
			if i < 5 {
				require.Zero(t, refused(), "the first 5 are free%s", tab.dump())
			}
		}
		require.Positive(t, refused(), "7 wrong passwords at once were all checked%s", tab.dump())
	})
}
