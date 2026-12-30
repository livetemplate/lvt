package lvtpb

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// team adds a team of the notes with these members.
func (b *boardServer) team(t testing.TB, name string, members ...*core.Record) *core.Record {
	t.Helper()
	col, err := b.app.FindCollectionByNameOrId("note_teams")
	if err != nil {
		t.Fatal(err)
	}
	team := core.NewRecord(col)
	team.Set("name", name)
	var ids []string
	for _, m := range members {
		ids = append(ids, m.Id)
	}
	team.Set("members", ids)
	if err := b.app.Save(team); err != nil {
		t.Fatal(err)
	}
	return team
}

// notesPage is a page whose Mount shows the notes that it finds with how.
func notesPage(how ...finder) *listPage {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx, how...)) }
	return c
}

// TestLostRight_ManageRule: PocketBase shows a hidden email to a person whom
// the manage rule names. It goes away from an open page when this right does.
func TestLostRight_ManageRule(t *testing.T) {
	type person struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		found, err := Table[person]{"users"}.Find(ctx, Filter("username ~ 'race'"))
		var out []string
		for _, p := range found {
			out = append(out, p.Email+"/")
		}
		return out, err
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	boss, token := b.user(t)
	other, _ := b.user(t)
	team := b.team(t, "red", boss)
	users, err := b.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.ListRule, users.ViewRule = types.Pointer(""), types.Pointer("")
	users.ManageRule = types.Pointer("@collection.note_teams.members.id ?= @request.auth.id")
	if err := b.app.Save(users); err != nil {
		t.Fatal(err)
	}
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, other.Email(), "the page of the manager")
	save(t, b.app, team, "members", []string{})
	var last string
	for frame := range strings.SplitSeq(pageText(page, time.Second), "\n") {
		if strings.Contains(frame, "rows[") {
			last = frame
		}
	}
	if last == "" || strings.Contains(last, other.Email()) {
		t.Errorf("after the manager left the team, the page has %q", last)
	}
}

// TestLostRight_AuthAlias: the collection that a rule reads through the user
// can have any name, also one that PocketBase gives to a table in its query.
func TestLostRight_AuthAlias(t *testing.T) {
	for _, name := range []string{"users_role", "job_titles"} {
		t.Run(name, func(t *testing.T) {
			b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
			roles := core.NewBaseCollection(name)
			roles.Fields.Add(&core.BoolField{Name: "admin"})
			if err := b.app.Save(roles); err != nil {
				t.Fatal(err)
			}
			users, err := b.app.FindCollectionByNameOrId("users")
			if err != nil {
				t.Fatal(err)
			}
			users.Fields.Add(&core.RelationField{Name: "role", CollectionId: roles.Id, MaxSelect: 1})
			if err := b.app.Save(users); err != nil {
				t.Fatal(err)
			}
			role := core.NewRecord(roles)
			save(t, b.app, role, "admin", true)
			user, token := b.user(t)
			save(t, b.app, user, "role", role.Id)
			b.note(t, "title", "secret")
			b.setRule(t, "@request.auth.role.admin = true")
			page := b.openAt(t, "rows", token)
			frameWith(t, page.frames, "rows[secret]", "the page of the admin")
			save(t, b.app, role, "admin", false)
			frameWith(t, page.frames, "rows[]", "the admin lost the role")
		})
	}
}

// TestLostRight_Strftime: strftime without a time value is the time of now.
func TestLostRight_Strftime(t *testing.T) {
	b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
	end := time.Now().UTC().Add(2 * time.Second)
	b.setRule(t, "title = 'always' || strftime('%Y-%m-%d %H:%M:%S') < '"+end.Format("2006-01-02 15:04:05")+"'")
	b.note(t, "title", "expires")
	b.note(t, "title", "always")
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[expires always]", "the first load")
	time.Sleep(time.Until(end) + 50*time.Millisecond)
	b.note(t, "title", "always")
	frameWith(t, page.frames, "rows[always always]", "a change after the time")
}

const teamRule = "team.members.id ?= @request.auth.id"

// TestLostRight_OldCopy: the record of the team does not know what an update
// changes: a job saves it two times, or it saves a copy from before.
func TestLostRight_OldCopy(t *testing.T) {
	b := newStoreApp(t, teamRule, map[string]any{"rows": notesPage()})
	user, token := b.user(t)
	team := b.team(t, "red")
	b.note(t, "title", "one", "team", team.Id)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[]", "the first load")

	first := loaded(t, b.app, team)
	old := loaded(t, b.app, team)
	save(t, b.app, first, "members", []string{user.Id})
	frameWith(t, page.frames, "rows[one]", "the user joins")
	save(t, b.app, first, "members", []string{})
	frameWith(t, page.frames, "rows[]", "the same copy takes the user out")

	save(t, b.app, first, "members", []string{user.Id})
	frameWith(t, page.frames, "rows[one]", "the user joins again")
	save(t, b.app, old, "name", "blue")
	frameWith(t, page.frames, "rows[]", "a copy from before the user joined")

	err := b.app.RunInTransaction(func(tx core.App) error {
		rec, err := tx.FindRecordById("note_teams", team.Id)
		if err != nil {
			return err
		}
		rec.Set("members", []string{user.Id})
		if err := tx.Save(rec); err != nil {
			return err
		}
		rec.Set("name", "green")
		return tx.Save(rec)
	})
	if err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "rows[one]", "two saves of one copy in a transaction")
	if n := len(b.s.updates.done) + len(b.s.updates.running); n != 0 {
		t.Errorf("%d updates stay in the memory", n)
	}
}

func loaded(t *testing.T, app core.App, rec *core.Record) *core.Record {
	t.Helper()
	now, err := app.FindRecordById(rec.Collection().Id, rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	return now
}

// TestLostRight_ManyUpdates: updates of one team at the same time from old
// copies. In the end, the page is right.
func TestLostRight_ManyUpdates(t *testing.T) {
	b := newStoreApp(t, teamRule, map[string]any{"rows": notesPage()})
	user, token := b.user(t)
	team := b.team(t, "red", user)
	b.note(t, "title", "one", "team", team.Id)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[one]", "the first load")
	has := true
	for round := range 40 {
		done := make(chan error)
		for _, members := range [][]string{{user.Id}, {}} {
			rec := loaded(t, b.app, team)
			rec.Set("members", members)
			rec.Set("name", fmt.Sprint("n", round))
			go func() { done <- b.app.Save(rec) }()
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		settleLists(t, b.s)
		now := len(loaded(t, b.app, team).GetStringSlice("members")) == 1
		if got := strings.Contains(b.get(t, "rows", token), "rows[one]"); got != now {
			t.Fatalf("round %d: a new page has the note: %v, want %v", round, got, now)
		}
		has = now
		b.s.lists.mu.Lock()
		open := maps.Clone(b.s.lists.m)
		b.s.lists.mu.Unlock()
		for key, l := range open {
			if rows, _ := listRows(l); (len(rows) == 1) != has {
				t.Fatalf("round %d: the open list %s has %d rows, and the user is in the team: %v", round, key, len(rows), has)
			}
		}
	}
}

func listRows(l *liveList) ([]Row, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rows, l.more
}

// TestSecondCollection_Reads: a change in a second collection reads no row
// again, if it gives the page the same rows.
func TestSecondCollection_Reads(t *testing.T) {
	b := newStoreApp(t, teamRule, map[string]any{"rows": notesPage(notes.WithOwner)})
	user, token := b.user(t)
	other, _ := b.user(t)
	team := b.team(t, "red", user)
	for i := range 5 {
		b.note(t, "title", fmt.Sprint("n", i), "team", team.Id)
	}
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[n0 n1 n2 n3 n4]", "the first load")
	settleLists(t, b.s)
	var rows atomic.Int64
	b.app.OnRecordEnrich("notes").BindFunc(func(e *core.RecordEnrichEvent) error {
		rows.Add(1)
		return e.Next()
	})
	var looks atomic.Int64
	db := b.app.ConcurrentDB().(*dbx.DB)
	db.QueryLogFunc = func(_ context.Context, _ time.Duration, sql string, _ *sql.Rows, _ error) {
		if strings.Contains(sql, "`notes`") {
			looks.Add(1)
		}
	}
	t.Cleanup(func() { db.QueryLogFunc = nil })
	step := func(what string, wantLooks int64, change func()) {
		t.Helper()
		looks.Store(0)
		change()
		settleLists(t, b.s)
		if rows.Load() != 0 || looks.Load() != wantLooks {
			t.Errorf("%s: the page reads %d rows and looks at the notes %d times, want 0 and %d", what, rows.Load(), looks.Load(), wantLooks)
		}
	}
	step("a field that no rule reads", 0, func() { save(t, b.app, team, "name", "blue") })
	step("one more member", 1, func() { save(t, b.app, team, "members", []string{user.Id, other.Id}) })
	step("a team of nobody", 1, func() { b.team(t, "green") })
	save(t, b.app, team, "members", []string{other.Id})
	frameWith(t, page.frames, "rows[]", "the user left")
}
