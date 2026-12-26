//go:build browser

package e2e_test

import (
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

// randomEditsScript is a random user, and a list of what he typed and what the server
// accepted. It looks at the page after each step. If a text of the user is gone, one of
// the reasons in the table of the plan must fit. It does not read the record that the
// client keeps.
const randomEditsScript = `
const texts = ["note", "area", "auto", "slow"];
const choices = {day: ["2024-01-01", "2025-02-02"], hour: ["10:00", "11:30"], qty: ["1.50", "7"], done: ["true", ""], color: ["red", "blue"], size: ["S", "M", "L"], tags: ["x", "y"]};
const names = [...texts, ...Object.keys(choices)];
const random = (seed) => (n) => {
	seed = (seed + 0x6d2b79f5) | 0;
	let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
	t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
	return Math.floor((((t ^ (t >>> 14)) >>> 0) / 4294967296) * n);
};
/** What the attributes in a page say, which is what the server sent last. */
const said = (root, name) => {
	const el = root.querySelector('[name="' + name + '"]');
	if (el.type === "checkbox") return el.defaultChecked ? "true" : "";
	if (el.type === "radio") return Array.from(root.querySelectorAll('[name="' + name + '"]')).filter((r) => r.defaultChecked).pop()?.value ?? "";
	if (el.tagName !== "SELECT") return el.type === "number" || el.tagName === "TEXTAREA" ? el.defaultValue : el.getAttribute("value");
	const marked = Array.from(el.options).filter((o) => o.defaultSelected).map((o) => o.value);
	return marked.join() || (el.multiple ? "" : "none");
};
/** A select without a mark shows its first option. */
const shownFor = (value) => (value === "none" ? "S" : value);
const all = (read) => Object.fromEntries(names.map((name) => [name, read(name)]));
const saysNow = () => all((name) => said(document, name));

const run = async (seed, steps) => {
	const pick = random(seed), one = (list) => list[pick(list.length)];
	const log = [], wrong = [], letters = {typed: 0, lost: 0}, permitted = {};
	const edits = {}, messages = [], accepted = {};
	// An app can store only some of the fields in Change(), and it always gives no error.
	const Always = {auto: pick(3) > 0, slow: pick(3) > 0};
	const planned = (p) => plan({...p, Always});
	await planned({});
	let now = 0, answered = 0, page = all(shows), known = saysNow(), plans = "";
	const isAccepted = (name) => name in accepted && accepted[name] === edits[name].value;

	/** Why a text of the user can go away. A sentence for each reason of the table. */
	const reason = (name, cause, before) => {
		const edit = edits[name], {message, reset, connect} = cause;
		const isLater = message && message.at > edit.at && !message.automatic;
		if (reset?.includes(name) && (!message || message.at > edit.at)) return "ctx.ResetField";
		const isKnown = isAccepted(name) || edit.sentBack || edit.value === before[name];
		if (connect) return known[name] !== edit.before && isKnown ? "a third value after a reconnect" : undefined;
		if (isLater && known[name] !== before[name]) return "an action after the edit";
		if (message && name in message.data && message.data[name] === edit.value && message.ok) return "the answer to the save";
		if (isAccepted(name) || edit.sentBack) return "the server had it";
		if (edit.value === before[name] && !cause.others?.has(name)) return "equal to the server before";
	};
	/** Compares the page with the list. */
	const look = (cause = {}, mine) => {
		const before = known, shown = all(shows);
		known = saysNow();
		for (const name of names) {
			const edit = edits[name];
			if (edit && known[name] === edit.value && before[name] !== known[name]) edit.sentBack = true;
			if (edit && cause.reset?.includes(name) && (!cause.message || cause.message.at > edit.at) && shown[name] === shownFor(known[name])) delete edits[name];
			if (shown[name] === page[name] || name === mine) continue;
			if (edit) {
				const why = reason(name, cause, before);
				permitted[why] = (permitted[why] ?? 0) + 1;
				if (!why) {
					letters.lost += Math.max(1, edit.value.length);
					wrong.push(name + " lost " + JSON.stringify(edit.value) + " and shows " + JSON.stringify(shown[name]));
				}
				delete edits[name];
			}
			if (shown[name] !== shownFor(known[name])) wrong.push(name + " shows " + JSON.stringify(shown[name]) + ", and the server said " + JSON.stringify(known[name]));
		}
		page = shown;
	};

	const note = (text) => {
		const {action, data} = JSON.parse(text);
		const sent = {};
		for (const [name, value] of Object.entries(data ?? {})) if (names.includes(name)) sent[name] = value === true ? "true" : value === false ? "" : String(value);
		messages.push({at: ++now, action, data: sent, open: true, automatic: "auto" in sent || "slow" in sent});
		log.push(action + " " + JSON.stringify(sent));
	};
	hold.up = hold.down = true;
	hold.sending = note;

	const type = (name, value) => {
		if (value === shows(name) || field(name).matches(":disabled")) return;
		letters.typed++;
		if (!edits[name]) delete accepted[name];
		edits[name] = {value, at: ++now, first: edits[name]?.first ?? now, before: edits[name]?.before ?? known[name], saw: known[name]};
		log.push("types " + name + " " + JSON.stringify(value));
		edit(name, value);
		look({}, name);
	};
	/** The server gets the oldest message, and its answer waits with the others. */
	const up = async () => {
		if (!hold.ups.length) return;
		await answer();
		log.push("the server gets a message");
	};
	const down = async () => {
		if (!hold.downs.length) return;
		const {meta, tree, reset} = JSON.parse(hold.downs[0].data);
		// A save with a different text is open, so the value from before can be the choice of the user.
		const others = new Set(names.filter((name) => messages.some((m) => m.open && name in m.data && m.data[name] !== edits[name]?.value)));
		const message = meta ? messages.filter((m) => !m.gone)[answered++] : undefined;
		if (message) {
			message.open = false;
			message.ok = meta.success;
		}
		log.push((message ? "answer to " + message.action + (message.ok ? "" : ", refused") : "push") + " " + JSON.stringify(tree) + (reset ? " reset " + reset : ""));
		hold.downs.shift()();
		await sleep(0);
		if (message?.ok) for (const [name, text] of Object.entries(message.data)) {
			const isStored = Always[name] !== false || said(document, name) === text;
			// A save from before the first edit had a different text of the user.
			if (!isStored || edits[name]?.first > message.at) delete accepted[name];
			else accepted[name] = text;
		}
		look({message, reset, others});
	};
	const connect = async () => {
		await sleep(40); // a save without a socket goes over HTTP, to a different copy of the state
		const forget = pick(2) === 0;
		log.push("a new connection" + (forget ? ", and the server lost its state" : ""));
		await planned({Forget: forget});
		for (const m of messages) { m.open = false; m.gone = true; }
		answered = 0;
		await reconnect(true);
		hold.down = true;
		await planned({});
		plans = "";
		look({connect: true});
		// The client writes the attributes of a date after the user left it.
		if (document.activeElement.matches("[type=date], [type=time], [type=number]")) {
			document.activeElement.blur();
			look({connect: true});
		}
		// What stays counts as not sent from now on.
		for (const name in edits) if (shows(name) !== shownFor(known[name])) { delete accepted[name]; Object.assign(edits[name], {sentBack: false, saw: known[name]}); }
	};

	for (let i = 0; i < steps && !wrong.length; i++) {
		const r = pick(100);
		if (r < 36) {
			const name = one(texts), old = shows(name);
			type(name, pick(4) ? old + "abcdefg "[pick(8)] : old.slice(0, -1));
		} else if (r < 46) { const name = one(Object.keys(choices)); type(name, one(choices[name]));
		} else if (r < 55) { $("#go").click(); look();
		} else if (r < 59) { await planned({Load: {[one(texts)]: "L" + i}, Save: plans}); $("#load").click(); look(); while (hold.ups.length) await up();
		} else if (r < 62) { $("#tick").click(); look();
		} else if (r < 70) { const name = one(names); await push({[name]: texts.includes(name) ? "P" + i : one(choices[name])});
		} else if (r < 72) { await planned({Reset: [one(names)], Save: plans}); await push({}); await planned({Save: plans});
		} else if (r < 77) { plans = one(["", "clean", "refuse", "ignore"]); log.push("save: " + plans); await planned({Save: plans});
		} else if (r < 79) { log.push("the user leaves"); document.activeElement.blur(); look();
		} else if (r < 88) await up();
		else if (r < 97) await down();
		else if (r < 98) await connect();
		else { await sleep(35); look(); }
	}
	// The end: each message arrives, and the user leaves the field.
	await planned({});
	for (let quiet = 0; quiet < 2 && !wrong.length; quiet++) {
		document.activeElement.blur();
		look();
		await sleep(40);
		while (hold.ups.length) { await up(); quiet = 0; }
		while (hold.downs.length && !wrong.length) await down();
	}
	const server = new DOMParser().parseFromString(await (await fetch(location)).text(), "text/html");
	for (const name of wrong.length ? [] : names) {
		const want = said(server, name), edit = edits[name];
		is(wrong, "the attribute of " + name, known[name], want);
		if (!edit || (isAccepted(name) && want !== edit.saw)) is(wrong, "at the end, " + name, shows(name), shownFor(want));
	}
	return {wrong: wrong.map((w) => "seed " + seed + ": " + w), log: wrong.length ? log : [], letters, permitted};
};
`

// TestUserEditsRandom counts the letters of a random user, against a server that
// refuses, cleans or does not store what came, and that loses its state. EDIT_SEED is
// the first of its random numbers.
func TestUserEditsRandom(t *testing.T) {
	const more = `
<input name="auto" value="{{.V.auto}}" lvt-on:input="save"><textarea name="slow" lvt-on:input="save" lvt-mod:debounce="30">{{.V.slow}}</textarea>`
	open := openEdits(t, randomEditsScript, editPage{html: allFields + more})
	const runs = 30
	first, _ := strconv.Atoi(os.Getenv("EDIT_SEED"))
	typed, lost, permitted := 0, 0, map[string]int{}
	failed := 0
	for seed := first; seed < first+runs && failed < 5; seed++ {
		tab := open(t, 0)
		var got struct {
			Wrong, Log []string
			Letters    struct{ Typed, Lost int }
			Permitted  map[string]int
		}
		tab.Run(t, "a random user", chromedp.Evaluate(fmt.Sprintf(`run(%d, 120)`, seed), &got, func(p *runtime.EvaluateParams) *runtime.EvaluateParams {
			return p.WithAwaitPromise(true)
		}))
		typed += got.Letters.Typed
		lost += got.Letters.Lost
		for why, n := range got.Permitted {
			permitted[why] += n
		}
		if len(got.Wrong) > 0 {
			failed++
			t.Errorf("%q\n%q", got.Wrong, got.Log)
		}
	}
	t.Logf("the user made %d changes in %d runs, and lost %d letters without a reason. The reasons: %v", typed, runs, lost, permitted)
}
