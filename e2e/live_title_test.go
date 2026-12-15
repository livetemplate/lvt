package e2e_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"
	e2etest "github.com/livetemplate/lvt/testing"
)

type liveTitleState struct {
	Unread int
}

type liveTitleController struct{}

func (liveTitleController) Read(s liveTitleState, _ *livetemplate.Context) (liveTitleState, error) {
	s.Unread = 0
	return s, nil
}

func (liveTitleController) More(s liveTitleState, _ *livetemplate.Context) (liveTitleState, error) {
	s.Unread++
	return s, nil
}

// TestLiveTitle: a page whose <title> is built from its data gets a new
// tab title after each action that changes it, with no reload. On failure
// it prints the browser console, the WebSocket frames, the server log and
// the rendered HTML.
func TestLiveTitle(t *testing.T) {
	var serverLog bytes.Buffer
	var logMu sync.Mutex
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lockedWriter{&logMu, &serverLog}, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	tmpl := livetemplate.Must(livetemplate.New("live-title"))
	if _, err := tmpl.Parse(`<!DOCTYPE html>
<html>
<head>
	<title>{{if .Unread}}({{.Unread}}) {{end}}Inbox</title>
</head>
<body>
	<p>Unread: <strong id="unread">{{.Unread}}</strong></p>
	<button id="read" lvt-on:click="read">Read</button>
	<button id="more" lvt-on:click="more">More</button>
	<script src="/client.js"></script>
</body>
</html>`); err != nil {
		t.Fatalf("parse: %v", err)
	}

	mux := http.NewServeMux()
	mux.Handle("/", tmpl.Handle(liveTitleController{}, livetemplate.AsState(&liveTitleState{Unread: 3})))
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)
	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server", "error", err)
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	})

	chrome, cleanup := e2etest.SetupDockerChrome(t, 30*time.Second)
	defer cleanup()
	ctx := chrome.Context

	var events []string
	var evMu sync.Mutex
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		evMu.Lock()
		defer evMu.Unlock()
		switch e := ev.(type) {
		case *runtime.EventConsoleAPICalled:
			var parts []string
			for _, a := range e.Args {
				parts = append(parts, string(a.Value))
			}
			events = append(events, "[console."+string(e.Type)+"] "+strings.Join(parts, " "))
		case *network.EventWebSocketFrameReceived:
			events = append(events, "[ws recv] "+e.Response.PayloadData)
		case *network.EventWebSocketFrameSent:
			events = append(events, "[ws sent] "+e.Response.PayloadData)
		}
	})
	defer func() {
		if !t.Failed() {
			return
		}
		var html string
		dump, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = chromedp.Run(dump, chromedp.OuterHTML("html", &html))
		evMu.Lock()
		logMu.Lock()
		t.Logf("--- browser ---\n%s\n--- server log ---\n%s\n--- html ---\n%s", strings.Join(events, "\n"), serverLog.String(), html)
		logMu.Unlock()
		evMu.Unlock()
	}()

	title := func(want string) chromedp.Action {
		return e2etest.WaitFor(fmt.Sprintf("document.title === %q", want), 5*time.Second)
	}
	if err := chromedp.Run(ctx,
		network.Enable(),
		chromedp.Navigate(e2etest.GetChromeTestURL(port)),
		chromedp.WaitVisible(`#unread`, chromedp.ByID),
		e2etest.WaitForWebSocketReady(5*time.Second),
		title("(3) Inbox"),
		chromedp.Evaluate(`window.__noReload = true`, nil),
		chromedp.Click(`#read`, chromedp.ByID),
		e2etest.WaitFor(`document.getElementById('unread').textContent === '0'`, 5*time.Second),
		title("Inbox"),
		chromedp.Click(`#more`, chromedp.ByID),
		title("(1) Inbox"),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	var kept bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__noReload === true`, &kept)); err != nil || !kept {
		t.Fatalf("the page reloaded: %v", err)
	}
	evMu.Lock()
	frames := strings.Join(events, "\n")
	evMu.Unlock()
	if !strings.Contains(frames, `"title":"(1) Inbox"`) {
		t.Errorf("no WebSocket frame carried the new title")
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}
