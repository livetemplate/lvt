//go:build browser

package e2e_test

import (
	"fmt"
	"math/rand"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/livetemplate/livetemplate"

	e2etest "github.com/livetemplate/lvt/testing"
)

// patchState is what a page of these tests shows. On is for a page with two states,
// and the lists are for a random page.
type patchState struct {
	Step  int
	On    bool
	Rows  []string
	Texts []string
	Ifs   []bool
	Lists [][]string
}

// patchController shows the state of the step. All requests see the same step, so a
// new load of the page is what the open page must look like.
type patchController struct {
	step atomic.Int32
	show func(step int) patchState
}

func (c *patchController) Mount(patchState, *livetemplate.Context) (patchState, error) {
	step := int(c.step.Load())
	s := c.show(step)
	s.Step = step
	return s, nil
}

func (c *patchController) Next(s patchState, ctx *livetemplate.Context) (patchState, error) {
	c.step.Add(1)
	return c.Mount(s, ctx)
}

// patchScript drives a page of these tests. next() types in each field, asks for the
// next step, and says what is wrong after it:
//   - the page is not the one that a new load gives
//   - an element of stay is a new one, or it was out of the page for a moment
//   - a field lost its text, or the first field lost the focus or its selection
const patchScript = `
let updates = 0, blurs = 0;
addEventListener("lvt:updated", () => updates++, true);
addEventListener("blur", () => blurs++, true);
const page = () => document.querySelector("#page");
const update = async (work) => {
	const wanted = updates + 1;
	await work();
	while (updates < wanted) await new Promise((r) => setTimeout(r, 1));
};
const sendNext = () => update(() => liveTemplateClient.send({action: "next"}));
const loaded = async () => new DOMParser().parseFromString(await (await fetch(location)).text(), "text/html").querySelector("#page");
const all = (css) => Array.from(page().querySelectorAll(css));
// The HTML with the attributes of each element in one order.
const htmlOf = (root) => {
	const copy = root.cloneNode(true);
	for (const e of copy.querySelectorAll("*")) {
		const attrs = Array.from(e.attributes).sort((a, b) => (a.name < b.name ? -1 : 1));
		attrs.forEach((a) => e.removeAttributeNode(a));
		attrs.forEach((a) => e.setAttributeNode(a));
	}
	return copy.innerHTML;
};
const kinds = (root) => Array.from(root.querySelectorAll("*"), (e) => e.namespaceURI + e.localName).join();
const differs = async () => {
	const want = await loaded();
	if (htmlOf(want) !== htmlOf(page())) return ["the page is\n" + page().innerHTML + "\nand not\n" + want.innerHTML];
	return page().querySelector("noscript") || kinds(want) === kinds(page()) ? [] : ["an element has a different namespace"];
};
const next = async (stay) => {
	const before = stay.map(all), fields = all("input,textarea"), choices = all("select");
	for (const field of fields) field.value = "typed";
	for (const select of choices) select.selectedIndex = select.options.length - 1;
	const chosen = choices.map((select) => select.value);
	fields[0]?.focus();
	fields[0]?.setSelectionRange(1, 3);
	blurs = 0;
	const watch = new MutationObserver(() => {});
	watch.observe(page(), {childList: true, subtree: true});
	await sendNext();
	const removed = watch.takeRecords().flatMap((r) => [...r.removedNodes]);
	const wrong = await differs();
	stay.forEach((css, i) => {
		const now = all(css);
		if (now.length === 0) wrong.push(css + " is not in the page");
		before[i].slice(0, now.length).forEach((e, n) => {
			if (e !== now[n]) wrong.push(css + " is a new element");
			if (removed.some((r) => r.contains(e))) wrong.push(css + " was out of the page");
		});
	});
	if (stay.length === 0) return wrong;
	if (fields.some((f) => f.isConnected && f.value !== "typed")) wrong.push("a field lost its text");
	if (choices.some((s, i) => s.isConnected && s.value !== chosen[i])) wrong.push("a select lost its choice");
	const f = fields[0];
	if (f?.isConnected && (document.activeElement !== f || blurs || f.selectionStart !== 1 || f.selectionEnd !== 3)) {
		wrong.push("the first field lost the focus or its selection");
	}
	return wrong;
};`

type patchPage struct {
	name, html string
	stay       string // selectors, with spaces between them
	rows       [2]string
	quirks     bool
}

// patchHandler shows html, which gets the state of each step from show.
func patchHandler(html, scripts string, quirks bool, show func(step int) patchState) http.Handler {
	doctype := "<!DOCTYPE html>"
	if quirks {
		doctype = ""
	}
	return livetemplate.Must(livetemplate.New("page-patch-e2e", livetemplate.WithParseText(doctype+`<html>
<head><title>Patch</title><script>`+patchScript+scripts+`</script></head>
<body><output>{{.Step}}</output><main id="page">`+html+`</main><script src="/client.js"></script></body>
</html>`))).Handle(&patchController{show: show}, livetemplate.AsState(&patchState{}))
}

// openPatchPages opens a tab for pages at /0/, /1/ and so on.
func openPatchPages(t *testing.T, pages []http.Handler) (open func(t *testing.T, i int) *e2etest.Tab) {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle("/", pages[0])
	for i, page := range pages {
		mux.Handle(fmt.Sprintf("/%d/", i), page)
	}
	tab, url := openCoreApp(t, mux)
	return func(t *testing.T, i int) *e2etest.Tab {
		t.Helper()
		tab.Run(t, "open a page", chromedp.Navigate(fmt.Sprintf("%s/%d/", strings.TrimSuffix(url, "/"), i)))
		tab.WaitFor(t, `!!window.liveTemplateClient && liveTemplateClient.isReady() && updates > 0`)
		return tab
	}
}

// problems runs a script that gives a list of problems, and reports each one.
func problems(t *testing.T, tab *e2etest.Tab, script string) {
	t.Helper()
	var wrong []string
	tab.Run(t, script, chromedp.Evaluate(script, &wrong, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
		return p.WithAwaitPromise(true)
	}))
	for _, w := range wrong {
		t.Errorf("%s: %s", script, w)
	}
}

func runPatchPages(t *testing.T, pages []patchPage, scripts string, after func(t *testing.T, tab *e2etest.Tab, p patchPage)) {
	t.Helper()
	handlers := make([]http.Handler, len(pages))
	for i, p := range pages {
		handlers[i] = patchHandler(p.html, scripts, p.quirks, func(step int) patchState {
			return patchState{On: step%2 == 1, Rows: strings.Fields(p.rows[step%2])}
		})
	}
	open := openPatchPages(t, handlers)
	for i, p := range pages {
		t.Run(p.name, func(t *testing.T) {
			tab := open(t, i)
			for _, step := range []string{"on", "off", "on again"} {
				problems(t, tab, fmt.Sprintf("/* %s */ next(%q.split(' ').filter(Boolean))", step, p.stay))
			}
			if after != nil {
				after(t, tab, p)
			}
		})
	}
	open(t, 0).NoConsoleErrors(t)
}

// TestPatchKeepsElements: something comes or goes beside elements. They stay the same
// ones, with the text, the focus and the selection of the user.
func TestPatchKeepsElements(t *testing.T) {
	const (
		nav    = `<div class="nav"><input class="q"></div>`
		main   = `<div class="main"><textarea class="t"></textarea><i class="deep">x</i></div>`
		body   = nav + "\n" + main
		all    = ".nav .q .main .t .deep"
		banner = `<div class="banner">B</div>`
		on     = `{{if .On}}` + banner + `{{end}}`
		off    = `{{if not .On}}` + banner + `{{end}}`
		list   = `<ul class="l">{{range .Rows}}<li class="r" data-key="{{.}}"><input class="ri"></li>{{end}}</ul><div class="main"><input class="q"></div>`
		rows   = ".l .r .ri .main .q"
	)
	same := [2]string{"1 2", "1 2"}
	runPatchPages(t, []patchPage{
		{name: "a banner before them", html: on + "\n" + body, stay: all},
		{name: "a banner that goes", html: off + "\n" + body, stay: all},
		{name: "a banner between them", html: nav + on + main, stay: all},
		{name: "two messages", html: `{{if .On}}<div class="banner">a</div><div class="banner">b</div>{{end}}` + "\n" + body, stay: all},
		{name: "one goes and another one comes, in two slots", html: off + `{{if .On}}<div class="toast">T</div>{{end}}` + "\n" + body, stay: all},
		{name: "one goes before and one comes after them", html: off + "\n" + body + "\n" + on, stay: all},
		{name: "the class of the next element changes too", html: on + `<div class="nav{{if .On}} on{{end}}"><input class="q"></div>` + main, stay: all},
		{name: "a p before a div", html: `{{if .On}}<p class="banner">B</p>{{end}}` + "\n" + body, stay: all},
		{name: "no whitespace: a banner goes", html: off + nav + main, stay: all},
		{name: "no whitespace: one goes before and one comes after them", html: off + nav + main + on, stay: all},
		{name: "equal elements without a class", html: `{{if .On}}<div>new</div>{{end}}<div><input class="q"></div><div><textarea class="t"></textarea></div>`, stay: ".q .t"},
		{name: "a button before a button and a field", html: `{{if .On}}<button class="n">New</button>{{end}}<button class="b">Save</button><input class="q">`, stay: ".b .q"},
		{name: "a banner before a list and a field", html: on + list, rows: same, stay: rows},
		{name: "a banner and a new row", html: on + list, rows: [2]string{"1 2", "1 2 3"}, stay: rows},
		{name: "a banner deep inside", html: `<div class="m"><section class="s">` + on + body + `</section></div>`, stay: ".m .s " + all},
		{name: "a text that comes", html: `<section>{{if .On}}Saved{{end}}` + nav + main + `</section>`, stay: all},
		{name: "a text that goes", html: `<section>{{if not .On}}Saved{{end}}` + nav + main + `</section>`, stay: all},
		{name: "two branches with the same tag", html: `{{if .On}}<div class="b"><input class="ib"></div>{{else}}<div class="a"><b>a</b></div>{{end}}` + nav, stay: ".nav .q"},
	}, "", nil)
}

// TestPatchSpecialPlaces: places in HTML where the parser of the browser has rules of
// its own, and events that only a browser sends.
func TestPatchSpecialPlaces(t *testing.T) {
	const table = `<p class="p">a<table class="t"><tr><td>1</td></tr>{{if .On}}<tr><td>2</td></tr>{{end}}</table></p><input class="q">`
	const script = `<script>window.ran = (window.ran || 0) + 1</script>`
	ab := [2]string{"a b", "b c"}
	runPatchPages(t, []patchPage{
		{name: "a branch that ends in a tag", html: `{{if .On}}<a class="a" href="/x"{{else}}<a class="a"{{end}} id="link">f</a><input class="q">`, stay: ".a .q"},
		{name: "a branch in an attribute", html: `<p class="p" title="{{if .On}}<b>{{end}}x" {{if .On}}hidden{{end}}>t</p><input class="q">`, stay: ".p .q"},
		{name: "noscript", html: `<noscript>{{if .On}}<b>x &amp; y</b>{{end}}</noscript><input class="q">`, stay: "noscript .q"},
		{name: "noscript beside a script", html: script + `<noscript>a &amp; b{{if .On}}<b>x</b>{{end}}</noscript><input class="q">`, stay: "noscript .q"},
		{name: "svg", html: `<input class="q"><svg class="s">{{if .On}}<circle r="1"/>{{end}}{{range .Rows}}<g data-key="{{.}}"><text>{{.}}</text></g>{{end}}<g class="g"></g></svg>`, rows: ab, stay: ".q .s .g"},
		{name: "select", html: `<select class="s">{{if .On}}<option value="0">0</option>{{end}}<option class="x">1</option><option class="y">2</option></select><input class="q">`, stay: ".s .x .y .q"},
		{name: "li in li", html: `<ul class="u">{{range .Rows}}<li data-key="{{.}}">{{.}}<li>in {{.}}</li></li>{{end}}</ul><input class="q">`, rows: ab, stay: ".u .q"},
		{name: "rows that the browser does not show as elements", html: `<div class="b">{{range .Rows}}<tr data-key="{{.}}"><td>{{.}}</td></tr>{{end}}</div><p>{{.On}}</p><input class="q">`, rows: [2]string{"a b", ""}, stay: ".b .q"},
		{name: "a table without a tbody", html: `<table class="t">{{range .Rows}}<tr data-key="{{.}}"><td>{{.}}</td></tr>{{end}}</table><input class="q">`, rows: [2]string{"a b", ""}, stay: ".t .q"},
		{name: "one open details of a group", html: `{{range .Rows}}<details name="g" open data-key="{{.}}"><summary>{{.}}</summary>x</details>{{end}}<input class="q">`, rows: [2]string{"a", "b"}, stay: ".q"},
		{name: "a table after a p, with a script", html: script + table, stay: ".p .t .q"},
		{name: "a table in a p, in a page without a doctype", html: table, quirks: true, stay: ".p .t .q"},
		{name: "a table in a p, with a script, in a page without a doctype", html: script + table, quirks: true, stay: ".p .t .q"},
	}, "", func(t *testing.T, tab *e2etest.Tab, p patchPage) {
		if strings.Contains(p.html, "<script>") {
			tab.WaitValue(t, `String(window.ran)`, "1")
		}
	})
}

// TestPatchMovesRows: a row that moves keeps what only the browser knows of it.
func TestPatchMovesRows(t *testing.T) {
	const html = `{{range .Rows}}<div data-key="{{.}}"><iframe></iframe><div class="box" style="height: 20px; overflow: auto"><p style="height: 200px">{{.}}</p></div></div>{{end}}`
	open := openPatchPages(t, []http.Handler{patchHandler(html, `
const move = async () => {
	const boxes = all(".box"), frames = all("iframe").map((f) => f.contentWindow);
	boxes.forEach((e, i) => (e.scrollTop = 10 * (i + 1)));
	await sendNext();
	const wrong = await differs();
	boxes.forEach((e, i) => e.scrollTop === 10 * (i + 1) || wrong.push("box " + i + " is at " + e.scrollTop));
	if (!all("iframe").every((f) => frames.includes(f.contentWindow))) wrong.push("a frame has a new page");
	return wrong;
};`, false, func(step int) patchState {
		return patchState{Rows: strings.Fields([]string{"a b c d", "d b a c", "c d a b"}[step%3])}
	})})
	tab := open(t, 0)
	for step := range 3 {
		problems(t, tab, fmt.Sprintf("/* %d */ move()", step))
	}
	tab.NoConsoleErrors(t)
}

// TestPatchOfABoard: a script moves a card to a different list, and tells the server
// nothing. The next update brings the lists of the server back.
func TestPatchOfABoard(t *testing.T) {
	const html = `<p>{{.Step}}</p>{{range $i, $_ := .Lists}}<ul data-key="l{{$i}}">{{range .}}<li data-key="{{.}}"><input value="{{.}}"></li>{{end}}</ul>{{end}}`
	open := openPatchPages(t, []http.Handler{patchHandler(html, `
const drag = async (card, list) => {
	const el = page().querySelector("[data-key=" + card + "]");
	page().querySelector("[data-key=" + list + "]").append(el);
	el.firstChild.focus();
	await sendNext();
	const wrong = await differs();
	if (!el.isConnected) wrong.push("the card is a new element");
	if (document.activeElement !== el.firstChild) wrong.push("the card lost the focus");
	return wrong;
};`, false, func(int) patchState { return patchState{Lists: [][]string{{"a", "b", "c"}, {"x", "y"}}} })})
	tab := open(t, 0)
	for _, drag := range []string{`"a", "l1"`, `"a", "l0"`, `"y", "l0"`, `"b", "l1"`} {
		problems(t, tab, "drag("+drag+")")
	}
	tab.NoConsoleErrors(t)
}

// TestPatchWithABlurHandler: Chrome sends "blur" while the client removes the element
// with the focus. The handler takes the elements out itself, and starts an update.
func TestPatchWithABlurHandler(t *testing.T) {
	runPatchPages(t, []patchPage{{
		name: "a handler that removes elements",
		html: `<div class="box">{{if not .On}}<p class="gone"><input class="g"></p><p class="gone">x</p>{{end}}</div><i class="z">{{.Step}}</i>`,
	}}, `
let during;
addEventListener("blur", (e) => {
	if (!e.target.matches?.(".g")) return;
	document.querySelectorAll(".gone").forEach((p) => p.remove());
	during = liveTemplateClient.updateDOM(document.querySelector("[data-lvt-id]"), {});
}, true);`, func(t *testing.T, tab *e2etest.Tab, _ patchPage) {
		tab.WaitValue(t, `JSON.stringify(during)`, `{"ok":true,"y":[],"z":[]}`)
	})
}

// patchRandom makes a random page. Each element of its template has a class of its own,
// and each row has its name in data-r. So the test knows which elements must stay.
type patchRandom struct {
	*rand.Rand
	guards              bool
	classes, texts, ifs int
	lists               int
	values              int
}

func (r *patchRandom) class() string {
	r.classes++
	return fmt.Sprintf(`class="c%d"`, r.classes)
}

func (r *patchRandom) text() string {
	r.texts++
	return fmt.Sprintf(`{{index $.Texts %d}}`, r.texts-1)
}

func (r *patchRandom) part(depth int) string {
	tag := []string{"div", "div", "p", "section"}[r.Intn(4)]
	what := r.Intn(8)
	switch {
	case depth == 0 || what < 2:
		return fmt.Sprintf(`<%s %s><input %s value="%s"></%[1]s>`, tag, r.class(), r.class(), r.text())
	case what == 2:
		return r.text()
	case what < 5:
		r.ifs++
		html := fmt.Sprintf(`{{if index $.Ifs %d}}%s`, r.ifs-1, r.parts(depth-1))
		if r.Intn(3) == 0 {
			html += "{{else}}" + r.parts(depth-1)
		}
		return html + "{{end}}"
	case what == 5:
		r.lists++
		return fmt.Sprintf(`{{range index $.Lists %d}}%s<div %s data-key="{{.}}" data-r="{{.}}"><input %s>%s</div>{{end}}`,
			r.lists-1, []string{"", "\n"}[r.Intn(2)], r.class(), r.class(), r.parts(min(depth-1, 1)))
	default:
		guard := ""
		if r.guards && r.Intn(2) == 0 {
			guard = " lvt-guard"
		}
		return fmt.Sprintf(`<div %s%s>%s</div>`, r.class(), guard, r.parts(depth-1))
	}
}

func (r *patchRandom) parts(depth int) string {
	var b strings.Builder
	for range 1 + r.Intn(4) {
		b.WriteString([]string{"", "", " ", "\n  "}[r.Intn(4)])
		b.WriteString(r.part(depth))
	}
	return b.String()
}

func (r *patchRandom) value() string {
	r.values++
	return fmt.Sprintf("v%d", r.values)
}

func (r *patchRandom) row(old []string) []string {
	rows := append([]string(nil), old...)
	switch at := r.Intn(len(rows) + 1); r.Intn(4) {
	case 0:
		rows = append(rows[:at], append([]string{r.value()}, rows[at:]...)...)
	case 1:
		rows = append(rows, r.value())
	case 2:
		if at < len(rows) {
			rows = append(rows[:at], rows[at+1:]...)
		}
	default:
		r.Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] })
	}
	return rows
}

// states are the states of the page. Each one is a change of the one before.
func (r *patchRandom) states(n int) []patchState {
	s := patchState{Texts: make([]string, r.texts), Ifs: make([]bool, r.ifs), Lists: make([][]string, r.lists)}
	var states []patchState
	for range n {
		s.Texts, s.Ifs, s.Lists = append([]string{}, s.Texts...), append([]bool{}, s.Ifs...), append([][]string{}, s.Lists...)
		for i := range s.Texts {
			if s.Texts[i] == "" || r.Intn(6) == 0 {
				s.Texts[i] = r.value()
			}
		}
		for i := range s.Ifs {
			s.Ifs[i] = s.Ifs[i] != (r.Intn(4) == 0)
		}
		for i := range s.Lists {
			if r.Intn(2) == 0 {
				s.Lists[i] = r.row(s.Lists[i])
			}
		}
		states = append(states, s)
	}
	return states
}

// patchRandomScript changes the page before a step, as a script of the page does, and
// refuses some of the elements that ask. After such a step, an update without a
// refusal must repair all of the page.
const patchRandomScript = `
let seed = 1, refuse = false, held = new Map();
const pick = (n) => {
	seed = (seed + 0x6d2b79f5) | 0;
	let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
	t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
	return Math.floor((((t ^ (t >>> 14)) >>> 0) / 4294967296) * n);
};
addEventListener("lvt:before-update", (e) => {
	if (!refuse || pick(2)) return;
	held.set(e.target, e.target.outerHTML);
	e.preventDefault();
}, true);
const nameOf = (e) => {
	let name = e.className;
	for (let r = e.closest("[data-r]"); r; r = r.parentElement.closest("[data-r]")) name += "/" + r.className + r.dataset.r;
	return name;
};
const named = () => new Map(all("[class^=c]").map((e) => [nameOf(e), e]));
const change = () => {
	const parents = [page(), ...all("div,section")].filter((e) => !e.closest("[data-r]"));
	const parent = parents[pick(parents.length)], child = parent.children[pick(parent.children.length + 1)] ?? null;
	const x = document.createElement(pick(2) ? "div" : "p");
	x.innerHTML = "<input>";
	const what = pick(4);
	if (what < 2) parent.insertBefore(x, child);
	else if (what === 2 && child) { child.replaceWith(x); x.append(child); }
	else if (child) child.remove();
	return what;
};
// The elements and comments in an element, with the text that is before each one and at the end.
const partsOf = (root) => {
	const parts = [""];
	for (const n of root.childNodes) {
		if (n.nodeType === 3) parts[parts.length - 1] += n.nodeValue;
		else parts.push(n, "");
	}
	return parts;
};
const wrongIn = (live, want) => {
	if (held.has(live)) return held.get(live) === live.outerHTML ? "" : "an element that refused changed: " + live.outerHTML;
	const [now, wanted] = [partsOf(live), partsOf(want)];
	const not = "\nand not\n";
	if (now.length !== wanted.length) return live.innerHTML + not + want.innerHTML;
	for (const [i, a] of now.entries()) {
		const b = wanted[i];
		if (typeof a === "string") {
			if (a !== b) return "the text " + a + not + b;
			continue;
		}
		if (!held.has(a) && !a.cloneNode(false).isEqualNode(b.cloneNode(false))) {
			return a.outerHTML + not + b.outerHTML;
		}
		const inside = a.nodeType === 1 && wrongIn(a, b);
		if (inside) return inside;
	}
	return "";
};
const steps = async (kind, start, n) => {
	const wrong = [], counts = {stayed: 0, refused: 0, scripts: 0};
	seed = start;
	for (let i = 0; i < n && wrong.length === 0; i++) {
		let did = "";
		if (kind === "scripts" && pick(2)) { did = " after script " + change(); counts.scripts++; }
		held.clear();
		refuse = kind === "guards";
		const before = named(), fields = all("input"), field = kind === "scripts" ? null : fields[pick(fields.length)];
		if (field) { field.value = "typed"; field.focus(); }
		const was = field?.defaultValue;
		const bad = (why) => wrong.push("step " + i + did + ": " + why);
		await sendNext();
		const problem = wrongIn(page(), await loaded());
		if (problem) bad(problem);
		counts.refused += held.size;
		// The answer to an action of the user can change the field.
		const want = field?.defaultValue === was ? "typed" : field?.defaultValue;
		if (field?.isConnected && (document.activeElement !== field || field.value !== want)) bad("the field lost the focus or its text");
		if (kind === "plain") for (const [name, e] of named()) {
			if (!before.has(name)) continue;
			counts.stayed++;
			if (before.get(name) !== e) bad(name + " is a new element");
		}
	}
	return {wrong, counts};
};`

func TestPatchRandomPages(t *testing.T) {
	const pages, steps = 20, 12
	for _, kind := range []string{"plain", "scripts", "guards"} {
		t.Run(kind, func(t *testing.T) {
			handlers := make([]http.Handler, pages)
			for i := range handlers {
				r := &patchRandom{Rand: rand.New(rand.NewSource(int64(i))), guards: kind == "guards"}
				html := r.parts(3)
				states := r.states(steps + 1)
				handlers[i] = patchHandler(html, patchRandomScript, false, func(step int) patchState { return states[min(step, steps)] })
			}
			open := openPatchPages(t, handlers)
			total := map[string]int{}
			for i := range handlers {
				tab := open(t, i)
				var got struct {
					Wrong  []string
					Counts map[string]int
				}
				tab.Run(t, "run the steps", chromedp.Evaluate(fmt.Sprintf("steps(%q, %d, %d)", kind, i, steps), &got,
					func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }))
				for _, w := range got.Wrong {
					t.Errorf("page %d, %s", i, w)
				}
				// The last state is now the same, so this update brings what was refused.
				problems(t, tab, `(async () => {
					refuse = false;
					held.clear();
					document.body.tabIndex = 0;
					document.body.focus();
					await sendNext();
					const problem = wrongIn(page(), await loaded());
					return problem ? ["at the end: " + problem] : [];
				})()`)
				tab.NoConsoleErrors(t)
				for name, n := range got.Counts {
					total[name] += n
				}
				if t.Failed() {
					return
				}
			}
			t.Logf("%v", total)
			if (kind == "guards") != (total["refused"] > 0) || (kind == "scripts") != (total["scripts"] > 0) || (kind == "plain") != (total["stayed"] > 0) {
				t.Errorf("the pages do not test %s: %v", kind, total)
			}
		})
	}
}
