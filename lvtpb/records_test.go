package lvtpb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/ozzo-validation/v4"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// writeApp is an audit app whose tasks have write rules, a required title
// and a unique code, served by a Page that writes through PocketBase's mux.
func writeApp(t *testing.T) (*auditApp, *Page) {
	t.Helper()
	a := newAuditApp(t, "owner = @request.auth.id")
	a.tasks.CreateRule = types.Pointer("@request.auth.id != '' && @request.body.owner = @request.auth.id")
	a.tasks.UpdateRule = types.Pointer("owner = @request.auth.id")
	a.tasks.DeleteRule = types.Pointer("owner = @request.auth.id")
	a.tasks.Fields.Add(&core.TextField{Name: "code"}, &core.BoolField{Name: "done"})
	a.tasks.AddIndex("idx_write_code", true, "code", "code != ''")
	a.tasks.Fields.GetByName("title").(*core.TextField).Required = true
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	s.srv = &http.Server{Handler: auditMux(t, a)}
	return a, &Page{pageBase{s: s, collection: a.tasks.Name}}
}

func act(user *core.Record, action string, data map[string]any) *livetemplate.Context {
	ctx := livetemplate.NewContext(context.Background(), action, data)
	if user != nil {
		ctx = ctx.WithUserID(user.Id)
	}
	return ctx
}

func refusal(err error) string {
	var we *WriteError
	if errors.As(err, &we) {
		return fmt.Sprint(we.Status)
	}
	return fmt.Sprint(err)
}

// TestPage_WriteRules: the built-in actions go through each write rule.
// The create fills the owner from the signed-in user.
func TestPage_WriteRules(t *testing.T) {
	a, p := writeApp(t)

	if _, err := p.Create(State{}, act(a.alice, "create", map[string]any{"title": "mine", "lvt-x": "ignored"})); err != nil {
		t.Fatalf("alice creates: %v", err)
	}
	mine, err := a.FindFirstRecordByData(a.tasks.Name, "title", "mine")
	if err != nil || mine.GetString("owner") != a.alice.Id {
		t.Fatalf("created task = %v %v, want owner alice", mine, err)
	}

	_, err = p.Create(State{}, act(a.alice, "create", map[string]any{"title": "for bob", "owner": a.bob.Id}))
	if got := refusal(err); got != "400" {
		t.Errorf("alice creates for bob: %s, want the create rule's 400", got)
	}
	_, err = p.Create(State{}, act(nil, "create", map[string]any{"title": "anon"}))
	if got := refusal(err); got != "400" {
		t.Errorf("signed out creates: %s, want 400", got)
	}
	_, err = p.Update(State{}, act(a.bob, "update", map[string]any{"id": mine.Id, "title": "bob was here"}))
	if got := refusal(err); got != "404" {
		t.Errorf("bob updates alice's task: %s, want 404", got)
	}
	_, err = p.Delete(State{}, act(a.bob, "delete", map[string]any{"id": mine.Id}))
	if got := refusal(err); got != "404" {
		t.Errorf("bob deletes alice's task: %s, want 404", got)
	}

	if _, err := p.Update(State{}, act(a.alice, "update", map[string]any{"id": mine.Id, "done": true})); err != nil {
		t.Fatalf("alice ticks her task: %v", err)
	}
	if _, err := p.Update(State{}, act(a.alice, "update", map[string]any{"id": mine.Id, "done": false})); err != nil {
		t.Fatalf("alice unticks her task: %v", err)
	}
	if r, _ := a.FindRecordById(a.tasks, mine.Id); r.GetBool("done") {
		t.Error("unticking did not save false")
	}
	if _, err := p.Delete(State{}, act(a.alice, "delete", map[string]any{"id": mine.Id})); err != nil {
		t.Fatalf("alice deletes her task: %v", err)
	}
}

// TestPage_FieldErrors: a required field and a unique index each come back
// under their field, as the map that core shows beside each field.
func TestPage_FieldErrors(t *testing.T) {
	a, p := writeApp(t)
	_, err := p.Create(State{}, act(a.alice, "create", map[string]any{"title": ""}))
	var fe validation.Errors
	if !errors.As(err, &fe) || fe["title"] == nil {
		t.Fatalf("blank title: %v, want a title field error", err)
	}
	if _, err := p.Create(State{}, act(a.alice, "create", map[string]any{"title": "one", "code": "x"})); err != nil {
		t.Fatal(err)
	}
	_, err = p.Create(State{}, act(a.alice, "create", map[string]any{"title": "two", "code": "x"}))
	if !errors.As(err, &fe) || fe["code"] == nil {
		t.Fatalf("duplicate code: %v, want a code field error", err)
	}
}

// TestRecords_FindAndDelete: Find applies the list rule and the filter;
// Delete applies the delete rule.
func TestRecords_FindAndDelete(t *testing.T) {
	a, p := writeApp(t)
	for _, owner := range []*core.Record{a.alice, a.alice, a.bob} {
		r := core.NewRecord(a.tasks)
		r.Set("title", "t")
		r.Set("owner", owner.Id)
		r.Set("done", true)
		if err := a.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	recs := p.As(act(a.alice, "", nil))
	done, err := recs.Find(a.tasks.Name, "done = true")
	if err != nil || len(done) != 2 {
		t.Fatalf("alice finds %d done tasks (%v), want 2", len(done), err)
	}
	for _, r := range done {
		if err := recs.Delete(a.tasks.Name, r["id"].(string)); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := a.CountRecords(a.tasks.Name); n != 1 {
		t.Errorf("%d tasks left, want bob's one", n)
	}
}

func TestFormBool(t *testing.T) {
	for _, tc := range []struct {
		in, want any
	}{
		{true, true},
		{false, false},
		{"on", true},
		{"On", true},
		{float64(1), float64(1)},
		{[]any{true}, true},
		{"false", "false"},
		{[]any{"false", "on"}, true},
		{[]any{"false"}, "false"},
	} {
		if got := formBool(tc.in); got != tc.want {
			t.Errorf("formBool(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

// TestRecords_FormCannotSetProtectedFields: a form can name any field, so
// the route must refuse what the REST API refuses. A user cannot mark their
// own account verified, and the hidden tokenKey cannot be set.
func TestRecords_FormCannotSetProtectedFields(t *testing.T) {
	a, p := writeApp(t)
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.UpdateRule = types.Pointer("id = @request.auth.id")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	before := a.alice.TokenKey()
	_, err = p.As(act(a.alice, "", nil)).Update("users", a.alice.Id, map[string]any{"verified": true, "tokenKey": "forged"})
	after, ferr := a.FindRecordById("users", a.alice.Id)
	if ferr != nil {
		t.Fatal(ferr)
	}
	if after.Verified() || after.TokenKey() != before {
		t.Errorf("a form set protected fields (err %v): verified=%v tokenKey changed=%v", err, after.Verified(), after.TokenKey() != before)
	}
}

// TestRecords_FindParams: Find takes form values as placeholders, so a value
// cannot change the filter.
func TestRecords_FindParams(t *testing.T) {
	a, p := writeApp(t)
	a.addTask(t, a.alice, "mine", "")
	recs := p.As(act(a.alice, "", nil))
	rows, err := recs.Find(a.tasks.Name, "title = {:t}", dbx.Params{"t": "x' || title != '"})
	if err != nil || len(rows) != 0 {
		t.Errorf("an injected value matched %d rows (%v), want 0", len(rows), err)
	}
	if rows, _ := recs.Find(a.tasks.Name, "title = {:t}", dbx.Params{"t": "mine"}); len(rows) != 1 {
		t.Errorf("found %d rows by placeholder, want 1", len(rows))
	}
}

func TestWriteResult(t *testing.T) {
	for _, tc := range []struct {
		method string
		status int
		body   string
		want   string
	}{
		{http.MethodPost, 200, `{"id":"a"}`, "row a"},
		{http.MethodPost, 200, `not json`, "row "},
		{http.MethodDelete, 204, ``, "row "},
		{http.MethodPost, 400, `{"data":{"title":{"message":"Cannot be blank."}}}`, "fields title"},
		{http.MethodPost, 400, `{"message":"Failed to create record."}`, "You cannot add this record."},
		{http.MethodPatch, 400, `{"message":"bad"}`, "The change was not saved (400)."},
		{http.MethodPatch, 403, `{}`, "You are not allowed to do this."},
		{http.MethodPatch, 404, `{}`, notFoundMessage},
		{http.MethodPost, 429, `{}`, "Too many changes at once. Try again in a moment."},
	} {
		row, err := writeResult(tc.method, tc.status, []byte(tc.body))
		var got string
		var fe validation.Errors
		switch {
		case errors.As(err, &fe):
			got = "fields title"
			if fe["title"] == nil {
				got = fmt.Sprint(fe)
			}
		case err != nil:
			got = err.Error()
		default:
			got = fmt.Sprint("row ", row["id"])
			if row["id"] == nil {
				got = "row "
			}
		}
		if got != tc.want {
			t.Errorf("%s %d %s: %q, want %q", tc.method, tc.status, tc.body, got, tc.want)
		}
	}
}

// TestPage_WriteRuleReadingHeadersIsRefused: a write rule that reads
// request headers cannot be checked through a page write, so it fails
// closed.
func TestPage_WriteRuleReadingHeadersIsRefused(t *testing.T) {
	a, p := writeApp(t)
	a.tasks.CreateRule = types.Pointer("@request.headers.x_team = 'a'")
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	_, err := p.Create(State{}, act(a.alice, "create", map[string]any{"title": "t"}))
	if got := refusal(err); got != "403" {
		t.Errorf("create under a header rule: %s, want a 403 refusal", got)
	}
}

func TestFormDate(t *testing.T) {
	for in, want := range map[any]any{
		"2026-12-24T10:30":         "2026-12-24 10:30:00.000Z",
		"2026-12-24T10:30:15":      "2026-12-24 10:30:15.000Z",
		"2026-12-24":               "2026-12-24 00:00:00.000Z",
		"2026-12-24 10:30:00.000Z": "2026-12-24 10:30:00.000Z",
		"":                         "",
		float64(3):                 float64(3),
	} {
		if got := formDate(in); got != want {
			t.Errorf("formDate(%v) = %v, want %v", in, got, want)
		}
	}
}
