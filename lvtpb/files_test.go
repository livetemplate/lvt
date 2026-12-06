package lvtpb

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// fakeUploads stands in for core's upload registry: the finished uploads of
// each field, plus fields whose only upload core refused.
type fakeUploads struct {
	done    map[string][]*livetemplate.UploadEntry
	refused map[string]bool
}

func (f fakeUploads) HasUploads(name string) bool { return len(f.done[name]) > 0 || f.refused[name] }
func (f fakeUploads) GetCompletedUploads(name string) []*livetemplate.UploadEntry {
	return f.done[name]
}

func tempUpload(t *testing.T, name, body string) *livetemplate.UploadEntry {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return &livetemplate.UploadEntry{ClientName: name, TempPath: path, Done: true, Valid: true}
}

// TestPage_UploadsIntoFileFields: create saves files into a single and a
// multi-file field; update replaces the single file and adds to the multi
// field; temp files are removed; a refused upload saves nothing.
func TestPage_UploadsIntoFileFields(t *testing.T) {
	a, p := writeApp(t)
	a.tasks.Fields.Add(
		&core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 1 << 20},
		&core.FileField{Name: "photos", MaxSelect: 5, MaxSize: 1 << 20},
	)
	a.tasks.ViewRule = types.Pointer("owner = @request.auth.id")
	if err := a.Save(a.tasks); err != nil {
		t.Fatal(err)
	}
	withUploads := func(ctx *livetemplate.Context, f fakeUploads) *livetemplate.Context { return ctx.WithUploads(f) }

	cover1 := tempUpload(t, "c1.txt", "one")
	photo1 := tempUpload(t, "p1.txt", "p1")
	ctx := withUploads(act(a.alice, "create", map[string]any{"title": "with files"}),
		fakeUploads{done: map[string][]*livetemplate.UploadEntry{"cover": {cover1}, "photos": {photo1}}})
	if _, err := p.Create(State{}, ctx); err != nil {
		t.Fatalf("create with files: %v", err)
	}
	rec, err := a.FindFirstRecordByData(a.tasks.Name, "title", "with files")
	if err != nil {
		t.Fatal(err)
	}
	if rec.GetString("cover") == "" || len(rec.GetStringSlice("photos")) != 1 {
		t.Fatalf("after create: cover %q, photos %v", rec.GetString("cover"), rec.GetStringSlice("photos"))
	}
	if _, err := os.Stat(cover1.TempPath); !os.IsNotExist(err) {
		t.Errorf("the temp file was not removed: %v", err)
	}
	firstCover := rec.GetString("cover")

	ctx = withUploads(act(a.alice, "update", map[string]any{"id": rec.Id}),
		fakeUploads{done: map[string][]*livetemplate.UploadEntry{"cover": {tempUpload(t, "c2.txt", "two")}, "photos": {tempUpload(t, "p2.txt", "p2")}}})
	if _, err := p.Update(State{}, ctx); err != nil {
		t.Fatalf("update with files: %v", err)
	}
	rec, _ = a.FindRecordById(a.tasks, rec.Id)
	if rec.GetString("cover") == firstCover || len(rec.GetStringSlice("photos")) != 2 {
		t.Errorf("after update: cover %q (was %q), photos %v; want a new cover and two photos",
			rec.GetString("cover"), firstCover, rec.GetStringSlice("photos"))
	}

	ctx = withUploads(act(a.alice, "update", map[string]any{"id": rec.Id, "title": "renamed"}),
		fakeUploads{refused: map[string]bool{"cover": true}})
	if _, err := p.Update(State{}, ctx); err == nil {
		t.Error("an update with a refused file succeeded")
	}
	if rec, _ = a.FindRecordById(a.tasks, rec.Id); rec.GetString("title") != "with files" {
		t.Errorf("an update with a refused file saved the title %q", rec.GetString("title"))
	}
}

// TestServeFile_ForwardsEscapedPath: a file name that needs escaping reaches
// PocketBase's file route encoded once, and a "/" in a segment stays in it.
func TestServeFile_ForwardsEscapedPath(t *testing.T) {
	a := newAuditApp(t, "owner = @request.auth.id")
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	var got *http.Request
	s.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = r })}
	for name, want := range map[string]string{
		"a b.txt":    "/api/files/" + a.tasks.Name + "/rec1/a%20b.txt",
		"x/../y.txt": "/api/files/" + a.tasks.Name + "/rec1/x%2F..%2Fy.txt",
	} {
		req := httptest.NewRequest(http.MethodGet, "/files/x/y/z?thumb=10x10&token=forged", nil)
		req.SetPathValue("collection", a.tasks.Name)
		req.SetPathValue("record", "rec1")
		req.SetPathValue("filename", name)
		e := &core.RequestEvent{App: a}
		e.Request, e.Response = req, httptest.NewRecorder()
		if err := s.serveFile(e); err != nil {
			t.Fatal(err)
		}
		if got.URL.EscapedPath() != want || got.URL.Query().Get("token") != "" || got.URL.Query().Get("thumb") != "10x10" {
			t.Errorf("%q forwarded as %s ?%s, want %s with thumb and no token", name, got.URL.EscapedPath(), got.URL.RawQuery, want)
		}
	}
}
