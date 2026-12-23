package lvtpb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
)

// TestNotFound_BrokenPage: a not-found.tmpl that does not
// execute still gives the visitor a 404 with text.
func TestNotFound_BrokenPage(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	page := `{{define "title"}}x{{end}}{{define "page"}}{{(index .Live.shops 0).name}}{{end}}`
	s, err := newServer(app, Config{Pages: fstest.MapFS{"not-found.tmpl": {Data: []byte(page)}}}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.writeNotFound(w, httptest.NewRequest(http.MethodGet, "/nosuch", nil))
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "404 page not found") {
		t.Errorf("%d %q, want Go's plain 404", w.Code, w.Body)
	}
}

func TestBrokenPageStopsRegister(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	for _, tc := range []struct{ file, page string }{
		{"tasks.tmpl", "page tasks"},
		{"{shop}/orders.tmpl", "page {shop}/orders"},
		{"signin.tmpl", "page signin"},
		{"collection.tmpl", "page collection"},
		{"not-found.tmpl", "page not-found"},
		{"layout.tmpl", "page "},
	} {
		t.Run(tc.file, func(t *testing.T) {
			router, err := apis.NewRouter(app)
			if err != nil {
				t.Fatal(err)
			}
			serve := &core.ServeEvent{App: app, Router: router}

			app.OnServe().UnbindAll()
			Register(app, Config{})
			if err := app.OnServe().Trigger(serve); err != nil {
				t.Fatalf("the pages of lvtpb should register: %v", err)
			}

			app.OnServe().UnbindAll()
			broken := `{{define "title"}}x{{end}}{{define "page"}}{{if}}{{end}}`
			Register(app, Config{Pages: fstest.MapFS{tc.file: {Data: []byte(broken)}}})
			err = app.OnServe().Trigger(serve)
			if err == nil || !strings.Contains(err.Error(), tc.page) {
				t.Errorf("error %v, want one that names %q", err, tc.page)
			}
		})
	}
}
