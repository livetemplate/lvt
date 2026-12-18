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
	e2etest "github.com/livetemplate/lvt/testing"
)

// TabSyncState has a field that follows the session's other tabs, and one that
// only survives a reload. The app has no Subscribe, no Publish and no action
// for its other tabs.
type TabSyncState struct {
	Counter int    `lvt:"persist,sync"`
	Search  string `lvt:"persist"`
}

type TabSyncController struct{}

func (c *TabSyncController) Increment(s TabSyncState, _ *livetemplate.Context) (TabSyncState, error) {
	s.Counter++
	return s, nil
}

func (c *TabSyncController) Find(s TabSyncState, ctx *livetemplate.Context) (TabSyncState, error) {
	s.Search = ctx.GetString("q")
	return s, nil
}

// TestCoreTabSync opens one page in two tabs of one browser, clicks in the
// first, and expects the second to show the new number and to keep its own
// search.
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
	<p id="search">Search: {{.Search}}</p>
	<form method="POST"><input name="q" id="q"><button name="find" id="find">Find</button></form>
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

	first := e2etest.OpenTab(t, chromeCtx.Context, pageURL)
	first.WaitConnected(t)
	second := e2etest.OpenTab(t, chromeCtx.Context, pageURL)
	second.WaitConnected(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("server log:\n%s", serverLog.String())
		}
	})
	find := func(tab *e2etest.Tab, text string) {
		t.Helper()
		tab.Run(t, "search", chromedp.SetValue(`#q`, text, chromedp.ByID))
		tab.Click(t, "#find")
		tab.WaitText(t, "#search", "Search: "+text)
	}

	first.WaitText(t, "#counter", "Counter: 0")
	second.WaitText(t, "#counter", "Counter: 0")

	// Each tab has its own search, and the clicks below must not change that.
	find(first, "milk")
	find(second, "bread")

	for i := 1; i <= 2; i++ {
		first.Click(t, "#inc")
		first.WaitText(t, "#counter", fmt.Sprintf("Counter: %d", i))
		second.WaitText(t, "#counter", fmt.Sprintf("Counter: %d", i))
	}

	// The second tab is a peer too: a click there reaches the first.
	second.Click(t, "#inc")
	second.WaitText(t, "#counter", "Counter: 3")
	first.WaitText(t, "#counter", "Counter: 3")
	first.WaitText(t, "#search", "Search: milk")
	second.WaitText(t, "#search", "Search: bread")

	// A reload keeps the search: the one the last active tab saved.
	second.Run(t, "reload", chromedp.Reload(), chromedp.WaitVisible(`#inc`, chromedp.ByID))
	second.WaitText(t, "#search", "Search: bread")
	second.WaitText(t, "#counter", "Counter: 3")

	if out := serverLog.String(); out != "" {
		t.Errorf("the server logged at WARN or above:\n%s", out)
	}
	first.NoConsoleErrors(t)
	second.NoConsoleErrors(t)
}
