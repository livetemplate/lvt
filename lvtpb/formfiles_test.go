package lvtpb

import (
	"bytes"
	"crypto/sha256"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

// laterPage saves the file of a form after the answer.
type laterPage struct {
	Page
	saved chan error
}

func (p *laterPage) Later(st State, ctx *livetemplate.Context) (State, error) {
	upload := ctx.GetCompletedUploads("cover")[0]
	mine := File{Path: "mine", Name: upload.ClientName}
	if err := os.Rename(upload.TempPath, mine.Path); err != nil {
		return st, err
	}
	recs := p.As(ctx)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, err := recs.Create("docs", map[string]any{"title": "later", "cover": mine, "photos": []File{mine, mine}})
		p.saved <- err
	}()
	return st, nil
}

// TestLargeFormLeavesNoFile: PocketBase writes the files of a large form into the folder
// for temporary files. None stays, and each file that a page saves is whole.
func TestLargeFormLeavesNoFile(t *testing.T) {
	a := newAuditApp(t, "")
	signedIn := types.Pointer("@request.auth.id != ''")
	docs := core.NewBaseCollection("docs")
	docs.ListRule, docs.ViewRule, docs.CreateRule, docs.UpdateRule = signedIn, signedIn, signedIn, signedIn
	docs.Fields.Add(
		&core.TextField{Name: "title"},
		&core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 30 << 20, Protected: true},
		&core.FileField{Name: "photos", MaxSelect: 5, MaxSize: 30 << 20},
	)
	if err := a.Save(docs); err != nil {
		t.Fatal(err)
	}
	router, err := apis.NewRouter(a)
	if err != nil {
		t.Fatal(err)
	}
	later := &laterPage{saved: make(chan error, 1)}
	a.OnServe().UnbindAll()
	Register(a, Config{
		Pages:       fstest.MapFS{"docs.tmpl": {Data: []byte(`{{define "page"}}{{range .Live.docs}}{{.title}}{{end}}{{end}}`)}},
		Controllers: map[string]any{"docs": later},
	})
	server := &http.Server{}
	if err := a.OnServe().Trigger(&core.ServeEvent{App: a, Router: router, Server: server}); err != nil {
		t.Fatal(err)
	}
	if server.Handler, err = router.BuildMux(); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir()) // for the folder .uploads of core
	t.Setenv("TMPDIR", t.TempDir())
	srv := httptest.NewServer(server.Handler)
	defer srv.Close()

	token, err := a.alice.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	file := make([]byte, 20<<20)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(file)
	send := func(method, path, token string, fields map[string]string, files ...string) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for name, value := range fields {
			_ = form.WriteField(name, value)
		}
		for _, name := range files {
			part, err := form.CreateFormFile(name, name+".bin")
			if err != nil {
				t.Fatal(err)
			}
			_, _ = part.Write(file[:len(file)/len(files)])
		}
		_ = form.Close()
		req, err := http.NewRequest(method, srv.URL+path, &body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", form.FormDataContentType())
		if token != "" {
			req.AddCookie(&http.Cookie{Name: "pb_auth", Value: token})
		}
		resp, err := (&http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	record := func(title string) *core.Record {
		rec, _ := a.FindFirstRecordByData("docs", "title", title)
		return rec
	}
	// whole compares the files of a field with the first part of the file that was sent.
	whole := func(rec *core.Record, field string, count int) {
		t.Helper()
		names := rec.GetStringSlice(field)
		if len(names) != count {
			t.Errorf("%s has %d files, want %d", field, len(names), count)
		}
		for _, name := range names {
			got, err := os.ReadFile(filepath.Join(a.DataDir(), "storage", rec.BaseFilesPath(), name))
			if err != nil || len(got) < 5<<20 || sha256.Sum256(got) != sha256.Sum256(file[:len(got)]) {
				t.Errorf("%s: %d bytes, not the file that was sent: %v", field, len(got), err)
			}
		}
	}
	noFile := func(t *testing.T) {
		t.Helper()
		if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "multipart-*")); len(left) > 0 {
			t.Errorf("these files stay: %q", left)
			for _, path := range left {
				_ = os.Remove(path)
			}
		}
	}

	t.Run("a refused record", func(t *testing.T) {
		send(http.MethodPost, "/docs", "", map[string]string{"lvt-action": "create", "title": "refused"}, "cover")
		if record("refused") != nil {
			t.Error("a visitor without a sign-in saved a record")
		}
		noFile(t)
	})
	t.Run("a new record", func(t *testing.T) {
		send(http.MethodPost, "/docs", token, map[string]string{"lvt-action": "create", "title": "new"}, "cover")
		rec := record("new")
		if rec == nil {
			t.Fatal("no record")
		}
		whole(rec, "cover", 1)
		noFile(t)

		send(http.MethodPost, "/docs", token, map[string]string{"lvt-action": "update", "id": rec.Id, "title": "changed"}, "cover", "photos", "photos")
		send(http.MethodPost, "/docs", token, map[string]string{"lvt-action": "update", "id": rec.Id}, "photos")
		if rec = record("changed"); rec == nil {
			t.Fatal("no changed record")
		}
		whole(rec, "cover", 1)
		whole(rec, "photos", 3)
		noFile(t)

		// PocketBase reads the body of this request before it checks the user.
		send(http.MethodGet, "/files/docs/"+rec.Id+"/"+rec.GetString("cover"), "", nil, "cover")
		noFile(t)
	})
	t.Run("a record after the answer", func(t *testing.T) {
		send(http.MethodPost, "/docs", token, map[string]string{"lvt-action": "later"}, "cover")
		if err := <-later.saved; err != nil {
			t.Fatal(err)
		}
		whole(record("later"), "cover", 1)
		whole(record("later"), "photos", 2)
		noFile(t)
	})
}
