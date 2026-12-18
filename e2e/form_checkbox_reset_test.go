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

// TestForm_SuccessResetsCheckboxes: after a successful submit, the form goes
// back to what the server rendered. A checkbox the user ticked is unticked,
// and a radio group returns to the rendered choice. A failed submit keeps
// both.
//
// It needs a client with the fix. Set LVT_LOCAL_CLIENT_JS to a built bundle
// to run it against an unreleased one.
func TestForm_SuccessResetsCheckboxes(t *testing.T) {
	serverLogger := e2etest.NewServerLogger()
	serverLogger.Start()
	defer serverLogger.Stop()
	// slog.SetDefault is process-global, so this test must not run in parallel.
	prevSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, serverLogger.Writer()), nil)))
	defer slog.SetDefault(prevSlog)

	port, shutdown := startCheckboxFormServer(t)
	defer shutdown()

	chromeCtx, cleanup := e2etest.SetupDockerChrome(t, 60*time.Second)
	defer cleanup()
	ctx := chromeCtx.Context
	consoleLog := e2etest.NewConsoleLogger()
	consoleLog.Start(ctx)
	wsLog := e2etest.RecordWSFrames(ctx)
	dump := func() {
		var lines []string
		for _, l := range consoleLog.GetLogs() {
			lines = append(lines, l.Type+": "+strings.Join(l.Args, " "))
		}
		t.Logf("──────── CONSOLE ────────\n%s", strings.Join(lines, "\n"))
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
	run := func(label string, actions ...chromedp.Action) {
		t.Helper()
		if err := chromedp.Run(ctx, actions...); err != nil {
			dump()
			t.Fatalf("%s: %v", label, err)
		}
	}
	type controls struct{ Urgent, Small, Large bool }
	read := func() controls {
		t.Helper()
		var c controls
		run("read controls", chromedp.Evaluate(`({
			urgent: document.querySelector('input[name="urgent"]').checked,
			small: document.querySelector('input[value="s"]').checked,
			large: document.querySelector('input[value="l"]').checked,
		})`, &c))
		return c
	}

	run("open", chromedp.Navigate(e2etest.GetChromeTestURL(port)), chromedp.WaitVisible(`input[name="item"]`, chromedp.ByQuery))
	e2e.PollUntil(t, ctx, `window.liveTemplateClient && window.liveTemplateClient.isReady()`, 10*time.Second, "the client never connected", dump)

	// An empty item fails, so the error arrives and the choices stay.
	run("pick", chromedp.Click(`input[name="urgent"]`, chromedp.ByQuery), chromedp.Click(`input[value="l"]`, chromedp.ByQuery))
	run("submit empty", chromedp.Click(`button[name="add"]`, chromedp.ByQuery))
	e2e.PollUntil(t, ctx, `!!document.querySelector('#err')`, 10*time.Second, "the error never came", dump)
	if got := read(); got != (controls{Urgent: true, Large: true}) {
		dump()
		t.Fatalf("after a failed submit: %+v, want urgent and large kept", got)
	}

	run("submit", chromedp.SendKeys(`input[name="item"]`, "Milk", chromedp.ByQuery), chromedp.Click(`button[name="add"]`, chromedp.ByQuery))
	e2e.PollUntil(t, ctx, `!!document.querySelector('li')`, 10*time.Second, "the item never appeared", dump)
	var added string
	run("read item", chromedp.Text("li", &added, chromedp.ByQuery))
	if added != "Milk urgent=true size=l" {
		dump()
		t.Fatalf("added %q, want the submitted choices", added)
	}
	e2e.PollUntil(t, ctx, `document.querySelector('input[name="item"]').value === ''`, 10*time.Second, "the form was never reset", dump)
	if got := read(); got != (controls{Small: true}) {
		dump()
		t.Fatalf("after a successful submit: %+v, want only the rendered small choice", got)
	}
}

type checkboxFormState struct {
	Items []string
}

type checkboxFormController struct{}

func (c *checkboxFormController) Add(s checkboxFormState, ctx *livetemplate.Context) (checkboxFormState, error) {
	item := ctx.GetString("item")
	if item == "" {
		return s, livetemplate.NewFieldError("item", errors.New("Name the item."))
	}
	s.Items = append(s.Items, fmt.Sprintf("%s urgent=%t size=%s", item, ctx.GetBool("urgent"), ctx.GetString("size")))
	return s, nil
}

const checkboxFormTemplate = `<!DOCTYPE html>
<html>
<head><title>Checkbox form</title></head>
<body>
  <ul>{{range .Items}}<li>{{.}}</li>{{end}}</ul>
  <form method="post">
    <label>Item <input name="item"></label>
    {{if .lvt.HasError "item"}}<p id="err">{{.lvt.Error "item"}}</p>{{end}}
    <label><input type="checkbox" name="urgent" value="yes"> Urgent</label>
    <label><input type="radio" name="size" value="s" checked> Small</label>
    <label><input type="radio" name="size" value="l"> Large</label>
    <button name="add">Add</button>
  </form>
  <script src="/client.js" defer></script>
</body>
</html>`

func startCheckboxFormServer(t *testing.T) (int, func()) {
	t.Helper()
	tmpl := livetemplate.Must(livetemplate.New("checkbox-form-e2e"))
	if _, err := tmpl.Parse(checkboxFormTemplate); err != nil {
		t.Fatalf("parse template: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", tmpl.Handle(&checkboxFormController{}, livetemplate.AsState(&checkboxFormState{})))
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)
	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("checkbox form server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}
}
