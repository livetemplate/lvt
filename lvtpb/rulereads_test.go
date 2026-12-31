package lvtpb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// ruleWorld has notes, teams, users and roles with each kind of field.
type ruleWorld struct {
	*boardServer
	me   *core.Record
	recs map[string][]*core.Record // by collection
	rnd  *rand.Rand
}

func newRuleWorld(t *testing.T) *ruleWorld {
	seed := uint64(time.Now().UnixNano())
	if text := os.Getenv("LVTPB_SEED"); text != "" {
		seed, _ = strconv.ParseUint(text, 10, 64)
	}
	t.Logf("LVTPB_SEED=%d", seed)
	b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
	w := &ruleWorld{boardServer: b, recs: map[string][]*core.Record{}, rnd: rand.New(rand.NewPCG(seed, 7))}
	add := func(name string, fields func(own string) []core.Field) *core.Collection {
		col, err := b.app.FindCollectionByNameOrId(name)
		if err != nil {
			col = core.NewBaseCollection(name)
		}
		col.Fields.Add(fields(col.Id)...)
		col.ListRule = types.Pointer("")
		if err := b.app.Save(col); err != nil {
			t.Fatal(err)
		}
		return col
	}
	to := func(name, id string, most int) core.Field {
		return &core.RelationField{Name: name, CollectionId: id, MaxSelect: most}
	}
	tags := func() core.Field {
		return &core.SelectField{Name: "tags", Values: []string{"a", "b", "c"}, MaxSelect: 3}
	}
	roles := add("roles", func(string) []core.Field {
		return []core.Field{&core.TextField{Name: "name"}, &core.BoolField{Name: "admin"}, &core.GeoPointField{Name: "place"},
			&core.JSONField{Name: "data"}, &core.DateField{Name: "until"}}
	})
	roles.AddIndex("idx_roles_name", false, "name, admin", "")
	roles.AddIndex("idx_roles_part", false, "name", "admin = true")
	if err := b.app.Save(roles); err != nil {
		t.Fatal(err)
	}
	users := add("users", func(string) []core.Field {
		return []core.Field{to("role", roles.Id, 1), to("roles", roles.Id, 9), &core.JSONField{Name: "data"}, &core.GeoPointField{Name: "place"}, tags()}
	})
	teams := add("note_teams", func(own string) []core.Field {
		return []core.Field{to("boss", users.Id, 1), to("above", own, 1), to("role", roles.Id, 1), &core.JSONField{Name: "data"},
			&core.GeoPointField{Name: "place"}, tags(), &core.DateField{Name: "until"}, &core.NumberField{Name: "size"}}
	})
	add("notes", func(own string) []core.Field { return []core.Field{to("parent", own, 1), to("teams", teams.Id, 9)} })
	for _, some := range []struct {
		name string
		n    int
	}{{"roles", 3}, {"users", 4}, {"note_teams", 4}, {"notes", 8}} {
		for range some.n {
			w.add(t, some.name)
		}
	}
	w.me = w.recs["users"][0]
	return w
}

func (w *ruleWorld) pick(from ...string) string { return from[w.rnd.IntN(len(from))] }

func (w *ruleWorld) add(t *testing.T, name string) *core.Record {
	t.Helper()
	col, err := w.app.FindCachedCollectionByNameOrId(name)
	if err != nil {
		t.Fatal(err)
	}
	rec := core.NewRecord(col)
	if col.IsAuth() {
		rec.SetEmail(fmt.Sprintf("rule%d@example.com", w.rnd.Uint64()))
		rec.Set("username", fmt.Sprint("rule", w.rnd.Uint64()))
		givePassword(rec)
	}
	rec.Set("title", "red") // only a note has it
	for _, f := range col.Fields {
		if w.rnd.IntN(3) > 0 {
			w.fill(rec, f.GetName())
		}
	}
	if err := w.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	w.recs[name] = append(w.recs[name], rec)
	return rec
}

// fill gives a field a random value. It reports false for a field that a test
// cannot fill.
func (w *ruleWorld) fill(rec *core.Record, name string) bool {
	word := func() string { return w.pick("red", "blue", "Red", "") }
	switch f := rec.Collection().Fields.GetByName(name).(type) {
	case *core.RelationField:
		to, err := w.app.FindCachedCollectionByNameOrId(f.CollectionId)
		if err != nil {
			return false
		}
		var ids []string
		for _, r := range w.recs[to.Name] {
			if len(ids) < 8 && w.rnd.IntN(2) == 0 {
				ids = append(ids, r.Id)
			}
		}
		if f.IsMultiple() {
			rec.Set(name, ids)
		} else {
			rec.Set(name, append(ids, "")[0])
		}
	case *core.TextField:
		switch name {
		case "id", "tokenKey":
			return false
		case "username":
			rec.Set(name, fmt.Sprint(w.pick("red", "blue"), w.rnd.IntN(1e6)))
		case "title":
			rec.Set(name, w.pick("red", "blue", "gone"))
		default:
			rec.Set(name, word())
		}
	case *core.BoolField:
		rec.Set(name, w.rnd.IntN(2) == 0)
	case *core.NumberField:
		rec.Set(name, w.rnd.IntN(3))
	case *core.JSONField:
		rec.Set(name, map[string]any{"kind": word(), "list": []any{word(), word()}, "in": map[string]any{"n": w.rnd.IntN(3)}})
	case *core.GeoPointField:
		rec.Set(name, types.GeoPoint{Lon: float64(w.rnd.IntN(3) * 40), Lat: float64(w.rnd.IntN(3) * 20)})
	case *core.SelectField:
		rec.Set(name, [][]string{{}, {"a"}, {"a", "b"}, {"c"}}[w.rnd.IntN(4)])
	case *core.DateField:
		rec.Set(name, time.Now().UTC().AddDate(0, 0, w.rnd.IntN(5)-2))
	default:
		return false
	}
	return true
}

// ruleFields has what a rule can read of a record of each collection.
var ruleFields = map[string][]string{
	"users": {"id", "username", "username:lower", "email", "emailVisibility", "verified", "data", "data.kind", "data.list.0", "data.in.n", "place.lon",
		"tags", "tags:each", "tags:length", "role", "role.id", "role.name", "role.admin", "role.data.kind", "role.until", "roles", "roles.id", "roles.name",
		"roles:length", "roles:each", "note_teams_via_boss.name", "note_teams_via_members.name", "note_teams_via_members.id",
		"note_teams_via_members.role.admin", "notes_via_owner.id", "notes_via_owner.title"},
	"note_teams": {"id", "name", "name:lower", "data.kind", "data.list.1", "place.lat", "tags", "tags:each", "tags:length", "until", "size", "boss", "boss.id",
		"members", "members.id", "members:length", "members:each", "above.name", "above.members.id", "above.above.boss.username", "role.name", "role.admin",
		"notes_via_team.title", "notes_via_teams.id", "notes_via_teams.owner.username", "note_teams_via_above.name"},
	"notes": {"id", "title", "title:lower", "done", "count", "owner", "owner.id", "team", "team.id", "teams", "teams.id", "teams:length", "teams:each",
		"parent.title", "parent.parent.title", "parent.owner.verified", "notes_via_parent.title", "notes_via_parent.id"},
	"roles": {"id", "name", "admin", "data.kind", "until", "users_via_role.username", "users_via_roles.id"},
}

func (w *ruleWorld) path() string {
	at := func(from string) string { return w.pick(ruleFields[from]...) }
	any := w.pick("users", "note_teams", "roles", "notes")
	switch w.rnd.IntN(10) {
	case 0:
		return at("notes")
	case 1:
		return w.pick("owner.", "parent.owner.") + at("users")
	case 2, 3:
		return w.pick("team.", "teams.", "parent.team.") + at("note_teams")
	case 4:
		return "team." + w.pick("boss.", "members.") + at("users")
	case 5:
		return "@request.auth." + at("users")
	case 6:
		return "@request.auth.note_teams_via_" + w.pick("members.", "boss.") + at("note_teams")
	case 7:
		return "@collection." + any + "." + at(any)
	case 8:
		return "@collection." + any + ":" + w.pick("x.", "y.") + at(any)
	}
	return "@request.auth." + w.pick("role.", "roles.") + at("roles")
}

func (w *ruleWorld) term() string {
	op := w.pick("=", "!=", ">", ">=", "<", "<=", "~", "!~", "?=", "?!=", "?>", "?>=", "?<", "?<=", "?~", "?!~")
	switch w.rnd.IntN(10) {
	case 0:
		at := func() string {
			return w.pick("team.place", "@request.auth.place", "@collection.roles.place", "owner.place", "teams.place", "@request.auth.role.place")
		}
		a, b := at(), at()
		return fmt.Sprintf("geoDistance(%s.lon, %s.lat, %s.lon, %s.lat) %s %s", a, a, b, b, op, w.pick("100", "1", "5000"))
	case 1:
		return fmt.Sprintf("strftime('%%Y-%%m-%%d', %s) %s '2026'", w.pick("team.until", "@request.auth.role.until", "teams.until", "@collection.roles.until"), op)
	}
	a := w.path()
	b := w.pick("'red'", "'blue'", "'a'", "'e'", "1", "0", "true", "false", "null", "''", "@request.auth.id", "'"+w.me.Id+"'", w.path())
	if w.rnd.IntN(4) == 0 {
		a, b = b, a
	}
	return a + " " + op + " " + b
}

func (w *ruleWorld) text() string {
	switch w.rnd.IntN(4) {
	case 0:
		return w.term()
	case 1:
		return w.term() + " && (" + w.term() + " || " + w.term() + ") // a comment (team.name = 'x')"
	}
	return w.term() + " || " + w.term()
}

// TestRowReads_Random: a change of a record that gives a list other rows is one
// that rowReads names, for random rules, filters, list rules of the other
// collections and records. This compares with what the query gives, so it does
// not depend on how rowReads reads a query.
//
// SQLite says which tables a query opens. If rowReads leaves one of them out,
// no field of its records has an effect.
func TestRowReads_Random(t *testing.T) {
	w := newRuleWorld(t)
	texts := 35
	if n, err := strconv.Atoi(os.Getenv("LVTPB_ROUNDS")); err == nil {
		texts = n
	}
	listRules := map[string][]string{
		"users":      {"", "verified = true", "role.admin = true", "id = @request.auth.id", "note_teams_via_members.name ?= 'red'", "@collection.roles.admin ?= true"},
		"note_teams": {"", "name != 'blue'", "boss.verified = true", "members.id ?= @request.auth.id"},
		"roles":      {"", "admin = true", "users_via_role.verified ?= true"},
	}
	ran, changed, left := 0, 0, 0
	for tries := 0; ran < texts; tries++ {
		if tries > 100*texts {
			t.Fatalf("only %d of %d random texts are good", ran, tries)
		}
		for _, name := range []string{"users", "note_teams", "roles"} {
			if w.rnd.IntN(6) == 0 {
				col, err := w.app.FindCollectionByNameOrId(name)
				if err != nil {
					t.Fatal(err)
				}
				col.ListRule = types.Pointer(w.pick(listRules[name]...))
				if err := w.app.Save(col); err != nil {
					t.Fatal(err)
				}
			}
		}
		now, err := w.app.FindCachedCollectionByNameOrId("notes")
		if err != nil {
			t.Fatal(err)
		}
		col, rule := *now, w.text()
		src := source{name: "l", col: &col}
		if w.rnd.IntN(2) == 0 {
			src.filters, rule = []string{rule}, ""
		}
		col.ListRule = &rule
		text := fmt.Sprintf("rule %q, filters %q", rule, src.filters)
		w.me = loaded(t, w.app, w.me)
		w.recs["users"][0] = w.me
		read := func(limit time.Duration) (ids []string, err error) {
			ctx, stop := context.WithTimeout(t.Context(), limit)
			defer stop()
			q, err := w.s.query(src, w.me)
			if err == nil {
				err = q.WithContext(ctx).Select("notes.id").Column(&ids)
			}
			return ids, err
		}
		if _, err := read(20 * time.Millisecond); err != nil {
			continue // the random text is no rule, or SQLite needs minutes for its joins
		}
		slow := false // a change can make the joins slow too: then the text ends
		shows := func() []string {
			ids, err := read(2 * time.Second)
			if slow = slow || errors.Is(err, context.DeadlineExceeded); err != nil && !slow {
				t.Fatalf("%s: %v", text, err)
			}
			return ids
		}
		if n := len(shows()); (n == 0 || n == len(w.recs["notes"])) && w.rnd.IntN(10) > 0 {
			continue // a text without an effect shows little
		}
		ran++
		reads, err := w.s.rowReads(src, w.me)
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		// moves fills a field, and reports whether the other rows change.
		moves := func(rec *core.Record, field string) bool {
			without := func(ids []string) []string {
				return slices.DeleteFunc(ids, func(id string) bool { return id == rec.Id })
			}
			before := without(shows())
			return w.fill(rec, field) && w.app.Save(rec) == nil && !slices.Equal(before, without(shows())) && !slow
		}
		q, err := w.s.query(src, w.me)
		if err != nil {
			t.Fatal(err)
		}
		built := q.Build()
		tables, err := w.s.tablesOf(built.SQL(), built.Params())
		if err != nil {
			t.Fatalf("%s: %v", text, err)
		}
		for _, table := range tables {
			if slow {
				break
			}
			recs := w.recs[table]
			if table == "users" {
				recs = recs[1:] // a change of the user reads the list again, see refreshUser
			}
			if _, named := reads.fields[recs[0].Collection().Id]; named {
				continue
			}
			left++
			rec := recs[w.rnd.IntN(len(recs))]
			for _, f := range rec.Collection().Fields {
				if moves(rec, f.GetName()) {
					t.Fatalf("%s: a change of %s.%s gives other rows, and rowReads has only %s", text, table, f.GetName(), readsText(t, w.app, reads))
				}
			}
		}
		for n := 0; n < 30 && !slow; n++ {
			name := w.pick(tables...)
			if name == "roles" && w.rnd.IntN(3) == 0 {
				before := shows()
				rec := w.add(t, name)
				if !slices.Equal(before, shows()) && !slow && !reads.concerns(rec.Collection().Id, nil) {
					t.Fatalf("%s: a new record of %s gives other rows, and rowReads has only %s", text, name, readsText(t, w.app, reads))
				}
				continue
			}
			rec := w.recs[name][w.rnd.IntN(len(w.recs[name]))]
			field := rec.Collection().Fields[w.rnd.IntN(len(rec.Collection().Fields))].GetName()
			if rec.Id == w.me.Id || !moves(rec, field) {
				continue
			}
			changed++
			if !reads.concerns(rec.Collection().Id, map[string]bool{field: true}) {
				t.Fatalf("%s: a change of %s.%s gives other rows, and rowReads has only %s", text, name, field, readsText(t, w.app, reads))
			}
		}
	}
	t.Logf("%d texts, %d changes gave other rows, %d tables without a signal", ran, changed, left)
	if changed == 0 || left == 0 {
		t.Error("this run shows little")
	}
}

// TestTablesOf_OtherPages: a connection that has read the database before a new
// field and a VACUUM still finds the tables of a query.
func TestTablesOf_OtherPages(t *testing.T) {
	b := newStoreApp(t, "team.name = 'red'", map[string]any{"rows": notesPage()})
	src := func() source {
		col, err := b.app.FindCachedCollectionByNameOrId("notes")
		if err != nil {
			t.Fatal(err)
		}
		return source{name: "l", col: col}
	}
	tables := func(when string) {
		t.Helper()
		reads, err := b.s.rowReads(src(), nil)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if got := readsText(t, b.app, reads); got != "note_teams(id name)" {
			t.Errorf("%s, the rule reads %s", when, got)
		}
	}
	tables("at the start")
	junk := core.NewBaseCollection("junk")
	junk.Fields.Add(&core.TextField{Name: "text"})
	if err := b.app.Save(junk); err != nil {
		t.Fatal(err)
	}
	other, err := dbx.Open("sqlite", b.app.DataDir()+"/data.db")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for _, sql := range []string{"DROP TABLE junk", "CREATE TABLE first_table (a TEXT)", "VACUUM"} {
		if _, err := other.NewQuery(sql).Execute(); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		tables("after " + sql)
	}
}
