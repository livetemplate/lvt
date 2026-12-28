package lvtpb

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/router"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
)

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// bodyApp is an app with collections for files of different sizes.
type bodyApp struct {
	*auditApp
	copies []string // the files with a copy of the body, when the action Look ran
}

type lookController struct {
	Page
	a *bodyApp
}

func (c *lookController) Look(st State, _ *livetemplate.Context) (State, error) {
	c.a.copies, _ = filepath.Glob(filepath.Join(os.TempDir(), "pb_buffer_file_*"))
	return st, nil
}

func newBodyApp(t *testing.T) *bodyApp {
	t.Helper()
	a := &bodyApp{auditApp: newAuditApp(t, "")}
	const signedIn = "@request.auth.id != ''"
	for name, c := range map[string]struct {
		create string
		file   *core.FileField
	}{
		"big":    {signedIn, &core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 64 << 20}},
		"small":  {signedIn, &core.FileField{Name: "cover", MaxSelect: 1}},
		"plain":  {signedIn, nil},
		"open":   {"", &core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 64 << 20}},
		"locked": {"", &core.FileField{Name: "cover", MaxSelect: 1, MaxSize: 64 << 20}},
		"most":   {signedIn, &core.FileField{Name: "cover", MaxSelect: 1<<53 - 1, MaxSize: 1<<53 - 1}},
	} {
		col := core.NewBaseCollection(name)
		col.CreateRule = types.Pointer(c.create)
		if name != "locked" {
			col.ListRule = types.Pointer("")
		}
		col.Fields.Add(&core.TextField{Name: "title"})
		if c.file != nil {
			col.Fields.Add(c.file)
		}
		if err := a.Save(col); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

// serve starts the app with more pages. before and after change the router as the app
// can do it, in a hook before the one of lvtpb and after it.
func (a *bodyApp) serve(t *testing.T, before, after func(appRouter), pages ...string) *httptest.Server {
	t.Helper()
	files := fstest.MapFS{"big.tmpl": {Data: []byte(`{{define "page"}}big{{end}}`)}}
	for _, name := range pages {
		files[name] = &fstest.MapFile{Data: []byte(`{{define "page"}}page{{end}}`)}
	}
	r, err := apis.NewRouter(a)
	if err != nil {
		t.Fatal(err)
	}
	bind := func(change func(appRouter)) {
		if change != nil {
			a.OnServe().BindFunc(func(se *core.ServeEvent) error {
				change(se.Router)
				return se.Next()
			})
		}
	}
	a.OnServe().UnbindAll()
	bind(before)
	Register(a, Config{Pages: files, Controllers: map[string]any{"big": &lookController{a: a}}})
	bind(after)
	server := &http.Server{}
	if err := a.OnServe().Trigger(&core.ServeEvent{App: a, Router: r, Server: server}); err != nil {
		t.Fatal(err)
	}
	if server.Handler, err = r.BuildMux(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler)
	t.Cleanup(srv.Close)
	return srv
}

type bodyPost struct {
	path, action string
	size         int64
	token        string // the cookie
	header       http.Header
	noLength     bool // the browser, or a proxy, does not say how long the body is
}

// post sends a form with a file and returns the status. The body goes only if the
// server asks for it, so that a refusal arrives.
func (p bodyPost) post(t *testing.T, srv *httptest.Server) (int, string) {
	t.Helper()
	const boundary = "limit"
	head := "--" + boundary + "\r\nContent-Disposition: form-data; name=\"lvt-action\"\r\n\r\n" + p.action +
		"\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nfrom the page" +
		"\r\n--" + boundary + "\r\nContent-Disposition: form-data; name=\"cover\"; filename=\"cover.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n"
	tail := "\r\n--" + boundary + "--\r\n"
	req, err := http.NewRequest(http.MethodPost, srv.URL+p.path,
		io.MultiReader(strings.NewReader(head), io.LimitReader(zeros{}, p.size), strings.NewReader(tail)))
	if err != nil {
		t.Fatal(err)
	}
	if !p.noLength {
		req.ContentLength = int64(len(head)+len(tail)) + p.size
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.Header.Set("Expect", "100-continue")
	for name, values := range p.header {
		req.Header[name] = values
	}
	if p.token != "" {
		req.AddCookie(&http.Cookie{Name: "pb_auth", Value: p.token})
	}
	client := &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{ExpectContinueTimeout: 20 * time.Second, DisableKeepAlives: true},
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func (a *bodyApp) saved(t *testing.T, collection string) (files []string) {
	t.Helper()
	records, err := a.FindAllRecords(collection)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		files = append(files, strings.Join(r.GetStringSlice("cover"), ","))
	}
	return files
}

func authToken(t *testing.T, rec *core.Record) string {
	t.Helper()
	token, err := rec.NewAuthToken()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// TestLargeBody: a page takes 40 MB if its file fields and its write rules permit it,
// and PocketBase makes no copy of it. All else keeps the limit of 32 MB.
func TestLargeBody(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	a := newBodyApp(t)
	alice := authToken(t, a.alice)
	admin, err := a.FindFirstRecordByFilter(core.CollectionNameSuperusers, "")
	if err != nil {
		t.Fatal(err)
	}
	const large = 40 << 20
	big, err := a.FindCollectionByNameOrId("big")
	if err != nil {
		t.Fatal(err)
	}
	form := http.Header{"Content-Type": {"application/x-www-form-urlencoded"}}

	srv := a.serve(t, nil, nil)
	for name, c := range map[string]struct {
		bodyPost
		saves bool
	}{
		"a large field":                      {bodyPost{path: "/big", token: alice}, true},
		"a large field, no length":           {bodyPost{path: "/big", token: alice, noLength: true}, true},
		"a rule for everybody":               {bodyPost{path: "/open"}, true},
		"a field with the largest numbers":   {bodyPost{path: "/most", token: alice}, true},
		"a small field":                      {bodyPost{path: "/small", token: alice}, false},
		"no file field":                      {bodyPost{path: "/plain", token: alice}, false},
		"no sign-in":                         {bodyPost{path: "/big"}, false},
		"a false cookie":                     {bodyPost{path: "/big", token: alice + "x"}, false},
		"the cookie of a superuser":          {bodyPost{path: "/big", token: authToken(t, admin)}, false},
		"a token in a header":                {bodyPost{path: "/big", header: http.Header{"Authorization": {alice}}}, false},
		"no multipart form":                  {bodyPost{path: "/big", token: alice, header: form}, false},
		"a locked collection":                {bodyPost{path: "/locked", token: alice}, false},
		"the sign-in page":                   {bodyPost{path: "/signin", token: alice}, false},
		"the page of the languages":          {bodyPost{path: "/lang", token: alice}, false},
		"a route of PocketBase":              {bodyPost{path: "/api/collections/users/auth-with-password", token: alice}, false},
		"a page that does not exist":         {bodyPost{path: "/missing", token: alice}, false},
		"a page with the id of a collection": {bodyPost{path: "/" + big.Id, token: alice}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c.action, c.size = "create", large
			status, body := c.post(t, srv)
			collection := strings.TrimPrefix(c.path, "/")
			if !c.saves {
				if status != http.StatusRequestEntityTooLarge {
					t.Errorf("status %d, want 413: %.200s", status, body)
				}
				return
			}
			files := a.saved(t, collection)
			if status >= 400 || len(files) == 0 || files[len(files)-1] == "" {
				t.Errorf("status %d, saved %q: %.200s", status, files, body)
			}
		})
	}

	t.Run("no sign-in, no length", func(t *testing.T) {
		before := len(a.saved(t, "big"))
		status, body := bodyPost{path: "/big", action: "create", size: large, noLength: true}.post(t, srv)
		if after := len(a.saved(t, "big")); after != before {
			t.Errorf("status %d, saved %d records: %.200s", status, after-before, body)
		}
	})

	t.Run("no file of a form stays", func(t *testing.T) {
		for path, saves := range map[string]int{"/big": 1, "/small": 0} { // /small refuses the file
			collection := strings.TrimPrefix(path, "/")
			before := len(a.saved(t, collection))
			status, body := bodyPost{path: path, action: "create", size: 20 << 20, token: alice}.post(t, srv)
			if saved := len(a.saved(t, collection)) - before; saved != saves {
				t.Errorf("%s: status %d, saved %d: %.200s", path, status, saved, body)
			}
		}
		var left []string
		for range 50 { // net/http removes the files of the browser's request after the answer
			if left, _ = filepath.Glob(filepath.Join(os.TempDir(), "multipart-*")); len(left) == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Errorf("%d files stay", len(left))
	})

	for _, noLength := range []bool{false, true} {
		t.Run(fmt.Sprintf("PocketBase makes no copy, no length %t", noLength), func(t *testing.T) {
			a.copies = []string{"the action did not run"}
			status, body := bodyPost{path: "/big", action: "look", size: large, token: alice, noLength: noLength}.post(t, srv)
			if len(a.copies) != 0 {
				t.Errorf("status %d, copies %q: %.200s", status, a.copies, body)
			}
		})
	}
}

type appRouter = *router.Router[*core.RequestEvent]

// TestLargeBody_OtherRouters: the limit follows what the app does with its router.
func TestLargeBody_OtherRouters(t *testing.T) {
	a := newBodyApp(t)
	alice := authToken(t, a.alice)
	const large, tooLarge = 40 << 20, http.StatusRequestEntityTooLarge
	small := func(r appRouter) { r.Bind(apis.BodyLimit(1000)) }
	unbind := func(r appRouter) { r.Unbind(apis.DefaultBodyLimitMiddlewareId) }
	replace := func(r appRouter) { unbind(r); small(r) }
	for name, c := range map[string]struct {
		before, after func(appRouter)
		page, path    string
		size          int64
		status        int // 0: the record is saved
	}{
		"a page with a path parameter has no files":   {page: "{shop}/orders.tmpl", path: "/open/orders", size: large, status: tooLarge},
		"a collection beside this page":               {page: "{shop}/orders.tmpl", size: large},
		"a page that takes each name has no files":    {page: "{shop}/index.tmpl", size: large, status: tooLarge},
		"the app sets a smaller limit":                {after: small, size: 2000, status: tooLarge},
		"the app sets a smaller limit first":          {before: small, size: 2000, status: tooLarge},
		"the app replaces the limit first":            {before: replace, size: 2000, status: tooLarge},
		"the app removes the limit":                   {after: unbind, size: large},
		"a middleware reads the body before the page": {after: func(r appRouter) { r.BindFunc(readInfo) }, size: 2000},
		"a middleware reads all of a large body":      {after: func(r appRouter) { r.BindFunc(readAll) }, size: large},
	} {
		t.Run(name, func(t *testing.T) {
			var pages []string
			if c.page != "" {
				pages = append(pages, c.page)
			}
			if c.path == "" {
				c.path = "/open"
			}
			srv := a.serve(t, c.before, c.after, pages...)
			before := len(a.saved(t, "open"))
			status, body := bodyPost{path: c.path, action: "create", size: c.size, token: alice}.post(t, srv)
			saved := len(a.saved(t, "open")) - before
			if c.status == 0 && (status >= 400 || saved != 1) || c.status != 0 && (status != c.status || saved != 0) {
				t.Errorf("status %d, saved %d: %.200s", status, saved, body)
			}
		})
	}
}

func readInfo(e *core.RequestEvent) error {
	if _, err := e.RequestInfo(); err != nil {
		return err
	}
	return e.Next()
}

func readAll(e *core.RequestEvent) error {
	if _, err := io.Copy(io.Discard, e.Request.Body); err != nil {
		return err
	}
	if body, ok := e.Request.Body.(router.Rereader); ok {
		body.Reread()
	}
	return e.Next()
}

// TestEarlyStatus: before an action over HTTP, core sends the status 103 to the innermost
// writer, because the writer of PocketBase keeps only the first status. The browser must
// still get the status of the answer.
func TestEarlyStatus(t *testing.T) {
	a := newBodyApp(t)
	srv := a.serve(t, nil, func(r appRouter) {
		r.GET("/probe/{status}", func(e *core.RequestEvent) error {
			w := e.Response
			for {
				outer, ok := w.(interface{ Unwrap() http.ResponseWriter })
				if !ok {
					break
				}
				w = outer.Unwrap()
			}
			w.WriteHeader(http.StatusEarlyHints)
			if e.Request.PathValue("status") == "303" {
				http.Redirect(e.Response, e.Request, "/open", http.StatusSeeOther)
			} else {
				http.Error(e.Response, "too large", http.StatusRequestEntityTooLarge)
			}
			return nil
		})
	})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, status := range []int{http.StatusSeeOther, http.StatusRequestEntityTooLarge} {
		early := 0
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{Got1xxResponse: func(code int, _ textproto.MIMEHeader) error {
			early = code
			return nil
		}})
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/probe/%d", srv.URL, status), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if early != http.StatusEarlyHints || resp.StatusCode != status {
			t.Errorf("the browser got %d and then %d, want 103 and then %d", early, resp.StatusCode, status)
		}
	}
}
