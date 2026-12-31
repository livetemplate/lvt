package lvtpb

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// change changes a collection and saves it.
func (b *boardServer) change(t testing.TB, name string, f func(*core.Collection)) {
	t.Helper()
	col, err := b.app.FindCollectionByNameOrId(name)
	if err != nil {
		t.Fatal(err)
	}
	f(col)
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
}

// TestOpenPage_OlderCopyWaits: a transaction gives the user a right. An older
// copy of the team waits for it, and its save takes the right back.
func TestOpenPage_OlderCopyWaits(t *testing.T) {
	b := newStoreApp(t, teamRule, map[string]any{"rows": notesPage()})
	user, token := b.user(t)
	team := b.team(t, "red")
	b.note(t, "title", "secret", "team", team.Id)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[]", "the first load")
	seen := 0
	for round := range 4 {
		old := loaded(t, b.app, team)
		old.Set("name", fmt.Sprint("n", round))
		wrote, done := make(chan struct{}), make(chan error)
		go func() {
			done <- b.app.RunInTransaction(func(tx core.App) error {
				rec := loaded(t, tx, team)
				rec.Set("members", []string{user.Id})
				defer time.Sleep(100 * time.Millisecond)
				defer close(wrote)
				return tx.Save(rec)
			})
		}()
		<-wrote
		go func() { // the list reads the right during this one
			done <- b.app.RunInTransaction(func(core.App) error { time.Sleep(200 * time.Millisecond); return nil })
		}()
		time.Sleep(20 * time.Millisecond)
		go func() { done <- b.app.Save(old) }()
		for range 3 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if len(loaded(t, b.app, team).GetStringSlice("members")) == 0 {
			seen++
		} else { // the older copy was first
			save(t, b.app, loaded(t, b.app, team), "members", []string{})
		}
		settleLists(t, b.s)
		for key, l := range b.openLists() {
			if rows, _ := listRows(l); len(rows) != 0 {
				t.Fatalf("round %d: the open list %s has %d rows, and the user is in no team", round, key, len(rows))
			}
		}
	}
	if seen == 0 {
		t.Error("the older copy never waited, so this run shows nothing")
	}
}

func (b *boardServer) openLists() map[string]*liveList {
	b.s.lists.mu.Lock()
	defer b.s.lists.mu.Unlock()
	return maps.Clone(b.s.lists.m)
}

// TestOpenPage_NewField: while the page is open, the users get a new field, a
// rule reads it, and the user gets the right and loses it.
func TestOpenPage_NewField(t *testing.T) {
	b := newStoreApp(t, "title != 'secret'", map[string]any{"rows": notesPage()})
	roles := core.NewBaseCollection("roles")
	roles.Fields.Add(&core.BoolField{Name: "admin"})
	if err := b.app.Save(roles); err != nil {
		t.Fatal(err)
	}
	role := core.NewRecord(roles)
	save(t, b.app, role, "admin", true)
	user, token := b.user(t)
	b.note(t, "title", "open")
	b.note(t, "title", "secret")
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[open]", "the first load")
	b.change(t, "users", func(users *core.Collection) {
		users.Fields.Add(&core.RelationField{Name: "role", CollectionId: roles.Id, MaxSelect: 1})
	})
	b.setRule(t, "title != 'secret' || @request.auth.role.admin = true")
	settleLists(t, b.s)
	save(t, b.app, loaded(t, b.app, user), "role", role.Id)
	frameWith(t, page.frames, "rows[open secret]", "the user is an admin")
	save(t, b.app, role, "admin", false)
	frameWith(t, page.frames, "rows[open]", "the user is no admin any more")

	// The collection of the users gets a different name, so a page that signs in
	// at the old name has no user any more.
	save(t, b.app, role, "admin", true)
	frameWith(t, page.frames, "rows[open secret]", "the user is an admin again")
	b.change(t, "users", func(users *core.Collection) { users.Name = "people" })
	b.note(t, "title", "last")
	if got := pageText(page, time.Second); !strings.HasSuffix(got, "CLOSED") {
		t.Errorf("the page of a user without a sign-in is open, with %q", got)
	}
}

// TestOpenPage_ReadForTheUser: a list reads its new user again, and with it a
// change that has no signal yet. The page gets this change too.
func TestOpenPage_ReadForTheUser(t *testing.T) {
	b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
	user, token := b.user(t)
	note := b.note(t, "title", "one")
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[one]", "the first load")
	settleLists(t, b.s)
	if _, err := b.app.DB().Update("notes", dbx.Params{"title": "two"}, dbx.HashExp{"id": note.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	for _, l := range b.openLists() {
		l.c.mu.Lock()
		l.c.setUser(loaded(t, b.app, user), false)
		l.c.mu.Unlock()
	}
	frameWith(t, page.frames, "rows[two]", "the read for the user")
}

// TestOpenPage_ListRuleBehindAFilter: PocketBase adds the list rule of each
// collection that a filter reaches. The page follows a change of this rule, and
// of what it reads.
func TestOpenPage_ListRuleBehindAFilter(t *testing.T) {
	for _, filter := range []string{"team.members.username ?~ 'race'", "team.members.id ?~ 'a' || team.members.id ?!~ 'a'", "@request.auth.username ~ 'race'"} {
		t.Run(filter, func(t *testing.T) {
			b := newStoreApp(t, "", map[string]any{"rows": notesPage(Filter(filter))})
			for _, name := range []string{"users", "note_teams"} {
				b.change(t, name, func(col *core.Collection) { col.ListRule = types.Pointer("") })
			}
			user, token := b.user(t)
			b.note(t, "title", "one", "team", b.team(t, "red", user).Id)
			page := b.openAt(t, "rows", token)
			frameWith(t, page.frames, "rows[one]", "the first load")
			b.change(t, "users", func(col *core.Collection) { col.ListRule = types.Pointer("verified = true") })
			frameWith(t, page.frames, "rows[]", "the list rule of the users is stricter")
			save(t, b.app, loaded(t, b.app, user), "verified", true)
			frameWith(t, page.frames, "rows[one]", "the user is verified")
			save(t, b.app, loaded(t, b.app, user), "verified", false)
			frameWith(t, page.frames, "rows[]", "the user is not verified any more")
		})
	}
}

// TestOpenPage_ShowMoreBesideOthers: two pages show one list under two names.
// "Show more" on one of them gives it the longer list, and runs only its Mount.
func TestOpenPage_ShowMoreBesideOthers(t *testing.T) {
	file := func(name string) *fstest.MapFile {
		return &fstest.MapFile{Data: []byte(strings.Replace(listText, "{{.Shows}}", "{{.Shows}} {{len .Live."+name+"}} of "+name, 1))}
	}
	one, two := &listPage{}, &listPage{}
	for _, c := range []*listPage{one, two} {
		c.read = func(*livetemplate.Context) ([]string, error) { return nil, nil }
	}
	b := newBoardServer(t, "users", func(cfg *Config) {
		cfg.Pages = fs.FS(fstest.MapFS{"one.tmpl": file("open"), "two.tmpl": file("todo")})
		cfg.Live = Queries{"open": Query("notes").Filter("done = false").PageSize(2), "todo": Query("notes").Filter("done = false").PageSize(2)}
		cfg.Controllers = map[string]any{"one": one, "two": two}
	})
	b.addNotes(t)
	b.setRule(t, "")
	for i := range 6 {
		b.note(t, "title", fmt.Sprint("n", i))
	}
	first, second, third := b.openAt(t, "one", ""), b.openAt(t, "two", ""), b.openAt(t, "two", "")
	for _, p := range []*openPage{first, second, third} {
		frameWith(t, p.frames, `"2"`, "the first load")
	}
	runs := one.runs.Load() + two.runs.Load()
	third.act(t, `{"action":"show-more","data":{"list":"todo"}}`)
	frameWith(t, third.frames, `"4"`, "Show more")
	third.act(t, `{"action":"show-more","data":{"list":"todo"}}`)
	frameWith(t, third.frames, `"6"`, "Show more again")
	if got := one.runs.Load() + two.runs.Load() - runs; got != 2 {
		t.Errorf("two clicks ran Mount %d times", got)
	}
	b.note(t, "title", "n6", "done", true)
	save(t, b.app, b.note(t, "title", "n7"), "done", true)
	settleLists(t, b.s)
	_ = pageText(third, 200*time.Millisecond)
	rec, err := b.app.FindFirstRecordByData("notes", "title", "n5")
	if err != nil {
		t.Fatal(err)
	}
	save(t, b.app, rec, "done", true)
	frameWith(t, third.frames, `"5"`, "a change in the longer list")
}

// connectPage reads in OnConnect too, which core does not run again.
type connectPage struct {
	listPage
	found chan string
}

func (c *connectPage) OnConnect(s listState, ctx *livetemplate.Context) (listState, error) {
	c.found <- findWrapped(ctx, "in OnConnect")
	return s, nil
}

func findWrapped(ctx context.Context, title string) string {
	ctx, stop := context.WithTimeout(ctx, time.Minute)
	defer stop()
	return fmt.Sprint(showNotes(notes.Find(ctx, notes.Title.Is(title))))
}

// TestOpenPage_NoListForOneRead: lvtpb keeps a list only for what core reads
// again. An action that wraps its ctx, and OnConnect, read the database once.
func TestOpenPage_NoListForOneRead(t *testing.T) {
	c := &connectPage{found: make(chan string, 1)}
	c.read = notesPage().read
	b := newStoreApp(t, "", map[string]any{"rows": c})
	b.note(t, "title", "in OnConnect")
	b.note(t, "title", "in the action")
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[in OnConnect in the action]", "the first load")
	if got := <-c.found; got != "[in OnConnect] <nil>" {
		t.Errorf("OnConnect finds %s", got)
	}
	wantLists(t, b.s, 1, "after OnConnect")
	err := b.inAction(t, &c.listPage, page, func(ctx *livetemplate.Context) error {
		if got := findWrapped(ctx, "in the action"); got != "[in the action] <nil>" {
			t.Errorf("the action finds %s", got)
		}
		if got := len(b.openLists()); got != 1 {
			t.Errorf("during the action, %d lists are open, want 1", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestOpenPage_FilterWithAComment: a comment, or brackets that do not fit, in
// one filter cannot change what a different filter does.
func TestOpenPage_FilterWithAComment(t *testing.T) {
	c := notesPage()
	b := newStoreApp(t, "", map[string]any{"rows": c})
	b.note(t, "title", "open")
	b.note(t, "title", "done", "done", true)
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[open done*]", "the first load")
	err := b.inAction(t, c, page, func(ctx *livetemplate.Context) error {
		for _, text := range []string{"done = true // only the done ones", "done = true // ) || (id != ''", "// all\ndone = true\n// end", "done = true || title = 'none'"} {
			for _, how := range [][]finder{{Filter(text), notes.Title.Is("open")}, {notes.Title.Is("open"), Filter(text)}} {
				if found, err := showNotes(notes.Find(ctx, how...)); err != nil || len(found) != 0 {
					t.Errorf("%q with a second filter finds %v, %v", text, found, err)
				}
			}
			if found, err := showNotes(notes.Find(ctx, Filter(text))); err != nil || fmt.Sprint(found) != "[done*]" {
				t.Errorf("%q finds %v, %v", text, found, err)
			}
		}
		if found, err := notes.Find(ctx, Filter("done = true) || (id != ''")); err == nil {
			t.Errorf("a filter with wrong brackets finds %v", found)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestOpenPage_PanicInATransaction: it leaves nothing in the memory, and the
// page still gets the next changes.
func TestOpenPage_PanicInATransaction(t *testing.T) {
	c := notesPage()
	b := newStoreApp(t, "team = '' || team.name != 'gone'", map[string]any{"rows": c})
	team := b.team(t, "red")
	b.note(t, "title", "one", "team", team.Id)
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[one]", "the first load")
	for _, inside := range []bool{true, false} {
		c.act = func(ctx *livetemplate.Context) error {
			if !inside { // a hook of the app after the write
				_, err := notes.Create(ctx, note{Title: "panic"})
				return errors.New(fmt.Sprint("no panic: ", err))
			}
			return b.app.RunInTransaction(func(tx core.App) error {
				if _, err := notes.Create(InTransaction(ctx, tx), note{Title: "in the panic"}); err != nil {
					return err
				}
				save(t, tx, loaded(t, tx, team), "name", "gone")
				panic("a fault of the app")
			})
		}
		id := b.app.OnRecordCreateExecute("notes").BindFunc(func(e *core.RecordEvent) error {
			if e.Record.GetString("title") == "panic" {
				panic("a fault of a hook")
			}
			return e.Next()
		})
		page.act(t, `{"action":"do","data":{}}`)
		frameWith(t, page.frames, `"success":false`, "the panic")
		b.app.OnRecordCreateExecute("notes").Unbind(id)
	}
	b.s.writing.Range(func(rec, _ any) bool { t.Errorf("the write of %v stays in the memory", rec); return true })
	b.note(t, "title", "two")
	frameWith(t, page.frames, "rows[one two]", "a write after the panic")
	save(t, b.app, loaded(t, b.app, team), "name", "gone")
	frameWith(t, page.frames, "rows[two]", "an update of the team")
}

// TestOpenPage_ManageRuleOfARequest: a manage rule that reads the request does
// not count on a page, which has none. So it shows no hidden email but the own.
func TestOpenPage_ManageRuleOfARequest(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		people, err := c.As(ctx).Find("users", "username ~ 'race'")
		if err != nil {
			return nil, err
		}
		var out []string
		for _, row := range people {
			out = append(out, fmt.Sprint("list:", row["email"]))
		}
		notes, err := Table[struct {
			Expand struct {
				Owner map[string]any `json:"owner"`
			} `json:"expand"`
		}]{"notes"}.Find(ctx, With("owner"))
		for _, n := range notes {
			out = append(out, fmt.Sprint("owner:", n.Expand.Owner["email"]))
		}
		return out, err
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	other, _ := b.user(t)
	me, token := b.user(t)
	for _, owner := range []*core.Record{other, me} {
		b.note(t, "title", "one", "owner", owner.Id)
	}
	for rule, all := range map[string]bool{"@request.headers.x_app != 'page'": false, "@request.query.x != 'page'": false, "@request.auth.id != ''": true} {
		b.change(t, "users", func(users *core.Collection) {
			users.ListRule, users.ViewRule, users.ManageRule = types.Pointer(""), types.Pointer(""), &rule
		})
		text := pageText(b.openAt(t, "rows", token), 300*time.Millisecond)
		for _, where := range []string{"list:", "owner:"} {
			if !strings.Contains(text, where+me.Email()) {
				t.Errorf("%s: %s does not show the own email: %s", rule, where, text)
			}
			if got := strings.Contains(text, where+other.Email()); got != all {
				t.Errorf("%s: %s shows the email of a different person: %v, want %v", rule, where, got, all)
			}
		}
	}
}

// TestOpenPage_ManageRuleReadsATeam: a manage rule says who sees the emails. If
// a record that it reads changes, the open page shows or hides them.
func TestOpenPage_ManageRuleReadsATeam(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		people, err := c.As(ctx).Find("users", "username ~ 'race'")
		var out []string
		for _, row := range people {
			email, _ := row["email"].(string)
			out = append(out, fmt.Sprint("sees the email: ", email != ""))
		}
		return out, err
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	b.user(t)
	team := b.team(t, "closed")
	b.change(t, "users", func(users *core.Collection) {
		users.ListRule, users.ManageRule = types.Pointer(""), types.Pointer("@collection.note_teams.name ?= 'open'")
	})
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "email: false", "the first load")
	save(t, b.app, team, "name", "open")
	frameWith(t, page.frames, "email: true", "the rule lets the page see the email")
	save(t, b.app, team, "name", "closed")
	frameWith(t, page.frames, "email: false", "the rule hides the email again")
}

// TestUpdate_SavedFields: the hooks learn what an update changed in the
// database, however the app writes.
func TestUpdate_SavedFields(t *testing.T) {
	b := newStoreApp(t, "team = '' || team.name != 'gone'", map[string]any{"rows": notesPage()})
	team := b.team(t, "red")
	b.openAt(t, "rows", "") // so that a rule reads the teams
	settleLists(t, b.s)
	got := make(chan string, 10)
	b.app.OnModelAfterUpdateSuccess("note_teams").BindFunc(func(e *core.ModelEvent) error {
		saved, ok := e.Extra[savedNote].(map[string]bool)
		got <- fmt.Sprint(slices.Sorted(maps.Keys(saved)), ok)
		return e.Next()
	})
	want := func(how string, lines ...string) {
		t.Helper()
		var all []string
		for len(got) > 0 {
			all = append(all, <-got)
		}
		if !slices.Equal(all, lines) {
			t.Errorf("%s: %q, want %q", how, all, lines)
		}
	}
	set := func(app core.App, field string, value any) error {
		rec := loaded(t, app, team)
		rec.Set(field, value)
		return app.Save(rec)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	old := loaded(t, b.app, team)
	must(set(b.app, "name", "blue"))
	want("a save", "[name] true")
	must(b.app.Save(old))
	want("an older copy takes a change back", "[name] true")
	must(set(b.app, "name", "red"))
	want("the same value again", "[] true")

	stop := errors.New("stop")
	for _, end := range []error{nil, stop} {
		err := b.app.RunInTransaction(func(tx core.App) error {
			must(set(tx, "name", fmt.Sprint("n", end)))
			must(tx.RunInTransaction(func(tx core.App) error { return set(tx, "members", []string{}) }))
			must(set(tx, "name", "n2"))
			return end
		})
		if !errors.Is(err, end) {
			t.Fatal(err)
		}
		if end == nil {
			want("a transaction", "[name] true", "[] true", "[name] true")
		} else {
			want("a transaction that fails")
		}
	}

	// A hook of the app fails, or panics, after the write.
	fail := func() error { return stop }
	id := b.app.OnRecordUpdateExecute("note_teams").BindFunc(func(e *core.RecordEvent) error { return errors.Join(e.Next(), fail()) })
	if err := set(b.app, "name", "written"); !errors.Is(err, stop) {
		t.Errorf("a hook that fails: %v", err)
	}
	fail = func() error { panic("a fault of a hook") }
	func() {
		defer func() { _ = recover() }()
		_ = set(b.app, "name", "panic")
	}()
	b.app.OnRecordUpdateExecute("note_teams").Unbind(id)
	want("a hook that fails")

	// A second program writes for some time.
	other, err := dbx.Open("sqlite", b.app.DataDir()+"/data.db")
	must(err)
	defer other.Close()
	held := make(chan struct{})
	go func() {
		_ = other.Transactional(func(tx *dbx.Tx) error {
			_, err := tx.NewQuery("UPDATE note_teams SET name = 'by the other'").Execute()
			close(held)
			time.Sleep(300 * time.Millisecond)
			return err
		})
	}()
	<-held
	team.Set("name", "written") // as it was before the other program wrote
	must(b.app.Save(team))
	want("beside a different program", "[name] true")
}
