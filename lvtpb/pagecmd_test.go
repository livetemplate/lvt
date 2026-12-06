package lvtpb

import (
	"bytes"
	"flag"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

var update = flag.Bool("update", false, "rewrite golden files")

// TestPageCmd_FieldsToWidgets: one collection with each field type gets the
// widgets of the field-to-widget contract. The output is checked against a
// golden file and must parse and render as a livetemplate page.
func TestPageCmd_FieldsToWidgets(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	users, _ := a.FindCollectionByNameOrId("users")
	col := core.NewBaseCollection("things")
	col.Fields.Add(
		&core.TextField{Name: "title", Required: true},
		&core.TextField{Name: "body", Max: 1000},
		&core.TextField{Name: "secret", Hidden: true},
		&core.EditorField{Name: "notes"},
		&core.NumberField{Name: "count", OnlyInt: true},
		&core.NumberField{Name: "price"},
		&core.BoolField{Name: "done"},
		&core.EmailField{Name: "contact"},
		&core.URLField{Name: "link"},
		&core.DateField{Name: "due"},
		&core.AutodateField{Name: "created", OnCreate: true},
		&core.SelectField{Name: "status", Values: []string{"open", `a "b" <c> {{d}}`}, MaxSelect: 1},
		&core.SelectField{Name: "tags", Values: []string{"a", "b"}, MaxSelect: 2},
		&core.RelationField{Name: "owner", CollectionId: users.Id, MaxSelect: 1},
		&core.RelationField{Name: "task", CollectionId: a.tasks.Id, MaxSelect: 1},
		&core.RelationField{Name: "watchers", CollectionId: users.Id, MaxSelect: 5},
		&core.FileField{Name: "cover", MaxSelect: 1},
		&core.FileField{Name: "photos", MaxSelect: 3},
		&core.JSONField{Name: "meta"},
		&core.GeoPointField{Name: "where"},
	)
	if err := a.Save(col); err != nil {
		t.Fatal(err)
	}
	got, err := pageTemplate(col, users, func(id string) *core.Collection {
		c, _ := a.FindCollectionByNameOrId(id)
		return c
	})
	if err != nil {
		t.Fatal(err)
	}

	const golden = "testdata/page_all_fields.tmpl"
	if *update {
		if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to write it)", err)
	}
	if got != string(want) {
		t.Errorf("template differs from %s (run with -update after checking):\n%s", golden, got)
	}

	// It must parse with the default layout and render a row.
	layout, err := defaultTemplates.ReadFile("templates/layout.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := livetemplate.New("things", livetemplate.WithParseFS(fstest.MapFS{
		"layout.tmpl": {Data: layout},
		"things.tmpl": {Data: []byte(got)},
	}, "layout.tmpl", "things.tmpl"))
	if err != nil {
		t.Fatalf("the template does not parse: %v", err)
	}
	st := State{Live: map[string][]Row{
		"things": {{"id": "r1", "title": "first", "done": true, "status": `a "b" <c> {{d}}`, "tags": []any{"a"},
			"task": "t1", "watchers": []any{"u1"}, "cover": "c.png", "photos": []any{"p.png"}}},
		"audit_tasks": {{"id": "t1", "title": "a task"}},
		"users":       {{"id": "u1", "email": "u@example.com"}},
	}}
	var out bytes.Buffer
	if err := tmpl.Execute(&out, st); err != nil {
		t.Fatalf("the template does not render: %v", err)
	}
	for _, want := range []string{`/files/things/r1/c.png`, `value="t1" selected`, `value="u1" selected`, `checked`,
		`<option selected>a &#34;b&#34; &lt;c&gt; {{d}}</option>`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("rendered page lacks %q", want)
		}
	}
	// A row with empty values, as PocketBase sends for unset fields.
	empty := State{Live: map[string][]Row{"things": {{"id": "r2", "title": "", "done": false, "status": "",
		"tags": []any{}, "task": "", "watchers": []any{}, "cover": "", "photos": []any{}}}}}
	if err := tmpl.Execute(&bytes.Buffer{}, empty); err != nil {
		t.Errorf("a row with empty values does not render: %v", err)
	}
}
