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
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// TestLoginLimitInChrome loads the login page ten times, and then sends 14
// magic links to one mailbox at once, some over the WebSocket and some over
// HTTP. The limit is one count for both.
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

	send := func(email string, n int) chromedp.Action {
		return chromedp.Evaluate(fmt.Sprintf(`for (let i = 0; i < %d; i++) liveTemplateClient.send({action: "MagicLink", data: {email: %q}})`, n, email), nil)
	}
	tabs := func(t *testing.T) (both [2]*browserDiag) {
		for i := range both {
			both[i] = newRecordedTab(t, appDir)
			both[i].run(t, "open the login page", chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second))
		}
		return both
	}

	t.Run("14 magic links over the WebSocket", func(t *testing.T) {
		emails := [2]string{"socket@example.com", `"socket"@example.com`} // one mailbox
		both := tabs(t)                                                   // two, because one connection may send only 10 at once
		for i, tab := range both {
			tab.run(t, "send 7", send(emails[i], 7))
		}
		for _, tab := range both {
			tab.run(t, "see the refusal", waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, tooMany), 5*time.Second))
			require.True(t, tab.sentAction("MagicLink"), tab.dump())
		}
		n := mails(emails[:]...)
		t.Logf("14 requests sent %d mails", n)
		require.LessOrEqual(t, n, 6, "5 at once, and one more after 10 seconds%s", both[1].dump())
		require.Positive(t, n)
	})

	t.Run("14 magic links over the WebSocket and HTTP", func(t *testing.T) {
		tab := tabs(t)[0]
		var wg sync.WaitGroup
		for range 7 {
			wg.Go(func() {
				resp, err := http.PostForm(fmt.Sprintf("http://localhost:%d/auth", port), url.Values{"lvt-action": {"MagicLink"}, "email": {"both@example.com"}})
				if err != nil {
					t.Errorf("post: %v", err)
					return
				}
				resp.Body.Close()
			})
		}
		tab.run(t, "send 7", send("both@example.com", 7))
		wg.Wait()
		tab.run(t, "see an answer", waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, tooMany), 5*time.Second))
		n := mails("both@example.com")
		t.Logf("14 requests sent %d mails", n)
		require.LessOrEqual(t, n, 6, tab.dump())
		require.Positive(t, n)
	})

	// The links are on a page of a different site, as in a web mail. The browser
	// sends the Origin of each form, and a cookie rule can block the first page.
	t.Run("the links of a mail sign in from a page of a different site", func(t *testing.T) {
		const email = "links@example.com"
		for _, link := range []struct{ action, path, sent string }{
			{"MagicLink", "/auth/magic", "Check your email"}, // makes the account
			{"ForgotPassword", "/auth/reset", "password reset link"},
		} {
			tab := newRecordedTab(t, appDir)
			tab.run(t, "ask for a mail", network.ClearBrowserCookies(),
				chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second),
				chromedp.Evaluate(fmt.Sprintf(`liveTemplateClient.send({action: %q, data: {email: %q}})`, link.action, email), nil),
				waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, link.sent), 5*time.Second))
			log, err := os.ReadFile(filepath.Join(appDir, "server.log"))
			require.NoError(t, err)
			links := regexp.MustCompile(link.path+`\?token=\S+`).FindAllString(string(log), -1)
			require.NotEmpty(t, links, tab.dump())
			tab.run(t, "click the link",
				chromedp.Navigate(`data:text/html,<a id="mail" href="`+getTestURL(port)+links[len(links)-1]+`">link</a>`),
				chromedp.Click("#mail", chromedp.ByQuery))
			if link.path == "/auth/reset" {
				tab.run(t, "set a new password",
					chromedp.WaitVisible(`input[name="password"]`, chromedp.ByQuery),
					chromedp.SetValue(`input[name="password"]`, "new-password", chromedp.ByQuery),
					chromedp.Click(`button[type="submit"]`, chromedp.ByQuery))
			}
			signedIn := waitFor(fmt.Sprintf(`location.pathname === "/" && document.body.innerText.includes(%q)`, email), 5*time.Second)
			tab.run(t, link.action+": see the home page as "+email, signedIn)
			tab.run(t, link.action+": still signed in after a reload", chromedp.Reload(), waitForWebSocketReady(5*time.Second), signedIn)
			if link.path == "/auth/reset" {
				tab.run(t, "log in with the new password", network.ClearBrowserCookies(),
					chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second),
					chromedp.SetValue(`form[action="/auth/login"] input[name="email"]`, email, chromedp.ByQuery),
					chromedp.SetValue(`form[action="/auth/login"] input[name="password"]`, "new-password", chromedp.ByQuery),
					chromedp.Click(`form[action="/auth/login"] button[type="submit"]`, chromedp.ByQuery), signedIn)
			}
		}
	})

	t.Run("a refused login shows the login page with the message", func(t *testing.T) {
		tab := newRecordedTab(t, appDir)
		const wrong = "Invalid email or password"
		var body string
		tab.run(t, "open the login page", chromedp.Navigate(getTestURL(port)+"/auth"), waitForWebSocketReady(5*time.Second))
		for i := range 8 {
			tab.run(t, fmt.Sprintf("wrong password %d", i+1),
				chromedp.Evaluate(`window.beforeLogin = true`, nil),
				chromedp.SetValue(`form[action="/auth/login"] input[name="email"]`, "login@example.com", chromedp.ByQuery),
				chromedp.SetValue(`form[action="/auth/login"] input[name="password"]`, "wrong-password", chromedp.ByQuery),
				chromedp.Click(`form[action="/auth/login"] button[type="submit"]`, chromedp.ByQuery),
				waitFor(fmt.Sprintf(`!window.beforeLogin && (document.body.innerText.includes(%q) || document.body.innerText.includes(%q))`, wrong, tooMany), 5*time.Second),
				waitForWebSocketReady(5*time.Second),
				chromedp.Text("body", &body, chromedp.ByQuery),
			)
			if strings.Contains(body, tooMany) {
				require.GreaterOrEqual(t, i, 5, "the first 5 are free%s", tab.dump())
				tab.run(t, "reload", chromedp.Reload(), waitForWebSocketReady(5*time.Second), chromedp.Text("body", &body, chromedp.ByQuery))
				require.NotContains(t, body, tooMany, tab.dump())
				require.Contains(t, body, "Sign in to your account")
				return
			}
		}
		t.Errorf("8 wrong passwords at once were all checked%s", tab.dump())
	})
}
