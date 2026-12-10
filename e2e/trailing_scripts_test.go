//go:build browser

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/e2e"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestE2E_TrailingScriptsOnce covers livetemplate#595: the <script> tags at
// the end of <body> sit after the page wrapper, and live updates leave them
// out, so the client never adds a second copy inside the wrapper.
func TestE2E_TrailingScriptsOnce(t *testing.T) {
	serverLogger := e2etest.NewServerLogger()
	serverLogger.Start()
	defer serverLogger.Stop()
	// slog.SetDefault is process-global, so this test must not run in parallel.
	prevSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, serverLogger.Writer()), nil)))
	defer slog.SetDefault(prevSlog)

	port, shutdown := startTrailingScriptsServer(t)
	defer shutdown()

	chromeCtx, cleanup := e2etest.SetupDockerChrome(t, 60*time.Second)
	defer cleanup()
	ctx := chromeCtx.Context
	consoleLog := e2etest.NewConsoleLogger()
	consoleLog.Start(ctx)
	wsLog := e2etest.RecordWSFrames(ctx)

	dump := func() {
		t.Log("──────── CONSOLE ────────")
		for _, l := range consoleLog.GetLogs() {
			t.Log(l.Type + ": " + strings.Join(l.Args, " "))
		}
		t.Log("──────── SERVER LOGS ────────")
		for _, l := range serverLogger.GetLogs() {
			t.Log(l)
		}
		t.Log("──────── WS FRAMES (last 20) ────────")
		wsLog.PrintLast(20)
		var html string
		if err := chromedp.Run(ctx, chromedp.OuterHTML("html", &html, chromedp.ByQuery)); err == nil {
			t.Logf("──────── RENDERED HTML ────────\n%s", html)
		}
	}

	if err := chromedp.Run(ctx,
		chromedp.Navigate(e2etest.GetChromeTestURL(port)),
		chromedp.WaitVisible("#bump", chromedp.ByID),
	); err != nil {
		dump()
		t.Fatalf("navigate: %v", err)
	}
	e2e.PollUntil(t, ctx, `window.liveTemplateClient && window.liveTemplateClient.isReady()`,
		10*time.Second, "the client never connected", dump)
	if err := chromedp.Run(ctx, chromedp.Click("#bump", chromedp.ByID)); err != nil {
		dump()
		t.Fatalf("click #bump: %v", err)
	}
	e2e.PollUntil(t, ctx, `document.getElementById("count").textContent.trim() === "1"`,
		10*time.Second, "the update never arrived", dump)

	var counts struct{ Client, Marker, InWrapper int }
	if err := chromedp.Run(ctx, chromedp.Evaluate(`({
		Client: document.querySelectorAll('script[src="/client.js"]').length,
		Marker: document.querySelectorAll('script[data-marker]').length,
		InWrapper: document.querySelectorAll('[data-lvt-id] script').length,
	})`, &counts)); err != nil {
		dump()
		t.Fatal(err)
	}
	if counts.Client != 1 || counts.Marker != 1 || counts.InWrapper != 0 {
		dump()
		t.Fatalf("scripts after an update: %+v, want one of each and none inside the wrapper", counts)
	}
	for _, f := range wsLog.GetMessages() {
		if f.Direction == "received" && strings.Contains(f.Data, "client.js") {
			dump()
			t.Fatalf("a live update carries the trailing script: %s", f.Data)
		}
	}
}

type trailingScriptsState struct{ Count int }

type trailingScriptsController struct{}

func (c *trailingScriptsController) Bump(s trailingScriptsState, _ *livetemplate.Context) (trailingScriptsState, error) {
	s.Count++
	return s, nil
}

const trailingScriptsTemplate = `<!DOCTYPE html>
<html>
<head><title>Trailing scripts</title></head>
<body>
  <p id="count">{{.Count}}</p>
  <button id="bump" lvt-on:click="Bump">bump</button>
  <script src="/client.js" defer></script>
  <script data-marker>window.markerRuns = (window.markerRuns || 0) + 1</script>
</body>
</html>`

func startTrailingScriptsServer(t *testing.T) (int, func()) {
	t.Helper()
	tmpl := livetemplate.Must(livetemplate.New("trailing-scripts-e2e"))
	if _, err := tmpl.Parse(trailingScriptsTemplate); err != nil {
		t.Fatalf("parse template: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", tmpl.Handle(&trailingScriptsController{}, livetemplate.AsState(&trailingScriptsState{})))
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)
	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("trailing scripts server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			slog.Error("trailing scripts server shutdown failed", slog.Any("error", err))
		}
	}
}
