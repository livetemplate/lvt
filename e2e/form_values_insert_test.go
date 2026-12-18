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

// TestForm_TypedValuesSurviveInsert: a failed submit makes the server insert
// a warning and a checkbox in the middle of the form. The fields after it
// keep what the user typed, and the field the error marks keeps its text
// too, so the next submit posts every value. The focused field keeps its
// focus and caret.
//
// It needs a client with the fix. Set LVT_LOCAL_CLIENT_JS to a built bundle
// to run it against an unreleased one.
func TestForm_TypedValuesSurviveInsert(t *testing.T) {
	serverLogger := e2etest.NewServerLogger()
	serverLogger.Start()
	defer serverLogger.Stop()
	// slog.SetDefault is process-global, so this test must not run in parallel.
	prevSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, serverLogger.Writer()), nil)))
	defer slog.SetDefault(prevSlog)

	port, shutdown := startInsertFormServer(t)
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

	run("open", chromedp.Navigate(e2etest.GetChromeTestURL(port)), chromedp.WaitVisible(`input[name="phone"]`, chromedp.ByQuery))
	e2e.PollUntil(t, ctx, `window.liveTemplateClient && window.liveTemplateClient.isReady()`, 10*time.Second, "the client never connected", dump)

	typed := map[string]string{"name": "Ada", "street": "Nowhere 1", "city": "10999 Berlin", "email": "ada@example.com", "phone": "030 1234567"}
	for _, f := range []string{"name", "street", "city", "email", "phone"} {
		run("type "+f, chromedp.SendKeys(`input[name="`+f+`"]`, typed[f], chromedp.ByQuery))
	}
	// The caret sits inside the phone number when the warning arrives.
	run("submit", chromedp.Evaluate(`(() => {
		const p = document.querySelector('input[name="phone"]'); p.focus(); p.setSelectionRange(3, 5);
		document.querySelector('button[name="save"]').click();
	})()`, nil))
	e2e.PollUntil(t, ctx, `!!document.querySelector('#warn')`, 10*time.Second, "the warning never came", dump)

	for f, want := range typed {
		var got string
		run("read "+f, chromedp.Value(`input[name="`+f+`"]`, &got, chromedp.ByQuery))
		if got != want {
			dump()
			t.Fatalf("after the warning, %s holds %q, want %q", f, got, want)
		}
	}
	var focus struct {
		Name       string
		Start, End int
	}
	run("read focus", chromedp.Evaluate(`({name: document.activeElement.name, start: document.activeElement.selectionStart, end: document.activeElement.selectionEnd})`, &focus))
	if focus.Name != "phone" || focus.Start != 3 || focus.End != 5 {
		dump()
		t.Fatalf("focus after the warning: %+v, want phone 3-5", focus)
	}

	// The second submit, with the box ticked, posts every value.
	run("confirm", chromedp.Click(`input[name="keep"]`, chromedp.ByQuery), chromedp.Click(`button[name="save"]`, chromedp.ByQuery))
	e2e.PollUntil(t, ctx, `!!document.querySelector('#saved')`, 10*time.Second, "the second submit never saved", dump)
	var saved string
	run("read saved", chromedp.Text("#saved", &saved, chromedp.ByQuery))
	if want := "Ada|Nowhere 1|10999 Berlin|ada@example.com|030 1234567"; saved != want {
		dump()
		t.Fatalf("saved %q, want %q", saved, want)
	}
}

type insertFormState struct {
	Saved string
}

type insertFormController struct{}

// Save refuses an address it does not know until the user ticks "keep",
// the way a form asks to confirm an address a lookup cannot find.
func (c *insertFormController) Save(s insertFormState, ctx *livetemplate.Context) (insertFormState, error) {
	if !ctx.GetBool("keep") {
		return s, livetemplate.NewFieldError("street", errors.New("We could not find this address."))
	}
	var parts []string
	for _, f := range []string{"name", "street", "city", "email", "phone"} {
		parts = append(parts, ctx.GetString(f))
	}
	s.Saved = strings.Join(parts, "|")
	return s, nil
}

const insertFormTemplate = `<!DOCTYPE html>
<html>
<head><title>Insert form</title></head>
<body>
  <form method="post">
    <label>Name <input name="name"></label>
    <label>Street <input name="street" {{.lvt.AriaInvalid "street"}}></label>
    <label>City <input name="city"></label>
    {{if .lvt.HasError "street"}}<p id="warn">{{.lvt.Error "street"}}</p>
    <label><input type="checkbox" name="keep" value="true"> Keep it</label>{{end}}
    <label>Email <input name="email"></label>
    <label>Phone <input name="phone"></label>
    <button name="save">Save</button>
  </form>
  {{if .Saved}}<p id="saved">{{.Saved}}</p>{{end}}
  <script src="/client.js" defer></script>
</body>
</html>`

func startInsertFormServer(t *testing.T) (int, func()) {
	t.Helper()
	tmpl := livetemplate.Must(livetemplate.New("insert-form-e2e"))
	if _, err := tmpl.Parse(insertFormTemplate); err != nil {
		t.Fatalf("parse template: %v", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", tmpl.Handle(&insertFormController{}, livetemplate.AsState(&insertFormState{})))
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)
	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("insert form server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
	}
}
