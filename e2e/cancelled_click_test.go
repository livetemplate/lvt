//go:build browser

package e2e_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/livetemplate/livetemplate"
	e2etest "github.com/livetemplate/lvt/testing"
)

// TestE2E_CancelledClick: after No, no action goes to the server and the page
// stays as it is. After Yes, the same click sends the action, with one question.
func TestE2E_CancelledClick(t *testing.T) {
	p := openClickPage(t, clickApp())
	p.WaitConnected(t)

	click := func(sel string) chromedp.Action { return chromedp.Click(sel, chromedp.ByQuery) }
	enter := func(sel string) chromedp.Action { return chromedp.SendKeys(sel, kb.Enter, chromedp.ByQuery) }

	// First, because an update gives the focus back to the last text field, and
	// the rest of a simulated Enter then goes there.
	t.Run("a link with lvt-on:click", func(t *testing.T) {
		p.Run(t, "No", answer(false), click("#link"))
		p.expect(t, "link")
		p.Run(t, "Yes", answer(true), enter("#link"))
		p.expect(t, "link", "link")
		p.WaitFor(t, `location.search === "?page=2" && window.first`)
	})

	for _, tt := range []struct {
		name string
		act  chromedp.Action
		asks string
		want []string
	}{
		{"an icon in a button", click("#out svg"), "out", []string{"out"}},
		{"Enter on a button", enter("#out"), "out", []string{"out"}},
		{"an element with lvt-on:click", click("#on"), "on", []string{"on"}},
		{"an onclick on a button outside a form", click("#inline"), "inline", []string{"inline"}},
		{"an onsubmit", click("#onsubmit button"), "onsubmit", []string{"onsubmit"}},
		{"the submit button of a form", click("#in"), "in", []string{"in"}},
		{"Enter in the text field of a form", enter("#text"), "in", []string{"in"}},
		{"a button outside its form", click("#far"), "far", []string{"far"}},
		{"a submit from a script", chromedp.Evaluate(`document.getElementById("form").requestSubmit()`, nil), "form", []string{"form"}},
		{"a submit button with lvt-on:click", click("#both"), "both", []string{"on"}}, // one click sends one action
		{"a listener that the page added later", click("#late"), "late", []string{"late"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p.Run(t, "No", answer(false), tt.act)
			p.expect(t, tt.asks)
			p.Run(t, "Yes", answer(true), tt.act)
			p.expect(t, tt.asks, tt.want...)
		})
	}

	t.Run("a dialog with method=dialog", func(t *testing.T) {
		p.Run(t, "No", answer(false), chromedp.Evaluate(`document.getElementById("dialog").showModal()`, nil), click("#indialog"))
		p.expect(t, "indialog")
		p.WaitFor(t, `document.getElementById("dialog").open`)
		p.Run(t, "Yes", answer(true), click("#indialog"))
		p.expect(t, "indialog", "indialog")
		p.WaitFor(t, `!document.getElementById("dialog").open`)
	})

	t.Run("a dialog of the page that sends the form later", func(t *testing.T) {
		p.Run(t, "submit", answer(true), click("#async"))
		p.expect(t, "")
		p.Run(t, "sure", click("#sure"))
		p.expect(t, "", "async")
	})

	t.Run("a disabled button", func(t *testing.T) {
		p.Run(t, "click", answer(true), click("#off svg"))
		p.expect(t, "")
	})
}

// TestE2E_CommandWithQuestion: data-confirm also asks for a button that opens or
// closes a dialog. After No, the dialog and the address stay as they are.
func TestE2E_CommandWithQuestion(t *testing.T) {
	p := openClickPage(t, clickApp())
	p.WaitConnected(t)
	const open, closed = `box.open && location.hash === "#box"`, `!box.open && location.hash === ""`

	for _, step := range []struct {
		button string
		yes    bool
		state  string
	}{
		{"openbox", false, closed},
		{"openbox", true, open},
		{"closebox", false, open},
		{"closebox", true, closed},
	} {
		p.Run(t, step.button, answer(step.yes), chromedp.Click("#"+step.button, chromedp.ByQuery))
		p.expect(t, step.button)
		p.WaitFor(t, step.state)
	}
}

// TestE2E_PageListeners: the client works beside usual listeners of a page on
// the document.
func TestE2E_PageListeners(t *testing.T) {
	p := openClickPage(t, clickApp())
	p.WaitConnected(t)
	// once adds a listener of the page that runs for one event only.
	once := func(event, body string) chromedp.Action {
		return chromedp.Evaluate(fmt.Sprintf(`document.addEventListener(%q, (e) => { %s }, { once: true })`, event, body), nil)
	}

	for _, tt := range []struct {
		name, event, body, click string
		want                     []string
	}{
		{"a click that causes a click", "click", `menu.click()`, "#save", []string{"menu", "save"}},
		{"a click on a link that causes a click", "click", `menu.click()`, "#plain", []string{"menu"}},
		{"a submit that causes a submit", "submit", `other.requestSubmit()`, "#post", []string{"other", "post"}},
		{"a click that stops at the document", "click", `e.stopPropagation()`, "#save", []string{"save"}},
		{"a submit that stops at the document", "submit", `e.stopPropagation()`, "#post", []string{"post"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p.Run(t, "click", answer(true), once(tt.event, tt.body), chromedp.Click(tt.click, chromedp.ByQuery))
			p.expect(t, "", tt.want...)
			p.WaitFor(t, `!!window.first`)
		})
	}

	t.Run("a listener on the window sees that the client took the submit", func(t *testing.T) {
		p.Run(t, "click", once("submit", `window.seen = [e.defaultPrevented]`),
			chromedp.Evaluate(`window.addEventListener("submit", (e) => window.seen.push(e.defaultPrevented), { once: true })`, nil),
			chromedp.Click("#post", chromedp.ByQuery))
		p.expect(t, "", "post")
		p.WaitValue(t, `String(window.seen)`, "false,true")
	})
}

// TestE2E_ClickInNewTab: Ctrl with a click opens a new tab, and the page stays.
func TestE2E_ClickInNewTab(t *testing.T) {
	p := openClickPage(t, clickApp())
	p.WaitConnected(t)
	p.Run(t, "Ctrl and a click", chromedp.QueryAfter("#plain", func(ctx context.Context, _ runtime.ExecutionContextID, nodes ...*cdp.Node) error {
		return chromedp.MouseClickNode(nodes[0], chromedp.ButtonModifiers(input.ModifierCtrl)).Do(ctx)
	}, chromedp.ByQuery))

	var tabs []*target.Info
	if !waitFor(func() bool {
		p.Run(t, "list the tabs", chromedp.ActionFunc(func(ctx context.Context) (err error) {
			tabs, err = chromedp.Targets(ctx)
			return err
		}))
		return slices.ContainsFunc(tabs, func(tab *target.Info) bool { return strings.HasSuffix(tab.URL, "?page=3") })
	}, 10*time.Second) {
		t.Errorf("no new tab has the address of the link: %+v", tabs)
	}
	p.WaitFor(t, `location.search === "" && window.first`)

	p.Click(t, "#plain")
	p.WaitFor(t, `location.search === "?page=3" && window.first`)
}

// TestE2E_ConfirmBeforeConnect: the question also comes before the WebSocket is
// open. Yes lets the browser post the form, and No stops it.
func TestE2E_ConfirmBeforeConnect(t *testing.T) {
	var posts atomic.Int32
	app, connect := clickApp(), make(chan struct{})
	p := openClickPage(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "" {
			select {
			case <-connect:
			case <-r.Context().Done():
				return
			}
		}
		if r.Method == http.MethodPost {
			posts.Add(1)
		}
		app.ServeHTTP(w, r)
	}))
	const loaded = `document.readyState === "complete" && !!window.liveTemplateClient`

	p.Run(t, "Yes", answer(true), chromedp.Click("#in", chromedp.ByQuery))
	p.WaitFor(t, `!window.first && `+loaded)
	for _, button := range []string{"in", "out"} {
		p.Run(t, "No", answer(false), chromedp.Click("#"+button, chromedp.ByQuery))
		p.expect(t, button)
	}
	if n := posts.Load(); n != 1 {
		t.Errorf("%d form posts, want only the one after Yes", n)
	}
	if n := p.WS.Count(); n != 0 {
		t.Fatalf("the clicks were not before the connection: %d messages", n)
	}

	close(connect)
	p.WaitConnected(t)
	p.expect(t, "out")
}

type clickPage struct {
	*e2etest.Tab
	seen int // the actions that expect has checked
}

func openClickPage(t *testing.T, app http.Handler) *clickPage {
	t.Helper()
	tab, _ := openCoreApp(t, app)
	tab.WaitFor(t, `document.readyState === "complete" && !!window.liveTemplateClient`)
	tab.Run(t, "mark the page", answer(false), chromedp.Evaluate(`window.first = true`, nil))
	return &clickPage{Tab: tab}
}

// answer replaces window.confirm, because headless Chrome does not always
// report a dialog. It also forgets the questions so far.
func answer(yes bool) chromedp.Action {
	return chromedp.Evaluate(fmt.Sprintf(`window.asked = []; window.confirm = (text) => { window.asked.push(text); return %t; }`, yes), nil)
}

// expect checks the questions since the last answer, and the actions that the
// page sent since the last expect.
func (p *clickPage) expect(t *testing.T, question string, actions ...string) {
	t.Helper()
	sent := func() (names []string) {
		for _, m := range p.WS.GetSent() {
			name, _ := m.Parsed["action"].(string)
			if strings.HasPrefix(name, "__") { // a message of the client itself
				continue
			}
			if data, _ := m.Parsed["data"].(map[string]any); data["confirm"] != nil {
				name += " with the text of the question"
			}
			names = append(names, name)
		}
		return names[min(p.seen, len(names)):]
	}
	waitFor(func() bool { return len(sent()) >= len(actions) }, 10*time.Second)
	time.Sleep(300 * time.Millisecond) // for an action too many
	got := sent()
	p.seen += len(got)
	if !slices.Equal(got, actions) {
		t.Errorf("the page sent %q, want %q", got, actions)
	}
	var asked []string
	p.Run(t, "read the questions", chromedp.Evaluate(`window.asked`, &asked))
	if got := strings.Join(asked, ","); got != question {
		t.Errorf("the page asked %q, want %q", got, question)
	}
}

// clickApp has no methods for the actions. The tests read what the page sends.
func clickApp() http.Handler {
	return livetemplate.Must(livetemplate.New("click-e2e", livetemplate.WithParseText(clickTemplate), livetemplate.WithLoadingDisabled())).
		Handle(&struct{}{}, livetemplate.AsState(&struct{}{}))
}

const clickTemplate = `<!DOCTYPE html>
<html>
<head><title>Cancelled clicks</title></head>
<body>
  <button id="out" name="out" data-confirm="out"><svg width="16" height="16"><rect width="16" height="16"/></svg></button>
  <div id="on" lvt-on:click="on" data-confirm="on">on</div>
  <button id="inline" name="inline" onclick="return confirm('inline')">inline</button>
  <form id="onsubmit" method="post" onsubmit="return confirm('onsubmit')"><button name="onsubmit">onsubmit</button></form>
  <form method="post"><input id="text" name="text"><button id="in" name="in" data-confirm="in">in</button></form>
  <form id="form" name="form" method="post" data-confirm="form"></form>
  <button id="far" form="form" name="far" data-confirm="far">far</button>
  <form name="both" method="post"><button id="both" lvt-on:click="on" data-confirm="both">both</button></form>
  <button id="late" name="late">late</button>
  <dialog id="dialog"><form method="dialog"><button id="indialog" name="indialog" data-confirm="indialog">x</button></form></dialog>
  <form id="asyncform" method="post"><button id="async" name="async">async</button></form>
  <button id="sure" type="button">sure</button>
  <button id="off" name="off" lvt-on:click="off" data-confirm="off" disabled><svg width="16" height="16"><rect width="16" height="16"/></svg></button>
  <a id="link" href="?page=2" lvt-on:click="link" data-confirm="link">link</a>
  <a id="plain" href="?page=3">plain</a>
  <button id="menu" name="menu">menu</button>
  <button id="save" name="save">save</button>
  <form id="other" name="other" method="post"></form>
  <form method="post"><button id="post" name="post">post</button></form>
  <button id="openbox" command="show-modal" commandfor="box" data-confirm="openbox">open</button>
  <dialog id="box"><button id="closebox" command="close" commandfor="box" data-confirm="closebox">close</button></dialog>
  <script src="/client.js"></script>
  <script>
    window.addEventListener("load", () => {
      document.addEventListener("click", (e) => {
        if (e.target.id === "late" && !confirm("late")) e.preventDefault();
      });
      let waits = null, sure = false;
      document.getElementById("asyncform").addEventListener("submit", (e) => {
        if (sure) return;
        e.preventDefault();
        waits = e.submitter;
      });
      document.getElementById("sure").onclick = () => {
        sure = true;
        waits.form.requestSubmit(waits);
      };
    });
  </script>
</body>
</html>`
