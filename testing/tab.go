package testing

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
)

// NewBrowser starts a browser that runs until the test ends. Its tabs share
// cookies, so they are one session, as the tabs of a visitor's browser are.
func NewBrowser(t *testing.T) context.Context {
	t.Helper()
	allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("no-sandbox", true),
		chromedp.WSURLReadTimeout(45*time.Second),
	)...)
	t.Cleanup(cancel)
	browser, cancel := chromedp.NewContext(allocCtx)
	t.Cleanup(cancel)
	if err := chromedp.Run(browser); err != nil {
		t.Fatalf("start the browser: %v", err)
	}
	return browser
}

// Tab is one browser tab. It records the console and the WebSocket frames, and
// prints them with the rendered HTML when the test fails.
type Tab struct {
	WS      *WSMessageLogger
	ctx     context.Context
	console *ConsoleLogger
}

// OpenTab opens url in a new tab of the browser and waits for the page.
func OpenTab(t *testing.T, browser context.Context, url string) *Tab {
	t.Helper()
	ctx, cancel := chromedp.NewContext(browser)
	t.Cleanup(cancel)
	ctx, cancel = context.WithTimeout(ctx, 90*time.Second)
	t.Cleanup(cancel)
	b := &Tab{ctx: ctx, console: NewConsoleLogger(), WS: RecordWSFrames(ctx)}
	b.console.Start(ctx)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("console: %+v\nWebSocket: %+v\nHTML:\n%s", b.console.GetLogs(), b.WS.GetMessages(), b.HTML())
		}
	})
	if err := chromedp.Run(ctx, network.Enable(), ServeCDNFromCache(ctx),
		chromedp.Navigate(url), chromedp.WaitReady("[data-lvt-id]", chromedp.ByQuery)); err != nil {
		t.Fatalf("open %s: %v", url, err)
	}
	return b
}

// AppInTwoTabs builds and starts the app in pkg, a path from the test's
// folder, and opens it with TwoTabs. The test fails if the server logs a
// problem.
func AppInTwoTabs(t *testing.T, pkg string) (first, second *Tab) {
	t.Helper()
	if testing.Short() {
		t.Skip("drives a browser")
	}
	server := StartServer(t, ServerOptions{Package: pkg})
	t.Cleanup(func() { NoServerProblems(t, server.Logs.String()) })
	return TwoTabs(t, server.URL)
}

// TwoTabs opens url in two connected tabs of one browser. The test fails if
// either tab logs an error in its console.
func TwoTabs(t *testing.T, url string) (first, second *Tab) {
	t.Helper()
	browser := NewBrowser(t)
	open := func() *Tab {
		t.Helper()
		tab := OpenTab(t, browser, url)
		tab.WaitConnected(t)
		t.Cleanup(func() { tab.NoConsoleErrors(t) })
		return tab
	}
	return open(), open()
}

// HTML is the page as the browser has it now.
func (b *Tab) HTML() string {
	var html string
	_ = chromedp.Run(b.ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery))
	return html
}

// WaitConnected waits for the client and its first WebSocket frame, so an
// action that follows goes over the WebSocket and not as a form post.
func (b *Tab) WaitConnected(t *testing.T) {
	t.Helper()
	b.WaitFor(t, `!!(window.liveTemplateClient && window.liveTemplateClient.isReady())`)
	if _, err := b.WS.WaitForMessage("", 15*time.Second); err != nil {
		t.Fatalf("the page did not open a WebSocket: %v", err)
	}
}

// Click clicks the first element that matches the CSS selector.
func (b *Tab) Click(t *testing.T, selector string) {
	t.Helper()
	b.Run(t, "click "+selector, chromedp.Click(selector, chromedp.ByQuery))
}

// Type sends the text to the first element that matches the CSS selector.
func (b *Tab) Type(t *testing.T, selector, text string) {
	t.Helper()
	b.Run(t, "type in "+selector, chromedp.SendKeys(selector, text, chromedp.ByQuery))
}

// Run runs browser actions in the tab. what names them in a failure.
func (b *Tab) Run(t *testing.T, what string, actions ...chromedp.Action) {
	t.Helper()
	if err := chromedp.Run(b.ctx, actions...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// WaitFor waits until the JavaScript condition is true. The test asks in a
// loop: a wait inside the page stops in a background tab, which runs no
// animation frames.
func (b *Tab) WaitFor(t *testing.T, condition string) {
	t.Helper()
	b.Run(t, "wait", WaitFor(condition, 10*time.Second))
}

// jsString writes s as a JavaScript string literal. Go's %q is not one: it
// writes a character it cannot print as \U0010ffff, which JavaScript reads as
// the letter U and eight more characters.
func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// WaitValue waits until the JavaScript expression gives the string want.
func (b *Tab) WaitValue(t *testing.T, expr, want string) {
	t.Helper()
	b.WaitFor(t, fmt.Sprintf(`(%s) === %s`, expr, jsString(want)))
}

// WaitText waits until the first element that matches the CSS selector holds
// the text, and nothing else but spaces around it.
func (b *Tab) WaitText(t *testing.T, selector, want string) {
	t.Helper()
	b.WaitValue(t, fmt.Sprintf(`(document.querySelector(%s) || {textContent: ''}).textContent.trim()`, jsString(selector)), want)
}

// Unchanged runs act, which uses another tab, and fails the test if this tab
// gets a message from the server or its page changes.
func (b *Tab) Unchanged(t *testing.T, act func()) {
	t.Helper()
	html, received := b.HTML(), b.WS.CountByDirection("received")
	act()
	time.Sleep(500 * time.Millisecond) // a message for this tab leaves with the reply act waited for
	if n := b.WS.CountByDirection("received") - received; n != 0 {
		t.Errorf("the other tab's action sent this tab %d messages, want none", n)
	}
	if now := b.HTML(); now != html {
		t.Errorf("the other tab's action changed this tab. Before:\n%s", html)
	}
}

// NoConsoleErrors fails the test for each error in the browser's console.
func (b *Tab) NoConsoleErrors(t *testing.T) {
	t.Helper()
	for _, e := range b.console.GetErrors() {
		t.Errorf("browser error: %s", e.Message)
	}
}

// NoServerProblems fails the test for each WARN or ERROR line in a server log.
// The warning that LVT_INSPECT is on is no problem: a person set the variable.
func NoServerProblems(t *testing.T, log string) {
	t.Helper()
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, "LVT_INSPECT is on") {
			continue
		}
		if strings.Contains(line, " WARN ") || strings.Contains(line, " ERROR ") {
			t.Errorf("the server logged a problem: %s", line)
		}
	}
}
