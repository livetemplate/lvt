package lvtpb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"ganigeorgiev.com/pocketbase/pocketbase/tests"
)

// TestNotFound_BrokenPage: a not-found.tmpl that does not parse or does
// not execute still gives the visitor a 404 with text.
func TestNotFound_BrokenPage(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	defer app.Cleanup()
	for name, page := range map[string]string{
		"parse":   `{{define "title"}}x{{end}}{{define "page"}}{{if}}{{end}}`,
		"execute": `{{define "title"}}x{{end}}{{define "page"}}{{(index .Live.shops 0).name}}{{end}}`,
	} {
		s, err := newServer(app, Config{Pages: fstest.MapFS{"not-found.tmpl": {Data: []byte(page)}}}.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		s.writeNotFound(w, httptest.NewRequest(http.MethodGet, "/nosuch", nil))
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "404 page not found") {
			t.Errorf("%s: %d %q, want Go's plain 404", name, w.Code, w.Body)
		}
	}
}
