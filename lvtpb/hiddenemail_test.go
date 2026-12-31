package lvtpb

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// managedApp has the page "people" for alice, who sees her tasks and those of
// bob with their owners. A record in "teams" with her as the boss gives the
// right to manage, if the rule reads it.
func managedApp(t *testing.T, manage string) (a *auditApp, team *core.Record, lists map[string]source) {
	t.Helper()
	a = newAuditApp(t, "")
	teams := core.NewBaseCollection("teams")
	teams.Fields.Add(&core.RelationField{Name: "boss", CollectionId: a.alice.Collection().Id, MaxSelect: 1})
	if err := a.Save(teams); err != nil {
		t.Fatal(err)
	}
	team = core.NewRecord(teams)
	save(t, a, team, "boss", a.alice.Id)
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.ListRule, users.ViewRule, users.ManageRule = types.Pointer(""), types.Pointer(""), &manage
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	a.addTask(t, a.alice, "hers", "")
	a.addTask(t, a.bob, "his", "")
	return a, team, map[string]source{
		"the list": {name: "users", col: users, filter: "username = 'alice' || username = 'bob'"},
		"expand":   {name: "tasks", col: a.tasks, expand: []string{"owner"}},
	}
}

// emails says whose email the rows show.
func (p *testPage) emails() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	text := fmt.Sprint(p.rows)
	var out []string
	for _, name := range []string{"alice", "bob"} {
		if strings.Contains(text, name+"@audit.test") {
			out = append(out, name)
		}
	}
	return fmt.Sprint(out)
}

// TestHiddenEmail_ManageRuleOfARequest: a page has no request, so a manage rule
// that reads one gives no right there. The own email always shows.
func TestHiddenEmail_ManageRuleOfARequest(t *testing.T) {
	for rule, want := range map[string]string{
		"@request.headers.x_app != 'page'": "[alice]",
		"@request.query.app != 'page'":     "[alice]",
		"@request.body.app != 'page'":      "[alice]",
		"@request.auth.id != ''":           "[alice bob]",
	} {
		a, _, lists := managedApp(t, rule)
		admin, err := a.FindFirstRecordByFilter(core.CollectionNameSuperusers, "")
		if err != nil {
			t.Fatal(err)
		}
		for name, src := range lists {
			_, page := serveLive(t, a, src, a.alice)
			if got := page.emails(); got != want {
				t.Errorf("%s, %s: the emails of %s show, want %s", rule, name, got, want)
			}
			// The API shows a superuser all emails.
			_, page = serveLive(t, a, src, admin)
			if got := page.emails(); got != "[alice bob]" {
				t.Errorf("%s, %s: the emails of %s show to a superuser", rule, name, got)
			}
		}
	}
}

// TestHiddenEmail_LostRight: a hidden email leaves an open page when the
// record that gave the right changes, and comes back with the right.
func TestHiddenEmail_LostRight(t *testing.T) {
	for _, list := range []string{"the list", "expand"} {
		for _, rule := range []string{"@collection.teams.boss ?= @request.auth.id", "@request.auth.teams_via_boss.id ?!= ''"} {
			a, team, lists := managedApp(t, rule)
			_, page := serveLive(t, a, lists[list], a.alice)
			page.waitFor(t, page.emails, "[alice bob]")
			save(t, a, team, "boss", "")
			page.waitFor(t, page.emails, "[alice]")
			if _, later := serveLive(t, a, lists[list], a.alice); later.emails() != "[alice]" {
				t.Errorf("a page that loads later shows %s", later.emails())
			}
			save(t, a, team, "boss", a.alice.Id)
			page.waitFor(t, page.emails, "[alice bob]")
			if err := a.Delete(team); err != nil {
				t.Fatal(err)
			}
			page.waitFor(t, page.emails, "[alice]")

			before := page.rechecks.Load()
			a.addTask(t, a.bob, "new", "")
			time.Sleep(200 * time.Millisecond)
			if got := page.rechecks.Load() - before; list == "the list" && got != 0 {
				t.Errorf("%s: a task read the list %d times", rule, got)
			}
		}
	}
}

// TestHiddenEmail_RuleOfOtherUsers: the right can hang on another user, who is
// not on the page. A change to that user is seen too.
func TestHiddenEmail_RuleOfOtherUsers(t *testing.T) {
	a, _, lists := managedApp(t, "id = @request.auth.id")
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.Fields.Add(&core.RelationField{Name: "lead", CollectionId: users.Id, MaxSelect: 1})
	users.ManageRule = types.Pointer("lead.lead = @request.auth.id")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	middle := core.NewRecord(users)
	middle.SetEmail("middle@audit.test")
	middle.Set("username", "middle")
	middle.SetPassword("1234567890")
	save(t, a, middle, "lead", a.alice.Id)
	bob, err := a.FindRecordById("users", a.bob.Id)
	if err != nil {
		t.Fatal(err)
	}
	save(t, a, bob, "lead", middle.Id)
	for name, src := range lists {
		src.col, err = a.FindCollectionByNameOrId(src.col.Id)
		if err != nil {
			t.Fatal(err)
		}
		_, page := serveLive(t, a, src, a.alice)
		page.waitFor(t, page.emails, "[alice bob]")
		save(t, a, middle, "lead", "")
		page.waitFor(t, page.emails, "[alice]")
		save(t, a, middle, "lead", a.alice.Id)
		page.waitFor(t, page.emails, "[alice bob]")
		if t.Failed() {
			t.Fatal(name)
		}
	}
}

// TestHiddenEmail_EnrichHook: an app's hook can show an email, as in the API.
func TestHiddenEmail_EnrichHook(t *testing.T) {
	a, _, lists := managedApp(t, "@request.auth.verified = 'x'")
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	a.OnRecordEnrich("users").BindFunc(func(e *core.RecordEnrichEvent) error {
		if err := e.Next(); err != nil {
			return err
		}
		e.Record.IgnoreEmailVisibility(true)
		return nil
	})
	for _, rule := range []*string{nil, types.Pointer("id = @request.auth.id")} {
		users.ManageRule = rule
		if err := a.Save(users); err != nil {
			t.Fatal(err)
		}
		_, page := serveLive(t, a, lists["the list"], a.alice)
		if got := page.emails(); got != "[alice bob]" {
			t.Errorf("the emails of %s show", got)
		}
	}
}
