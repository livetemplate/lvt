package lvtpb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/ozzo-validation/v4"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// The types that lvt gen store writes for the collections of newStoreApp.
type noteUser struct {
	ID       string `json:"id,omitempty"`
	Username string `json:"username"`
}

type note struct {
	ID     string `json:"id,omitempty"`
	Title  string `json:"title"`
	Done   bool   `json:"done"`
	Count  int    `json:"count"`
	List   string `json:"list"`
	Owner  string `json:"owner"`
	Team   string `json:"team"`
	Expand struct {
		Owner *noteUser `json:"owner"`
	} `json:"expand,omitzero"`
}

var notes = struct {
	Table[note]
	ID        Field[string]
	Title     Field[string]
	Done      Field[bool]
	Count     Number[int]
	List      Field[string]
	Owner     Field[string]
	WithOwner With
}{Table[note]{"notes"}, "id", "title", "done", Number[int]{"count"}, "list", "owner", "owner"}

// newStoreApp serves pages over the collections notes and note_teams. rule is
// each rule of the notes.
func newStoreApp(t testing.TB, rule string, pages map[string]any) *boardServer {
	t.Helper()
	b := newBoardServer(t, "users", listConfig(pages))
	b.addNotes(t)
	b.setRule(t, rule)
	return b
}

func (b *boardServer) addNotes(t testing.TB) {
	t.Helper()
	users, err := b.app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	teams := core.NewBaseCollection("note_teams")
	teams.Fields.Add(&core.TextField{Name: "name"}, &core.RelationField{Name: "members", CollectionId: users.Id, MaxSelect: 99})
	if err := b.app.Save(teams); err != nil {
		t.Fatal(err)
	}
	col := core.NewBaseCollection("notes")
	col.Fields.Add(&core.TextField{Name: "title", Required: true}, &core.BoolField{Name: "done"},
		&core.NumberField{Name: "count", OnlyInt: true}, &core.TextField{Name: "list"},
		&core.RelationField{Name: "owner", CollectionId: users.Id, MaxSelect: 1},
		&core.RelationField{Name: "team", CollectionId: teams.Id, MaxSelect: 1})
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
}

// setRule gives the notes one rule for all that a user can do.
func (b *boardServer) setRule(t testing.TB, rule string) {
	t.Helper()
	col, err := b.app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	col.ListRule, col.ViewRule, col.CreateRule, col.UpdateRule, col.DeleteRule = &rule, &rule, &rule, &rule, &rule
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
}

// note saves a note as a job or the dashboard does. fields are names and values.
func (b *boardServer) note(t testing.TB, fields ...any) *core.Record {
	t.Helper()
	col, err := b.app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	for i := 0; i < len(fields); i += 2 {
		rec.Set(fields[i].(string), fields[i+1])
	}
	if err := b.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	return rec
}

func showNotes(found []note, err error) ([]string, error) {
	var out []string
	for _, n := range found {
		text := n.Title
		if n.Done {
			text += "*"
		}
		if n.Expand.Owner != nil {
			text += "@" + n.Expand.Owner.Username
		}
		out = append(out, text)
	}
	return out, err
}

const ownRows = "@request.auth.id != '' && owner = @request.auth.id"

// TestTyped: a page finds, creates, changes and deletes records as Go types,
// under the rules of the collection.
func TestTyped(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		return showNotes(notes.Find(ctx, notes.List.Is("a"), Filter("title !~ {:no}", dbx.Params{"no": "hidden"}),
			Filter("title != {:no} || done = true", dbx.Params{"no": "x"}), notes.Done.Up(), notes.Title.Down(), notes.WithOwner, Limit(3)))
	}
	var step func(ctx *livetemplate.Context) error
	c.act = func(ctx *livetemplate.Context) error { return step(ctx) }
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	// A create rule that refuses a value which the user must not set.
	col, err := b.app.FindCollectionByNameOrId("notes")
	if err != nil {
		t.Fatal(err)
	}
	col.CreateRule = types.Pointer(ownRows + " && @request.body.done:isset = false")
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
	user, token := b.user(t)
	other, _ := b.user(t)
	b.note(t, "title", "not-mine", "list", "a", "owner", other.Id)
	b.note(t, "title", "different-list", "list", "b", "owner", user.Id)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[]", "the first load")
	name := "@" + user.GetString("username")
	do := func(what, want string, run func(*livetemplate.Context) error) {
		t.Helper()
		step = run
		page.act(t, `{"action":"do","data":{}}`)
		frameWith(t, page.frames, want, what)
	}

	var made note
	do("a create", "rows[one"+name+"]", func(ctx *livetemplate.Context) (err error) {
		made, err = notes.Create(ctx, note{Title: "one", List: "a", Count: 7})
		return err
	})
	if made.ID == "" || made.Owner != user.Id || made.Count != 7 {
		t.Errorf("Create gave %+v", made)
	}
	do("a second create", "rows[two"+name+" one"+name+"]", func(ctx *livetemplate.Context) error {
		_, err := notes.Create(ctx, note{Title: "two", List: "a"})
		return err
	})
	do("an update", "rows[one"+name+" two*"+name+"]", func(ctx *livetemplate.Context) error {
		found, err := notes.Find(ctx, notes.Title.Is("two"))
		if err != nil || len(found) != 1 {
			return fmt.Errorf("found %v, %w", found, err)
		}
		now, err := notes.Update(ctx, found[0].ID, notes.Done.To(true))
		if now.Title != "two" || !now.Done {
			t.Errorf("Update gave %+v", now)
		}
		return err
	})
	do("the error of a field", "Cannot be blank", func(ctx *livetemplate.Context) error {
		_, err := notes.Create(ctx, note{List: "a"})
		if fields := (validation.Errors{}); !errors.As(err, &fields) || fields["title"] == nil {
			t.Errorf("Create without a title gave %v", err)
		}
		return err
	})
	do("a delete", "rows[two*"+name+"]", func(ctx *livetemplate.Context) error { return notes.Delete(ctx, made.ID) })
	do("a record of a different user", "cannot change this record", func(ctx *livetemplate.Context) error {
		recs, err := b.app.FindRecordsByFilter("notes", "title = 'not-mine'", "", 1, 0)
		if err != nil {
			return err
		}
		return notes.Delete(ctx, recs[0].Id)
	})
	b.note(t, "title", "dash", "list", "a", "owner", user.Id)
	frameWith(t, page.frames, "rows[dash"+name+" two*"+name+"]", "a write of the dashboard")
	b.note(t, "title", "aaa", "list", "a", "owner", user.Id)
	b.note(t, "title", "bbb", "list", "a", "owner", user.Id)
	frameWith(t, page.frames, "rows[dash"+name+" bbb"+name+" aaa"+name+"]", "the limit")
	if user, err = b.app.FindRecordById("users", user.Id); err != nil {
		t.Fatal(err)
	}
	user.Set("username", "renamed")
	if err := b.app.Save(user); err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "dash@renamed", "a change of the related record")
}

// TestTypedCopies: a page can change the records that Find gave it. No other
// Find sees that, also not for a record that Find reads with them.
func TestTypedCopies(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		found, err := notes.Find(ctx, notes.WithOwner)
		for i := range found {
			found[i].Title += "-changed"
			if found[i].Expand.Owner != nil {
				found[i].Expand.Owner.Username = "changed"
			}
		}
		if err != nil {
			return nil, err
		}
		return showNotes(notes.Find(ctx, notes.WithOwner))
	}
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	user, token := b.user(t)
	b.note(t, "title", "one", "owner", user.Id)
	want := "rows[one@" + user.GetString("username") + "]"
	first := b.openAt(t, "rows", token)
	frameWith(t, first.frames, want, "the first page")
	second := b.openAt(t, "rows", token)
	frameWith(t, second.frames, want, "the second page")
}

// TestTypedOwnAnswer: the answer to an action has the row that the action
// wrote, also over HTTP, and in each page the change comes one time.
func TestTypedOwnAnswer(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx)) }
	n := 0
	c.act = func(ctx *livetemplate.Context) error {
		n++
		_, err := notes.Create(ctx, note{Title: fmt.Sprint("n", n)})
		return err
	}
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	_, token := b.user(t)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[]", "the first load")
	want := ""
	for i := range 20 {
		want = strings.TrimSpace(want + fmt.Sprint(" n", i+1))
		page.act(t, `{"action":"do","data":{}}`)
		select {
		case frame := <-page.frames:
			if !strings.Contains(string(frame), "rows["+want+"]") {
				t.Fatalf("answer %d is %s, want rows[%s]", i+1, frame, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the action has no answer")
		}
		if sent, _ := page.sent(150 * time.Millisecond); len(sent) > 0 {
			t.Errorf("after answer %d, the page got also %s", i+1, sent)
		}
	}
}

// TestTypedRules: rows go away when the user may not see them any more.
func TestTypedRules(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx)) }
	b := newStoreApp(t, "team.members.id ?= @request.auth.id", map[string]any{"rows": c})
	user, token := b.user(t)
	teams, err := b.app.FindCollectionByNameOrId("note_teams")
	if err != nil {
		t.Fatal(err)
	}
	team := core.NewRecord(teams)
	team.Set("members", []string{user.Id})
	if err := b.app.Save(team); err != nil {
		t.Fatal(err)
	}
	b.note(t, "title", "ours", "team", team.Id)
	b.note(t, "title", "of-nobody")
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[ours]", "the first load")

	save(t, b.app, team, "members", []string{})
	frameWith(t, page.frames, "rows[]", "the user left the team")
	save(t, b.app, team, "members", []string{user.Id})
	frameWith(t, page.frames, "rows[ours]", "the user came back")
	b.setRule(t, "title = 'of-nobody'")
	frameWith(t, page.frames, "rows[of-nobody]", "a different rule")
	b.setRule(t, "@request.auth.verified = true")
	frameWith(t, page.frames, "rows[]", "a rule about the user")
	if user, err = b.app.FindRecordById("users", user.Id); err != nil {
		t.Fatal(err)
	}
	user.SetVerified(true)
	if err := b.app.Save(user); err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "rows[ours of-nobody]", "the user has the right")
	user.SetVerified(false)
	if err := b.app.Save(user); err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "rows[]", "the user lost the right")

	// A rule with the time: each Find reads all.
	soon := types.NowDateTime().Add(1500 * time.Millisecond)
	b.setRule(t, "title = 'of-nobody' || @now < '"+soon.String()+"'")
	frameWith(t, page.frames, "rows[ours of-nobody]", "a rule with the time")
	time.Sleep(time.Until(soon.Time()) + 100*time.Millisecond)
	second := b.openAt(t, "rows", token)
	frameWith(t, second.frames, "rows[of-nobody]", "a new page after the time")
	frameWith(t, page.frames, "rows[of-nobody]", "the open page then")
}

// TestTypedAsync: Find in the work of Async reads as the user of the page, and
// the work runs again after a change.
func TestTypedAsync(t *testing.T) {
	c := &asyncPage{}
	b := newStoreApp(t, ownRows, map[string]any{"rows": c})
	one, token := b.user(t)
	two, token2 := b.user(t)
	b.note(t, "title", "first", "owner", one.Id)
	b.note(t, "title", "second", "owner", two.Id)
	pageOne, pageTwo := b.openAt(t, "rows", token), b.openAt(t, "rows", token2)
	frameWith(t, pageOne.frames, "rows[first]", "one user")
	frameWith(t, pageTwo.frames, "rows[second]", "the other user")
	b.note(t, "title", "third", "owner", one.Id)
	frameWith(t, pageOne.frames, "rows[first third]", "a change")
	noFrame(t, pageTwo.frames, "a change of a different user")
}

type asyncPage struct{ PageOf[listState] }

func (c *asyncPage) Mount(s listState, ctx *livetemplate.Context) (listState, error) {
	livetemplate.Async(ctx, func(ctx context.Context) ([]string, error) {
		return showNotes(notes.Find(ctx))
	}, func(s listState, texts []string, err error) (listState, error) {
		s.Shows = "rows[" + strings.Join(texts, " ") + "]"
		return s, err
	})
	return s, nil
}

// TestTypedNoPage: in a job, which has no page and no user, the store reads
// and writes nothing.
func TestTypedNoPage(t *testing.T) {
	ctx := t.Context()
	if _, err := notes.Find(ctx); !errors.Is(err, errNoPage) {
		t.Errorf("Find gave %v", err)
	}
	if _, err := notes.Create(ctx, note{Title: "x"}); !errors.Is(err, errNoPage) {
		t.Errorf("Create gave %v", err)
	}
	if _, err := notes.Update(ctx, "x", notes.Done.To(true)); !errors.Is(err, errNoPage) {
		t.Errorf("Update gave %v", err)
	}
	if err := notes.Delete(ctx, "x"); !errors.Is(err, errNoPage) {
		t.Errorf("Delete gave %v", err)
	}
}

// TestTypedTwoApps: two apps in one process have the same collections and
// the same user id, and each page has the rows of its app only.
func TestTypedTwoApps(t *testing.T) {
	var pages [2]*openPage
	var apps [2]*boardServer
	var ctrls [2]*listPage
	for i := range apps {
		c := &listPage{}
		c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx)) }
		ctrls[i] = c
		b := newStoreApp(t, "@request.auth.id != ''", map[string]any{"rows": c})
		apps[i] = b
		users, err := b.app.FindCollectionByNameOrId("users")
		if err != nil {
			t.Fatal(err)
		}
		user := core.NewRecord(users)
		user.Id = "sameuserid00001"
		user.SetEmail("same@example.com")
		user.Set("username", "same")
		givePassword(user)
		if err := b.app.Save(user); err != nil {
			t.Fatal(err)
		}
		token, err := user.NewAuthToken()
		if err != nil {
			t.Fatal(err)
		}
		pages[i] = b.openAt(t, "rows", token)
		frameWith(t, pages[i].frames, "rows[]", "the first load")
	}
	t.Cleanup(func() { // each app waits for the end of all lists of the process
		_, _ = pages[0].c.Close(), pages[1].c.Close()
	})
	runs := ctrls[1].runs.Load()
	apps[0].note(t, "title", "only-here")
	frameWith(t, pages[0].frames, "rows[only-here]", "the app of the write")
	noFrame(t, pages[1].frames, "the other app")
	if got := ctrls[1].runs.Load(); got != runs {
		t.Errorf("Mount of the other app ran %d times", got-runs)
	}
}

// TestOldCopy: a job read a record before it moved to a different list, and
// saves its old copy afterwards. Both lists are right.
func TestOldCopy(t *testing.T) {
	pages := map[string]any{}
	for _, list := range []string{"a", "b"} {
		c := &listPage{}
		c.read = func(ctx *livetemplate.Context) ([]string, error) {
			return showNotes(notes.Find(ctx, notes.List.Is(list)))
		}
		pages["list"+list] = c
	}
	b := newStoreApp(t, "", pages)
	rec := b.note(t, "title", "moves", "list", "a")
	inA, inB := b.openAt(t, "lista", ""), b.openAt(t, "listb", "")
	frameWith(t, inA.frames, "rows[moves]", "list a")
	frameWith(t, inB.frames, "rows[]", "list b")
	old, err := b.app.FindRecordById("notes", rec.Id)
	if err != nil {
		t.Fatal(err)
	}
	save(t, b.app, rec, "list", "b")
	frameWith(t, inA.frames, "rows[]", "list a after the move")
	frameWith(t, inB.frames, "rows[moves]", "list b after the move")
	save(t, b.app, old, "title", "back")
	frameWith(t, inA.frames, "rows[back]", "list a after the old copy")
	frameWith(t, inB.frames, "rows[]", "list b after the old copy")
}

// TestCreate_Owner: Create gives a relation to the user only where the create
// rule asks for it. The other relations stay empty.
func TestCreate_Owner(t *testing.T) {
	type task struct {
		ID       string `json:"id,omitempty"`
		Owner    string `json:"owner"`
		Assignee string `json:"assignee"`
	}
	for rule, filled := range map[string]bool{
		"":                         false,
		"@request.auth.id != ''":   false,
		"owner = @request.auth.id": true,
		"@request.auth.id = owner": true,
		"@request.auth.id != '' && @request.body.owner = @request.auth.id": true,
		"owner = @request.auth.id || @request.auth.id != ''":               false,
		"owner != @request.auth.id":                                        false,
	} {
		t.Run(rule, func(t *testing.T) {
			c := &listPage{}
			c.read = func(*livetemplate.Context) ([]string, error) { return nil, nil }
			b := newStoreApp(t, "", map[string]any{"rows": c})
			users, err := b.app.FindCollectionByNameOrId("users")
			if err != nil {
				t.Fatal(err)
			}
			col := core.NewBaseCollection("board")
			for _, name := range []string{"owner", "assignee"} {
				col.Fields.Add(&core.RelationField{Name: name, CollectionId: users.Id, MaxSelect: 1})
			}
			col.CreateRule = &rule
			if err := b.app.Save(col); err != nil {
				t.Fatal(err)
			}
			user, token := b.user(t)
			page := b.openAt(t, "rows", token)
			frameWith(t, page.frames, "rows[]", "the first load")
			var made task
			if err := b.inAction(t, c, page, func(ctx *livetemplate.Context) (err error) {
				made, err = Table[task]{"board"}.Create(ctx, task{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			want := ""
			if filled {
				want = user.Id
			}
			if made.Owner != want || made.Assignee != "" {
				t.Errorf("owner is %q and assignee %q, want %q and none", made.Owner, made.Assignee, want)
			}
		})
	}
}
