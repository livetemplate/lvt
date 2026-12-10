package lvtpb

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// viewPage opens a view of a's tasks with their titles, for alice.
func viewPage(t *testing.T) (*auditApp, *testPage) {
	t.Helper()
	a := newAuditApp(t, "")
	view := core.NewViewCollection("task_titles")
	view.ListRule = types.Pointer("")
	view.ViewQuery = "SELECT id, title FROM " + a.tasks.Name
	if err := a.Save(view); err != nil {
		t.Fatal(err)
	}
	a.addTask(t, a.alice, "first", "")
	_, page := serveLive(t, a, source{name: view.Name, col: view}, a.alice)
	page.waitTitles(t, "[first]")
	return a, page
}

// TestView_SourceChangeUpdates: a record added to a collection that a view
// reads shows on an open page of the view.
func TestView_SourceChangeUpdates(t *testing.T) {
	a, page := viewPage(t)
	a.addTask(t, a.alice, "second", "")
	page.waitTitles(t, "[first second]")
}

// TestView_UnrelatedChangeReadsNothing: a change in a collection that the
// view does not read wakes no open page of the view.
func TestView_UnrelatedChangeReadsNothing(t *testing.T) {
	a, page := viewPage(t)
	before := page.rechecks.Load()
	save(t, a, a.bob, "emailVisibility", true)
	time.Sleep(300 * time.Millisecond)
	if got := page.rechecks.Load(); got != before {
		t.Errorf("a change to users woke the view's page %d times", got-before)
	}
}

// TestViewSources: the collections a view reads, through a GROUP BY and a
// join.
func TestViewSources(t *testing.T) {
	a := newAuditApp(t, "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		"SELECT owner AS id, count(*) AS total FROM audit_tasks GROUP BY owner":                                   "[audit_tasks]",
		"SELECT t.id AS id, t.title AS title, u.email AS email FROM audit_tasks t JOIN users u ON u.id = t.owner": "[audit_tasks users]",
	} {
		view := core.NewViewCollection("v" + fmt.Sprint(len(query)))
		view.ViewQuery = query
		if err := a.Save(view); err != nil {
			t.Fatal(err)
		}
		cols, err := s.viewSources(view)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, c := range cols {
			names = append(names, c.Name)
		}
		slices.Sort(names)
		if got := fmt.Sprint(names); got != want {
			t.Errorf("%s: %s, want %s", query, got, want)
		}
	}
}
