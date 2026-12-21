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

// TestE2E_RangeTemplateSwap: one slot shows the same rows in one of two
// lists, as <b> rows or as <i> rows. When the list changes, the rows keep
// their keys and values, and only their HTML changes. The page must show the
// new list after each click. Each layout puts the list in a different place:
// in a div, beside a heading and a footer, and as the first thing in <body>.
//
// Set LVT_LOCAL_CLIENT_JS to a built bundle to run it against an unreleased
// client.
func TestE2E_RangeTemplateSwap(t *testing.T) {
	serverLogger := e2etest.NewServerLogger()
	serverLogger.Start()
	defer serverLogger.Stop()
	// slog.SetDefault is process-global, so this test must not run in parallel.
	prevSlog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(
		io.MultiWriter(os.Stderr, serverLogger.Writer()),
		&slog.HandlerOptions{Level: slog.LevelDebug},
	)))
	defer slog.SetDefault(prevSlog)

	port, shutdown := startSwapServer(t)
	defer shutdown()

	chromeCtx, cleanup := e2etest.SetupDockerChrome(t, 60*time.Second)
	defer cleanup()
	ctx := chromeCtx.Context
	consoleLog := e2etest.NewConsoleLogger()
	consoleLog.Start(ctx)
	wsLog := e2etest.RecordWSFrames(ctx)

	for _, layout := range []string{"div", "heading", "body"} {
		t.Run(layout, func(t *testing.T) {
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
			if err := chromedp.Run(ctx,
				chromedp.Navigate(e2etest.GetChromeTestURL(port)+"/"+layout),
				chromedp.WaitVisible("#toggle", chromedp.ByID),
			); err != nil {
				dump()
				t.Fatalf("navigate: %v", err)
			}
			e2e.PollUntil(t, ctx, `window.liveTemplateClient && window.liveTemplateClient.isReady()`,
				10*time.Second, "the client never connected", dump)

			steps := []struct{ click, want string }{
				{"", "B:1:a,B:2:b"},
				{"toggle", "I:1:a,I:2:b"},
				{"toggle", "B:1:a,B:2:b"},
				{"empty", ""},
				{"toggle", ""},
				{"fill", "I:1:a,I:2:b"},
				{"add", "I:0:z,I:1:a,I:2:b"},
				{"toggle", "B:0:z,B:1:a,B:2:b"},
				{"fill", "B:1:a,B:2:b"},
				{"toggle", "I:1:a,I:2:b"},
			}
			for i, step := range steps {
				if step.click != "" {
					if err := chromedp.Run(ctx, chromedp.Click("#"+step.click, chromedp.ByID)); err != nil {
						dump()
						t.Fatalf("step %d: click #%s: %v", i, step.click, err)
					}
				}
				e2e.PollUntil(t, ctx, fmt.Sprintf(`(%s) === %q`, swapRowsJS, step.want),
					5*time.Second, fmt.Sprintf("step %d (%s): the page never showed %q", i, step.click, step.want), func() {
						var got string
						_ = chromedp.Run(ctx, chromedp.Evaluate(swapRowsJS, &got))
						t.Logf("step %d: the page shows %q", i, got)
						dump()
					})
			}
		})
	}
}

// swapRowsJS lists the rows of either list as TAG:key:text, in page order.
const swapRowsJS = `Array.from(document.querySelectorAll("b[data-key], i[data-key]")).map(e => e.tagName + ":" + e.dataset.key + ":" + e.textContent).join(",")`

type swapTask struct {
	ID   string
	Text string
}

type swapState struct {
	Grid  bool
	Tasks []swapTask
}

func swapTasks() []swapTask { return []swapTask{{"1", "a"}, {"2", "b"}} }

type swapController struct{}

func (c *swapController) Toggle(s swapState, _ *livetemplate.Context) (swapState, error) {
	s.Grid = !s.Grid
	return s, nil
}

func (c *swapController) Empty(s swapState, _ *livetemplate.Context) (swapState, error) {
	s.Tasks = []swapTask{}
	return s, nil
}

func (c *swapController) Fill(s swapState, _ *livetemplate.Context) (swapState, error) {
	s.Tasks = swapTasks()
	return s, nil
}

func (c *swapController) Add(s swapState, _ *livetemplate.Context) (swapState, error) {
	s.Tasks = append([]swapTask{{"0", "z"}}, s.Tasks...)
	return s, nil
}

const swapList = `{{if .Grid}}{{range .Tasks}}<b data-key="{{.ID}}">{{.Text}}</b>{{end}}` +
	`{{else}}{{range .Tasks}}<i data-key="{{.ID}}">{{.Text}}</i>{{end}}{{end}}`

const swapButtons = `<button id="toggle" lvt-on:click="Toggle">toggle</button>
  <button id="empty" lvt-on:click="Empty">empty</button>
  <button id="fill" lvt-on:click="Fill">fill</button>
  <button id="add" lvt-on:click="Add">add</button>`

const swapPage = `<!DOCTYPE html>
<html>
<head><title>Two lists</title></head>
<body>%s
  <script src="/client.js" defer></script>
</body>
</html>`

func startSwapServer(t *testing.T) (int, func()) {
	t.Helper()
	bodies := map[string]string{
		"div":     `<div id="list">` + swapList + `</div>` + swapButtons,
		"heading": `<h1>Tasks</h1>` + swapList + `<footer>end</footer>` + swapButtons,
		"body":    swapList + swapButtons,
	}
	mux := http.NewServeMux()
	for layout, body := range bodies {
		tmpl := livetemplate.Must(livetemplate.New("swap-"+layout, livetemplate.WithDevMode(true)))
		if _, err := tmpl.Parse(fmt.Sprintf(swapPage, body)); err != nil {
			t.Fatalf("parse template %s: %v", layout, err)
		}
		mux.Handle("/"+layout, tmpl.Handle(&swapController{}, livetemplate.AsState(&swapState{Grid: true, Tasks: swapTasks()})))
	}
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)

	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("swap server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			slog.Error("swap server shutdown failed", slog.Any("error", err))
		}
	}
}
