//go:build browser

package e2e_test

import (
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/livetemplate/livetemplate"

	e2etest "github.com/livetemplate/lvt/testing"
)

type replyState struct{ Count int32 }

// replyController waits in SaveA and SaveB until the test lets them go.
type replyController struct {
	count atomic.Int32
	a, b  chan struct{}
}

func (c *replyController) Mount(s replyState, _ *livetemplate.Context) (replyState, error) {
	s.Count = c.count.Load()
	return s, nil
}

func (c *replyController) save(s replyState, ctx *livetemplate.Context, wait chan struct{}) (replyState, error) {
	s.Count = c.count.Load()
	<-wait
	if ctx.GetString("text") == "bad" {
		return s, livetemplate.NewFieldError("text", errors.New("a bad text"))
	}
	return s, nil
}

func (c *replyController) SaveA(s replyState, ctx *livetemplate.Context) (replyState, error) {
	return c.save(s, ctx, c.a)
}

func (c *replyController) SaveB(s replyState, ctx *livetemplate.Context) (replyState, error) {
	return c.save(s, ctx, c.b)
}

func (c *replyController) Add(s replyState, _ *livetemplate.Context) (replyState, error) {
	s.Count = c.count.Add(1)
	return s, nil
}

func openReplyPage(t *testing.T, opts ...livetemplate.Option) (*e2etest.Tab, *replyController) {
	t.Helper()
	c := &replyController{a: make(chan struct{}), b: make(chan struct{})}
	handler := livetemplate.Must(livetemplate.New("action-reply-e2e", append(opts,
		livetemplate.WithParseText(`<!DOCTYPE html>
<html>
<head>
	<title>Replies</title>
	<script>
		window.sockets = [];
		window.WebSocket = class extends WebSocket { constructor(...a) { super(...a); sockets.push(this); } };
	</script>
</head>
<body>
	<form id="a" method="post"><input name="text"> <button name="saveA">Save A</button>
		{{if .lvt.HasError "text"}}<small>{{.lvt.Error "text"}}</small>{{end}}</form>
	<form id="b" method="post"><input name="text"> <button name="saveB">Save B</button></form>
	<button name="add">Add</button> <p id="count">{{.Count}}</p>
	<script src="/client.js"></script>
</body>
</html>`))...)).Handle(c, livetemplate.AsState(&replyState{}))
	tab, _ := openCoreApp(t, handler)
	return tab, c
}

func submitText(t *testing.T, tab *e2etest.Tab, form, text string) {
	t.Helper()
	tab.Type(t, form+" [name=text]", text)
	tab.Click(t, form+" button")
	waitLocked(t, tab, form)
}

func waitLocked(t *testing.T, tab *e2etest.Tab, form string) {
	t.Helper()
	tab.WaitFor(t, fmt.Sprintf(`document.querySelector(%q).ariaBusy === "true"`, form))
}

// waitOpen waits until the form is open and its field has the text.
func waitOpen(t *testing.T, tab *e2etest.Tab, form, text string) {
	t.Helper()
	tab.WaitFor(t, fmt.Sprintf(`(form => form.ariaBusy !== "true" && !form.elements.text.matches(":disabled") &&
		form.elements.text.value === %q)(document.querySelector(%q))`, text, form))
}

// TestFormWaitsForItsOwnReply: two forms wait at the same time. Each one opens, and
// is empty after a success, only at its own reply.
func TestFormWaitsForItsOwnReply(t *testing.T) {
	tab, c := openReplyPage(t)
	tab.WaitConnected(t)
	submitText(t, tab, "#a", "one")
	submitText(t, tab, "#b", "two")
	close(c.a)
	waitOpen(t, tab, "#a", "")
	waitLocked(t, tab, "#b")
	tab.WaitValue(t, `document.querySelector("#b").elements.text.value`, "two")
	close(c.b)
	waitOpen(t, tab, "#b", "")
	tab.NoConsoleErrors(t)
}

// TestFormOpensWhenTheConnectionCloses: nobody knows if the server saved the text, so
// the form opens and keeps it. The user can then save again, now over HTTP.
func TestFormOpensWhenTheConnectionCloses(t *testing.T) {
	tab, c := openReplyPage(t)
	tab.WaitConnected(t)
	submitText(t, tab, "#a", "one")
	tab.WaitValue(t, `(sockets.at(-1).close(), "closed")`, "closed")
	waitOpen(t, tab, "#a", "one")
	close(c.a)
	tab.Click(t, "#a button")
	waitOpen(t, tab, "#a", "")
}

// TestOldAnswerOverHTTP: the answer to the first request arrives last. The page keeps
// the newer state, and the form of the first request shows its error.
func TestOldAnswerOverHTTP(t *testing.T) {
	tab, c := openReplyPage(t, livetemplate.WithWebSocketDisabled())
	tab.WaitFor(t, `!document.querySelector("[data-lvt-loading]") && !document.querySelector("#a button").disabled`)
	submitText(t, tab, "#a", "bad")
	tab.Click(t, "[name=add]")
	tab.WaitText(t, "#count", "1")
	waitLocked(t, tab, "#a")
	close(c.a)
	tab.WaitText(t, "#a small", "a bad text")
	waitOpen(t, tab, "#a", "bad")
	tab.WaitText(t, "#count", "1")
	tab.NoConsoleErrors(t)
}
