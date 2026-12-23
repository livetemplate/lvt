---
name: lvt-debug-rendering
description: Find out why a LiveTemplate page is wrong, does not change, or gets large updates, with the log of each update
category: maintenance
version: 2.0.0
keywords: ["lvt", "livetemplate", "lt"]
---

# lvt:debug-rendering

Use this skill when the user says that a page of a LiveTemplate app does not change, shows old or wrong data, or gets large updates. The project has a `.lvtrc` file, or the user says "lvt", "livetemplate" or "lt".

Do not guess from the code of the framework. LiveTemplate writes one record for each update. It compares the page in the browser with the correct page, and names the rule that sent each change.

## 1. Start the app with the log

```bash
LVT_INSPECT=log go run .
```

Use the command that starts the app in this project, with `LVT_INSPECT=log` before it. For example, `LVT_INSPECT=log go run ./cmd/<app>` or `LVT_INSPECT=log lvt serve`. The log goes to stderr.

If `LVT_INSPECT=log` writes nothing, not even a warning at the start, the app uses a version of LiveTemplate without this log. Update `github.com/livetemplate/livetemplate` first.

CAUTION: Do not set `LVT_INSPECT` in production. Each browser then sends its page back after each update, and the updates are slower.

Then do the steps that show the problem in a real browser. If you have no browser tool, write a chromedp test (see `lvt:run-and-test`). A request with `curl` runs no client, so it has no result.

## 2. Read the update

```text
update 2 of counter: increment, 86 bytes
  The page is correct.
  counter.tmpl:1 {{.Count}} in <p>: 3 bytes
    c8 sent: the new value
       because the value changed
  reply and number: 83 bytes
```

- The first line has the name of the template, the action and the size of the message.
- `counter.tmpl:1 {{.Count}} in <p>` is a slot: one action of the template, with its file, its line and its element. In a list, it also has the key of the row.
- `c8` is the name of a rule. A rule is one "if X, do Y" in the code of LiveTemplate.
- `NOT sent` is a rule that did not apply. The log shows it when the change was necessary.

## 3. Find the cause

Find the update of the user's step, and read its second line.

| The log says | Cause | Do this |
|---|---|---|
| No update for this step | The click did not get to the server | See "No update" |
| `The page is correct.`, and all slots are `not sent: equal` | The action changed nothing | See "The action changed nothing" |
| `The page is correct.`, and the user sees wrong data | The data or the template is wrong | See "Correct page, wrong data" |
| `THE PAGE IS WRONG.` with a `NOT sent` line | A bug in LiveTemplate | Report it, see "Report a bug" |
| `THE PAGE IS WRONG.` without a `NOT sent` line | A script of the app changed the page, or a bug in the client | See "The app changed the page" |
| `THE NEW TREE IS WRONG` | A bug in LiveTemplate, before it compares anything | Report it, see "Report a bug" |
| `TOO LARGE.` | More than half of the message did not change | See "Large updates" |
| `The page was not compared.` | The next line has the reason | For "did not answer", update the client of LiveTemplate |

### No update

1. Look at the console of the browser. An error of a script can stop the client.
2. Make sure that the button has a `name`, or that the element has `lvt-on:click`.
3. If a timer or another user must change the page, make sure that `Mount` calls `ctx.Subscribe`, and that the code calls `Publish` for the same topic.

### The action changed nothing

LiveTemplate sends an update also when no method has the name of the action, or when the method returned an error.

1. Make sure that the name of the button is the name of a method. `add_item` calls `AddItem`.
2. Make sure that the method has this form, and that it starts with an uppercase letter:

   ```go
   func (c *Controller) AddItem(state State, ctx *livetemplate.Context) (State, error)
   ```

3. Read the log of the server for the error of the action.
4. Make sure that the method returns the changed state.

### Correct page, wrong data

The browser shows what the template makes from the state. So examine the state.

1. Make sure that the method changes a copy of a slice or a map, because another session can hold the same one.
2. Make sure that `Mount` does not load the old data again.

### The app changed the page

The log names the place, for example `ul > li[data-key="1"] is in the wrong place`.

1. Search the scripts of the app for code that changes this element.
2. If the script owns the element, such as a chart or an editor, put `lvt-ignore` on it. LiveTemplate then leaves it alone.
3. If the script sets only a class or an attribute, use `lvt-el:` instead of a script, or put `lvt-ignore-attrs` on the element.
4. If no script changes the element, it is a bug in the client. Report it.

### Large updates

The page is correct, and more than half of the message did not change. Read the rule below the largest slot:

- `j1`: one value of a row changed, and the server sent all values of that row. This is how LiveTemplate operates today. You do not have to do anything.
- A rule that sends the full list: read its reason. The usual reason is two rows with the same key. Give each row a key from its data: `<li data-key="{{.ID}}">`. Do not use the number of the row, because it changes when a row goes.

## Report a bug

Write the record as JSON, which has the paths, the rules and the sizes. The log has the keys of rows and the actions of the template, but no other value of the app. Show it to the user before you send it.

```bash
LVT_INSPECT=json go run . 2> updates.jsonl
```

Put the line of the wrong update and the template into an issue at `github.com/livetemplate/livetemplate`.

## Look at an update on a page

With `WithInspect`, the app also serves a page that shows each step of an update, with the page before, the page after and the correct page:

```go
rec := inspect.NewRecorder(inspect.Info{}, nil)
tmpl := livetemplate.Must(livetemplate.New("app", livetemplate.WithInspect(rec)))
go func() { log.Fatal(http.ListenAndServe("127.0.0.1:8091", rec)) }()
```

Open `http://localhost:8091/`. Remove this code before you deploy the app.

## Keep the bug away

Write a test that does the same steps in a browser, and reads the records:

```go
for _, r := range rec.Records() {
	if r.Verdict.Value != nil && *r.Verdict.Value == inspect.VerdictWrong {
		t.Errorf("update %d: %+v", r.ID, r.Differences)
	}
}
```
