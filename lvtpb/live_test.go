package lvtpb

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// TestFirstRead_RefusesRequestRules: a list rule that reads the request
// fails closed on a live page, which has no request to give it.
func TestFirstRead_RefusesRequestRules(t *testing.T) {
	for rule, refused := range map[string]bool{
		"tenant = @request.headers.x_tenant": true,
		"tenant = @request.query.tenant":     true,
		"tenant = @request.body.tenant":      true,
		"owner = @request.auth.id":           false,
	} {
		a := newAuditApp(t, rule)
		s, err := newServer(a, Config{}.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		col, err := a.FindCollectionByNameOrId("audit_tasks")
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.read(source{name: col.Name, col: col}, a.alice)
		if got := err != nil && strings.Contains(err.Error(), "live pages cannot see"); got != refused {
			t.Errorf("rule %q: refused=%v, want %v (err %v)", rule, got, refused, err)
		}
	}
}

// testPage runs one live list the way a page does: it subscribes, and on
// each wake-up rechecks its rows.
type testPage struct {
	mu   sync.Mutex
	rows []Row
	c    *liveClient
}

func openLive(t *testing.T, s *server, src source, auth *core.Record) *testPage {
	t.Helper()
	rows, err := s.read(src, auth)
	if err != nil {
		t.Fatal(err)
	}
	p := &testPage{rows: rows, c: newLiveClient(src, auth, rows)}
	p.run(t, s)
	p.settle(t)
	return p
}

// settle waits for the full read that a page queues when it registers, so
// that read cannot pick up a change the test makes next and hide a missing
// recheck.
func (p *testPage) settle(t *testing.T) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		p.c.mu.Lock()
		done := !p.c.all && !p.c.reading
		p.c.mu.Unlock()
		if done {
			return
		}
	}
	t.Fatal("the page's first full read did not finish")
}

// run subscribes the page and rechecks its rows on each wake-up.
func (p *testPage) run(t *testing.T, s *server) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	kicks, err := s.subscribe(p.c)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-kicks:
				p.mu.Lock()
				p.rows = s.recheck(p.c, p.rows)
				p.mu.Unlock()
			}
		}
	}()
}

// waitFor waits until show prints want.
func (p *testPage) waitFor(t *testing.T, show func() string, want string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if show() == want {
			return
		}
	}
	t.Errorf("page = %q, want %q", show(), want)
}

func (p *testPage) titles() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprint(titlesOf(p.rows))
}

// waitTitles waits until the page's titles, sorted, print as want.
func (p *testPage) waitTitles(t *testing.T, want string) {
	t.Helper()
	p.waitFor(t, p.titles, want)
}

// livePage is a test app with the hooks and broker bound, and alice's page.
func livePage(t *testing.T, listRule string, setup func(a *auditApp)) (*auditApp, *server, *testPage) {
	t.Helper()
	a := newAuditApp(t, listRule)
	if setup != nil {
		setup(a)
	}
	s, page := serveLive(t, a, source{name: a.tasks.Name, col: a.tasks}, a.alice)
	return a, s, page
}

// serveLive binds the hooks and broker of a and opens src for viewer.
func serveLive(t *testing.T, a *auditApp, src source, viewer *core.Record) (*server, *testPage) {
	t.Helper()
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	a.bindBroker(t)
	s.bindHooks()
	// A copy, as a real page loads its own: the test changes viewer later.
	viewer, err = a.FindRecordById(viewer.Collection(), viewer.Id)
	if err != nil {
		t.Fatal(err)
	}
	return s, openLive(t, s, src, viewer)
}

func save(t *testing.T, a *auditApp, rec *core.Record, field string, v any) {
	t.Helper()
	rec.Set(field, v)
	if err := a.Save(rec); err != nil {
		t.Fatal(err)
	}
}

// TestLive_UpdateThatHidesRowRemovesIt: when an update makes a row fail the
// list rule for a page, the page drops it. PocketBase's broker sends that
// page nothing; the update hook queues the recheck.
func TestLive_UpdateThatHidesRowRemovesIt(t *testing.T) {
	var task *core.Record
	a, _, page := livePage(t, "owner = @request.auth.id", func(a *auditApp) {
		task = a.addTask(t, a.alice, "alice-1", "")
	})
	save(t, a, task, "owner", a.bob.Id)
	page.waitTitles(t, "[]")

	mine := a.addTask(t, a.alice, "alice-2", "")
	page.waitTitles(t, "[alice-2]")
	save(t, a, mine, "title", "alice-2b")
	page.waitTitles(t, "[alice-2b]")
	if err := a.Delete(mine); err != nil {
		t.Fatal(err)
	}
	page.waitTitles(t, "[]")
}

// TestLive_HidingUpdateAfterVisibleUpdate: an update the page sees, then an
// update that hides the row. The second still drops it.
func TestLive_HidingUpdateAfterVisibleUpdate(t *testing.T) {
	var task *core.Record
	a, _, page := livePage(t, "owner = @request.auth.id", func(a *auditApp) {
		task = a.addTask(t, a.alice, "alice-1", "")
	})
	save(t, a, task, "title", "alice-1b")
	page.waitTitles(t, "[alice-1b]")
	save(t, a, task, "owner", a.bob.Id)
	page.waitTitles(t, "[]")
}

// TestLive_StaleMessageCannotRestoreRow: PocketBase sends each message from
// its own goroutine, so an old update can arrive after the change that hid
// the row. The page rechecks the row instead of applying the message, so
// the row stays gone.
func TestLive_StaleMessageCannotRestoreRow(t *testing.T) {
	var task *core.Record
	a, s, page := livePage(t, "owner = @request.auth.id", func(a *auditApp) {
		task = a.addTask(t, a.alice, "alice-1", "")
	})
	stale, err := json.Marshal(map[string]any{"action": "update", "record": map[string]any{"id": task.Id, "title": "alice-1"}})
	if err != nil {
		t.Fatal(err)
	}
	save(t, a, task, "owner", a.bob.Id)
	page.waitTitles(t, "[]")

	page.c.Send(subscriptions.Message{Data: stale})
	time.Sleep(200 * time.Millisecond)
	fresh, err := s.read(page.c.src, a.alice)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := page.titles(), fmt.Sprint(titlesOf(fresh)); got != want {
		t.Errorf("after a stale message the page shows %s, a fresh read %s", got, want)
	}
}

// TestLive_TightenedRuleDropsRows: a list rule tightened after the page
// subscribed applies to the recheck, as it does in the broker.
func TestLive_TightenedRuleDropsRows(t *testing.T) {
	var task *core.Record
	a, _, page := livePage(t, "owner = @request.auth.id", func(a *auditApp) {
		task = a.addTask(t, a.alice, "alice-1", "")
	})
	tasks, err := a.FindCollectionByNameOrId(a.tasks.Name)
	if err != nil {
		t.Fatal(err)
	}
	tasks.ListRule = types.Pointer("owner = @request.auth.id && title != 'hidden'")
	if err := a.Save(tasks); err != nil {
		t.Fatal(err)
	}
	if task, err = a.FindRecordById(tasks, task.Id); err != nil {
		t.Fatal(err)
	}
	save(t, a, task, "title", "hidden")
	page.waitTitles(t, "[]")
}

// TestLive_ChangedUserDropsRows: when the user changes after the page
// subscribed (here, loses verified), the recheck uses the user the broker
// holds now, not the one from Mount.
func TestLive_ChangedUserDropsRows(t *testing.T) {
	var task *core.Record
	a, _, page := livePage(t, "owner = @request.auth.id && @request.auth.verified = true", func(a *auditApp) {
		a.alice.SetVerified(true)
		if err := a.Save(a.alice); err != nil {
			t.Fatal(err)
		}
		task = a.addTask(t, a.alice, "alice-1", "")
	})
	page.waitTitles(t, "[alice-1]")
	a.alice.SetVerified(false)
	if err := a.Save(a.alice); err != nil {
		t.Fatal(err)
	}
	save(t, a, task, "title", "alice-1b")
	page.waitTitles(t, "[]")
}

func TestApplyRecheck(t *testing.T) {
	ids := func(rows []Row) string {
		var out []string
		for _, r := range rows {
			out = append(out, fmt.Sprint(r["id"], "=", r["v"]))
		}
		return strings.Join(out, ",")
	}
	rows := []Row{{"id": "a", "v": 1}, {"id": "b", "v": 1}}
	for _, step := range []struct {
		ids   []string
		found []Row
		max   int
		want  string
	}{
		{[]string{"a"}, []Row{{"id": "a", "v": 2}}, 0, "a=2,b=1"},
		{[]string{"c"}, []Row{{"id": "c", "v": 1}}, 0, "a=2,b=1,c=1"},
		{[]string{"b", "zz"}, nil, 0, "a=2,c=1"},
		{[]string{"d"}, []Row{{"id": "d", "v": 1}}, 2, "a=2,c=1"},
	} {
		rows, _ = applyRecheck(rows, step.ids, step.found, step.max)
		if got := ids(rows); got != step.want {
			t.Fatalf("after recheck of %v: %s, want %s", step.ids, got, step.want)
		}
	}
}

// TestLiveClient_ReadingCountsAsHeld: while a page reads ids, or its whole
// list, a change to those rows queues another recheck. Otherwise a row that
// a change hid during the read would stay on the page.
func TestLiveClient_ReadingCountsAsHeld(t *testing.T) {
	c := newLiveClient(source{}, nil, nil)
	c.signal("a", false)
	if ids, _, _ := c.take(); len(ids) != 1 || !c.holds("a") {
		t.Errorf("an id being read is not held: %v", ids)
	}
	c.resyncAll()
	if _, _, full := c.take(); !full || !c.holds("new") {
		t.Error("during a full read, a change to a new row is not rechecked")
	}
	c.hold([]Row{{"id": "a"}})
	if c.holds("new") {
		t.Error("after the read, an id the page does not show is still held")
	}
}

// TestLive_ChangeBeforeRegisterIsRead: a change between Mount's read and the
// page's broker registration reaches no page. The page reads its whole list
// once it is registered, so it still ends up right.
func TestLive_ChangeBeforeRegisterIsRead(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	task := a.addTask(t, a.alice, "alice-1", "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	a.bindBroker(t)
	s.bindHooks()
	src := source{name: a.tasks.Name, col: a.tasks}
	rows, err := s.read(src, a.alice) // Mount's read
	if err != nil {
		t.Fatal(err)
	}
	save(t, a, task, "owner", a.bob.Id)  // before the page registers
	a.addTask(t, a.alice, "alice-2", "") // likewise
	page := &testPage{rows: rows, c: newLiveClient(src, a.alice, rows)}
	page.run(t, s)
	page.waitTitles(t, "[alice-2]")
}

// TestLive_FailedRecheckHidesRows: a recheck that fails hides the rows it
// was for, instead of leaving rows on the page that nobody checked.
func TestLive_FailedRecheckHidesRows(t *testing.T) {
	var task *core.Record
	a, _, page := livePage(t, "owner = @request.auth.id", func(a *auditApp) {
		task = a.addTask(t, a.alice, "alice-1", "")
	})
	page.waitTitles(t, "[alice-1]")
	tasks, err := a.FindCollectionByNameOrId(a.tasks.Name)
	if err != nil {
		t.Fatal(err)
	}
	tasks.ListRule = types.Pointer("owner = @request.auth.id && tenant = @request.headers.x_tenant")
	if err := a.Save(tasks); err != nil {
		t.Fatal(err)
	}
	if task, err = a.FindRecordById(tasks, task.Id); err != nil {
		t.Fatal(err)
	}
	save(t, a, task, "title", "alice-1b")
	page.waitTitles(t, "[]")
}

// TestLiveClient_ConcurrentSignals: broker sends, hook signals and takes run
// at once without losing an id (run with -race).
func TestLiveClient_ConcurrentSignals(t *testing.T) {
	c := newLiveClient(source{}, nil, nil)
	msg := func(id string) subscriptions.Message {
		data, _ := json.Marshal(map[string]any{"action": "update", "record": map[string]any{"id": id}})
		return subscriptions.Message{Data: data}
	}
	seen := map[string]bool{}
	var mu sync.Mutex
	done := make(chan struct{})
	go func() {
		defer close(done)
		for len(seen) < 200 {
			<-c.kick
			ids, _, _ := c.take()
			mu.Lock()
			for _, id := range ids {
				seen[id] = true
			}
			mu.Unlock()
			c.hold(nil)
		}
	}()
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(2)
		go func(i int) { defer wg.Done(); c.Send(msg(fmt.Sprint("b", i))) }(i)
		go func(i int) { defer wg.Done(); c.signal(fmt.Sprint("h", i), false) }(i)
	}
	wg.Wait()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		mu.Lock()
		t.Fatalf("saw %d of 200 ids", len(seen))
	}
}

// TestLive_ViewCollectionReadsButSendsNoEvents pins what the docs say about
// view collections: a page reads their rows, but PocketBase sends no event
// when the rows under the view change.
func TestLive_ViewCollectionReadsButSendsNoEvents(t *testing.T) {
	a := newAuditApp(t, "")
	view := core.NewViewCollection("task_titles")
	view.ListRule = types.Pointer("")
	view.ViewQuery = "SELECT id, title FROM " + a.tasks.Name
	if err := a.Save(view); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	add := func(title string) {
		rec := core.NewRecord(a.tasks)
		rec.Set("title", title)
		rec.Set("owner", a.alice.Id)
		if err := a.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	add("first")
	p := openLive(t, s, source{name: view.Name, col: view}, a.alice)
	time.Sleep(500 * time.Millisecond) // let the read after subscribing finish
	add("second")
	time.Sleep(500 * time.Millisecond)
	p.waitTitles(t, "[first]")
}
