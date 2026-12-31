//go:build browser

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/stretchr/testify/require"
)

// TestResourceNeedsLogin adds a resource with the lvt binary to an app that has a sign-in.
// A visitor gets the login page at each address of the resource. A signed-in user adds a
// record, opens and changes it, and it is there after a reload.
func TestResourceNeedsLogin(t *testing.T) {
	lvt := filepath.Join(t.TempDir(), "lvt")
	build := exec.Command("go", "build", "-o", lvt, ".")
	build.Dir, build.Env = localLvt(), append(os.Environ(), "GOWORK=off")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "%s", out)

	appDir := createTestApp(t, t.TempDir(), "guardapp", nil)
	for _, args := range [][]string{
		{"gen", "auth", "--no-email-confirm"},
		{"gen", "resource", "posts", "title:string", "--edit-mode", "page"},
		{"migration", "up"},
	} {
		cmd := exec.Command(lvt, args...)
		cmd.Dir, cmd.Env = appDir, append(os.Environ(), "GOWORK=off")
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	port := allocateTestPort()
	_ = buildAndRunNative(t, appDir, port)
	site := getTestURL(port)
	tab := newRecordedTab(t, appDir)

	const loginForm, registerForm = `form[action="/auth/login"]`, `form[name="Register"]`
	for _, page := range []string{"/posts", "/posts/", "/posts/1", "/posts/1/edit"} {
		var path, body string
		tab.run(t, "open "+page+" as a visitor",
			chromedp.Navigate(site+page),
			chromedp.WaitVisible(loginForm, chromedp.ByQuery),
			chromedp.Location(&path),
			chromedp.Text("body", &body, chromedp.ByQuery),
		)
		if path != site+"/auth" || strings.Contains(body, "Posts") {
			t.Fatalf("a visitor gets %s at %s%s", path, page, tab.dump())
		}
	}

	submit := func(form string) chromedp.Tasks {
		return chromedp.Tasks{
			chromedp.SetValue(form+` input[name="email"]`, "someone@example.com", chromedp.ByQuery),
			chromedp.SetValue(form+` input[name="password"]`, "right-password", chromedp.ByQuery),
			chromedp.Click(form+` button[type="submit"]`, chromedp.ByQuery),
		}
	}
	tab.run(t, "register and log in",
		waitForWebSocketReady(5*time.Second),
		chromedp.Click(`button[name="SwitchToRegister"]`, chromedp.ByQuery),
		chromedp.WaitVisible(registerForm, chromedp.ByQuery),
		submit(registerForm),
		waitFor(`document.body.innerText.includes("Account created!")`, 5*time.Second),
		submit(loginForm),
		waitFor(`location.pathname === "/"`, 5*time.Second),
	)

	const row = `table a[href^="/posts/"]`
	tab.run(t, "add a post",
		chromedp.Navigate(site+"/posts"),
		waitForWebSocketReady(5*time.Second),
		chromedp.Click(`[command="show-modal"][commandfor="add-modal"]`, chromedp.ByQuery),
		chromedp.WaitVisible(`form[name="add"] input[name="title"]`, chromedp.ByQuery),
		chromedp.SetValue(`form[name="add"] input[name="title"]`, "First", chromedp.ByQuery),
		chromedp.Click(`form[name="add"] button[type="submit"]`, chromedp.ByQuery),
		waitFor(`document.querySelector('`+row+`')?.innerText.includes("First")`, 5*time.Second),
	)
	tab.run(t, "change it on its own page",
		chromedp.Evaluate(`location.href = document.querySelector('`+row+`').href + "/edit"`, nil),
		chromedp.WaitVisible(`form[name="update"] input[name="title"]`, chromedp.ByQuery),
		waitForWebSocketReady(5*time.Second),
		chromedp.SetValue(`form[name="update"] input[name="title"]`, "Second", chromedp.ByQuery),
		chromedp.Click(`form[name="update"] button[type="submit"]`, chromedp.ByQuery),
		waitFor(`!document.querySelector('form[name="update"]') && document.body.innerText.includes("Second")`, 5*time.Second),
	)
	tab.run(t, "reload the list",
		chromedp.Navigate(site+"/posts"),
		waitFor(`document.querySelector('`+row+`')?.innerText.includes("Second")`, 5*time.Second),
	)
	tab.run(t, "log out",
		chromedp.Navigate(site+"/auth/logout"),
		chromedp.Navigate(site+"/posts"),
		chromedp.WaitVisible(loginForm, chromedp.ByQuery),
	)
}
