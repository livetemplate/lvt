package lvtpb

import (
	"fmt"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// expandPage is a test app whose users have a name and a public flag, where
// a user can view another user only when that user is public, and a page
// for viewer that lists every task with its owner expanded.
func expandPage(t *testing.T, viewer func(a *auditApp) *core.Record, setup func(a *auditApp)) (*auditApp, *testPage) {
	t.Helper()
	a := newAuditApp(t, "")
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	if users.Fields.GetByName("name") == nil {
		users.Fields.Add(&core.TextField{Name: "name"})
	}
	users.Fields.Add(&core.BoolField{Name: "public"})
	users.ViewRule = types.Pointer("public = true || id = @request.auth.id")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	for _, u := range []**core.Record{&a.alice, &a.bob} {
		if *u, err = a.FindRecordById(users, (*u).Id); err != nil {
			t.Fatal(err)
		}
	}
	save(t, a, a.alice, "name", "Alice")
	save(t, a, a.alice, "public", true)
	if setup != nil {
		setup(a)
	}
	_, page := serveLive(t, a, source{name: "tasks", col: a.tasks, expand: []string{"owner"}}, viewer(a))
	return a, page
}

// owners prints each row's title and the name of its expanded owner, or "-"
// when the owner is not expanded.
func (p *testPage) owners() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, r := range p.rows {
		name := "-"
		if exp, ok := r["expand"].(map[string]any); ok {
			if owner, ok := exp["owner"].(map[string]any); ok {
				name = fmt.Sprint(owner["name"])
			}
		}
		out = append(out, fmt.Sprintf("%s:%s", r["title"], name))
	}
	return strings.Join(out, " ")
}

func (p *testPage) waitOwners(t *testing.T, want string) {
	t.Helper()
	p.waitFor(t, p.owners, want)
}

func bob(a *auditApp) *core.Record { return a.bob }

// TestExpand_RelatedChangeUpdatesRow: renaming a related record updates the
// rows that point at it, though the page's own collection did not change.
func TestExpand_RelatedChangeUpdatesRow(t *testing.T) {
	a, page := expandPage(t, bob, func(a *auditApp) { a.addTask(t, a.alice, "t1", "") })
	page.waitOwners(t, "t1:Alice")
	save(t, a, a.alice, "name", "Alice B")
	page.waitOwners(t, "t1:Alice B")
}

// TestExpand_LostAccessRemovesRelated: a related record that the viewer may
// no longer see leaves the row's expand, and comes back when it may again.
// A deleted related record leaves it too, and the row stays.
func TestExpand_LostAccessRemovesRelated(t *testing.T) {
	a, page := expandPage(t, bob, func(a *auditApp) { a.addTask(t, a.alice, "t1", "") })
	page.waitOwners(t, "t1:Alice")
	save(t, a, a.alice, "public", false)
	page.waitOwners(t, "t1:-")
	save(t, a, a.alice, "public", true)
	page.waitOwners(t, "t1:Alice")
	if err := a.Delete(a.alice); err != nil {
		t.Fatal(err)
	}
	page.waitOwners(t, "t1:-")
}

// TestExpand_ViewRuleHides: a related record that the view rule hides from
// the viewer is not in the row at all, and the row still shows.
func TestExpand_ViewRuleHides(t *testing.T) {
	_, page := expandPage(t, bob, func(a *auditApp) {
		save(t, a, a.alice, "public", false)
		a.addTask(t, a.alice, "t1", "")
	})
	page.waitOwners(t, "t1:-")
	page.mu.Lock()
	defer page.mu.Unlock()
	if s := fmt.Sprint(page.rows); strings.Contains(s, "Alice") || strings.Contains(s, "alice@") {
		t.Errorf("a hidden owner reached the page's rows: %s", s)
	}
}

// TestExpand_NestedSelfRelation: a path two relations deep, through a
// relation of the collection to itself, reads the records it reaches and
// rechecks the row when any of them changes. A parent task is both a row
// and a related record of its child.
func TestExpand_NestedSelfRelation(t *testing.T) {
	a := newAuditApp(t, "")
	a.tasks.Fields.Add(&core.RelationField{Name: "parent", CollectionId: a.tasks.Id, MaxSelect: 1})
	a.tasks.ViewRule = types.Pointer("") // a nil view rule lets only superusers expand
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	if users.Fields.GetByName("name") == nil {
		users.Fields.Add(&core.TextField{Name: "name"})
	}
	users.ViewRule = types.Pointer("")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	if a.alice, err = a.FindRecordById(users, a.alice.Id); err != nil {
		t.Fatal(err)
	}
	save(t, a, a.alice, "name", "Alice")
	parent := a.addTask(t, a.alice, "parent", "")
	child := a.addTask(t, a.bob, "child", "")
	save(t, a, child, "parent", parent.Id)

	_, page := serveLive(t, a, source{name: "tasks", col: a.tasks, expand: []string{"parent.owner"}}, a.bob)
	show := func() string {
		page.mu.Lock()
		defer page.mu.Unlock()
		var out []string
		for _, r := range page.rows {
			exp, _ := r["expand"].(map[string]any)
			p, _ := exp["parent"].(map[string]any)
			pexp, _ := p["expand"].(map[string]any)
			owner, _ := pexp["owner"].(map[string]any)
			out = append(out, fmt.Sprintf("%s<%v/%v>", r["title"], p["title"], owner["name"]))
		}
		return strings.Join(out, " ")
	}
	page.waitFor(t, show, "parent<<nil>/<nil>> child<parent/Alice>")
	save(t, a, parent, "title", "parent2")
	page.waitFor(t, show, "parent2<<nil>/<nil>> child<parent2/Alice>")
	save(t, a, a.alice, "name", "Alice B")
	page.waitFor(t, show, "parent2<<nil>/<nil>> child<parent2/Alice B>")
}

// TestExpand_RefusedPaths: an expand path must be relation fields, and the
// view rules it reaches must not read the request, which live pages lack.
func TestExpand_RefusedPaths(t *testing.T) {
	a := newAuditApp(t, "")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"title":             `"title" is not a relation field`,
		"ownr":              `"ownr" is not a relation field`,
		"owner.title":       `"title" is not a relation field of "users"`,
		"tasks_via_owner":   "back-relations",
		"owner.a.b.c.d.e.f": "at most 6",
		"owner":             "",
	} {
		_, err := s.expandCollections(a.tasks, []string{path})
		switch {
		case want == "" && err != nil:
			t.Errorf("expand %q: unexpected error %v", path, err)
		case want != "" && (err == nil || !strings.Contains(err.Error(), want)):
			t.Errorf("expand %q: err = %v, want %q", path, err, want)
		}
	}

	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.ViewRule = types.Pointer("id = @request.headers.x_user")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	_, err = s.read(source{name: "tasks", col: a.tasks, expand: []string{"owner"}}, a.alice)
	if err == nil || !strings.Contains(err.Error(), `view rule of "users" uses @request.headers`) {
		t.Errorf("read with a view rule on headers: err = %v", err)
	}
}

// TestLiveClient_RelatedSignals: a change to a related record queues the
// rows that point at it, and the rows being read, whose new values the
// client does not know yet. During a read of the whole list it queues the
// whole list again.
func TestLiveClient_RelatedSignals(t *testing.T) {
	c := newLiveClient(source{expand: []string{"owner.team"}}, nil, []Row{
		{"id": "a", "owner": "u1", "expand": map[string]any{"owner": map[string]any{"id": "u1", "team": []any{"t1"}}}},
		{"id": "b", "owner": "u2"},
	})
	c.signalRelated("u1", nil)
	if ids, _, _ := c.take(); fmt.Sprint(ids) != "[a]" {
		t.Errorf("owner change queued %v, want [a]", ids)
	}
	c.hold([]Row{{"id": "a", "owner": "u1", "expand": map[string]any{"owner": map[string]any{"id": "u1", "team": []any{"t1"}}}}, {"id": "b", "owner": "u2"}})
	c.signalRelated("t1", nil)
	if ids, _, _ := c.take(); fmt.Sprint(ids) != "[a]" {
		t.Errorf("nested team change queued %v, want [a]", ids)
	}
	// "a" is being read now; a change to any related record queues it again.
	c.signalRelated("u9", nil)
	if ids, _, _ := c.take(); fmt.Sprint(ids) != "[a]" {
		t.Errorf("change during a read of a queued %v, want [a]", ids)
	}
	c.hold([]Row{{"id": "b", "owner": "u2"}})
	c.signalRelated("u9", nil)
	if ids, _, how := c.take(); len(ids) != 0 || how == readList {
		t.Errorf("a change no row points at queued %v (how %v)", ids, how)
	}
	c.resyncAll(nil)
	c.take()
	c.signalRelated("u9", nil)
	if _, _, how := c.take(); how != readList {
		t.Error("a related change during a full read did not queue a full read")
	}
}
