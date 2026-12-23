//go:build browser

package e2e_test

import (
	"context"
	"errors"
	"fmt"
	"html/template"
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

// TestE2E_EscapedItemKeys changes, reorders and removes list rows whose keys
// hold characters that html/template escapes. A message names a row by the key
// as the HTML source has it, and the client decodes it to find the row.
func TestE2E_EscapedItemKeys(t *testing.T) {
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

	port, shutdown := startEscapedKeyServer(t)
	defer shutdown()

	for _, page := range escapedKeyPages {
		t.Run(page.name, func(t *testing.T) {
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
				chromedp.Navigate(e2etest.GetChromeTestURL(port)+"/"+page.name),
				chromedp.WaitVisible("#rename", chromedp.ByID),
			); err != nil {
				dump()
				t.Fatalf("navigate: %v", err)
			}
			e2e.PollUntil(t, ctx, `window.liveTemplateClient && window.liveTemplateClient.isReady()`,
				10*time.Second, "the client never connected", dump)
			// The client names its rules in lvt:updated: y8 and z7 mean that only
			// rows changed. A full comparison of the page hides a wrong key.
			if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__rowUpdates = 0;
document.addEventListener("lvt:updated", ({detail: {rules}}) => {
	if ([...rules.y, ...rules.z].map(d => d.rule).join() === "y8,z7") window.__rowUpdates++;
}, true)`, nil)); err != nil {
				t.Fatal(err)
			}

			k := func(id string) string { return page.keyPrefix + id + page.keySuffix }
			rows := func(want ...string) string {
				return fmt.Sprintf(`Array.from(document.querySelectorAll("#list li")).map(li => li.getAttribute("data-key") + "=" + li.textContent.trim()).join("|") === %q`,
					strings.Join(want, "|"))
			}
			step := func(button, why string, want ...string) {
				t.Helper()
				if button != "" {
					if err := chromedp.Run(ctx, chromedp.Click("#"+button, chromedp.ByID)); err != nil {
						dump()
						t.Fatalf("click #%s: %v", button, err)
					}
				}
				e2e.PollUntil(t, ctx, rows(want...), 10*time.Second, why, dump)
			}

			step("", "the first page does not show the four rows",
				k(`one`)+`=One`, k(`a"b`)+`=Quote`, k(`x&y`)+`=Amp`, k(`<t>`)+`=Tag`)
			step("rename", `the row with key a"b did not change`,
				k(`one`)+`=One`, k(`a"b`)+`=Renamed`, k(`x&y`)+`=Amp`, k(`<t>`)+`=Tag`)
			step("reverse", "the rows did not reverse",
				k(`<t>`)+`=Tag`, k(`x&y`)+`=Amp`, k(`a"b`)+`=Renamed`, k(`one`)+`=One`)
			step("remove", `the row with key a"b is still on the page`,
				k(`<t>`)+`=Tag`, k(`x&y`)+`=Amp`, k(`one`)+`=One`)
			// A later update redraws from the client's tree, so a row the tree
			// still held would come back here.
			step("rename-amp", `the row with key x&y did not change, or a removed row came back`,
				k(`<t>`)+`=Tag`, k(`x&y`)+`=Amp again`, k(`one`)+`=One`)

			// An {{if}} around the row hides its element, so the client compares
			// the whole page there.
			wantHits := 4
			if page.name == "inside-if" {
				wantHits = 0
			}
			var hits int
			if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__rowUpdates`, &hits)); err != nil || hits != wantHits {
				dump()
				t.Fatalf("the client changed only rows in %d of 4 updates, want %d (%v)", hits, wantHits, err)
			}
			// Each of these lines means that the client started to change the rows
			// in place and gave up, or lost a row.
			for _, line := range consoleLines() {
				for _, bad := range []string{"not found", "targeted DOM ops failed", "will be dropped"} {
					if strings.Contains(line, bad) {
						dump()
						t.Fatalf("the client could not change the rows in place: %s", line)
					}
				}
			}
			// The list's static HTML arrives with the first message. A later
			// message that carries it again resent the whole list.
			received := wsLog.GetReceived()
			if len(received) < 2 {
				dump()
				t.Fatalf("want the first message and one per click, got %d messages", len(received))
			}
			for _, m := range received[1:] {
				if strings.Contains(m.Data, `data-key=`) {
					dump()
					t.Fatalf("an update resent the list's static HTML: %s", m.Data)
				}
			}
			// Each click changes the rows with one kind of list op.
			wantOps := []string{`["u",`, `["o",`, `["r",`, `["u",`}
			if len(received) != len(wantOps)+1 {
				dump()
				t.Fatalf("want the first message and %d updates, got %d messages", len(wantOps), len(received))
			}
			for i, op := range wantOps {
				if data := received[i+1].Data; strings.Count(data, op) != 1 || strings.Contains(data, `],[`) {
					dump()
					t.Fatalf("update %d: want the one list op %s, got %s", i+1, op, data)
				}
			}
		})
	}
}

type escapedKeyRow struct {
	ID    string
	Label string
	Typed template.HTML // html/template keeps the bare "&" of this type
}

type escapedKeyState struct {
	Rows []escapedKeyRow
}

type escapedKeyController struct{}

func (c *escapedKeyController) setLabel(s escapedKeyState, id, label string) escapedKeyState {
	rows := make([]escapedKeyRow, len(s.Rows))
	copy(rows, s.Rows)
	for i := range rows {
		if rows[i].ID == id {
			rows[i].Label = label
		}
	}
	s.Rows = rows
	return s
}

func (c *escapedKeyController) Rename(s escapedKeyState, _ *livetemplate.Context) (escapedKeyState, error) {
	return c.setLabel(s, `a"b`, "Renamed"), nil
}

func (c *escapedKeyController) RenameAmp(s escapedKeyState, _ *livetemplate.Context) (escapedKeyState, error) {
	return c.setLabel(s, `x&y`, "Amp again"), nil
}

func (c *escapedKeyController) Reverse(s escapedKeyState, _ *livetemplate.Context) (escapedKeyState, error) {
	rows := make([]escapedKeyRow, len(s.Rows))
	for i, r := range s.Rows {
		rows[len(s.Rows)-1-i] = r
	}
	s.Rows = rows
	return s, nil
}

func (c *escapedKeyController) Remove(s escapedKeyState, _ *livetemplate.Context) (escapedKeyState, error) {
	var rows []escapedKeyRow
	for _, r := range s.Rows {
		if r.ID != `a"b` {
			rows = append(rows, r)
		}
	}
	s.Rows = rows
	return s, nil
}

// escapedKeyPages are the ways a list row gets its key: the key attribute is
// one template value, it is text plus a value, or it sits on an element inside
// an {{if}}. In the last two pages the template's own text, or a typed value,
// holds a bare "&" before a name, which a browser leaves as it is inside an
// attribute.
var escapedKeyPages = []struct {
	name      string
	keyPrefix string
	keySuffix string
	row       string
}{
	{"value", "", "", `<li data-key="{{.ID}}">{{.Label}}</li>`},
	{"text-and-value", "row-", "", `<li data-key="row-{{.ID}}">{{.Label}}</li>`},
	{"inside-if", "", "", `{{if .Label}}<li data-key="{{.ID}}">{{.Label}}</li>{{end}}`},
	{"bare-ampersand", "", "&notes", `<li data-key="{{.ID}}&notes">{{.Label}}</li>`},
	{"typed-value", "", "&notes", `<li data-key="{{.Typed}}">{{.Label}}</li>`},
}

const escapedKeyTemplate = `<!DOCTYPE html>
<html>
<head><title>Escaped keys</title></head>
<body>
  <ul id="list">{{range .Rows}}%s{{end}}</ul>
  <button id="rename" lvt-on:click="Rename">rename</button>
  <button id="rename-amp" lvt-on:click="RenameAmp">rename amp</button>
  <button id="reverse" lvt-on:click="Reverse">reverse</button>
  <button id="remove" lvt-on:click="Remove">remove</button>
  <script src="/client.js" defer></script>
</body>
</html>`

func startEscapedKeyServer(t *testing.T) (int, func()) {
	t.Helper()

	rows := []escapedKeyRow{{ID: "one", Label: "One"}, {ID: `a"b`, Label: "Quote"}, {ID: "x&y", Label: "Amp"}, {ID: "<t>", Label: "Tag"}}
	for i := range rows {
		rows[i].Typed = template.HTML(template.HTMLEscapeString(rows[i].ID) + "&notes")
	}
	mux := http.NewServeMux()
	for _, page := range escapedKeyPages {
		tmpl := livetemplate.Must(livetemplate.New("escaped-key-"+page.name, livetemplate.WithDevMode(true)))
		if _, err := tmpl.Parse(fmt.Sprintf(escapedKeyTemplate, page.row)); err != nil {
			t.Fatalf("parse template %s: %v", page.name, err)
		}
		mux.Handle("/"+page.name, tmpl.Handle(&escapedKeyController{}, livetemplate.AsState(&escapedKeyState{Rows: rows})))
	}
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)

	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("escaped key server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			slog.Error("escaped key server shutdown failed", slog.Any("error", err))
		}
	}
}
