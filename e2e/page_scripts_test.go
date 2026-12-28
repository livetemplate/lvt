//go:build browser

package e2e_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

const pageScripts = `
const wrong = [];
/** Draws itself from its attribute, and the template has nothing in it. */
customElements.define("x-price", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) { this.textContent = "$" + v; }
});
/** Gives itself attributes. */
customElements.define("x-host", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) { this.setAttribute("role", "img"); this.setAttribute("aria-label", v + " stars"); this.style.width = v + "0px"; }
});
/** Puts a title before the content of the template. */
customElements.define("x-bar", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) {
		if (!this.querySelector("h6")) this.prepend(document.createElement("h6"));
		this.querySelector("h6").textContent = v + " things";
	}
});
/** Needs its parent, so its code throws in an element that is in no page. */
let errors = 0;
addEventListener("error", (e) => { if (e.message.includes("no parent")) { e.preventDefault(); errors++; } });
customElements.define("x-place", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) {
		if (!this.parentElement) throw new Error("no parent");
		if (!this.querySelector("h6")) this.prepend(document.createElement("h6"));
		this.querySelector("h6").textContent = this.parentElement.localName + v;
	}
});
/** Puts an element beside itself. */
customElements.define("x-tip", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) {
		if (this.nextElementSibling?.localName !== "output") this.after(document.createElement("output"));
		this.nextElementSibling.textContent = "tip " + v;
	}
});
/** Counts its rows, and draws nothing if it has none. */
customElements.define("x-foot", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) {
		const rows = this.querySelectorAll("i").length;
		if (!rows) return;
		if (!this.querySelector("small")) this.append(document.createElement("small"));
		this.querySelector("small").textContent = v + " of " + rows;
	}
});
/** Puts an element beside itself, but only if it has a value. */
customElements.define("x-nav", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) {
		if (!v) return;
		if (this.nextElementSibling?.localName !== "nav") this.after(document.createElement("nav"));
		this.nextElementSibling.textContent = "nav " + v;
	}
});
/**
 * Two libraries that sort by drag, in short. On a list with data-sort="pointer", the row
 * goes to the list under the pointer. A list with data-sort="native" uses the drag events
 * of the browser. Both send the action save at the end of the drag.
 */
let dragged, answers = 0;
addEventListener("lvt:updated", () => answers++, true);
const listAt = (e) => document.elementFromPoint(e.clientX, e.clientY)?.closest("ul[data-sort]");
const put = (list) => { if (list && list !== dragged.parentElement) list.append(dragged); };
const drop = () => { dragged = undefined; liveTemplateClient.send({ action: "save", data: {} }); };
addEventListener("pointerdown", (e) => { dragged = e.target.closest?.('ul[data-sort="pointer"] li'); });
addEventListener("pointermove", (e) => { if (dragged && e.buttons) put(listAt(e)); });
addEventListener("pointerup", () => { if (dragged?.closest('[data-sort="pointer"]')) drop(); });
addEventListener("dragstart", (e) => { dragged = e.target; e.dataTransfer.setData("text/plain", dragged.textContent); });
addEventListener("dragover", (e) => { e.preventDefault(); put(e.target.closest?.("ul[data-sort]")); });
addEventListener("drop", (e) => e.preventDefault());
addEventListener("dragend", () => { if (dragged) drop(); });
/** Draws its field a moment after it is in the page, and its focus() needs the field. */
customElements.define("x-later", class extends HTMLElement {
	connectedCallback() { if (!this.firstChild) setTimeout(() => this.append(document.createElement("input"))); }
	focus() { this.querySelector("input").focus(); }
});
/** Says how many rows it has, in an attribute. */
customElements.define("x-count", class extends HTMLElement {
	static observedAttributes = ["v"];
	attributeChangedCallback(_, __, v) { this.setAttribute("aria-label", v + " for " + this.querySelectorAll("i").length); }
});
/** Draws its field late, and says with updateComplete when it did. */
customElements.define("x-slow", class extends HTMLElement {
	connectedCallback() {
		this.updateComplete ??= new Promise((done) => setTimeout(() => { this.append(document.createElement("input")); done(); }, 400));
	}
	focus() { this.querySelector("input").focus(); }
});
/** How often a script or the client gave the parser some HTML. */
let parses = 0;
const html = Object.getOwnPropertyDescriptor(Element.prototype, "innerHTML");
Object.defineProperty(Element.prototype, "innerHTML", { ...html, set(value) { parses++; html.set.call(this, value); } });
const all = (css) => Array.from(document.querySelectorAll(css));
const keys = (css) => Array.from(document.querySelectorAll(css), (el) => el.dataset.key).join();
/** A page can put its own function around the one of the client. */
const replace = (to) => { liveTemplateClient.updateDOM = to(liveTemplateClient.updateDOM.bind(liveTemplateClient)); };
`

// boards are two lists of which a script moves the rows by drag.
func boards(how string) string {
	list := func(id, field string) string {
		return `<ul id="` + id + `" data-sort="` + how + `" style="min-height: 60px; width: 200px; border: 1px solid">{{range .All "` + field +
			`"}}<li data-key="{{.}}" ` + map[bool]string{true: `draggable="true"`}[how == "native"] + `>{{.}}</li>{{end}}</ul>`
	}
	return list("todo", "cards") + list("done", "done") + `<p>{{.V.head}}</p>`
}

// drag presses on one element and lets go on another one, with the mouse of the browser.
// held runs before the release, while the pointer is down.
func drag(t *testing.T, from, to string, held ...string) chromedp.Action {
	return chromedp.ActionFunc(func(ctx context.Context) error {
		var at []float64
		js := fmt.Sprintf(`[%q, %q].flatMap((css) => { const r = document.querySelector(css).getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; })`, from, to)
		if err := chromedp.Evaluate(js, &at).Do(ctx); err != nil {
			return err
		}
		var native []*input.DragData
		listen, stop := context.WithCancel(ctx)
		defer stop()
		intercepted := make(chan *input.DragData, 1)
		chromedp.ListenTarget(listen, func(ev any) {
			if e, ok := ev.(*input.EventDragIntercepted); ok {
				intercepted <- e.Data
			}
		})
		mouse := func(kind input.MouseType, x, y float64) error {
			return input.DispatchMouseEvent(kind, x, y).WithButton(input.Left).WithButtons(1).WithClickCount(1).Do(ctx)
		}
		if err := input.SetInterceptDrags(true).Do(ctx); err != nil {
			return err
		}
		for _, err := range []error{
			mouse(input.MousePressed, at[0], at[1]),
			mouse(input.MouseMoved, at[0]+10, at[1]+10),
			mouse(input.MouseMoved, at[2], at[3]),
		} {
			if err != nil {
				return err
			}
		}
		for _, script := range held {
			await := func(p *runtime.EvaluateParams) *runtime.EvaluateParams { return p.WithAwaitPromise(true) }
			if err := chromedp.Evaluate("(async () => {"+script+"})()", nil, await).Do(ctx); err != nil {
				return err
			}
		}
		select {
		case data := <-intercepted:
			native = append(native, data)
		case <-time.After(200 * time.Millisecond):
		}
		for _, data := range native {
			for _, kind := range []input.DispatchDragEventType{input.DragEnter, input.DragOver, input.Drop} {
				if err := input.DispatchDragEvent(kind, at[2], at[3], data).Do(ctx); err != nil {
					return err
				}
			}
		}
		if err := mouse(input.MouseReleased, at[2], at[3]); err != nil {
			return err
		}
		return input.SetInterceptDrags(false).Do(ctx)
	})
}

// TestPageScripts: a script of the page changes it, or the user does with a control of the
// script. Each case is as in the released client.
func TestPageScripts(t *testing.T) {
	const cards = `{{range .All "cards"}}<li data-key="{{.}}"><b>{{.}}</b><button>Add</button></li>{{end}}`
	pages := []editPage{
		{html: `<p title="{{.V.head}}">{{.V.head}}</p><ul>` + cards + `</ul>`},
		{html: `<p>{{.V.head}}</p>{{range .All "columns"}}<section data-key="{{.}}">{{range $.All .}}<i data-key="{{.}}">{{.}}</i>{{else}}<em>none</em>{{end}}</section>{{end}}`},
		{html: `<p>{{.V.head}}</p><x-price v="{{.V.price}}"></x-price>`},
		{html: `<form name="save"><input name="note" value="{{.V.note}}"><button id="go">Save</button></form><p>{{.V.head}}</p>`},
		{html: `<p>{{.V.head}}</p><textarea name="area" class="{{.V.class}}">{{.V.area}}</textarea><input type="password" name="note"><select name="size"><option>S</option></select>`},
		{html: `<form name="save" lvt-form:preserve><input name="note" value="{{.V.note}}" {{.V.lock}}><button id="go">Save</button></form><p>{{.V.head}}</p>`},
		{html: `<input name="note" value="{{.V.note}}"><ul {{if .V.shut}}hidden{{end}}><li><button id="pick" lvt-on:click="load">Berlin</button></li></ul>`},
		{html: `<input type="checkbox" name="done" lvt-on:click="box"><input type="radio" name="color" value="red" lvt-on:click="box" data-color="red"><p>{{.V.head}}</p>`},
		{html: `<input name="note" value="{{.V.note}}"><input name="area" value="{{.V.area}}"><p>{{.V.head}}</p>`, change: true},
		{html: `<input name="note" value="{{.V.note}}"><button id="flow" lvt-on:click="flow">write</button>`},
		{html: `<form name="save">{{range .All "lines"}}<li><input name="line" value="{{if ne . "-"}}{{.}}{{end}}"></li>{{end}}<button id="go">Send</button></form><p>{{.V.head}}</p>`},
		{html: `<p>{{.V.head}}</p>{{if .V.count}}<x-badge>{{.V.count}} new</x-badge>{{else}}<x-badge></x-badge>{{end}}{{range .All "cards"}}<div id="{{.}}"><button>Up</button><b contenteditable>12.50</b></div>{{end}}`},
		{html: `<form name="save">{{if .Is "step" "2"}}<input name="area" autofocus>{{else}}<input name="note"><input type="hidden" name="step" value="2">{{end}}<button id="go">Next</button></form>`},
		{html: `Cart <b>{{.V.count}}</b> <p>You have <i>{{.V.count}}</i> things</p><div lvt-ignore>{{.V.total}}</div>`},
		{html: `<p>{{.V.head}}</p>{{if .V.head}}<x-price v="{{.V.price}}"></x-price>{{end}}<x-price v="{{.V.price}}">
			</x-price><x-price v="{{.V.price}}">{{.V.price}}</x-price><x-host v="{{.V.price}}"></x-host><x-bar v="{{.V.price}}"><i>a</i><i>b</i></x-bar>
			<x-bar class="rows" v="{{.V.price}}"><ul>` + cards + `</ul></x-bar>`},
		{html: `<p>{{.V.head}}</p><ul>{{range .All "cards"}}<li>{{.}} {{if eq . "c7"}}{{$.V.head}}{{end}} <x-price v="5"></x-price></li>{{end}}</ul>`},
		{html: `<form name="post">{{if .Is "step" "2"}}<input name="area" autofocus>{{else}}<input name="note"><input type="hidden" name="step" value="{{.V.next}}">{{end}}<button id="go">Add</button></form><p>{{.V.list}}</p>`},
		{html: `<dl>{{range .All "cards"}}<dt data-key="{{.}}">{{.}}</dt><dd><x-price v="{{if eq . "a"}}{{$.V.price}}{{end}}"></x-price></dd>{{end}}</dl><ul>{{range .All "cards"}}{{if .}}<li data-key="{{.}}"><x-price v="{{if eq . "a"}}{{$.V.price}}{{end}}"></x-price></li>{{end}}{{end}}</ul>`},
		{html: `<x-price v="{{range .All "cards"}}{{.}} {{end}}"></x-price>`},
		{html: `{{range .All "cards"}}<div data-key="{{.}}"><x-place v="{{$.V.price}}">{{range $.All "lines"}}<i>{{.}}</i>{{end}}</x-place></div>{{end}}`},
		{html: `<ul>{{range .All "cards"}}<li><x-tip v="{{.}}"></x-tip><i>{{.}}</i></li>{{else}}<li>none</li>{{end}}</ul>`},
		{html: `<form name="post"><input name="note"><button id="go">Add</button><div id="own" onclick="this.closest('form').requestSubmit()">Add</div></form><p>{{.V.list}}{{.V.head}}</p>`},
		{html: `<form name="post"><details><summary>Menu</summary><input type="radio" name="color" value="red" onchange="this.form.requestSubmit()"><input type="hidden" name="size">
			<div id="own" onclick="field('size').value = 'L'; this.closest('form').requestSubmit()">Large</div></details></form><p>{{.V.color}}{{.V.size}}</p>`},
		{html: `<form lvt-on:change="post"><input name="note"></form><input name="area"><button id="out">Out</button><p>{{.V.list}}</p>`},
		{html: `<form name="save" onchange="this.requestSubmit()" lvt-form:preserve><input name="note"><input name="area"></form><p style="height: 40px">{{.V.note}} {{.V.area}}</p>`},
		{html: `<form name="post"><input name="note"></form><div id="own" tabindex="0" onclick="document.forms[0].requestSubmit()">Add</div><p>{{.V.list}}</p>`},
		{html: `<form name="post"><input name="note" {{if .Is "step" "2"}}disabled{{end}}>{{if .Is "step" "2"}}<input name="area" autofocus>{{end}}<input type="hidden" name="step" value="2"><button id="go">Next</button></form>`},
		{html: `<form name="post" data-key="f{{.V.list}}"><input name="note"><button id="go">Add</button></form>{{range .All "list"}}<form name="answer"><input name="note"></form>{{end}}<p>{{.V.list}}</p>`},
		{html: `<form name="post"><details><summary>Menu</summary><input type="hidden" name="size" value="L"><button id="go" onclick="setTimeout(() => $('summary').focus())">Large</button></details></form><p>{{.V.size}}</p>`},
		{html: `<p>{{.V.head}}</p>{{range .All "columns"}}<x-foot data-key="{{.}}" v="x">{{range $.All .}}<i data-key="{{.}}">{{.}}</i>{{end}}</x-foot>{{end}}<div class="beside"><x-nav v="{{.V.price}}"></x-nav></div><ul>` + cards + `</ul>`},
		{html: `<ul>{{range .All "ids"}}<li><form lvt-on:input="row" lvt-mod:debounce="60"><input type="hidden" name="id" value="{{if ne . "-"}}{{.}}{{end}}"><input name="title" value="{{index $.V (print "r" .)}}"></form></li>{{end}}</ul>`},
		{html: boards("pointer")},
		{html: boards("native")},
		{html: boards("pointer"), noSocket: true},
		{html: `<button id="sort" onclick="const list = $('ul'); list.append(...[...list.children].reverse())">Sort</button><ul>` + cards + `</ul><form name="save"><button id="go">Save</button></form><p>{{.V.head}}</p>`},
		{html: `<button id="open" lvt-on:click="load">Open</button>{{if .V.note}}<x-later autofocus></x-later>{{end}}`},
		{html: `<div style="height: 1500px"><button id="open" lvt-on:click="load">Open</button></div>{{if .V.note}}<x-slow autofocus></x-slow>{{end}}<div style="height: 1500px"></div>`},
		{html: `<ul>{{range .All "cards"}}<li data-key="{{.}}"><x-count v="{{$.V.price}}">{{range $.All "lines"}}<i data-key="{{.}}">{{.}}</i>{{end}}</x-count></li>{{end}}</ul>`},
	}
	open := openEdits(t, pageScripts, pages...)
	typed := func(text string) chromedp.Action { return chromedp.KeyEvent(text) }
	click := func(css string) chromedp.Action { return chromedp.Click(css, chromedp.ByQuery) }
	type step = any // a string is a script, and everything else is an action
	// A refused drag goes back, and an accepted one stays. In both, the second list is empty at first.
	// wait is for the answer to the last drag, and the lists of the server have the rows a, b and c.
	// A refused list gets the order of the server, so the app has to keep what it accepted.
	const (
		lists = `const lists = () => keys("#todo li") + "|" + keys("#done li");`
		start = `await plan({Load: {cards: "a,b,c"}, Save: "refuse"}); hold.n = answers; liveTemplateClient.send({action: "load", data: {}});
			await until(() => answers > hold.n, "the rows"); hold.n = answers;`
		wait   = `await until(() => answers > hold.n, "the answer"); hold.n = answers;` + lists
		refuse = wait + `is(wrong, "after a refused drag", lists(), "a,b,c|");`
	)
	drags := func(page int, name string) struct {
		name  string
		page  int
		steps []step
	} {
		return struct {
			name  string
			page  int
			steps []step
		}{name, page, []step{
			start, drag(t, "#todo [data-key=b]", "#done"), refuse,
			drag(t, "#todo [data-key=c]", "#done"), refuse + `await plan({});`,
			drag(t, "#todo [data-key=a]", "#done"), wait + `is(wrong, "after an accepted drag", lists(), "b,c|a"); await plan({Load: {cards: "b,c", done: "a"}, Save: "refuse"}); hold.n = answers;
				liveTemplateClient.send({action: "load", data: {}}); await until(() => answers > hold.n, "the new lists"); hold.n = answers;`,
			drag(t, "#todo [data-key=b]", "#done"), wait + `is(wrong, "the accepted one stays", lists(), "b,c|a");`,
		}}
	}
	for _, c := range []struct {
		name  string
		page  int
		steps []step
	}{
		{"what a script changed in a row goes back, but not when only other rows change", 0, []step{`
			await push({cards: "a,b"}); const row = $("[data-key=a]"), [text, button] = row.children;
			const change = () => { button.textContent = "Adding..."; button.className = "busy"; row.hidden = true; text.innerHTML = "<font>uno</font>"; };
			const as = (when, want) => { is(wrong, when, row.hidden + " " + row.innerHTML, want); is(wrong, when + ": the row", $("[data-key=a]"), row); };
			change(); await push({cards: "a,b,c"}); as("a new row", 'true <b><font>uno</font></b><button class="busy">Adding...</button>');
			await push({head: "x"}); as("a text beside the list", "false <b>a</b><button>Add</button>");
			const seen = []; document.addEventListener("lvt:updated", () => { seen.push(text.textContent); text.textContent = "€ " + text.textContent; }, true);
			for (const head of ["1", "2", "3"]) await push({head}); is(wrong, "a script that gives a format", seen.join(), "a,a,a");`,
		}},
		{"a card that a script moved to an empty column goes back", 1, []step{`
			await push({columns: "l,r", l: "card"}); const card = $("i"), right = $("[data-key=r]");
			right.replaceChildren(card); await push({head: "refused"});
			is(wrong, "the left column", $("[data-key=l]").innerHTML, '<i data-key="card">card</i>'); is(wrong, "the right column", right.innerHTML, "<em>none</em>");`,
		}},
		{"a custom element keeps what it drew", 2, []step{`
			await push({price: "1"}); is(wrong, "the first price", $("x-price").textContent, "$1"); await push({head: "x"}); is(wrong, "after a push", $("x-price").textContent, "$1");
			await push({price: "2"}); await push({head: "y"}); is(wrong, "the second price", $("x-price").textContent, "$2");`,
		}},
		{"custom elements that draw themselves from their attributes, in many places", 14, []step{`
			const look = (when, v, rows) => {
				is(wrong, when + ": the prices", all("x-price").map((el) => el.textContent).join(), ["$" + v, "$" + v, "$" + v].join());
				is(wrong, when + ": the attributes", $("x-host").outerHTML, '<x-host v="' + v + '" role="img" aria-label="' + v + ' stars" style="width: ' + v + '0px;"></x-host>');
				is(wrong, when + ": the title", $("x-bar").innerHTML, "<h6>" + v + " things</h6><i>a</i><i>b</i>");
				is(wrong, when + ": the list", all(".rows > *").map((el) => el.localName).join() + " " + keys("li"), "h6,ul " + rows);
			};
			await push({head: "x", price: "5", cards: "a,b"}); look("first", "5", "a,b"); const price = $("x-price"), row = $("[data-key=b]");
			await push({head: "y"}); look("a text beside them", "5", "a,b"); await push({price: "7"}); look("a new value", "7", "a,b");
			await push({cards: "b,c"}); look("other rows", "7", "b,c"); await reconnect(); look("after a lost connection", "7", "b,c"); await push({head: "z"}); look("one more text", "7", "b,c");
			is(wrong, "the same elements", $("x-price") === price && $("[data-key=b]") === row, true);`,
		}},
		{"80 rows with such an element come at one time", 15, []step{`
			await push({head: "one", cards: Array.from({length: 80}, (_, i) => "c" + i).join()});
			for (const head of ["two", "three"]) {
				await push({head}); is(wrong, "the changed row", all("li")[7].textContent, "c7 " + head + " $5");
				is(wrong, "the rows with a price", all("x-price").filter((el) => el.textContent === "$5").length, 80);
			}`,
		}},
		{"a page that replaces updateDOM with an async function", 3, []step{`
			replace((update) => async (...args) => { await sleep(1); return update(...args); }); await plan({Save: "clean"});
			field("note").focus();`, typed("mine"), `await message(() => $("form").requestSubmit()); await sleep(20); is(wrong, "after the submit", shows("note"), "MINE");
			for (const head of ["1", "2"]) await push({head}); await sleep(20); is(wrong, "the text", $("p").textContent, "2");`,
		}},
		{"the page does not jump when rows change their places", 0, []step{`
			const all = Array.from({length: 60}, (_, i) => "k" + i); await push({cards: all.join()}); scrollTo(0, 300); await sleep(50);
			const at = scrollY; await push({cards: [...all].reverse().join()}); await new Promise(requestAnimationFrame); await sleep(50);
			is(wrong, "the first row", $("li").dataset.key, "k59"); is(wrong, "the position", scrollY, at); if (at < 200) wrong.push("the page does not scroll");`,
		}},
		{"Tab goes to the new rows if the row with the focus went away", 0, []step{
			`await push({cards: "a,b,c"}); $("[data-key=b] button").focus(); await push({cards: "d,e"});`, typed(kb.Tab),
			`is(wrong, "the focus", document.activeElement.closest("li")?.dataset.key, "d");`,
		}},
		{"what a script or the user changed on the field with the focus", 4, []step{
			`$("textarea").focus(); $("textarea").style.height = "123px"; $("textarea").setAttribute("aria-expanded", "true"); await push({head: "x", class: "b"});
			 is(wrong, "the height", $("textarea").style.height, "123px"); is(wrong, "aria-expanded", $("textarea").getAttribute("aria-expanded"), "true"); is(wrong, "the class", $("textarea").className, "b");
			 $("[name=note]").type = "text"; $("[name=note]").focus(); await push({head: "y"}); is(wrong, "the type", $("[name=note]").type, "text"); is(wrong, "the height after the user left", $("textarea").style.height, "");`,
		}},
		{"a lock during the typing, and a click on Save", 5, []step{
			`field("note").focus();`, typed("a"), `await push({lock: "disabled"});`, typed("b"), click("#go"),
			`await until(() => field("note").defaultValue === "ab", "save"); await push({head: "x"}); is(wrong, "the lock", field("note").disabled, true);`,
		}},
		{"a hidden field during the typing", 5, []step{
			`field("note").focus();`, typed("a"), `await push({lock: "hidden"});`, typed("b"), `is(wrong, "the text", shows("note"), "ab");`, typed(kb.Enter),
			`await until(() => field("note").defaultValue === "ab", "save");`,
		}},
		{"a list of suggestions that an answer hides gives the focus back", 6, []step{
			`await plan({Load: {note: "Berlin", shut: "1"}}); field("note").focus();`, typed("ber"), click("#pick"),
			`await until(() => $("ul").hidden, "answer"); await sleep(50); is(wrong, "the focus", document.activeElement?.name, "note");`, typed("!"),
			`if (!shows("note").includes("!")) wrong.push("the letter is lost: " + shows("note"));`,
		}},
		{"a tick that the template does not write", 7, []step{
			`await message(() => $("[name=done]").click()); await message(() => $("[name=color]").click()); await push({head: "x"});
			 is(wrong, "the checkbox", $("[name=done]").checked, true); is(wrong, "the radio button", $("[name=color]").checked, true);
			 await plan({Save: "refuse"}); await message(() => $("[name=done]").click()); is(wrong, "after a refusal", $("[name=done]").checked, false);`,
		}},
		{"a lost save does not replace the newer text of a different person", 8, []step{
			`hold.up = true; field("note").focus();`, typed("old"), `await until(() => hold.ups.length, "save"); await plan({Mount: {note: "newer"}}); await reconnect(); await plan({}); await sleep(500);
			 is(wrong, "the server", field("note").defaultValue, "newer");`,
		}},
		{"a field that Change() corrected shows the later change of a different person", 8, []step{
			`await push({note: "A"}); await plan({Save: "clean"}); field("note").focus(); document.execCommand("selectAll");`, typed("a"),
			`await until(() => hold.got > 1, "answer"); await sleep(400); field("area").focus(); is(wrong, "the text of the user", shows("note"), "a");
			 await push({note: "theirs"}); is(wrong, "the change of the other person", shows("note"), "theirs");`,
		}},
		{"an event of a stream that a button starts", 9, []step{
			`field("note").focus();`, typed("mine"), `await message(() => $("#flow").click()); await until(() => shows("note") === "from the stream", "text of the stream");`,
		}},
		{"the text of the user stays in its line when another blank line gets a text", 10, []step{`
			await push({lines: "Anna,-,-,-"}); document.querySelectorAll("input")[2].focus();`, typed("mine"), `
			const mine = document.activeElement, texts = () => Array.from(document.querySelectorAll("input"), (el) => el.value).join();
			await push({lines: "Anna,Bob,-,-"}); is(wrong, "a line above", texts(), "Anna,Bob,mine,"); await push({lines: "-,Bob,-,-"}); is(wrong, "an empty line above", texts(), ",Bob,mine,");
			await push({lines: "-,Bob,-,-,-"}); is(wrong, "a new line", texts(), ",Bob,mine,,"); is(wrong, "the focus", document.activeElement, mine); mine.blur();
			await push({lines: "-,Bob,-,Eve,-"}); is(wrong, "after the user left", texts(), ",Bob,mine,Eve,");`,
		}},
		{"the first save of a new row gives it an id, and the next save has this id", 30, []step{
			`await push({ids: "-"});`, click("[name=title]"), typed("Hel"), `await until(() => all("li").length === 2, "the next empty row"); is(wrong, "the first row", field("id").value, "1");`, typed("lo"),
			`await until(() => field("title").defaultValue === "Hello", "the second save"); is(wrong, "the rows", all("li").map((el) => el.querySelector("[name=title]").value).join(), "Hello,"); is(wrong, "the focus", document.activeElement, field("title"));`,
		}},
		{"a custom element that the server empties, and a button in a row that has only an id", 11, []step{`
			await push({cards: "a,b,c", count: "3"}); is(wrong, "the badge", $("x-badge").textContent, "3 new"); await push({count: ""}); is(wrong, "the empty badge", $("x-badge").textContent, "");
			const button = $("#b button"); button.textContent = "Moving..."; await push({cards: "b,a,c"}); is(wrong, "the button", $("#b button").textContent, "Up"); is(wrong, "its element", $("#b button"), button);`,
		}},
		{"the cursor goes back to the text field after a click on Send, but not after a push", 10, []step{
			`await push({lines: "a,b"}); hold.up = true;`, click("li:nth-child(2) input"), typed("x"), click("#go"),
			`is(wrong, "during the action", document.activeElement === document.querySelectorAll("input")[1], false); await free(); await push({head: "y"}); await until(() => document.activeElement.tagName === "INPUT", "the cursor");
			 is(wrong, "after the answer", document.activeElement, document.querySelectorAll("input")[1]);`, typed(kb.Tab),
			`is(wrong, "the button", document.activeElement.id, "go"); await push({head: "z"}); is(wrong, "after a push", document.activeElement.id, "go");`,
		}},
		{"the cursor stays on the button if the answer changes nothing", 3, []step{
			`await plan({Save: "refuse"}); field("note").focus();`, typed("mine"), `hold.got0 = hold.got;`, click("#go"),
			`await until(() => hold.got > hold.got0, "answer"); await sleep(50); is(wrong, "the focus", document.activeElement.id, "go");`,
		}},
		{"the next step of a form has a field with autofocus", 12, []step{
			`field("note").focus();`, typed("mine"), click("#go"), `await until(() => field("area"), "next step"); await sleep(50);`, typed("next"),
			`is(wrong, "the new field", shows("area"), "next");`,
		}},
		{"the change comes after the answer to a click on Add, and the user types on", 16, []step{
			`field("note").focus();`, typed("one"), `hold.got = 0;`, click("#go"), `await until(() => hold.got, "answer"); is(wrong, "the focus after the answer", document.activeElement.id, "go");
			 await message(() => post("/release")); is(wrong, "the focus after the change", document.activeElement.name, "note");`, typed("two"), `hold.got = 0;`, typed(kb.Enter),
			`await until(() => hold.got, "answer"); await message(() => post("/release")); is(wrong, "the list", $("p").textContent, "one;two;");`,
		}},
		{"the next step of a form with autofocus comes after the answer", 16, []step{
			`await push({next: "2"}); field("note").focus();`, typed("one"), `hold.got = 0;`, click("#go"), `await until(() => hold.got, "answer"); await message(() => post("/release"));`, typed("next"),
			`is(wrong, "the new field", shows("area"), "next");`,
		}},
		{"an element that is no button sends the form with a script, and the cursor goes back", 21, []step{
			`field("note").focus();`, typed("one"), `hold.got = 0;`, click("#own"), `await until(() => hold.got, "answer"); await message(() => post("/release"));
			 is(wrong, "the focus", document.activeElement.name, "note"); is(wrong, "the list", $("p").textContent, "one;");`,
		}},
		{"the cursor goes back with the push of a different person before the answer", 21, []step{
			`field("note").focus();`, typed("one"), `hold.up = true;`, click("#go"), `await push({head: "x"}); is(wrong, "the focus", document.activeElement.name, "note"); await free(); await message(() => post("/release"));`,
		}},
		{"a letter after a click on Add stays a shortcut of the page", 21, []step{
			`field("note").focus();`, typed("one"), `hold.got = 0;`, click("#go"), `await until(() => hold.got, "answer");`, typed("j"),
			`is(wrong, "the focus after the letter", document.activeElement.id, "go"); await message(() => post("/release")); is(wrong, "the focus after the change", document.activeElement.name, "note");`,
		}},
		{"the user goes to the next field, and the change of the field before it comes later", 23, []step{
			click("[name=note]"), click("#out"), click("[name=note]"), typed("x"), `hold.got = 0;`, click("[name=area]"),
			`await until(() => hold.got, "answer"); await message(() => post("/release")); is(wrong, "the list", $("p").textContent, "x;");`, typed("mine"),
			`is(wrong, "the text", shows("area"), "mine"); is(wrong, "the first text", shows("note"), "x");`,
		}},
		{"a menu in its form closes after a choice that a script sends", 22, []step{
			click("summary"), `hold.got = 0;`, click("[name=color]"), `await until(() => hold.got, "answer"); is(wrong, "open before the change", $("details").open, true);
			 await message(() => post("/release")); is(wrong, "the color", $("p").textContent, "red"); is(wrong, "open after the change", $("details").open, false);`,
			click("summary"), `hold.got = 0;`, click("#own"), `await until(() => hold.got, "answer"); await message(() => post("/release"));
			 is(wrong, "the size", $("p").textContent, "redL"); is(wrong, "open after the second change", $("details").open, false);`,
		}},
		{"a form saves itself, and the user goes on after a press on an empty place", 24, []step{
			click("[name=note]"), typed("aa"), `hold.got = 0;`, click("[name=area]"), `await until(() => hold.got, "the first save");`, typed("bb"), `hold.got = 0;`, click("p"),
			`await until(() => hold.got, "the second save"); await sleep(20); is(wrong, "the focus", document.activeElement.name, "area");`, typed("cc"), `is(wrong, "the text", shows("note") + " " + shows("area"), "aa bbcc");`,
		}},
		{"an element outside of the form sends it, and the cursor goes back", 25, []step{
			click("[name=note]"), typed("one"), `hold.got = 0;`, click("#own"), `await until(() => hold.got, "answer"); await message(() => post("/release"));`, typed("two"),
			`hold.got = 0;`, click("#own"), `await until(() => hold.got, "answer"); await message(() => post("/release")); is(wrong, "the list", $("p").textContent, "one;two;");`,
		}},
		{"the next step locks the old field and brings one with autofocus", 26, []step{
			click("[name=note]"), typed("one"), `hold.got = 0;`, click("#go"), `await until(() => hold.got, "answer"); await message(() => post("/release"));`, typed("next"), `is(wrong, "the new field", shows("area"), "next");`,
		}},
		{"the form gets a new data-key, and more fields have the name of its field", 27, []step{
			click("[name=note]"), typed("one"), `hold.got = 0;`, click("#go"), `await until(() => hold.got, "answer"); await message(() => post("/release"));`, typed("two"), `is(wrong, "the field", shows("note"), "two");`,
		}},
		{"a menu closes if its script gives the focus back to it, or if a script clicks the choice", 28, []step{
			click("summary"), `hold.got = 0;`, click("#go"), `await until(() => hold.got, "answer"); await sleep(5); await message(() => post("/release")); is(wrong, "open after a choice of the user", $("details").open, false);
			 await push({size: ""});`, click("summary"), `hold.got = 0; $("#go").click(); await until(() => hold.got, "answer"); await message(() => post("/release")); is(wrong, "open after a click of a script", $("details").open, false);`,
		}},
		{"custom elements in a list, and nothing outside of the list changes", 17, []step{`
			const texts = (css) => all(css + " x-price").map((el) => el.textContent).join();
			await push({cards: "a,b", price: "1"}); await reconnect(); // the page starts with these rows
			for (const v of ["2", "3"]) { await push({price: v}); is(wrong, "two elements in a row", texts("dl"), "$" + v + ",$"); is(wrong, "a row from an if", texts("ul"), "$" + v + ",$"); }`,
		}},
		{"a custom element with a list in its attribute", 18, []step{`
			for (const cards of ["a,b", "a,c", "c"]) { await push({cards}); is(wrong, "the text", $("x-price").textContent, "$" + cards.split(",").map((x) => x + " ").join("")); }`,
		}},
		{"a custom element that needs its parent, and its code writes no error", 19, []step{`
			await push({cards: "a,b,c", lines: "x,y", price: "1"}); errors = 0;
			for (const price of ["2", "3"]) { await push({price}); is(wrong, "the rows", all("x-place").map((el) => el.textContent).join(), ["div" + price + "xy", "div" + price + "xy", "div" + price + "xy"].join()); }
			is(wrong, "the errors", errors, 0);`,
		}},
		{"a custom element that puts an element beside itself", 20, []step{`
			await push({cards: "a,b"}); is(wrong, "the rows", all("li").map((el) => el.textContent).join(), "tip aa,tip bb");`,
		}},
		{"what elements draw for their rows or beside themselves stays, also if the first one of the class draws nothing", 29, []step{`
			const look = (when, feet, nav) => { is(wrong, when + ": in them", all("x-foot").map((el) => el.textContent).join(), feet); is(wrong, when + ": beside", $(".beside").textContent, nav); };
			await push({columns: "l,r", r: "a,b"}); look("first", ",abx of 2", ""); await push({head: "y"}); look("a text", ",abx of 2", "");
			await push({cards: "a"}); look("a list beside them", ",abx of 2", ""); await push({price: "5"}); look("a value", ",abx of 2", "nav 5");
			await push({head: "z"}); look("one more text", ",abx of 2", "nav 5"); await push({cards: "a,b"}); look("one more row", ",abx of 2", "nav 5");`,
		}},
		{"a number in two places, and a script writes one of them before the answer", 13, []step{`
			const texts = () => $("b").textContent + "," + $("i").textContent;
			await push({count: "41", total: "41"}); $("b").textContent = "42";
			for (const count of ["42", "43", "44"]) { await push({count}); is(wrong, "both places", texts(), count + "," + count); }
			await push({count: "45", total: "45"}); await push({total: "46"}); is(wrong, "after a number in lvt-ignore", texts(), "45,45");
			$("b").setAttribute("lvt-ignore", ""); for (const count of ["46", "47", "46"]) await push({count}); is(wrong, "after a script set lvt-ignore", texts(), "45,46");`,
		}},
		{"a custom element that the server empties after a lost connection", 11, []step{`
			await push({cards: "a,b", count: "3"}); await reconnect(); is(wrong, "the badge", $("x-badge").textContent, "3 new");
			await push({count: ""}); is(wrong, "the empty badge", $("x-badge").textContent, "");`,
		}},
		{"the page calls connect() again", 0, []step{`
			await push({cards: "a,b"}); $("[data-key=a] button").textContent = "Saving..."; hold.socket.close(); await sleep(5);
			await message(() => { liveTemplateClient.connect(); }); is(wrong, "the button", $("[data-key=a] button").textContent, "Add");`,
		}},
		drags(31, "a refused drag by the pointer goes back"),
		drags(32, "a refused drag by the drag events of the browser goes back"),
		drags(33, "a refused drag goes back without a socket"),
		{"a table that a script sorted stays so if an unrelated action fails", 34, []step{
			`await push({cards: "a,b,c"}); await plan({Save: "refuse"});`, click("#sort"), `hold.n = answers;`, click("#go"),
			`await until(() => answers > hold.n, "the answer"); is(wrong, "the order", keys("li"), "c,b,a");`,
		}},
		{"a new element with autofocus gets the focus when it drew its field", 35, []step{
			`await plan({Load: {note: "x"}});`, click("#open"),
			`await until(() => document.activeElement.matches("x-later input"), "the focus in the field");`,
		}},
		{"a new element with autofocus does not take the page back after the user scrolled", 36, []step{
			`await plan({Load: {note: "x"}});`, click("#open"),
			`await until(() => $("x-slow"), "the element"); scrollTo(0, 200); await $("x-slow").updateComplete; await sleep(50);
			is(wrong, "the scroll position", scrollY, 200); is(wrong, "the focus", document.activeElement.matches("x-slow input"), false);`,
		}},
		{"an update leaves a dragged row where the user holds it, and a refusal then takes it back", 31, []step{
			start, `await push({done: "x"}); hold.n = answers;`,
			drag(t, "#todo [data-key=b]", "#done", `await push({done: "x,y"}); window.held = keys("#todo li") + "|" + keys("#done li"); window.seen = answers;`),
			`is(wrong, "while the user holds it", window.held, "a,c|x,b,y"); await until(() => answers > window.seen, "the answer");
			is(wrong, "after the refusal", keys("#todo li") + "|" + keys("#done li"), "a,b,c|x,y");`,
		}},
		{"many custom elements with lists draw with their rows, and the client parses the rows together", 37, []step{`
			const cards = Array.from({length: 60}, (_, i) => "c" + i).join(); await push({cards, lines: "a,b", price: "1"}); await push({price: "2"});
			parses = 0; await push({price: "3"}); is(wrong, "the labels", all("x-count").map((el) => el.getAttribute("aria-label")).join(), Array(60).fill("3 for 2").join());
			is(wrong, "the rows", all("x-count i").length, 120); if (parses > 20) wrong.push("the parser ran " + parses + " times");`,
		}},
		{"a table that a script sorted stays so while only values change", 0, []step{`
			await push({cards: "a,b,c", head: "1"}); const list = $("ul"); list.append(...[...list.children].reverse()); await sleep(5);
			await push({head: "2"}); is(wrong, "after a text beside it", keys("li"), "c,b,a"); await push({head: "3"}); is(wrong, "after one more", keys("li"), "c,b,a");
			await push({cards: "a,b,c,d"}); is(wrong, "after a new row", keys("li"), "a,b,c,d");`,
		}},
		{"a cell that the user edited in place shows the text of the server after the user left it", 11, []step{
			`await push({cards: "a,b"}); $("#a b").focus();`, typed("9"), `await push({head: "x"}); if (!$("#a b").textContent.includes("9")) wrong.push("the text of the user is gone");
			 $("#a b").blur(); await push({head: "y"}); is(wrong, "the cell", $("#a b").textContent, "12.50");`,
		}},
		{"a row that a script shows elsewhere and puts back", 0, []step{`
			await push({cards: "a,b", head: "x"}); const row = $("[data-key=a]"), list = row.parentNode;
			document.body.append(row); await sleep(5); row.className = "large"; await sleep(5); list.prepend(row); await sleep(5);
			await push({head: "y"}); is(wrong, "the class", row.className, ""); is(wrong, "the row", $("[data-key=a]"), row);`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, c.page)
			for _, s := range c.steps {
				if action, ok := s.(chromedp.Action); ok {
					tab.Run(t, "an action of the user", action)
				} else {
					problems(t, tab, `(async () => { wrong.length = 0; `+s.(string)+` return wrong; })()`)
				}
			}
			tab.NoConsoleErrors(t)
		})
	}
}
