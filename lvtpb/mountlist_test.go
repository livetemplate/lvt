package lvtpb

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// listState is the state of a page that shows what its Mount read.
type listState struct {
	State
	Shows string
}

// listPage is a page whose Mount and action come from the test.
type listPage struct {
	PageOf[listState]
	read func(*livetemplate.Context) ([]string, error)
	act  func(*livetemplate.Context) error
	runs atomic.Int64
}

func (c *listPage) Mount(s listState, ctx *livetemplate.Context) (listState, error) {
	c.runs.Add(1)
	texts, err := c.read(ctx)
	s.Shows = "rows[" + strings.Join(texts, " ") + "]"
	return s, err
}

func (c *listPage) Do(s listState, ctx *livetemplate.Context) (listState, error) {
	return s, c.act(ctx)
}

const listText = `{{define "title"}}Rows{{end}}{{define "page"}}<p>{{.Shows}}</p>{{end}}`

func listConfig(pages map[string]any) func(*Config) {
	return func(cfg *Config) {
		files := fstest.MapFS{}
		for name := range pages {
			files[name+".tmpl"] = &fstest.MapFile{Data: []byte(listText)}
		}
		cfg.Pages, cfg.Live, cfg.Controllers = files, nil, pages
	}
}

// titles reads the titles of the tasks that match filter.
func (c *listPage) titles(ctx *livetemplate.Context, filter string, params ...dbx.Params) ([]string, error) {
	rows, err := c.As(ctx).Find("race_tasks", filter, params...)
	return titlesOf(rows), err
}

func (b *boardServer) task(t *testing.T, title string) *core.Record {
	t.Helper()
	col, err := b.app.FindCollectionByNameOrId("race_tasks")
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	rec.Set("title", title)
	if err := b.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestMountList: a Mount that reads rows runs again when they change, also
// for an action of its own page, and only for a change that it can see.
func TestMountList(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return c.titles(ctx, "title !~ 'hidden'") }
	c.act = func(ctx *livetemplate.Context) error {
		_, err := c.As(ctx).Create("race_tasks", map[string]any{"title": "mine"})
		return err
	}
	b := newBoardServer(t, "users", listConfig(map[string]any{"rows": c}))
	b.openRules(t)
	_, token := b.user(t)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[members-only]", "the first load")

	task := b.task(t, "second")
	frameWith(t, page.frames, "rows[members-only second]", "a write of a job")
	save(t, b.app, task, "title", "now-hidden")
	frameWith(t, page.frames, "rows[members-only]", "a row that leaves the filter")

	runs := c.runs.Load()
	b.task(t, "also-hidden")
	time.Sleep(300 * time.Millisecond)
	if got := c.runs.Load(); got != runs {
		t.Errorf("Mount ran %d times for a row that the page does not show", got-runs)
	}

	page.act(t, `{"action":"do","data":{}}`)
	select {
	case frame := <-page.frames:
		if !strings.Contains(string(frame), "rows[members-only mine]") {
			t.Errorf("the answer to the action has no own row: %s", frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the action has no answer")
	}
	_ = page.c.Close()
	wantLists(t, b.s, 0, "the page closed")
}

// TestMountList_DatabaseDown: while the database does not answer, an open
// page keeps its rows, and it is right again afterwards. A rule that lvtpb
// cannot use empties it.
func TestMountList_DatabaseDown(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return c.titles(ctx, "") }
	b := newBoardServer(t, "users", listConfig(map[string]any{"rows": c}))
	_, token := b.user(t)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[members-only]", "the first load")
	rec := b.task(t, "two")
	frameWith(t, page.frames, "rows[members-only two]", "a second row")

	run := func(sql string) {
		t.Helper()
		if _, err := b.app.DB().NewQuery(sql).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	run("ALTER TABLE race_tasks RENAME TO away")
	run("DELETE FROM away WHERE id = '" + rec.Id + "'")
	runs := c.runs.Load()
	b.s.recheckHolders(rec, false, nil) // as the hook does
	for deadline := time.Now().Add(5 * time.Second); c.runs.Load() < runs+2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("core does not try again")
		}
	}
	if sent, err := page.sent(300 * time.Millisecond); err != nil || strings.Contains(string(sent), "rows[") {
		t.Errorf("without a database, the page got %s (%v)", sent, err)
	}
	run("ALTER TABLE away RENAME TO race_tasks")
	frameWith(t, page.frames, "rows[members-only]", "the database is back")

	col, err := b.app.FindCollectionByNameOrId("race_tasks")
	if err != nil {
		t.Fatal(err)
	}
	col.ListRule = types.Pointer("@request.headers.x_tenant = 'a'")
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "rows[]", "a rule that lvtpb cannot use")
}

// TestMountList_WritesForever: a Mount that at each run changes what it
// reads stops.
func TestMountList_WritesForever(t *testing.T) {
	c := &listPage{}
	var id string
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		if _, err := c.As(ctx).Update("race_tasks", id, map[string]any{"title": fmt.Sprint("run-", c.runs.Load())}); err != nil {
			return nil, err
		}
		return c.titles(ctx, "")
	}
	b := newBoardServer(t, "users", listConfig(map[string]any{"rows": c}))
	b.openRules(t)
	id = b.task(t, "x").Id
	_, token := b.user(t)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[", "the first load")
	b.task(t, "y")
	time.Sleep(2 * time.Second)
	if got := c.runs.Load(); got < 3 || got > 6 {
		t.Errorf("Mount ran %d times", got)
	}
}

// TestSignalTransaction: a write that rolls back changes no page, and a slow
// hook of the app does not hold the signal.
func TestSignalTransaction(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return c.titles(ctx, "") }
	b := newBoardServer(t, "users", listConfig(map[string]any{"rows": c}))
	_, token := b.user(t)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[members-only]", "the first load")
	col, err := b.app.FindCollectionByNameOrId("race_tasks")
	if err != nil {
		t.Fatal(err)
	}
	write := func(title string, end error) error {
		return b.app.RunInTransaction(func(tx core.App) error {
			rec := core.NewRecord(col)
			rec.Set("title", title)
			if err := tx.Save(rec); err != nil {
				return err
			}
			// The page reads now, and must not see the row.
			b.s.live.each(&b.s.live.shows, col.Id, func(c *liveClient) { c.resyncAll(nil) })
			time.Sleep(50 * time.Millisecond)
			return end
		})
	}
	stop := errors.New("stop")
	if err := write("rolled-back", stop); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if sent, _ := page.sent(300 * time.Millisecond); strings.Contains(string(sent), "rolled-back") {
		t.Errorf("the page shows a row that was never saved: %s", sent)
	}

	hold := make(chan struct{})
	b.app.OnRecordAfterCreateSuccess("race_tasks").BindFunc(func(e *core.RecordEvent) error {
		<-hold
		return e.Next()
	})
	done := make(chan error)
	go func() { done <- write("kept", nil) }()
	frameWith(t, page.frames, "rows[kept members-only]", "a commit with a slow hook of the app")
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// teamApp adds teams with members to the test app, and gives each task a team.
func teamApp(t *testing.T, rule string) (*auditApp, *server, *core.Record) {
	t.Helper()
	a, s := listsApp(t, "")
	teams := core.NewBaseCollection("teams")
	teams.ViewRule = types.Pointer("")
	teams.Fields.Add(&core.TextField{Name: "name"},
		&core.RelationField{Name: "members", CollectionId: a.alice.Collection().Id, MaxSelect: 99},
		&core.RelationField{Name: "boss", CollectionId: a.alice.Collection().Id, MaxSelect: 1})
	if err := a.Save(teams); err != nil {
		t.Fatal(err)
	}
	a.tasks.ListRule = &rule
	a.tasks.Fields.Add(&core.RelationField{Name: "team", CollectionId: teams.Id, MaxSelect: 1},
		&core.RelationField{Name: "parent", CollectionId: a.tasks.Id, MaxSelect: 1})
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	team := core.NewRecord(teams)
	team.Set("name", "red")
	team.Set("members", []string{a.alice.Id, a.bob.Id})
	if err := a.Save(team); err != nil {
		t.Fatal(err)
	}
	return a, s, team
}

// TestLive_SecondCollection: the rows of a list go away when a record of a
// different collection, which the rule reads, changes. This is so also if
// the rule came after the page.
func TestLive_SecondCollection(t *testing.T) {
	const rule = "team.members.id ?= @request.auth.id"
	for _, c := range []struct {
		name string
		src  func(*auditApp) source
	}{
		{"a plain list", func(a *auditApp) source { return source{name: "l", col: a.tasks} }},
		{"a routed list", func(a *auditApp) source { return byTenant(a, "a") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, s, team := teamApp(t, "")
			task := a.addTask(t, a.alice, "one", "a")
			save(t, a, task, "team", team.Id)
			page := openSeat(t, s, c.src(a), a.alice)
			page.waitTitles(t, "[one]")
			a.tasks.ListRule = types.Pointer(rule)
			if err := a.Save(a.tasks); err != nil {
				t.Fatal(err)
			}
			settleLists(t, s)
			page.waitTitles(t, "[one]")
			save(t, a, team, "members", []string{a.bob.Id})
			page.waitTitles(t, "[]")
			save(t, a, team, "members", []string{a.alice.Id})
			page.waitTitles(t, "[one]")
			if err := a.Delete(team); err != nil {
				t.Fatal(err)
			}
			page.waitTitles(t, "[]")
		})
	}
}

// TestWatchOf: which fields of which collections decide the rows of a list,
// from its rule.
func TestWatchOf(t *testing.T) {
	a, s, _ := teamApp(t, "")
	view := core.NewViewCollection("team_view")
	view.ViewQuery = "SELECT id, name FROM teams"
	if err := a.Save(view); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		rule, reads, must string
		timed             bool
	}{
		{"", "", "[]", false},
		{"owner = @request.auth.id", "", "[{owner alice}]", false},
		{"@request.auth.id = owner && tenant = 'a'", "", "[{owner alice} {tenant a}]", false},
		{"owner = @request.auth.id || tenant = 'a'", "", "[]", false},
		{"@request.auth.verified = true", "", "[]", false},
		{"@request.auth.username != 'x' && team.boss = @request.auth.id", "teams(boss)", "[]", false},
		{"team.members.id ?= @request.auth.id", "teams(members)", "[]", false},
		{"team.members.id = @request.auth.id", "teams(members)", "[]", false},
		{"team.members:length > 2", "teams(members)", "[]", false},
		{"team.members.username = 'x'", "teams(members) users(username)", "[]", false},
		{"(team.boss.verified = true || title = 'x') && tenant = 'a'", "teams(boss) users(verified)", "[{tenant a}]", false},
		{"team.id = 'x'", "", "[]", false},
		{"parent.owner = @request.auth.id", "audit_tasks(owner)", "[]", false},
		{"@collection.teams.id ?= tenant", "teams(id)", "[]", false},
		{"@collection.teams:mine.members.id ?= @request.auth.id", "teams(members)", "[]", false},
		{"@request.auth.teams_via_members.name ?= 'red'", "teams(members name)", "[]", false},
		{"@collection.team_view.name ?= 'red'", "team_view(name) teams(*)", "[]", false},
		{"title > @now", "", "[]", true},
		{"title != 'a@now.test' && title != \"b@now\"", "", "[]", false},
		{"title > strftime('%Y')", "", "[]", true},
		{"title > strftime('%Y', 'now', '-1 day')", "", "[]", true},
		{"title > strftime('%Y', @now)", "", "[]", true},
		{"'2026' > strftime('%Y', team.name)", "teams(name)", "[]", false},
	} {
		a.tasks.ListRule = &c.rule
		if err := a.Save(a.tasks); err != nil {
			t.Fatalf("%q: %v", c.rule, err)
		}
		w, err := s.watchOf(source{col: a.tasks}, a.alice)
		if err != nil {
			t.Errorf("%q: %v", c.rule, err)
			continue
		}
		must := strings.ReplaceAll(fmt.Sprint(w.must), a.alice.Id, "alice")
		if got := readsText(t, a, w.rows); got != c.reads || must != c.must || w.timed != c.timed {
			t.Errorf("%q: reads %q, terms %s, timed %v; want %q, %s, %v", c.rule, got, must, w.timed, c.reads, c.must, c.timed)
		}
	}
}

// readsText writes what a rule reads as names.
func readsText(t *testing.T, app core.App, r *reads) string {
	t.Helper()
	var out []string
	for id, fields := range r.fields {
		col, err := app.FindCachedCollectionByNameOrId(id)
		if err != nil {
			t.Fatal(err)
		}
		names := "*"
		if fields != nil {
			names = strings.Join(slices.Sorted(maps.Keys(fields)), " ")
		}
		out = append(out, col.Name+"("+names+")")
	}
	if r.any {
		out = append(out, "any")
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// TestLive_ExpandRuleReadsTeam: an expanded record goes away when a record
// that its view rule reads changes.
func TestLive_ExpandRuleReadsTeam(t *testing.T) {
	a, s, team := teamApp(t, "")
	users := a.alice.Collection()
	users.ViewRule = types.Pointer("@collection.teams.members.id ?= @request.auth.id && @collection.teams.name ?= 'red'")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	a.addTask(t, a.bob, "one", "a")
	page := openSeat(t, s, source{name: "l", col: a.tasks, expand: []string{"owner"}}, a.alice)
	owner := func(want bool) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			page.mu.Lock()
			got := len(page.rows) == 1 && page.rows[0]["expand"] != nil && fmt.Sprint(page.rows[0]["expand"]) != "map[]"
			page.mu.Unlock()
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the page shows the owner: %v, want %v", got, want)
			}
		}
	}
	owner(true)
	save(t, a, team, "name", "blue")
	owner(false)
}

// TestLive_OlderRowTakesItsPlace: a row that a change brings into a list
// stands where a new page has it.
func TestLive_OlderRowTakesItsPlace(t *testing.T) {
	a, s := listsApp(t, "owner = @request.auth.id")
	first := a.addTask(t, a.bob, "first", "a")
	second := a.addTask(t, a.alice, "second", "a")
	a.addTask(t, a.alice, "third", "a")
	page := openSeat(t, s, source{name: "l", col: a.tasks}, a.alice)
	inOrder := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			page.mu.Lock()
			var got []string
			for _, row := range page.rows {
				got = append(got, fmt.Sprint(row["title"]))
			}
			page.mu.Unlock()
			if strings.Join(got, " ") == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the page shows %q, want %q", got, want)
			}
		}
	}
	save(t, a, first, "owner", a.alice.Id)
	inOrder("first second third")
	save(t, a, second, "title", "second-b")
	a.addTask(t, a.alice, "fourth", "a")
	inOrder("first second-b third fourth")
}

// TestLive_LongSortedList: in a sorted list with many rows, a row with a new
// text keeps its place, and one with a new sort value moves.
func TestLive_LongSortedList(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		found, err := notes.Find(ctx, notes.Count.Up())
		var out []string
		for i, n := range found {
			if n.Title != "row" {
				out = append(out, fmt.Sprint(i, "=", n.Title))
			}
		}
		return out, err
	}
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	user, token := b.user(t)
	var recs []*core.Record
	for i := range smallList + 10 {
		recs = append(recs, b.note(t, "title", "row", "count", i+1, "owner", user.Id))
	}
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[]", "the first load")
	save(t, b.app, recs[7], "title", "seven")
	frameWith(t, page.frames, "rows[7=seven]", "a new text")
	save(t, b.app, recs[7], "count", 1000)
	frameWith(t, page.frames, fmt.Sprintf("rows[%d=seven]", smallList+9), "a new sort value")
}

// TestMountList_NoSignal: SQL that goes around PocketBase sends no signal. A
// page that opens shows this change, also when another page has the list.
func TestMountList_NoSignal(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx)) }
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	user, token := b.user(t)
	b.note(t, "title", "one", "owner", user.Id)
	first := b.openAt(t, "rows", token)
	frameWith(t, first.frames, "rows[one]", "the first page")
	if _, err := b.app.DB().NewQuery("UPDATE notes SET title = 'two'").Execute(); err != nil {
		t.Fatal(err)
	}
	second := b.openAt(t, "rows", token)
	frameWith(t, second.frames, "rows[two]", "the second page")
	frameWith(t, first.frames, "rows[two]", "the first page after it")
}

// TestLive_RecordOfAnOldRule: a job loaded a record before the list rule
// changed, and saves it afterwards. The list has the row.
func TestLive_RecordOfAnOldRule(t *testing.T) {
	a, s := listsApp(t, "tenant = 'a'")
	task := a.addTask(t, a.alice, "one", "a")
	a.tasks.ListRule = types.Pointer("tenant = 'b'")
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	stale := *a.tasks
	stale.ListRule = types.Pointer("tenant = 'a'")
	page := openSeat(t, s, source{name: "l", col: a.tasks}, a.alice)
	page.waitTitles(t, "[]")
	old := core.NewRecord(&stale)
	old.Load(task.FieldsData())
	old.Id = task.Id
	old.MarkAsNotNew()
	save(t, a, old, "tenant", "b")
	page.waitTitles(t, "[one]")
}

// TestLive_ManyChangesAtOnce: a transaction with more rows than one query
// can name leaves the list right.
func TestLive_ManyChangesAtOnce(t *testing.T) {
	a, s := listsApp(t, "")
	page := openSeat(t, s, source{name: "l", col: a.tasks, params: []dbx.Params{{}}, filter: "tenant = 'a'"}, a.alice)
	err := a.RunInTransaction(func(tx core.App) error {
		for i := range maxRecheck + 10 {
			rec := core.NewRecord(a.tasks)
			rec.Set("title", fmt.Sprint("t", i))
			rec.Set("tenant", "a")
			if err := tx.Save(rec); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := min(maxRecheck+10, s.cfg.MaxRows)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		page.mu.Lock()
		got := len(page.rows)
		page.mu.Unlock()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the page has %d rows, want %d", got, want)
		}
	}
}
