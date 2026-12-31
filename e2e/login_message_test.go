//go:build browser

package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// TestLoginMessageShowsOnce logs in with a wrong password. The message is on
// the page, stays there when the WebSocket connects, and is gone after a
// reload. Then it logs in as a new user, and the home page shows the user until
// the logout, also in a second tab. The second tab stays as it is when the same
// user logs in again.
func TestLoginMessageShowsOnce(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "loginapp", nil)
	require.NoError(t, runLvtCommand(t, appDir, "gen", "auth", "--no-email-confirm"))
	require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))
	port := allocateTestPort()
	_ = buildAndRunNative(t, appDir, port)

	const message = "Invalid email or password"
	tab := newRecordedTab(t, appDir)
	shown := func() (n int) {
		t.Helper()
		tab.run(t, "count the messages", chromedp.Evaluate(fmt.Sprintf(`document.body.innerText.split(%q).length - 1`, message), &n))
		return n
	}
	firstTrees := func() (trees []string) {
		for _, m := range tab.ws.GetReceived() {
			if strings.Contains(m.Data, "Sign in to your account") {
				trees = append(trees, m.Data)
			}
		}
		return trees
	}

	const email, password = "someone@example.com", "right-password"
	submit := func(form, password string) chromedp.Tasks {
		return chromedp.Tasks{
			chromedp.SetValue(form+` input[name="email"]`, email, chromedp.ByQuery),
			chromedp.SetValue(form+` input[name="password"]`, password, chromedp.ByQuery),
			chromedp.Click(form+` button[type="submit"]`, chromedp.ByQuery),
		}
	}
	const loginForm, registerForm = `form[action="/auth/login"]`, `form[name="Register"]`

	tab.run(t, "log in with a wrong password",
		chromedp.Navigate(getTestURL(port)+"/auth"),
		waitForWebSocketReady(5*time.Second),
		submit(loginForm, "wrong-password"),
		waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, message), 10*time.Second),
		waitForWebSocketReady(5*time.Second),
	)
	require.Eventually(t, func() bool { return len(firstTrees()) == 2 }, 5*time.Second, 50*time.Millisecond, "the page after the login did not connect%s", tab.dump())
	if trees := firstTrees(); strings.Contains(trees[0], message) || strings.Count(trees[1], message) != 1 {
		t.Errorf("only the first tree after the login should have the message%s", tab.dump())
	}
	if n := shown(); n != 1 {
		t.Errorf("the message shows %d times after the WebSocket connects, want 1%s", n, tab.dump())
	}

	tab.run(t, "reload", chromedp.Reload(), waitForWebSocketReady(5*time.Second))
	require.Eventually(t, func() bool { return len(firstTrees()) == 3 }, 5*time.Second, 50*time.Millisecond, "the page did not connect after the reload%s", tab.dump())
	if n := shown(); n != 0 {
		t.Errorf("the message shows %d times after a reload, want 0%s", n, tab.dump())
	}

	tab.run(t, "register and log in",
		chromedp.Click(`button[name="SwitchToRegister"]`, chromedp.ByQuery),
		chromedp.WaitVisible(registerForm, chromedp.ByQuery),
		submit(registerForm, password),
		waitFor(`document.body.innerText.includes("Account created!")`, 5*time.Second),
		submit(loginForm, password),
		waitFor(`location.pathname === "/"`, 5*time.Second),
		waitForWebSocketReady(5*time.Second),
	)
	require.Eventually(t, func() bool { return len(tab.ws.FindMessages("Welcome")) > 0 }, 5*time.Second, 50*time.Millisecond, "the home page did not connect%s", tab.dump())
	var home string
	tab.run(t, "read the home page", chromedp.Text("body", &home, chromedp.ByQuery))
	if !strings.Contains(home, email) || !strings.Contains(home, "Logout") {
		t.Errorf("the home page should show the user after the WebSocket connects%s", tab.dump())
	}

	other, closeOther := chromedp.NewContext(tab.ctx)
	defer closeOther()
	require.NoError(t, chromedp.Run(other,
		chromedp.Navigate(getTestURL(port)+"/"),
		waitFor(fmt.Sprintf(`document.body.innerText.includes(%q)`, email), 5*time.Second),
		waitForWebSocketReady(5*time.Second),
		chromedp.Evaluate(`window.isOpen = true`, nil),
	), "open the home page in a second tab")

	tab.run(t, "log in again",
		chromedp.Navigate(getTestURL(port)+"/auth"),
		waitForWebSocketReady(5*time.Second),
		submit(loginForm, password),
		waitFor(`location.pathname === "/"`, 5*time.Second),
		waitForWebSocketReady(5*time.Second),
	)
	var stays bool
	require.NoError(t, chromedp.Run(other, chromedp.Sleep(2*time.Second), chromedp.Evaluate(`window.isOpen === true`, &stays)))
	if !stays {
		t.Errorf("the second tab loaded again, although the same user logged in%s", tab.dump())
	}

	tab.run(t, "log out",
		chromedp.Click(`a[href="/auth/logout"]`, chromedp.ByQuery),
		waitFor(`document.querySelector('a[href="/auth/logout"]') === null`, 5*time.Second),
		waitForWebSocketReady(5*time.Second),
	)
	require.Eventually(t, func() bool { return len(tab.ws.FindMessages("Welcome")) > 2 }, 5*time.Second, 50*time.Millisecond, "the home page did not connect after the logout%s", tab.dump())
	tab.run(t, "read the home page", chromedp.Text("body", &home, chromedp.ByQuery))
	if strings.Contains(home, email) || strings.Contains(home, "Logout") || !strings.Contains(home, "Login") {
		t.Errorf("the home page should not show the user after the logout%s", tab.dump())
	}
	require.NoError(t, chromedp.Run(other,
		waitFor(`document.querySelector('a[href="/auth/logout"]') === null`, 5*time.Second),
		chromedp.Text("body", &home, chromedp.ByQuery),
	), "the second tab keeps the user after the logout%s", tab.dump())
	if strings.Contains(home, email) || !strings.Contains(home, "Login") {
		t.Errorf("the second tab should not show the user after the logout: %s", home)
	}
}
