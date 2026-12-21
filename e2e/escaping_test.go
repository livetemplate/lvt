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

// TestE2E_Escaping puts one hostile value in each place of a page, once on
// the first page and once through a live update. The first page is read after
// the client connected, because the connect sends a tree of its own. In every
// place the update must give the DOM that the first page gives, and no value
// may run as script. Each page also runs in the HTML fallback, through a
// {{break}}.
//
// Set LVT_LOCAL_CLIENT_JS to a built bundle to run it against an unreleased
// client.
func TestE2E_Escaping(t *testing.T) {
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

	port, shutdown := startEscapingServer(t)
	defer shutdown()

	for _, variant := range []string{"reactive", "fallback"} {
		t.Run(variant, func(t *testing.T) {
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
			open := func(path string) {
				t.Helper()
				if err := chromedp.Run(ctx,
					chromedp.Navigate(e2etest.GetChromeTestURL(port)+path),
					chromedp.WaitVisible("#set", chromedp.ByID),
				); err != nil {
					dump()
					t.Fatalf("navigate %s: %v", path, err)
				}
				e2e.PollUntil(t, ctx, `window.liveTemplateClient && window.liveTemplateClient.isReady()`,
					10*time.Second, "the client never connected on "+path, dump)
			}
			places := func() map[string]string {
				t.Helper()
				var out map[string]string
				if err := chromedp.Run(ctx, chromedp.Evaluate(escapingPlacesJS, &out)); err != nil {
					dump()
					t.Fatalf("read the places: %v", err)
				}
				return out
			}
			noScriptRan := func(where string) {
				t.Helper()
				var ran []string
				if err := chromedp.Run(ctx, chromedp.Evaluate(`window.__pwn || []`, &ran)); err != nil {
					dump()
					t.Fatalf("read window.__pwn: %v", err)
				}
				if len(ran) > 0 {
					dump()
					t.Fatalf("%s: a value ran as script: %v", where, ran)
				}
			}

			open("/" + variant + "/first")
			first := places()
			noScriptRan("the first page, after the client connected")
			if first["href"] != "#ZgotmplZ" {
				dump()
				t.Fatalf("the first page, after the client connected, should filter the javascript: link, got href %q", first["href"])
			}

			open("/" + variant + "/update")
			if err := chromedp.Run(ctx, chromedp.Click("#set", chromedp.ByID)); err != nil {
				dump()
				t.Fatalf("click #set: %v", err)
			}
			e2e.PollUntil(t, ctx, `document.getElementById("text").textContent !== "ok"`,
				10*time.Second, "the update never reached the page", dump)
			updated := places()
			noScriptRan("after the update")

			for name, want := range first {
				if got := updated[name]; got != want {
					dump()
					t.Errorf("%s: after the update %q, on the first page %q", name, got, want)
				}
			}
			if len(updated) != len(first) {
				t.Errorf("the update shows %d places, the first page %d", len(updated), len(first))
			}
		})
	}
}

// escapingPlacesJS reads, for each place, what the browser made of it.
const escapingPlacesJS = `(() => {
  const q = id => document.getElementById(id);
  const attrs = el => Array.from(el.attributes).map(a => a.name + "=" + a.value).sort().join(" ");
  return {
    "text": q("text").textContent,
    "text-html": q("text-html").innerHTML,
    "title": q("attr").getAttribute("title"),
    "unquoted": q("unquoted").getAttribute("title"),
    "href": q("href").getAttribute("href"),
    "href-url": q("href-url").getAttribute("href"),
    "query": q("query").getAttribute("href"),
    "onclick": q("onclick").getAttribute("onclick"),
    "style": q("style").getAttribute("style"),
    "srcset": q("srcset").getAttribute("srcset"),
    "attr-name": attrs(q("attr-name")),
    "textarea": q("textarea").value,
    "script": q("script").textContent,
    "style-el": q("style-el").textContent,
  };
})()`

type escapingState struct {
	S   string
	N   string
	H   template.HTML
	U   template.URL
	Set bool
	L   []int
}

const escapingPayload = `javascript:window.__pwn.push("js")//"'></textarea></script><img src=x onerror=window.__pwn.push("img")>`

func hostileEscapingState() escapingState {
	return escapingState{
		S:   escapingPayload,
		N:   "onclick",
		H:   `<b>trusted</b>`,
		U:   `https://example.com/?a=1&b=2`,
		Set: true,
		L:   []int{1, 2},
	}
}

type escapingController struct{}

func (c *escapingController) Set(_ escapingState, _ *livetemplate.Context) (escapingState, error) {
	return hostileEscapingState(), nil
}

// escapingPlaces holds one element for each place. The script and the style
// run on each page, so a value that escaped either would show in window.__pwn.
const escapingPlaces = `<p id="text">{{.S}}</p>
  <p id="text-html">{{.H}}</p>
  <p id="attr" title="{{.S}}">quoted</p>
  <p id="unquoted" title={{.S}}>unquoted</p>
  <a id="href" href="{{.S}}">link</a>
  <a id="href-url" href="{{.U}}">typed link</a>
  <a id="query" href="/search?q={{.S}}">query</a>
  <button id="onclick" type="button" onclick="window.__clicked = '{{.S}}'">onclick</button>
  <p id="style" style="color: {{.S}}">style</p>
  <img id="srcset" alt="" srcset="{{.S}}">
  <i id="attr-name" {{.N}}="window.__pwn.push('attr-name')">attribute name</i>
  <textarea id="textarea">{{.S}}</textarea>
  <script id="script">window.__value = "{{.S}}";</script>
  <style id="style-el">#style-el-target { color: {{.S}}; }</style>`

const escapingTemplate = `<!DOCTYPE html>
<html>
<head><title>Escaping</title><script>window.__pwn = [];</script></head>
<body>
  %s
  <button id="set" lvt-on:click="Set">set</button>
  <script src="/client.js" defer></script>
</body>
</html>`

func startEscapingServer(t *testing.T) (int, func()) {
	t.Helper()
	// The fallback variant needs a {{break}}, which the update program
	// cannot build, so that template is served by diffing HTML.
	bodies := map[string]string{
		"reactive": escapingPlaces,
		"fallback": escapingPlaces + "\n  <p id=\"loop\">{{range .L}}{{.}}{{break}}{{end}}</p>",
	}
	benign := escapingState{S: "ok", N: "data-x", H: "ok", U: "https://example.com/", L: []int{1}}

	mux := http.NewServeMux()
	for variant, body := range bodies {
		for page, state := range map[string]escapingState{"first": hostileEscapingState(), "update": benign} {
			tmpl := livetemplate.Must(livetemplate.New("escaping-"+variant+"-"+page, livetemplate.WithDevMode(true)))
			if _, err := tmpl.Parse(fmt.Sprintf(escapingTemplate, body)); err != nil {
				t.Fatalf("parse template %s/%s: %v", variant, page, err)
			}
			s := state
			mux.Handle("/"+variant+"/"+page, tmpl.Handle(&escapingController{}, livetemplate.AsState(&s)))
		}
	}
	mux.HandleFunc("/client.js", e2etest.ServeClientLibrary)

	port, err := e2etest.GetFreePort()
	if err != nil {
		t.Fatalf("free port: %v", err)
	}
	server := &http.Server{Addr: fmt.Sprintf(":%d", port), Handler: mux}
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("escaping server failed", slog.Any("error", err))
		}
	}()
	e2etest.WaitForServer(t, fmt.Sprintf("http://localhost:%d", port), 10*time.Second)
	return port, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			slog.Error("escaping server shutdown failed", slog.Any("error", err))
		}
	}
}
