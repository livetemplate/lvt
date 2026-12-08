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

// TestE2E_DuplicateKeyWarning covers livetemplate/client#177: a page in debug
// mode, turned on by data-lvt-debug, warns about two siblings that share a
// data-key when a patch runs.
//
// It needs a client that has the warning. Set LVT_LOCAL_CLIENT_JS to a built
// bundle to run it against an unreleased one.
func TestE2E_DuplicateKeyWarning(t *testing.T) {
	serverLogger := e2etest.NewServerLogger()
	serverLogger.Start()
	defer serverLogger.Stop()
	// slog.SetDefault is process-global, so this test must not run in parallel.
	// Restored before serverLogger.Stop closes the logger's pipe.
	prevSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(
		io.MultiWriter(os.Stderr, serverLogger.Writer()),
		&slog.HandlerOptions{Level: slog.LevelDebug},
	)))
	defer slog.SetDefault(prevSlog)

	port, shutdown := startDuplicateKeyServer(t)
	defer shutdown()

	chromeCtx, cleanup := e2etest.SetupDockerChrome(t, 60*time.Second)
	defer cleanup()
	ctx := chromeCtx.Context

	consoleLog := e2etest.NewConsoleLogger()
	consoleLog.Start(ctx)
	wsLog := e2etest.RecordWSFrames(ctx)

	consoleLines := func() []string {
		var lines []string
		for _, l := range consoleLog.GetLogs() {
			lines = append(lines, l.Type+": "+strings.Join(l.Args, " "))
		}
		return lines
	}
	warnings := func() []string {
		var out []string
		for _, line := range consoleLines() {
			// The message is the client's own wording (dom/duplicate-keys.ts
			// in livetemplate/client). The console logger quotes each
			// argument, so the key's own quotes arrive escaped.
			if strings.Contains(line, `Duplicate key \"same\" on 2 elements (<li>, <li>)`) {
				out = append(out, line)
			}
		}
		return out
	}
	dump := func() {
		t.Logf("──────── CONSOLE ────────\n%s", strings.Join(consoleLines(), "\n"))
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

	// Let any warning from the connect-time patch arrive, so the count below
	// only grows because of the patch the click causes.
	time.Sleep(500 * time.Millisecond)
	before := len(warnings())

	if err := chromedp.Run(ctx, chromedp.Click("#bump", chromedp.ByID)); err != nil {
		dump()
		t.Fatalf("click #bump: %v", err)
	}
	e2e.PollUntil(t, ctx, `document.getElementById("second").textContent.trim() === "1"`,
		10*time.Second, "the patch never changed the second item", dump)

	// A duplicate warning has time to show up before "once per patch" is read.
	time.Sleep(500 * time.Millisecond)
	if got := len(warnings()) - before; got != 1 {
		dump()
		t.Fatalf("want one duplicate-key warning for the patch, got %d", got)
	}
}

type duplicateKeyState struct {
	Count int
}

type duplicateKeyController struct{}

func (c *duplicateKeyController) Bump(s duplicateKeyState, _ *livetemplate.Context) (duplicateKeyState, error) {
	s.Count++
	return s, nil
}

const duplicateKeyTemplate = `<!DOCTYPE html>
<html>
<head><title>Duplicate keys</title></head>
<body {{if .lvt.DevMode}}data-lvt-debug{{end}}>
  <ul>
    <li data-key="same">first</li>
    <li data-key="same" id="second">{{.Count}}</li>
  </ul>
  <button id="bump" lvt-on:click="Bump">bump</button>
  <script src="/client.js" defer></script>
</body>
</html>`

func startDuplicateKeyServer(t *testing.T) (int, func()) {
	t.Helper()

	tmpl := livetemplate.Must(livetemplate.New("duplicate-key-e2e", livetemplate.WithDevMode(true)))
	if _, err := tmpl.Parse(duplicateKeyTemplate); err != nil {
		t.Fatalf("parse template: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", tmpl.Handle(&duplicateKeyController{}, livetemplate.AsState(&duplicateKeyState{})))
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)

	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("duplicate key server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			slog.Error("duplicate key server shutdown failed", slog.Any("error", err))
		}
	}
}
