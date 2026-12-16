//go:build browser

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/e2e"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TabSyncState has one field that survives a reload. The app has no
// Subscribe, no Publish and no action for its other tabs.
type TabSyncState struct {
	Counter int `lvt:"persist"`
}

type TabSyncController struct{}

func (c *TabSyncController) Increment(s TabSyncState, _ *livetemplate.Context) (TabSyncState, error) {
	s.Counter++
	return s, nil
}

// TestCoreTabSync opens one page in two tabs of one browser, clicks in the
// first, and expects the second to show the new number.
func TestCoreTabSync(t *testing.T) {
	// slog.SetDefault is process-global, so this test must not run in parallel.
	serverLog := e2etest.NewSafeBuffer()
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(serverLog, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(previous)

	tmpl := livetemplate.Must(livetemplate.New("tab-sync-e2e"))
	if _, err := tmpl.Parse(`<!DOCTYPE html>
<html>
<head><title>Tab sync</title></head>
<body>
	<h1 id="counter">Counter: {{.Counter}}</h1>
	<form method="POST"><button name="increment" id="inc">+1</button></form>
	<script src="/client.js"></script>
</body>
</html>`); err != nil {
		t.Fatalf("parse the template: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", tmpl.Handle(&TabSyncController{}, livetemplate.AsState(&TabSyncState{})))
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)

	listener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	server := &http.Server{Handler: mux}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()

	chromeCtx, cleanup := e2etest.SetupDockerChrome(t, 60*time.Second)
	defer cleanup()
	pageURL := e2etest.GetChromeTestURL(port)

	type tab struct {
		name    string
		ctx     context.Context
		console *e2etest.ConsoleLogger
		frames  *e2etest.WSMessageLogger
	}
	open := func(name string, ctx context.Context) *tab {
		t.Helper()
		tb := &tab{name: name, ctx: ctx, console: e2etest.NewConsoleLogger(), frames: e2etest.RecordWSFrames(ctx)}
		tb.console.Start(ctx)
		if err := chromedp.Run(ctx,
			chromedp.Navigate(pageURL),
			chromedp.WaitVisible(`#inc`, chromedp.ByID),
			e2etest.WaitFor(`(() => {
				const w = document.querySelector('[data-lvt-id]');
				return w && !w.hasAttribute('data-lvt-loading');
			})()`, 10*time.Second),
		); err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		return tb
	}
	// shows polls from the test. A tab in the background does not run the
	// animation frames that a wait inside the page needs.
	shows := func(tb *tab, want string) {
		t.Helper()
		e2e.PollUntil(t, tb.ctx,
			fmt.Sprintf(`document.querySelector('#counter').textContent.trim() === %q`, want),
			10*time.Second, tb.name+" to show "+want, nil)
	}

	first := open("the first tab", chromeCtx.Context)
	// A second tab of the same browser shares the session cookie.
	secondCtx, cancelSecond := chromedp.NewContext(chromeCtx.Context)
	defer cancelSecond()
	second := open("the second tab", secondCtx)

	defer func() {
		if !t.Failed() {
			return
		}
		for _, tb := range []*tab{first, second} {
			var html string
			_ = chromedp.Run(tb.ctx, chromedp.OuterHTML(`html`, &html, chromedp.ByQuery))
			for _, entry := range tb.console.GetLogs() {
				t.Logf("%s console [%s] %s", tb.name, entry.Type, entry.Message)
			}
			for _, frame := range tb.frames.GetMessages() {
				t.Logf("%s WebSocket %s: %s", tb.name, frame.Direction, frame.Data)
			}
			t.Logf("%s HTML:\n%s", tb.name, html)
		}
		t.Logf("server log:\n%s", serverLog.String())
	}()

	shows(first, "Counter: 0")
	shows(second, "Counter: 0")

	for i := 1; i <= 2; i++ {
		if err := chromedp.Run(first.ctx, chromedp.Click(`#inc`, chromedp.ByID)); err != nil {
			t.Fatalf("click %d: %v", i, err)
		}
		shows(first, fmt.Sprintf("Counter: %d", i))
		shows(second, fmt.Sprintf("Counter: %d", i))
	}

	// The second tab is a peer too: a click there reaches the first.
	if err := chromedp.Run(second.ctx, chromedp.Click(`#inc`, chromedp.ByID)); err != nil {
		t.Fatalf("click in the second tab: %v", err)
	}
	shows(second, "Counter: 3")
	shows(first, "Counter: 3")

	if out := serverLog.String(); out != "" {
		t.Errorf("the server logged at WARN or above:\n%s", out)
	}
	for _, tb := range []*tab{first, second} {
		for _, entry := range tb.console.GetErrors() {
			t.Errorf("%s console error: %s", tb.name, entry.Message)
		}
	}
}
