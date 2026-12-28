//go:build browser

package e2e_test

import (
	"testing"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// allFields has a field of each type.
const allFields = `<form id="f" name="save" lvt-form:preserve class="{{.V.class}}">
<input name="note" class="{{.V.class}}" value="{{.V.note}}">
<textarea name="area" class="{{.V.class}}">{{.V.area}}</textarea>
<input type="date" name="day" class="{{.V.class}}" value="{{.V.day}}">
<input type="time" name="hour" class="{{.V.class}}" value="{{.V.hour}}">
<input type="number" name="qty" step="any" class="{{.V.class}}" value="{{.V.qty}}">
<input type="checkbox" name="done" class="{{.V.class}}" {{if .Is "done" "true"}}checked{{end}}>
<input type="radio" name="color" value="red" class="{{.V.class}}" {{if .Is "color" "red"}}checked{{end}}><input type="radio" name="color" value="blue" {{if .Is "color" "blue"}}checked{{end}}>
<select name="size" class="{{.V.class}}"><option {{if .Is "size" "S"}}selected{{end}}>S</option><option {{if .Is "size" "M"}}selected{{end}}>M</option><option {{if .Is "size" "L"}}selected{{end}}>L</option></select>
<select name="tags" multiple class="{{.V.class}}"><option {{if .Has "tags" "x"}}selected{{end}}>x</option><option {{if .Has "tags" "y"}}selected{{end}}>y</option></select>
<button id="go">Save</button></form>
<button id="load" name="load">Load</button><button id="tick" name="tick">+</button>`

// tableScript has the choice of the user (mine) and the value of a different person
// (theirs) for each field. A checkbox has only two values, so a value that is not the
// one of the user is the one from before the edit. pushTheirs changes it two times.
const tableScript = `
const fields = {
	note: {first: "", mine: "my text", theirs: "Z"}, area: {first: "", mine: "my\ntext", theirs: "Z"},
	day: {first: "", mine: "2024-01-01", theirs: "2025-02-02"}, hour: {first: "", mine: "10:00", theirs: "11:30"},
	qty: {first: "", mine: "1.50", theirs: "7"}, done: {first: "", mine: "true", theirs: ""},
	color: {first: "", mine: "red", theirs: "blue"}, size: {first: "S", mine: "M", theirs: "L"}, tags: {first: "", mine: "x", theirs: "y"},
};
const values = (which) => Object.fromEntries(Object.entries(fields).map(([name, f]) => [name, f[which]]));
const editAll = (which = "mine") => { for (const name in fields) edit(name, fields[name][which]); };
const pushTheirs = async () => { await push(values("mine")); await push(values("theirs")); };
const wrong = [];
const shown = (when, which, not = []) => { for (const name in fields) if (!not.includes(name)) is(wrong, when + ": " + name, shows(name), fields[name][which]); };
const sentBack = (when, which) => { const v = fields.note[which]; is(wrong, when + ": the attribute", field("note").defaultValue, v); };
`

// TestUserEditsTable has a case for each row of the table that decides about a field:
// the Contract in docs/plans/update-flow/details/m4b.md of core. Each case looks at
// each type of field.
func TestUserEditsTable(t *testing.T) {
	open := openEdits(t, tableScript, editPage{html: allFields})
	for _, c := range []struct{ name, script string }{
		{"row 1: a new connection has the value from before the edit", `
			editAll(); await reconnect(); shown("not sent", "mine");
			await press("go"); await plan({Forget: true}); await reconnect(); shown("the server lost its state", "mine");
			await plan({}); await push({class: "b"}); shown("after the next push", "mine");`},
		{"row 1: a new connection has a different value", `
			editAll(); await plan({Mount: values("theirs")}); await reconnect(); shown("not sent", "mine");
			hold.up = true; $("#go").click(); await reconnect(); shown("a lost save", "mine");
			await press("go"); await plan({Mount: values("theirs")}); await reconnect(); shown("after an accepted save", "theirs", ["done"]); // for a tick, this is the value from before`},
		{"row 3: the save ends, and a value of the server waits", `
			await plan({Save: "ignore"}); editAll(); hold.up = true; $("#go").click();
			await pushTheirs(); shown("while the save is open", "mine");
			await free(); shown("after the answer", "theirs");`},
		{"row 4: the server did not change the value", `
			editAll(); await push({class: "b"}); shown("a push", "mine");
			is(wrong, "the class", field("note").className, "b");
			await press("tick"); shown("an answer to a different action", "mine");`},
		{"row 5: the user made no edit", `
			await push(values("mine")); shown("a push", "mine");
			await push(values("theirs")); shown("a second push", "theirs");`},
		{"row 6: the answer to the action that sent the edit", `
			await plan({Save: "clean"}); edit("note", " my text "); edit("area", "my\ntext "); await press("go");
			is(wrong, "note", shows("note"), "MY TEXT"); is(wrong, "area", shows("area"), "MY\nTEXT");`},
		{"row 6: the user started the action after the edit", `
			await plan({Load: values("theirs")}); editAll(); await press("load"); shown("the button loads a template", "theirs", ["done"]);`},
		{"row 7: the edit is not sent", `
			editAll(); await push(values("theirs")); shown("a push", "mine");
			document.activeElement.blur(); shown("the user left", "mine");
			sentBack("the page knows the value of the server", "theirs");
			await press("go"); shown("the save", "mine");`},
		{"row 7: its save is open, and then refused", `
			editAll(); await plan({Save: "refuse"}); hold.up = true; $("#go").click();
			await pushTheirs(); shown("open", "mine"); await free(); shown("refused", "mine");`},
		{"row 7: its save is lost", `
			editAll(); hold.up = true; $("#go").click(); await reconnect(); await push(values("theirs")); shown("lost", "mine");`},
		{"row 8: the server accepted the text", `
			editAll(); await press("go"); shown("the save", "mine"); await push(values("theirs")); shown("a push", "theirs");`},
		{"an edit after the submit stays", `
			editAll(); hold.up = true; $("#go").click(); editAll("theirs"); await free(); shown("the answer", "theirs");`},
		{"ctx.ResetField", `
			const Reset = Object.keys(fields);
			editAll(); await plan({Reset}); await press("load"); shown("a button outside the form", "first");
			await plan({}); editAll(); await plan({Reset}); await push({}); shown("a push", "first");
			editAll(); hold.up = true; $("#load").click(); editAll("theirs"); edit("done", "true"); edit("done", ""); edit("done", "true");
			await free(); shown("an edit after the click", "theirs", ["done"]); is(wrong, "the tick after the click", shows("done"), "true");`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, 0)
			problems(t, tab, `(async () => {`+c.script+`
			return wrong; })()`)
			tab.NoConsoleErrors(t)
		})
	}
}

// TestUserEditsOfABox: a click on a box with lvt-on:click is an action, and the server
// has the last word about it.
func TestUserEditsOfABox(t *testing.T) {
	const page = `<input type="checkbox" name="done" lvt-on:click="box" {{if .Is "done" "true"}}checked{{end}}>
<input type="radio" name="color" value="red" lvt-on:click="box" data-color="red" {{if .Is "color" "red"}}checked{{end}}>
<input type="radio" name="color" value="blue" lvt-on:click="box" data-color="blue" {{if .Is "color" "blue"}}checked{{end}}>
<select name="size" lvt-on:change="save"><option>S</option><option>M</option></select>`
	open := openEdits(t, "const wrong = [];", editPage{html: page})
	for _, c := range []struct{ name, script string }{
		{"row 2: the server refuses the click", `
			await plan({Save: "refuse"});
			await message(() => edit("done", "true")); is(wrong, "done", shows("done"), "");
			await message(() => edit("color", "red")); is(wrong, "color", shows("color"), "");`},
		{"row 2: the server does not store the click", `
			await plan({Save: "ignore"}); await message(() => edit("done", "true")); is(wrong, "done", shows("done"), "");`},
		{"the server stores the click", `
			await message(() => edit("done", "true")); is(wrong, "done", shows("done"), "true");
			await message(() => edit("color", "red")); await message(() => edit("color", "blue")); is(wrong, "color", shows("color"), "blue");`},
		{"two clicks before the first answer", `
			hold.up = true; edit("done", "true"); edit("done", ""); await answer(); is(wrong, "done after one answer", shows("done"), "");
			await free(); is(wrong, "done", shows("done"), "");`},
		{"a select with lvt-on:change in an app that does not write selected", `
			await message(() => edit("size", "M")); await push({class: "b"}); is(wrong, "size", shows("size"), "M");`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, 0)
			problems(t, tab, `(async () => {`+c.script+` return wrong; })()`)
			tab.NoConsoleErrors(t)
		})
	}
}

// TestOpenState: the open state of a <details>, a dialog and a popover.
func TestOpenState(t *testing.T) {
	const page = `<details id="d" {{if .Is "d" "true"}}open{{end}}><summary>s</summary><p class="n">{{.N}}</p><button id="in" name="tick">in</button><button id="same" name="load">same</button><button id="later" name="post" data-x="3">later</button><a id="link" href="?other=1">link</a></details>
<dialog id="g" {{if .Is "g" "true"}}open{{end}}><p class="n">{{.N}}</p></dialog>
<div id="p" popover><p class="n">{{.N}}</p></div>
<i>{{.V.x}}</i><button id="tick" name="tick">+</button><button id="load" name="load">reset</button>`
	open := openEdits(t, `const wrong = [], isOpen = (id) => $("#" + id).matches(id === "p" ? ":popover-open" : "[open]");
const isNew = () => document.querySelectorAll(".n").forEach((p) => is(wrong, "the text in #" + p.parentElement.id, p.textContent, "1"));`, editPage{html: page})
	for _, c := range []struct{ name, script string }{
		{"what the user opened stays open, with new content", `
			$("summary").click(); $("#g").showModal(); $("#p").showPopover();
			await message(() => liveTemplateClient.send({action: "tick"})); isNew();
			for (const id of ["d", "g", "p"]) is(wrong, id, isOpen(id), true);
			is(wrong, "the dialog is modal", $("#g").matches(":modal"), true);`},
		{"a menu closes after a choice, and not after a push", `
			$("summary").click(); await push({x: "1"}); is(wrong, "after a push", isOpen("d"), true);
			await press("same"); is(wrong, "after a button that changes nothing", isOpen("d"), true);
			await plan({Save: "ignore"}); await press("in"); is(wrong, "after a button in it", isOpen("d"), false);
			$("summary").click(); await plan({Mount: {x: "2"}}); await press("link"); is(wrong, "after a link in it", isOpen("d"), false);`},
		{"a menu closes if the change comes after the answer, but not after a press on something else", `
			$("summary").click(); await press("later"); is(wrong, "after the answer", isOpen("d"), true);
			await message(() => post("/release")); is(wrong, "after the change", isOpen("d"), false); is(wrong, "the change", $("i").textContent, "3");
			$("summary").click(); await press("later"); event($("i"), "pointerdown"); await message(() => post("/release")); await push({x: "4"}); is(wrong, "after a press", isOpen("d"), true);`},
		{"what the user closed stays closed", `
			await push({d: true, g: true}); is(wrong, "d", isOpen("d"), true); is(wrong, "g", isOpen("g"), true);
			$("summary").click(); $("#g").close(); await press("tick"); isNew();
			is(wrong, "d", isOpen("d"), false); is(wrong, "g", isOpen("g"), false);`},
		{"the server wins when it changes the state", `
			await push({d: true, g: true}); $("summary").click(); $("#g").close(); $("#g").showModal();
			await push({d: "", g: ""}); is(wrong, "d", isOpen("d"), false); is(wrong, "g", isOpen("g"), false);
			is(wrong, "the element that a click finds", document.elementFromPoint(20, 15).localName, "summary");
			await push({d: true, g: true}); is(wrong, "d", isOpen("d"), true); is(wrong, "g", isOpen("g"), true);`},
		{"ctx.ResetField with the id", `
			$("summary").click(); $("#g").showModal(); $("#p").showPopover();
			await plan({Reset: ["d", "g", "p", "nothing"]}); await message(() => $("#load").click());
			for (const id of ["d", "g", "p"]) is(wrong, id, isOpen(id), false);
			await plan({}); await push({g: true}); $("#g").close(); await plan({Reset: ["g"]}); await press("load"); is(wrong, "g again", isOpen("g"), true);`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, 0)
			problems(t, tab, `(async () => {`+c.script+` return wrong; })()`)
			tab.NoConsoleErrors(t)
		})
	}
}

// TestUserEditsWithKeys: the user types with the keyboard. A script cannot type a part
// of a date, or compose a character.
func TestUserEditsWithKeys(t *testing.T) {
	const list = `<ol id="list"><li>{{.V.list}}</li></ol>`
	pages := []editPage{
		{html: `<form name="save" lvt-form:preserve><input name="note" class="{{.V.class}}" value="{{.V.note}}">
<input type="date" name="day" min="{{.V.min}}" class="{{.V.class}}" value="{{.V.day}}">
<input type="time" name="hour" min="{{.V.min}}" class="{{.V.class}}" value="{{.V.hour}}">
<input type="number" step="any" name="qty" min="{{.V.min}}" class="{{.V.class}}" value="{{.V.qty}}"><button id="go">Save</button></form>`},
		{html: `<input name="note" value="{{.V.note}}" lvt-on:input="save"><input name="area" value="{{.V.area}}">
<input name="size" value="{{.V.size}}" lvt-on:keydown="tick" lvt-key="Enter">
<button id="late" lvt-on:click="late">late</button><button id="again" lvt-on:click="again">again</button><button id="tick" lvt-on:click="tick">+</button>`},
		{html: `<form name="send"><input name="note" value="{{.V.note}}"><button id="go">Send</button></form>` + list, change: true},
		{html: `<form name="save" data-key="{{.V.record}}" lvt-form:preserve><input name="note" value="{{.V.note}}"></form>`},
		{html: `<form name="save" lvt-form:preserve><fieldset><input name="note" value="{{.V.note}}" lvt-on:input="save"><button id="go">Save</button></fieldset></form><button id="tick" lvt-on:click="tick">+</button>`},
		{html: `<textarea name="area" rows="3" class="{{.V.class}}">{{.V.area}}</textarea><button id="b" title="{{.V.title}}" lvt-el:setAttr:on:click="title:mine">b</button>`},
		{html: `<form name="save"><input name="note" value="{{.V.note}}" {{if .Is "locked" "true"}}disabled{{end}}><button id="go" lvt-form:disable-with="Saving">Save</button></form>`},
		{html: `<form name="save"><fieldset><input type="date" name="day" value="{{.V.day}}"><button id="go">Save</button></fieldset></form>`},
		{html: `<form name="send"><input name="note" value="{{.V.note}}" class="{{.V.class}}"><input name="area" value="{{.V.area}}"><button id="go">Send</button></form>`, change: true},
		{html: `<form name="save" lvt-form:preserve><input name="note" value="{{.V.note}}"><input name="area" value="{{.V.area}}"></form><button id="load" name="load">load</button>`, change: true},
		{html: `<form name="save" lvt-form:preserve><input name="note" value="{{.V.note}}"><textarea name="area">{{.V.area}}</textarea><input type="number" name="qty" value="{{.V.qty}}">
<input name="tag"><button id="go">Save</button><button id="add" name="addTag">Add a tag</button></form>`},
	}
	open := openEdits(t, "const wrong = [];", pages...)
	keys := func(text string) chromedp.Action { return chromedp.KeyEvent(text) }
	compose := func(text string) chromedp.Action {
		n := int64(len([]rune(text)))
		return input.ImeSetComposition(text, n, n)
	}
	type step = any // a string is a script, and everything else is an action
	for _, c := range []struct {
		name  string
		page  int
		steps []step
	}{
		{"a part of a date, a time and a number", 0, []step{
			`field("day").focus();`, keys("01"), `is(wrong, "badInput", field("day").validity.badInput, true); await push({day: "2025-02-02", min: "2020-01-01", class: "b"});
			 is(wrong, "the class", field("day").className, "b"); is(wrong, "badInput after the push", field("day").validity.badInput, true);`,
			keys("022024"), `is(wrong, "day", shows("day"), "2024-01-02"); is(wrong, "min while the user types", field("day").min, "");
			 field("hour").focus(); is(wrong, "min after the user left", field("day").min, "2020-01-01"); is(wrong, "day after the user left", shows("day"), "2024-01-02");
			 await push({min: "", class: "c"});`, keys("10"), `await push({hour: "03:04", class: "d"});`, keys("30a"), `is(wrong, "hour", shows("hour"), "10:30"); field("qty").focus();`,
			keys("1e"), `is(wrong, "badInput", field("qty").validity.badInput, true); await push({qty: "7", class: "e"});`, keys("3"), `is(wrong, "qty", shows("qty"), "1e3");`,
		}},
		{"a number with a point, and a push after each key", 0, []step{
			`field("qty").focus();`, keys("1"), `await push({class: "b"});`, keys("."), `await push({class: "c"});`, keys("0"), `await push({class: "d"});`, keys("5"),
			`is(wrong, "qty", shows("qty"), "1.05");`,
		}},
		{"the user leaves a part of a date, and the field shows the server", 0, []step{
			`field("day").focus();`, keys("01"), `await push({day: "2025-02-02"}); field("note").focus(); is(wrong, "day", shows("day"), "2025-02-02");`,
		}},
		{"a composition, and a push", 0, []step{
			`field("note").focus();`, compose("に"), `await push({note: "theirs"}); is(wrong, "during it", shows("note"), "に");`, compose("にほ"),
			`await push({note: "theirs 2"}); is(wrong, "still during it", shows("note"), "にほ");`, input.InsertText("日本"),
			`is(wrong, "after it", shows("note"), "日本"); await push({class: "b"}); is(wrong, "after the next push", shows("note"), "日本");`,
		}},
		{"a word that is composed in three steps, with an answer in the middle", 1, []step{
			`hold.up = true; field("note").focus();`, compose("H"), compose("He"), `while (hold.ups.length) await answer(); is(wrong, "after an answer", shows("note"), "He");`,
			compose("Hello"), input.InsertText("Hello"), `await sleep(350); await free(); is(wrong, "note", shows("note"), "Hello");`,
		}},
		{"the caret stays with its word when the answer changes the text", 0, []step{
			`await plan({Save: "clean"}); field("note").focus();`, keys("  my text"), `field("note").setSelectionRange(4, 7, "backward");`,
			`await message(() => field("note").form.requestSubmit()); const el = field("note");
			 is(wrong, "note", el.value, "MY TEXT"); is(wrong, "the selection", [el.selectionStart, el.selectionEnd, el.selectionDirection].join(), "2,5,backward");
			 is(wrong, "the focus", document.activeElement === el, true);`,
		}},
		{"a deleted letter does not come back", 1, []step{
			`hold.up = true; field("note").focus();`, keys("ab"), `await until(() => hold.ups.length, "save");`, keys(kb.Backspace),
			`await sleep(350); await free(); is(wrong, "note", shows("note"), "a"); field("area").focus(); is(wrong, "note after the user left", shows("note"), "a");`,
		}},
		{"the save of one field brings a change for a different one", 1, []step{
			`field("area").focus();`, keys("mine"), `hold.up = true; field("note").focus();`, keys("x"), `await until(() => hold.ups.length, "save"); await push({area: "theirs"});
			 await free(); is(wrong, "area", shows("area"), "mine"); is(wrong, "note", shows("note"), "x");`,
		}},
		{"an Enter key whose action has no text", 1, []step{
			`field("size").focus();`, keys("mine"), `hold.got0 = hold.got;`, keys(kb.Enter), `await until(() => hold.got > hold.got0, "answer"); await push({size: "Z"});
			 is(wrong, "size", shows("size"), "mine"); is(wrong, "its attribute", field("size").defaultValue, "Z");`,
		}},
		{"an Async result comes while text is not sent", 1, []step{
			`await press("late"); hold.up = true; field("note").focus();`, keys("mine"), `await message(() => fetch("/release")); is(wrong, "note", shows("note"), "mine");`,
		}},
		{"a goroutine pushes after its action", 1, []step{
			`await press("again"); hold.up = true; field("note").focus();`, keys("mine"), `await message(() => fetch("/release")); is(wrong, "note", shows("note"), "mine");`,
		}},
		{"a chat with Change(): Enter comes at once, and the answers are slow", 2, []step{
			`hold.up = true; field("note").focus();`, keys("hello" + kb.Enter), `await sleep(400); while (hold.ups.length) await answer();
			 is(wrong, "note", shows("note"), ""); is(wrong, "the list", $("li").textContent, "hello;");`,
			keys("next"), `await sleep(400); await free(); is(wrong, "the next text", shows("note"), "next");`,
		}},
		{"a form of a different record", 3, []step{
			`field("note").focus();`, keys("mine"), `await push({record: "2", note: ""}); is(wrong, "note", shows("note"), "");`,
		}},
		{"a form that locks its fieldset does not write what waits", 4, []step{
			`await plan({Save: "clean"}); field("note").focus();`, keys(" a"), `await until(() => field("note").defaultValue === "A", "answer"); is(wrong, "after the save", shows("note"), " a");
			 await plan({Save: "refuse"}); hold.up = true; $("#go").click(); is(wrong, "the fieldset is locked", $("fieldset").disabled, true); is(wrong, "while it is locked", shows("note"), " a");
			 await free(); is(wrong, "after the refusal", shows("note"), " a"); is(wrong, "the focus", document.activeElement?.name, "note");
			 $("#tick").focus(); is(wrong, "after the user left", shows("note"), "A");`,
		}},
		{"the scroll position stays, and the server can change an attribute of lvt-el:setAttr", 5, []step{
			`const el = field("area"), lines = (n) => Array(50).fill(n).join("\n"); await push({area: lines("a"), title: "one"});
			 el.focus(); el.scrollTop = 300; const at = el.scrollTop; await push({class: "b"}); is(wrong, "after a class", el.scrollTop, at);
			 await push({area: lines("b")}); is(wrong, "after a new text", el.scrollTop, at); is(wrong, "the text", el.value, lines("b"));
			 $("#b").click(); await push({class: "c"}); is(wrong, "the title of the page", $("#b").title, "mine");
			 await push({title: "two"}); is(wrong, "the title of the server", $("#b").title, "two");`,
		}},
		{"the server locks the field of the user", 6, []step{
			`field("note").focus();`, keys("mi"), `await push({locked: true}); is(wrong, "the lock waits", field("note").disabled, false);`, keys("ne"),
			`is(wrong, "note", shows("note"), "mine"); $("#go").focus(); await push({class: "b"}); is(wrong, "the lock after the user left", field("note").disabled, true);`,
		}},
		{"a button that is locked while its action runs", 6, []step{
			`hold.up = true; field("note").focus();`, keys("mine" + kb.Tab + " "), `is(wrong, "the button is locked", $("#go").disabled, true); await sleep(50);
			 is(wrong, "the focus while it is locked", document.activeElement.tagName, "BODY"); await free(); is(wrong, "the focus after it", document.activeElement.name, "note");`,
			keys(kb.Tab), `await push({class: "b"}); is(wrong, "the focus after a push", document.activeElement.id, "go");`,
		}},
		{"a date and Enter", 7, []step{
			`field("day").focus();`, keys("01022024"), `hold.up = true;`, keys(kb.Enter),
			`await until(() => hold.ups.length, "submit"); await free(); is(wrong, "day", shows("day"), "2024-01-02"); is(wrong, "the focus", document.activeElement?.name, "day");`,
		}},
		{"a composed text that is sent before the composition ends", 8, []step{
			`hold.up = true; field("note").focus();`, compose("日本"), `$("#go").click(); await sleep(400); await free(); is(wrong, "note", shows("note"), "");`,
		}},
		{"Change() does not store a field, and gives no error", 8, []step{
			`await plan({Always: {area: false}}); field("area").focus();`, keys("mine"), `await until(() => hold.got > 1, "answer"); await sleep(350);
			 field("note").focus(); is(wrong, "after the user left", shows("area"), "mine"); await push({class: "b"}); is(wrong, "after a push", shows("area"), "mine");
			 await push({area: "theirs"}); is(wrong, "after a different person changed it", shows("area"), "theirs");`,
		}},
		{"Change() stores only numbers: the text before does not come back", 9, []step{
			`await plan({Save: "numbers"}); hold.up = true; field("area").focus();`, keys("12"), `await until(() => hold.ups.length, "save");`, keys(",50"),
			`await answer(); is(wrong, "the server", field("area").defaultValue, "12"); await until(() => hold.ups.length, "second save"); await free();
			 is(wrong, "in the field", shows("area"), "12,50"); field("note").focus(); is(wrong, "after the user left", shows("area"), "12,50");`,
		}},
		{"Change() keeps the text only in the state, and a push loads the record again", 9, []step{
			`await push({area: "a"}); field("area").focus(); field("area").setSelectionRange(1, 1);`, keys(" my"), `await until(() => field("area").defaultValue === "a my", "answer");`,
			`await reload({area: "a"}); is(wrong, "in the field", shows("area"), "a my");`, keys(" draft"), `await until(() => field("area").defaultValue === "a my draft", "second answer");
			 await reload({area: "a"}); is(wrong, "after more text", shows("area"), "a my draft"); field("note").focus(); is(wrong, "after the user left", shows("area"), "a my draft");`,
		}},
		{"the same with a button for something else", 9, []step{
			`await push({area: "a"}); field("area").focus(); field("area").select();`, keys("mine"), `await until(() => field("area").defaultValue === "mine", "answer");
			 await plan({Load: {area: "a"}}); await press("load"); is(wrong, "area", shows("area"), "mine");`,
		}},
		{"Change() stores the text, something else changes, and then the user takes it back", 9, []step{
			`await push({area: "1"}); field("area").focus(); field("area").select();`, keys("2"), `await until(() => field("area").defaultValue === "2", "answer");
			 field("note").focus(); await push({note: "x"}); await plan({Load: {area: "1"}}); await press("load"); is(wrong, "area", shows("area"), "1");`,
		}},
		{"the user goes back to a text from before, for example with a button", 9, []step{
			`field("area").focus();`, keys("a"), `await until(() => field("area").defaultValue === "a", "answer");`, keys("b"), `await until(() => field("area").defaultValue === "ab", "second answer");
			 await plan({Load: {area: "a"}}); await press("load"); is(wrong, "area", shows("area"), "a");`,
		}},
		{"a second button of the form, whose action does not read the text", 10, []step{
			`field("note").focus();`, keys("mine"), `field("tag").focus();`, keys("x"), `await press("add"); field("note").focus(); await push({note: "theirs"}); is(wrong, "note", shows("note"), "mine");
			 await press("go"); await push({note: "theirs 2"}); is(wrong, "after Save", shows("note"), "theirs 2");`,
		}},
		{"a number changes while all of it is marked", 10, []step{
			`await push({qty: "10"}); field("qty").focus(); field("qty").select(); await push({qty: "12"});`, keys("5"), `is(wrong, "qty", shows("qty"), "5");`,
		}},
		{"a number changes, and the user types nothing", 10, []step{
			`await push({qty: "10"}); field("qty").focus(); await push({qty: "12"}); field("note").focus(); is(wrong, "qty", shows("qty"), "12");`,
		}},
		{"a text changes before the user types", 10, []step{
			`await push({note: "one two", area: "one two"}); field("note").focus(); field("note").setSelectionRange(7, 7); await push({note: "one two three", area: "one two three"});`, keys("XY"),
			`is(wrong, "note", shows("note"), "one twoXY three"); field("area").focus(); field("area").select(); await push({area: "four five"});`, keys("6"), `is(wrong, "area", shows("area"), "6");`,
		}},
		{"the socket closes before the answer to a save", 8, []step{
			`hold.up = true; field("area").focus();`, keys("mine"), `await until(() => hold.ups.length, "save"); await reconnect(); await until(() => field("area").defaultValue === "mine", "second save");
			 is(wrong, "area", shows("area"), "mine");`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, c.page)
			for _, s := range c.steps {
				if action, ok := s.(chromedp.Action); ok {
					tab.Run(t, "keys", action)
				} else {
					problems(t, tab, `(async () => { wrong.length = 0; `+s.(string)+` return wrong; })()`)
				}
			}
			tab.NoConsoleErrors(t)
		})
	}
}

// TestUserEditsWithLateAnswers: a form is locked until its own answer comes or cannot
// come any more, and it keeps the text of the user.
func TestUserEditsWithLateAnswers(t *testing.T) {
	const page = `<form name="save" lvt-form:preserve><fieldset><input name="note" value="{{.V.note}}"><button id="go">Save</button></fieldset></form>
<input name="area" value="{{.V.area}}" lvt-on:input="save"><input name="slow" value="{{.V.slow}}"><button id="tick" lvt-on:click="tick">+</button>`
	open := openEdits(t, `const wrong = [];
const locked = (when, want) => { is(wrong, when + ": the form is locked", $("fieldset").disabled, want); is(wrong, when + ": note", shows("note"), "mine"); };
const late = [], realFetch = window.fetch;
window.fetch = async (path, ...more) => {
	const response = await realFetch(path, ...more);
	if (hold.fetch && path !== "/plan") await new Promise((go) => late.push(go));
	return response;
};`, editPage{html: page}, editPage{html: page, noSocket: true})
	for _, c := range []struct {
		name   string
		page   int
		script string
	}{
		{"the answer to a different action comes first", 0, `
			hold.down = true; edit("note", "mine"); await press("tick"); await press("go"); locked("no answer", true);
			await down(); locked("the other answer", true); await down(); locked("its own answer", false);`},
		{"the answer waits for the full page, and the socket closes", 0, `
			hold.down = true; edit("note", "mine"); await press("go");
			hold.up = true; const answer = JSON.parse(hold.downs.shift().data); answer.tree = {0: [["u", "nothing", {0: "x"}]]};
			hold.socket.dispatchEvent(Object.assign(new MessageEvent("message", {data: JSON.stringify(answer)}), {passes: true}));
			await until(() => hold.ups.length, "question for the full page"); locked("the answer does not fit", true);
			await reconnect(); locked("a new connection", false);`},
		{"the socket closes, and the next one does not open", 0, `
			hold.up = true; edit("note", "mine"); $("#go").click(); locked("no answer", true);
			hold.broken = true; hold.socket.close(); await until(() => !$("fieldset").disabled, "open form"); locked("the socket closed", false);
			liveTemplateClient.performVisibilityReconnect(); $("#go").click();
			await until(() => !$("fieldset").disabled, "open form"); locked("after the connect failed", false);`},
		{"two answers over HTTP come in the wrong sequence", 1, `
			await plan({Save: "clean"}); hold.fetch = true; edit("slow", "not sent");
			edit("area", " ab"); await until(() => late.length === 1, "save"); edit("area", " abc"); await until(() => late.length === 2, "second save");
			late[1](); await until(() => field("area").defaultValue === "ABC", "answer"); is(wrong, "area with the focus", shows("area"), " abc");
			late[0](); await sleep(50); is(wrong, "after the older answer", shows("area"), " abc"); field("note").focus();
			hold.fetch = false; const text = await (await fetch(location)).text(), page = new DOMParser().parseFromString(text, "text/html");
			is(wrong, "area", shows("area"), page.querySelector("[name=area]").value); is(wrong, "slow", shows("slow"), "not sent");`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tab := open(t, c.page)
			problems(t, tab, `(async () => {`+c.script+` return wrong; })()`)
		})
	}
}
