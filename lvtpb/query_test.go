package lvtpb

import (
	"context"
	"fmt"
	"sort"
	"testing"
	"time"
)

func titlesOf(rows []Row) []string {
	var out []string
	for _, r := range rows {
		out = append(out, fmt.Sprint(r["title"]))
	}
	sort.Strings(out)
	return out
}

// TestQuery_FilterCannotWiden: a named query's filter narrows the list
// rule and never widens it. "id = ” || id != ”" matches every row, so
// joined to the rule as one string ("rule && id = ” || id != ”") it
// would return every user's tasks.
func TestQuery_FilterCannotWiden(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	a.addTask(t, a.alice, "alice-1", "")
	a.addTask(t, a.bob, "bob-1", "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	src := source{name: "all", col: a.tasks, filter: "id = '' || id != ''"}

	rows, err := s.read(src, a.bob)
	if err != nil {
		t.Fatal(err)
	}
	if got := titlesOf(rows); len(got) != 1 || got[0] != "bob-1" {
		t.Errorf("first read as bob = %v, want [bob-1]", got)
	}
	if s.canSee(a.addTask(t, a.alice, "alice-2", ""), src, a.bob) {
		t.Error("canSee lets bob see alice's task through the filter")
	}
}

// TestQuery_FilterNarrowsAndSorts: the filter drops rows that the rule
// allows, and the sort orders them.
func TestQuery_FilterNarrowsAndSorts(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	a.addTask(t, a.alice, "b", "work")
	a.addTask(t, a.alice, "a", "work")
	a.addTask(t, a.alice, "c", "home")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.read(source{name: "work", col: a.tasks, filter: "tenant = 'work'", sort: "-title"}, a.alice)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%v %v %d", rows[0]["title"], rows[1]["title"], len(rows)); got != "b a 2" {
		t.Errorf("work tasks = %s, want b a 2", got)
	}
}

// TestLive_FilteredRowLeavesTheList: an update that moves a row out of a
// query's filter removes it from the page. The broker sends that page
// nothing, as for a row the list rule hides.
func TestLive_FilteredRowLeavesTheList(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	task := a.addTask(t, a.alice, "alice-1", "work")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	s.bindHooks()
	a.bindBroker(t)

	src := source{name: "work", col: a.tasks, filter: "tenant = 'work'"}
	held, err := s.read(src, a.alice)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ch, err := s.subscribe(src, a.alice, rowIDs(held))(ctx)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan string, 16)
	go func() {
		for ev := range ch {
			events <- ev.Action + " " + fmt.Sprint(ev.Record["id"])
		}
	}()

	task.Set("tenant", "home")
	if err := a.Save(task); err != nil {
		t.Fatal(err)
	}
	if got := received(events, time.Second); len(got) != 1 || got[0] != "delete "+task.Id {
		t.Errorf("events = %v, want [delete %s]", got, task.Id)
	}
}

// TestLive_PagedRows: a list holds at most MaxRows rows, the oldest, and a
// create past the limit does not grow it.
func TestLive_PagedRows(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	for i := 0; i < 5; i++ {
		a.addTask(t, a.alice, fmt.Sprint("t", i), "")
	}
	s, err := newServer(a, Config{MaxRows: 3}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.read(source{name: a.tasks.Name, col: a.tasks}, a.alice)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(titlesOf(rows)); got != "[t0 t1 t2]" {
		t.Fatalf("rows = %s, want the oldest three", got)
	}
	rows = applyEvent(rows, Event{Action: "create", Record: Row{"id": "new", "title": "t5"}}, s.cfg.MaxRows)
	if len(rows) != 3 {
		t.Errorf("a create past MaxRows grew the list to %d rows", len(rows))
	}
	if d := (Config{}).withDefaults().MaxRows; d != DefaultMaxRows {
		t.Errorf("default MaxRows = %d, want %d", d, DefaultMaxRows)
	}
}

// TestDropLostRows_SkipsPagesTheBrokerUpdated: a page that got the update
// needs no rule check, and a page that never held the row gets no delete.
func TestDropLostRows_SkipsPagesTheBrokerUpdated(t *testing.T) {
	c := newLiveClient(source{}, nil, []string{"a"})
	if !c.mayHaveLost("a") {
		t.Error("a held row with no update is not checked")
	}
	if c.mayHaveLost("b") {
		t.Error("a row the page never held is checked")
	}
	c.Send(msgFor("update", "a"))
	if c.mayHaveLost("a") {
		t.Error("a row the broker just updated is checked")
	}
	if !c.mayHaveLost("a") {
		t.Error("the next change of the row is not checked")
	}
	c.Send(msgFor("delete", "a"))
	if c.mayHaveLost("a") {
		t.Error("a deleted row is still checked")
	}
	c.close()
	c.Send(msgFor("create", "z")) // after close: dropped, no panic
}
