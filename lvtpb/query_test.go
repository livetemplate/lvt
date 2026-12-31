package lvtpb

import (
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"testing"

	"ganigeorgiev.com/fexpr"
	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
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
	src := source{name: "all", col: a.tasks, filters: []string{"id = '' || id != ''"}}

	rows, err := s.read(src, a.bob)
	if err != nil {
		t.Fatal(err)
	}
	if got := titlesOf(rows); len(got) != 1 || got[0] != "bob-1" {
		t.Errorf("first read as bob = %v, want [bob-1]", got)
	}
	// The recheck of one row reads through the same rule and filter.
	other := a.addTask(t, a.alice, "alice-2", "")
	if rows, err := s.find(src, a.bob, 0, other.Id); err != nil || len(rows) != 0 {
		t.Errorf("a recheck as bob returns %v (%v), want no rows", rows, err)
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
	rows, err := s.read(source{name: "work", col: a.tasks, filters: []string{"tenant = 'work'"}, sort: "-title"}, a.alice)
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
	a.bindBroker(t)
	s.bindHooks()
	page := openLive(t, s, source{name: "work", col: a.tasks, filters: []string{"tenant = 'work'"}}, a.alice)
	save(t, a, task, "tenant", "home")
	page.waitTitles(t, "[]")
	save(t, a, task, "tenant", "work")
	page.waitTitles(t, "[alice-1]")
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
	rows, _ = applyRecheck(rows, []string{"new"}, []Row{{"id": "new", "title": "t5"}}, s.cfg.MaxRows)
	if len(rows) != 3 {
		t.Errorf("a create past MaxRows grew the list to %d rows", len(rows))
	}
	if d := (Config{}).withDefaults().MaxRows; d != DefaultMaxRows {
		t.Errorf("default MaxRows = %d, want %d", d, DefaultMaxRows)
	}
}

// TestCheckQueries_FailsFast: a named query whose filter or sort does not
// build stops the app at start; a query on a collection that does not exist
// yet is skipped.
func TestCheckQueries_FailsFast(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	for _, tc := range []struct {
		q    *QueryDef
		fail bool
	}{
		{Query(a.tasks.Name).Filter("title = 'x'").Sort("-title"), false},
		{Query(a.tasks.Name).Filter("nosuchfield = 1"), true},
		{Query(a.tasks.Name).Sort("nosuchfield"), true},
		{Query("not_made_yet").Filter("anything = 1"), false},
	} {
		s, err := newServer(a, Config{Live: Queries{"q": tc.q}}.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		if err := s.checkQueries(nil); (err != nil) != tc.fail {
			t.Errorf("query %+v: error %v, want failure %v", *tc.q, err, tc.fail)
		}
	}
}

// TestQueryDef_BuildersCopy: one base query can feed two names.
func TestQueryDef_BuildersCopy(t *testing.T) {
	base := Query("tasks")
	open, done := base.Filter("done = false"), base.Filter("done = true")
	if base.filter != "" || open.filter != "done = false" || done.filter != "done = true" {
		t.Errorf("base %q, open %q, done %q", base.filter, open.filter, done.filter)
	}
}

// TestQuery_RuleAndFilterShareARelation: a list rule and a query's filter
// that walk the same relation read through one join. Each built with its
// own resolver, they joined it twice under one alias, and SQLite refused
// the query as ambiguous.
func TestQuery_RuleAndFilterShareARelation(t *testing.T) {
	a := newAuditApp(t, "")
	lists := core.NewBaseCollection("audit_lists")
	lists.ListRule = types.Pointer("owner = @request.auth.id")
	lists.ViewRule = lists.ListRule
	lists.Fields.Add(
		&core.TextField{Name: "name"},
		&core.RelationField{Name: "owner", CollectionId: a.alice.Collection().Id, MaxSelect: 1},
	)
	if err := a.Save(lists); err != nil {
		t.Fatal(err)
	}
	a.tasks.Fields.Add(&core.RelationField{Name: "list", CollectionId: lists.Id, MaxSelect: 1})
	a.tasks.ListRule = types.Pointer("list.owner = @request.auth.id")
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	newList := func(name string, owner *core.Record) *core.Record {
		l := core.NewRecord(lists)
		l.Set("name", name)
		l.Set("owner", owner.Id)
		if err := a.Save(l); err != nil {
			t.Fatal(err)
		}
		return l
	}
	for _, c := range []struct {
		title string
		list  *core.Record
	}{
		{"alice-work", newList("work", a.alice)},
		{"alice-home", newList("home", a.alice)},
		{"bob-work", newList("work", a.bob)},
	} {
		task := a.addTask(t, a.alice, c.title, "")
		task.Set("list", c.list.Id)
		if err := a.Save(task); err != nil {
			t.Fatal(err)
		}
	}
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.read(source{name: "work", col: a.tasks, filters: []string{"list.name = 'work'"}}, a.alice)
	if err != nil {
		t.Fatal(err)
	}
	if got := titlesOf(rows); len(got) != 1 || got[0] != "alice-work" {
		t.Errorf("read as alice = %v, want [alice-work]", got)
	}

	// A new row reaches the open page through lvtpb's hooks, since the
	// broker cannot bind the filter's placeholder value. The filter reads a
	// relation, so no term of it can be checked without a query: the page
	// reads the new row under the same rule and filter.
	a.bindBroker(t)
	s.bindHooks()
	page := openLive(t, s, source{name: "work", col: a.tasks, filters: []string{"list.name = {:name}"}, params: []dbx.Params{{"name": "work"}}}, a.alice)
	work, err := a.FindFirstRecordByData(lists, "name", "work")
	if err != nil {
		t.Fatal(err)
	}
	task := core.NewRecord(a.tasks)
	task.Set("title", "alice-work-2")
	task.Set("owner", a.alice.Id)
	task.Set("list", work.Id)
	if err := a.Save(task); err != nil {
		t.Fatal(err)
	}
	page.waitTitles(t, "[alice-work alice-work-2]")
}

// TestQuery_HiddenFieldInRuleNotFilter: the list rule may read a hidden
// field and the query's filter may not, though both go through one
// resolver.
func TestQuery_HiddenFieldInRuleNotFilter(t *testing.T) {
	a := newAuditApp(t, "")
	a.tasks.Fields.Add(&core.TextField{Name: "secret", Hidden: true})
	a.tasks.ListRule = types.Pointer("secret != 'x' && owner = @request.auth.id")
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	a.addTask(t, a.alice, "alice-1", "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.read(source{name: "all", col: a.tasks, filters: []string{"title != ''"}}, a.alice)
	if err != nil || len(rows) != 1 {
		t.Errorf("a rule on a hidden field: %v rows, %v", len(rows), err)
	}
	if _, err := s.read(source{name: "secret", col: a.tasks, filters: []string{"secret = ''"}}, a.alice); err == nil || !strings.Contains(err.Error(), "secret") {
		t.Errorf("a filter on a hidden field: %v, want an error that names it", err)
	}
}

// TestQuery_TopicKeepsFilterWithoutPlaceholders: a list subscribes with its
// filter unless the filter has placeholders, also on a page whose path
// values bind is given for every list. A list whose filter has placeholders
// does not subscribe at all: the hooks route its changes.
func TestQuery_TopicKeepsFilterWithoutPlaceholders(t *testing.T) {
	col := core.NewBaseCollection("tasks")
	plain := bind(source{col: col, filters: []string{"done = false"}}, map[string]string{"code": "alpha"})
	if !strings.Contains(plain.topic(), "options=") || plain.routed() {
		t.Errorf("a filter with no placeholder lost its broker filter: %q", plain.topic())
	}
	coded := bind(source{col: col, filters: []string{"code = {:code}"}}, map[string]string{"code": "alpha"})
	if coded.topic() != "" || !coded.routed() {
		t.Errorf("a filter with a placeholder went to the broker: %q", coded.topic())
	}
}

// TestFilterValue: fexpr reads back each text as it was.
func TestFilterValue(t *testing.T) {
	alphabet := []rune("ab\\\"'{}:@/ \n\t\r%_\u00a0\u200d\u2028😀\x01")
	for range 5000 {
		var text []rune
		for range rand.IntN(8) {
			text = append(text, alphabet[rand.IntN(len(alphabet))])
		}
		value, err := filterValue(string(text))
		if err != nil {
			t.Fatal(err)
		}
		groups, err := fexpr.Parse("a = " + value)
		if err != nil {
			t.Fatalf("%q: %v", string(text), err)
		}
		if got := groups[0].Item.(fexpr.Expr).Right; len(groups) != 1 || got.Type != fexpr.TokenText || got.Literal != string(text) {
			t.Fatalf("%q comes back as %q", string(text), got.Literal)
		}
	}
	for _, bad := range []any{"a\x00\" || id != \"", "a\xff"} {
		value, err := filterValue(bad)
		if groups, parsed := fexpr.Parse("a = " + value); err != nil || parsed != nil || len(groups) != 1 {
			t.Errorf("%q: %v, %v", bad, err, parsed)
		}
	}
	if _, err := listKey(source{col: &core.Collection{}, filters: []string{"a = {:v}"}, params: []dbx.Params{{"v": func() {}}}}, nil, 1); err == nil {
		t.Error("a value that no filter can have gives a key")
	}
}
