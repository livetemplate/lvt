package e2e_test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// httpPages has a list directly in <body> beside a heading, and the same list
// in a <ul>.
var httpPages = map[string]string{
	"layout.tmpl": `<!DOCTYPE html><html><head><meta charset="utf-8"><title>{{block "title" .}}App{{end}}</title><script defer src="{{lvtClientScriptURL}}"></script></head>
<body>{{if .Auth}}<a data-testid="auth-email">{{.Auth.email}}</a>{{end}}{{.lvt.FlashTag "success"}}{{template "page" .}}</body></html>`,
	"tasks.tmpl": `{{define "title"}}Tasks{{end}}{{define "page"}}
<form method="post" id="add"><input name="title"><button name="create">Add</button></form>
<form method="post"><button name="clear-done">Clear done</button></form>
<h2>Tasks</h2>
{{range .Live.tasks}}<form method="post" class="row" data-key="{{.id}}"><input type="hidden" name="id" value="{{.id}}"><b>{{.title}}</b>{{if .done}}<i>done</i>{{end}}<button name="update">Save</button><input name="title" value="{{.title}}"><input type="checkbox" name="done" {{if .done}}checked{{end}}><button name="delete">Delete</button></form>{{end}}
<ul id="list">{{range .Live.tasks}}<li data-key="{{.id}}">{{.title}}</li>{{end}}</ul>
{{end}}`,
}

// TestWrite_ShowsWithoutWebSocket: without a WebSocket, the page shows each of
// its own writes without a reload.
func TestWrite_ShowsWithoutWebSocket(t *testing.T) {
	dir := t.TempDir()
	for name, text := range httpPages {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s := startServer(t, "LVT_WEBSOCKET_DISABLED=true", "PAGES="+dir)
	alloc := startChrome(t)
	for _, js := range []bool{true, false} {
		t.Run(fmt.Sprintf("JavaScript %v", js), func(t *testing.T) {
			b := newBrowser(t, alloc)
			run := func(actions ...chromedp.Action) {
				t.Helper()
				if err := chromedp.Run(b.ctx, actions...); err != nil {
					t.Fatalf("%v\n%s\n%s", err, bodyHTML(t, b.ctx), s.log.String())
				}
			}
			shows := func(want string) chromedp.Action {
				return e2etest.WaitFor(fmt.Sprintf(`["body > div > form.row b", "#list li"].every(rows =>
					[...document.querySelectorAll(rows)].map(el => el.textContent).sort().join() === %q)`, want), 10*time.Second)
			}
			click := func(sel string) chromedp.Action { return chromedp.Click(sel, chromedp.BySearch) }
			add := func(title string) chromedp.Tasks {
				return chromedp.Tasks{chromedp.SetValue(`#add input`, title, chromedp.ByQuery), click(`//form[@id="add"]/button`)}
			}
			of := func(title, rest string) string {
				return fmt.Sprintf(`//form[@class="row" and b=%q]%s`, title, rest)
			}
			run(emulation.SetScriptExecutionDisabled(!js), fillSignIn(s, alice, alicePw), chromedp.WaitVisible(`[data-testid="auth-email"]`, chromedp.ByQuery),
				chromedp.Navigate(chromeURL(s, "/tasks")), chromedp.WaitVisible(`#add`, chromedp.ByQuery))
			if js {
				run(e2etest.WaitFor(`window.liveTemplateClient?.isReady()`, 10*time.Second), chromedp.Evaluate(`window.sameLoad = true`, nil))
			}
			run(shows(""), add("a"), shows("a"), add("b"), shows("a,b"),
				chromedp.SetValue(of("b", `/input[@name="title"]`), "c", chromedp.BySearch), click(of("b", `/button[@name="update"]`)), shows("a,c"),
				click(of("a", `/button[@name="delete"]`)), shows("c"),
				click(of("c", `/input[@name="done"]`)), click(of("c", `/button[@name="update"]`)), chromedp.WaitVisible(of("c", `/i`), chromedp.BySearch),
				add("d"), shows("c,d"), click(`//button[@name="clear-done"]`), shows("d"),
				click(of("d", `/button[@name="delete"]`)), shows(""), add("e"), shows("e"),
				click(of("e", `/button[@name="delete"]`)), shows(""))
			if js {
				run(e2etest.WaitFor(`window.sameLoad === true`, time.Second))
			}
		})
	}
	if got := s.tasksOf(t, ""); len(got) != 0 {
		t.Errorf("%d tasks are left", len(got))
	}
}
