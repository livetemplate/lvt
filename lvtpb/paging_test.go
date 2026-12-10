package lvtpb

import (
	"fmt"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// openWindow opens src for auth as a page that shows n rows.
func openWindow(t *testing.T, a *auditApp, src source, auth *core.Record, n int) (*server, *testPage) {
	t.Helper()
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	a.bindBroker(t)
	s.bindHooks()
	rows, more, err := s.readWindow(src, auth, n)
	if err != nil {
		t.Fatal(err)
	}
	p := &testPage{rows: rows, c: newLiveClient(src, auth, rows)}
	p.c.window, p.c.more = n, more
	p.run(t, s)
	p.settle(t)
	return s, p
}

// waitOrder waits until the page holds want, in order, and More is more.
func (p *testPage) waitOrder(t *testing.T, want string, more bool) {
	t.Helper()
	show := func() string { return fmt.Sprintf("%s more=%v", p.orderOf(), p.c.rowsBeyond()) }
	p.waitFor(t, show, fmt.Sprintf("%s more=%v", want, more))
}

// TestPaging_SortedWindow: a sorted list shows its first n rows, and a new
// row that sorts into the window pushes the last one out.
func TestPaging_SortedWindow(t *testing.T) {
	a := newAuditApp(t, "")
	for _, title := range []string{"b", "c", "d"} {
		a.addTask(t, a.alice, title, "")
	}
	_, p := openWindow(t, a, source{name: "w", col: a.tasks, sort: "title", pageSize: 2}, a.alice, 2)
	p.waitOrder(t, "b c", true)
	a.addTask(t, a.alice, "a", "")
	p.waitOrder(t, "a b", true)
}

// TestPaging_RowLeavesWindow: when a row leaves a list that has rows beyond
// its window, the next row moves in; when none are left, More turns off.
func TestPaging_RowLeavesWindow(t *testing.T) {
	a := newAuditApp(t, "")
	t1 := a.addTask(t, a.alice, "t1", "")
	a.addTask(t, a.alice, "t2", "")
	a.addTask(t, a.alice, "t3", "")
	_, p := openWindow(t, a, source{name: "w", col: a.tasks, pageSize: 2}, a.alice, 2)
	p.waitOrder(t, "t1 t2", true)
	if err := a.Delete(t1); err != nil {
		t.Fatal(err)
	}
	p.waitOrder(t, "t2 t3", false)
}

// TestPaging_AppendBeyondWindow: a new row of an unsorted list that does
// not fit the window stays off the page and turns More on.
func TestPaging_AppendBeyondWindow(t *testing.T) {
	a := newAuditApp(t, "")
	a.addTask(t, a.alice, "t1", "")
	a.addTask(t, a.alice, "t2", "")
	_, p := openWindow(t, a, source{name: "w", col: a.tasks, pageSize: 2}, a.alice, 2)
	p.waitOrder(t, "t1 t2", false)
	a.addTask(t, a.alice, "t3", "")
	p.waitOrder(t, "t1 t2", true)
}
