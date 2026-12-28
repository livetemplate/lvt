//go:build browser

package e2e_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"

	e2etest "github.com/livetemplate/lvt/testing"
)

// editState is what a page of the edit tests shows: one text for each field. A box that
// is on has "true", and a select with more than one choice has "x,y".
type editState struct {
	N int               `lvt:"persist"`
	V map[string]string `lvt:"persist"`
}

func (s editState) Is(field, value string) bool { return s.V[field] == value }

func (s editState) Has(field, value string) bool {
	return slices.Contains(strings.Split(s.V[field], ","), value)
}

// All are the parts of a value like "a,b".
func (s editState) All(field string) []string {
	return strings.FieldsFunc(s.V[field], func(r rune) bool { return r == ',' })
}

func (s editState) with(values map[string]string) editState {
	s.V = maps.Clone(s.V)
	if s.V == nil {
		s.V = map[string]string{}
	}
	maps.Copy(s.V, values)
	return s
}

// editPlan is what the test wants from the server for the next actions.
type editPlan struct {
	Save   string            // "" stores what came, "clean" stores it clean, "numbers" stores only numbers, "ignore" and "refuse" do not store it
	Always map[string]bool   // the fields that Save always stores, or never, also without an error
	Load   map[string]string // what the action load stores
	Reset  []string          // the names for ctx.ResetField in the next action
	Forget bool              // a new page or connection does not have the state from before
	Mount  map[string]string // what changed in the state while the browser had no connection
}

type editController struct {
	mu      sync.Mutex
	plan    editPlan
	release chan struct{}
	push    func(values map[string]any) error
}

func (c *editController) next() editPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.plan
}

func (c *editController) Mount(s editState, ctx *livetemplate.Context) (editState, error) {
	plan := c.next()
	if plan.Forget {
		s = editState{}
	}
	return s.with(plan.Mount), ctx.Subscribe("edits")
}

// sent are the fields of a message.
func sent(ctx *livetemplate.Context) map[string]string {
	fields, values := map[string]any{}, map[string]string{}
	_ = ctx.Bind(&fields)
	for name, value := range fields {
		switch v := value.(type) {
		case bool:
			values[name] = map[bool]string{true: "true"}[v]
		case []any:
			var all []string
			for _, one := range v {
				all = append(all, fmt.Sprint(one))
			}
			values[name] = strings.Join(all, ",")
		case nil:
			values[name] = ""
		default:
			values[name] = fmt.Sprint(v)
		}
	}
	return values
}

func (c *editController) Save(s editState, ctx *livetemplate.Context) (editState, error) {
	plan := c.next()
	ctx.ResetField(plan.Reset...)
	values := sent(ctx)
	maps.DeleteFunc(values, func(name, _ string) bool {
		stores, ok := plan.Always[name]
		return !stores && (ok || plan.Save == "ignore")
	})
	if plan.Save == "numbers" {
		maps.DeleteFunc(values, func(_, text string) bool { _, err := strconv.ParseFloat(text, 64); return err != nil })
	}
	switch plan.Save {
	case "refuse":
		return s, errors.New("refused")
	case "clean":
		for name, value := range values {
			values[name] = strings.ToUpper(strings.TrimSpace(value))
		}
	}
	return s.with(values), nil
}

// Load stores what the user did not send, as a button that loads a template does.
func (c *editController) Load(s editState, ctx *livetemplate.Context) (editState, error) {
	plan := c.next()
	ctx.ResetField(plan.Reset...)
	return s.with(plan.Load), nil
}

// AddTag is a second button of the form. It reads only one field.
func (c *editController) AddTag(s editState, ctx *livetemplate.Context) (editState, error) {
	return s.with(map[string]string{"list": s.V["list"] + ctx.GetString("tag") + ";"}), nil
}

// Box turns a checkbox, or takes the radio button in data-color.
func (c *editController) Box(s editState, ctx *livetemplate.Context) (editState, error) {
	switch plan := c.next(); {
	case plan.Save == "refuse":
		return s, errors.New("refused")
	case plan.Save == "ignore":
		return s, nil
	case ctx.GetString("color") != "":
		return s.with(map[string]string{"color": ctx.GetString("color")}), nil
	}
	return s.with(map[string]string{"done": map[bool]string{false: "true"}[s.Is("done", "true")]}), nil
}

func (c *editController) Tick(s editState, _ *livetemplate.Context) (editState, error) {
	s.N++
	return s, nil
}

// Put is a push of a different person.
func (c *editController) Put(s editState, ctx *livetemplate.Context) (editState, error) {
	ctx.ResetField(c.next().Reset...)
	return s.with(sent(ctx)), nil
}

// Send stores a message of a chat, and its field is empty after it.
func (c *editController) Send(s editState, ctx *livetemplate.Context) (editState, error) {
	return s.with(map[string]string{"note": "", "list": s.V["list"] + ctx.GetString("note") + ";"}), nil
}

// Post stores what came and answers with the old state, as the actions of lvtpb do. When the
// test calls /release, a push brings the change.
func (c *editController) Post(s editState, ctx *livetemplate.Context) (editState, error) {
	values := map[string]any{}
	for name, value := range sent(ctx) {
		values[name] = value
	}
	if note, ok := values["note"]; ok {
		values = map[string]any{"step": values["step"], "list": fmt.Sprint(s.V["list"], note, ";")}
	}
	go func() {
		<-c.release
		_ = c.push(values)
	}()
	return s, nil
}

// Row stores a row while the user types. Its first save gives it an id, and a new empty row, which is "-", comes.
func (c *editController) Row(s editState, ctx *livetemplate.Context) (editState, error) {
	id, ids := ctx.GetString("id"), s.V["ids"]
	if id == "" {
		id = strconv.Itoa(len(s.All("ids")))
		ids = strings.Replace(ids, "-", id+",-", 1)
	}
	return s.with(map[string]string{"ids": ids, "r" + id: ctx.GetString("title")}), nil
}

// Late answers at once, and its result comes when the test calls /release.
func (c *editController) Late(s editState, ctx *livetemplate.Context) (editState, error) {
	livetemplate.Async(ctx, func(run context.Context) (string, error) {
		select {
		case <-c.release:
		case <-run.Done():
		}
		return "late", nil
	}, func(s editState, text string, err error) (editState, error) {
		return s.with(map[string]string{"note": text}), err
	})
	return s, nil
}

// Again starts a goroutine that pushes to this page after the action is over.
func (c *editController) Again(s editState, ctx *livetemplate.Context) (editState, error) {
	session := ctx.Session()
	go func() {
		<-c.release
		_ = session.TriggerAction("put", map[string]any{"note": "again"})
	}()
	return s, nil
}

// Flow starts a stream with one event, which writes in a field.
func (c *editController) Flow(s editState, ctx *livetemplate.Context) (editState, error) {
	livetemplate.Stream(ctx, "flow", func(context.Context) (<-chan string, error) {
		events := make(chan string, 1)
		events <- "from the stream"
		close(events)
		return events, nil
	}, func(s editState, text string) (editState, error) {
		return s.with(map[string]string{"note": text}), nil
	})
	return s, nil
}

// changeController saves the text while the user types.
type changeController struct{ *editController }

func (c *changeController) Change(s editState, ctx *livetemplate.Context) (editState, error) {
	return c.Save(s, ctx)
}

type editPage struct {
	html     string
	change   bool // saves while the user types
	noSocket bool
}

// editScript is in the head of each page of these tests, before the client. The test can
// hold the messages of a socket and let them go one by one.
const editScript = `
const hold = {up: false, down: false, broken: false, ups: [], downs: [], got: 0, opened: 0, sending: () => {}};
const Socket = WebSocket;
window.WebSocket = class extends Socket {
	constructor(...args) {
		if (hold.broken) args[0] = "ws://localhost:1/";
		super(...args);
		hold.socket = this;
		hold.ups = []; hold.downs = [];
		hold.opened++;
		this.addEventListener("message", (e) => {
			if (e.passes) { hold.got++; return; }
			e.stopImmediatePropagation();
			const pass = () => this.dispatchEvent(Object.assign(new MessageEvent("message", {data: e.data}), {passes: true}));
			if (hold.down) hold.downs.push(Object.assign(pass, {data: e.data})); else pass();
		});
	}
	send(data) {
		hold.sending(data);
		if (hold.up) hold.ups.push(() => super.send(data)); else super.send(data);
	}
};
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const until = async (is, what) => {
	for (const end = Date.now() + 5000; !is(); await sleep(1)) if (Date.now() > end) throw new Error("no " + what + " in 5 s");
};
const $ = (css) => document.querySelector(css);
const field = (name) => $('[name="' + name + '"]');
const event = (el, type) => el.dispatchEvent(new Event(type, {bubbles: true}));
const post = (path, body) => fetch(path, {method: "POST", body: JSON.stringify(body)}).then((r) => { if (!r.ok) throw new Error(path + " " + r.status); });
/** What the server does with the next actions. */
const plan = (p) => post("/plan", p);
/** Does something that brings one message, and waits until the client has it, or until it is held. */
const message = async (work) => {
	const {got} = hold, {length} = hold.downs;
	await work();
	await until(() => (hold.down ? hold.downs.length > length : hold.got > got), "message");
	await sleep(0);
};
const push = (values) => message(() => post("/push", values));
const reload = (record) => message(async () => { await plan({Load: record}); await post("/reload"); });
const press = (id) => message(() => $("#" + id).click());
const down = async () => { hold.downs.shift()(); await sleep(0); };
/** The server gets the oldest held message, and its answer comes back. */
const answer = async () => { await message(() => hold.ups.shift()()); };
const free = async () => {
	hold.up = false;
	while (hold.ups.length) await answer();
	hold.down = false;
	while (hold.downs.length) await down();
};
const reconnect = async (up = false) => {
	const {opened} = hold;
	hold.up = up;
	hold.down = false;
	hold.socket.close();
	await sleep(5);
	await message(() => { liveTemplateClient.performVisibilityReconnect(); });
	if (hold.opened !== opened + 1) throw new Error("the socket opened " + (hold.opened - opened) + " times");
};
const shows = (name) => {
	const el = field(name);
	if (el.type === "checkbox") return el.checked ? "true" : "";
	if (el.type === "radio") return $('[name="' + name + '"]:checked')?.value ?? "";
	return el.tagName === "SELECT" ? Array.from(el.selectedOptions, (o) => o.value).join() : el.value;
};
/** The user changes a field. */
const edit = (name, value) => {
	const el = field(name);
	if (el.type === "checkbox") { if (shows(name) !== value) el.click(); return; }
	if (el.type === "radio") { $('[name="' + name + '"][value="' + value + '"]').click(); return; }
	el.focus();
	if (el.tagName === "SELECT") for (const o of el.options) o.selected = value.split(",").includes(o.value);
	else el.value = value;
	event(el, "input");
	if (el.tagName === "SELECT") event(el, "change");
};
const is = (wrong, what, got, want) => { if (got !== want) wrong.push(what + " is " + JSON.stringify(got) + " and not " + JSON.stringify(want)); };
`

// openEdits serves a page for each template, at /0/, /1/ and so on. Each page starts
// with an empty state.
func openEdits(t *testing.T, scripts string, pages ...editPage) (open func(t *testing.T, i int) *e2etest.Tab) {
	t.Helper()
	c := &editController{release: make(chan struct{})}
	mux := http.NewServeMux()
	handlers := make([]livetemplate.LiveHandler, len(pages))
	for i, page := range pages {
		opts := []livetemplate.Option{
			livetemplate.WithParseText(`<!DOCTYPE html><html><head><title>Edits</title><script>` + editScript + scripts + `</script></head>
<body>` + page.html + `<output>{{.N}}</output><script src="/client.js"></script></body></html>`),
			livetemplate.WithOpenTopics(), livetemplate.WithMessageRateLimit(10000, 10000),
		}
		if page.noSocket {
			opts = append(opts, livetemplate.WithWebSocketDisabled())
		}
		var controller any = c
		if page.change {
			controller = &changeController{c}
		}
		handlers[i] = livetemplate.Must(livetemplate.New(fmt.Sprintf("edits-%d", i), opts...)).Handle(controller, livetemplate.AsState(&editState{}))
		mux.Handle(fmt.Sprintf("/%d/", i), handlers[i])
	}
	mux.Handle("/", handlers[0])
	read := func(w http.ResponseWriter, r *http.Request, to any) bool {
		err := json.NewDecoder(r.Body).Decode(to)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
		return err == nil
	}
	mux.HandleFunc("/plan", func(w http.ResponseWriter, r *http.Request) {
		var plan editPlan
		if read(w, r, &plan) {
			c.mu.Lock()
			c.plan = plan
			c.mu.Unlock()
		}
	})
	c.push = func(values map[string]any) error {
		var all []error
		for _, h := range handlers {
			all = append(all, h.Publish("edits", "put", values))
		}
		return errors.Join(all...)
	}
	mux.HandleFunc("/push", func(w http.ResponseWriter, r *http.Request) {
		var values map[string]any
		if !read(w, r, &values) {
			return
		}
		if err := c.push(values); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
		}
	})
	// Each page loads its record again, as an app does after a push. The record is Load of the plan.
	mux.HandleFunc("/reload", func(w http.ResponseWriter, r *http.Request) {
		for _, h := range handlers {
			if err := h.Publish("edits", "load", nil); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
			}
		}
	})
	mux.HandleFunc("/release", func(http.ResponseWriter, *http.Request) { c.release <- struct{}{} })
	tab, url := openCoreApp(t, mux)
	return func(t *testing.T, i int) *e2etest.Tab {
		t.Helper()
		const ready = `!!window.liveTemplateClient && liveTemplateClient.isReady()`
		script(t, tab, `await plan({Forget: true})`)
		tab.Run(t, "open a page", chromedp.Navigate(fmt.Sprintf("%s/%d/", strings.TrimSuffix(url, "/"), i)))
		tab.WaitFor(t, ready+` && (hold.got > 0 || !hold.socket)`)
		script(t, tab, `await plan({})`)
		return tab
	}
}

// script runs JavaScript in the tab and waits for its promise.
func script(t *testing.T, tab *e2etest.Tab, js string) {
	t.Helper()
	tab.Run(t, js, chromedp.Evaluate(`(async () => {`+js+`})()`, nil, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
		return p.WithAwaitPromise(true)
	}))
}
