package lvtpb

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// TestRowReads_Random: a change of a record that gives a list other rows is
// one that rowReads names. The rules, filters and records are random.
func TestRowReads_Random(t *testing.T) {
	a, s, _ := teamApp(t, "")
	rnd := rand.New(rand.NewPCG(rand.Uint64(), 1))
	users := a.alice.Collection()
	teams, err := a.FindCollectionByNameOrId("teams")
	if err != nil {
		t.Fatal(err)
	}
	users.ListRule = types.Pointer("verified = true || teams_via_boss.name ?= 'red'")
	teams.ListRule = types.Pointer("boss.username != 'u1' && name != 'gone'")
	for _, col := range []*core.Collection{users, teams} {
		if err := a.Save(col); err != nil {
			t.Fatal(err)
		}
	}
	names := []string{"red", "blue", "gone"}
	pick := func(from []string) string { return from[rnd.IntN(len(from))] }
	var people, groups, tasks []*core.Record
	ids := func(recs []*core.Record) (out []string) {
		for _, rec := range recs {
			out = append(out, rec.Id)
		}
		return out
	}
	// fill gives one field of a record a random value, and returns the field.
	fill := func(rec *core.Record) string {
		field := map[string][]string{"users": {"verified", "username"}, "teams": {"name", "members", "boss"},
			"audit_tasks": {"title", "tenant", "owner", "team", "parent"}}[rec.Collection().Name]
		name := pick(field)
		switch name {
		case "verified":
			rec.Set(name, rnd.IntN(2) == 0)
		case "username":
			rec.Set(name, fmt.Sprint(rec.Id[:4], "u", rnd.IntN(3)))
		case "members":
			some := slices.Clone(ids(people))
			rnd.Shuffle(len(some), func(i, j int) { some[i], some[j] = some[j], some[i] })
			rec.Set(name, some[:rnd.IntN(3)])
		case "boss", "owner":
			rec.Set(name, pick(ids(people)))
		case "team":
			rec.Set(name, pick(ids(groups)))
		case "parent":
			rec.Set(name, pick(ids(tasks)))
		default:
			rec.Set(name, pick(names))
		}
		return name
	}
	add := func(col *core.Collection, to *[]*core.Record, fills int) {
		rec := core.NewRecord(col)
		if col.IsAuth() {
			rec.SetEmail(fmt.Sprintf("p%d@random.test", len(*to)))
			rec.Set("username", fmt.Sprint("person", len(*to)))
			rec.SetPassword("1234567890")
		}
		if err := a.Save(rec); err != nil {
			t.Fatal(err)
		}
		*to = append(*to, rec)
		for range fills {
			fill(rec)
		}
		if err := a.Save(rec); err != nil {
			t.Fatal(err)
		}
	}
	people = append(people, a.alice, a.bob)
	for range 3 {
		add(users, &people, 2)
		add(teams, &groups, 4)
	}
	for range 8 {
		add(a.tasks, &tasks, 8)
	}
	owner := []string{"username", "verified", "teams_via_members.name", "teams_via_boss.members.username", "teams_via_boss:length"}
	team := []string{"name", "members.username", "members.id", "boss", "boss.verified", "members:length", "audit_tasks_via_team.title", "audit_tasks_via_team.id"}
	paths := []string{"title", "parent.title", "parent.owner.username", "@collection.teams.name", "@collection.teams:x.members.id", "@collection.audit_tasks.title"}
	for _, p := range owner {
		paths = append(paths, "owner."+p, "@request.auth."+p)
	}
	for _, p := range team {
		paths = append(paths, "team."+p, "parent.team."+p, "@request.auth.teams_via_boss."+p)
	}
	values := []string{"'red'", "'blue'", "true", "'u1'", "''", "1", "@request.auth.id", "owner", "'person1'"}
	text := func() string {
		term := func() string {
			return pick(paths) + " " + pick([]string{"=", "?=", "!=", "?!=", "~", ">"}) + " " + pick(values)
		}
		switch rnd.IntN(3) {
		case 0:
			return term()
		case 1:
			return term() + " && (" + term() + " || " + term() + ")"
		}
		return term() + " || " + term()
	}
	shows := func(src source) (ids []string, err error) {
		q, err := s.query(src, a.alice)
		if err == nil {
			err = q.Select("audit_tasks.id").Column(&ids)
		}
		return ids, err
	}
	ran, changed := 0, 0
	for ran < 250 {
		src := source{name: "l", col: a.tasks}
		rule := text()
		if rnd.IntN(2) == 0 {
			src.filter, rule = rule, ""
		}
		col := *a.tasks
		col.ListRule = &rule
		src.col = &col
		if _, err := shows(src); err != nil {
			continue // the random text is no rule, such as a relation without its field
		}
		ran++
		reads := s.rowReads(src, a.alice)
		for range 6 {
			before, err := shows(src)
			if err != nil {
				t.Fatalf("%s: %v", src.filter+rule, err)
			}
			all := [][]*core.Record{people[1:], groups, tasks}[rnd.IntN(3)]
			rec := all[rnd.IntN(len(all))]
			field := fill(rec)
			if a.Save(rec) != nil {
				continue
			}
			after, err := shows(src)
			if err != nil {
				t.Fatal(err)
			}
			without := func(ids []string) []string { // the change of a row itself has its own check
				return slices.DeleteFunc(ids, func(id string) bool { return id == rec.Id })
			}
			if slices.Equal(without(before), without(after)) {
				continue
			}
			changed++
			if !reads.concerns(rec.Collection().Id, &savedFields{names: map[string]bool{field: true}}) {
				t.Fatalf("rule %q, filter %q: a change of %s.%s gives other rows, and rowReads has only %s", rule, src.filter, rec.Collection().Name, field, readsText(t, a, reads))
			}
		}
	}
	if changed < 8 {
		t.Errorf("only %d changes gave other rows, so this run shows little", changed)
	}
}
