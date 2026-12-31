package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// writeApp writes an app with the sign-in of lvt, the pages posts and board, and this code
// in the function main.
func writeApp(t *testing.T, body, rest string) string {
	t.Helper()
	root := t.TempDir()
	setupMinimalProject(t, root)
	if err := os.Remove(filepath.Join(root, "go.mod")); err != nil { // else lvt gen auth loads modules
		t.Fatal(err)
	}
	if err := GenerateAuth(root, &AuthConfig{ModuleName: "testapp", EnablePassword: true}); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"posts", "board", "home", "api"} {
		writeFile(t, root, "app/"+pkg+"/"+pkg+".go", "package "+pkg+"\n")
	}
	writeFile(t, root, "cmd/testapp/main.go", `package main

import (
	"net/http"

	"testapp/app/api"
	"testapp/app/auth"
	"testapp/app/board"
	"testapp/app/home"
	"testapp/app/posts"
	"testapp/database"
)

func main() {
	queries, err := database.InitDB("app.db")
`+body+`
}
`+rest)
	return root
}

// TestReadApp_Pages: lvt says who can open a page only if the code shows it.
func TestReadApp_Pages(t *testing.T) {
	const (
		serve = "\n\thttp.ListenAndServe(\":8080\", nil)"
		guard = `auth.NewUserController(queries, nil, "").RequireAuth(`
	)
	names := map[Access]string{Unclear: "unclear", Everyone: "everyone", SignedIn: "signed in"}
	for name, tt := range map[string]struct {
		body, rest string
		want       []string // path and access of the page posts
	}{
		"open":           {body: `http.Handle("/posts", posts.Handler(queries))` + serve, want: []string{"/posts everyone"}},
		"protected":      {body: `http.Handle("/posts", ` + guard + `posts.Handler(queries)))` + serve, want: []string{"/posts signed in"}},
		"on two lines":   {body: "http.Handle(\"/posts\",\n" + guard + "\nposts.Handler(queries)))" + serve, want: []string{"/posts signed in"}},
		"with arguments": {body: `http.Handle("/posts", posts.Handler(first(queries)))` + serve, want: []string{"/posts everyone"}},
		"a comment":      {body: `http.Handle("/posts", posts.Handler(queries)) // before: ` + guard + serve, want: []string{"/posts everyone"}},
		"only a comment": {body: `// http.Handle("/posts", posts.Handler(queries))` + serve},
		"a different check": {body: `http.Handle("/posts", tls.RequireTLS(posts.Handler(queries)))` + serve,
			want: []string{"/posts unclear"}},
		"RequireAuth of a different type": {body: `http.Handle("/posts", other.RequireAuth(posts.Handler(queries)))` + serve,
			want: []string{"/posts unclear"}},
		"middleware around the sign-in": {body: `http.Handle("/posts", slow(` + guard + `posts.Handler(queries))))` + serve,
			want: []string{"/posts signed in"}},
		"a controller in a variable": {body: `c := auth.NewUserController(queries, nil, "")
	http.Handle("/posts", c.RequireAuth(slow(posts.Handler(queries))))` + serve, want: []string{"/posts signed in"}},
		"a variable with two values": {body: `c := auth.NewUserController(queries, nil, "")
	c = nobody
	http.Handle("/posts", c.RequireAuth(posts.Handler(queries)))` + serve, want: []string{"/posts unclear"}},
		"a page in a variable": {body: `page := ` + guard + `posts.Handler(queries))
	http.Handle("/posts", page)` + serve, want: []string{"/posts signed in"}},
		"a constant path": {body: `http.Handle(path+"/", posts.Handler(queries))` + serve, rest: `const path = "/posts"`,
			want: []string{"/posts/ everyone"}},
		"a loop": {body: `for path, page := range map[string]http.Handler{"/posts": posts.Handler(queries)} {
		http.Handle(path, page)
	}` + serve, want: []string{" unclear"}},
		"HandleFunc":                 {body: `http.HandleFunc("/posts", posts.Handler(queries).ServeHTTP)` + serve, want: []string{"/posts everyone"}},
		"a function":                 {body: `http.HandleFunc("/posts", func(w http.ResponseWriter, r *http.Request) { posts.Handler(queries).ServeHTTP(w, r) })` + serve, want: []string{" unclear"}},
		"a different mux":            {body: `router := http.NewServeMux(); router.Handle("/posts", posts.Handler(queries))` + serve, want: []string{"/posts unclear"}},
		"a mux of its own":           {body: `router := http.NewServeMux(); router.Handle("/posts", posts.Handler(queries)); http.ListenAndServe(":8080", slow(router))`, want: []string{"/posts everyone"}},
		"a mux in a mux":             {body: `inner := http.NewServeMux(); inner.Handle("/posts", posts.Handler(queries)); http.Handle("/", ` + guard + `inner))` + serve, want: []string{"/posts signed in"}},
		"a mux in a check":           {body: `inner := http.NewServeMux(); inner.Handle("/posts", posts.Handler(queries)); http.Handle("/", check(inner))` + serve, want: []string{"/posts unclear"}},
		"files of your own":          {body: `http.Handle("GET /uploads/", http.StripPrefix("/uploads/", http.FileServer(http.Dir("uploads"))))` + serve, want: []string{"GET /uploads/ everyone"}},
		"files of a function":        {body: `http.HandleFunc("/uploads/", files)` + serve, rest: "func files(w http.ResponseWriter, r *http.Request) {}", want: []string{"/uploads/ unclear"}},
		"a mux in two places":        {body: `inner := http.NewServeMux(); inner.Handle("/posts", posts.Handler(queries)); http.Handle("/a/", ` + guard + `inner)); http.Handle("/b/", inner)` + serve, want: []string{"/posts everyone"}},
		"a mux on two servers":       {body: `inner := http.NewServeMux(); inner.Handle("/posts", posts.Handler(queries)); http.Handle("/", ` + guard + `inner)); go http.ListenAndServe(":9090", inner)` + serve, want: []string{"/posts everyone"}},
		"a router of a library":      {body: `r := chi.NewRouter(); r.Handle("/auth", auth.Handler(queries)); r.Handle("/posts", posts.Handler(queries)); http.ListenAndServe(":8080", r)`, want: []string{" unclear"}},
		"the sign-in around the mux": {body: `mux := http.NewServeMux(); mux.Handle("/posts", posts.Handler(queries)); http.ListenAndServe(":8080", ` + guard + `mux))`, want: []string{"/posts unclear"}},
		"a function of main": {body: `mux := http.NewServeMux(); routes(mux, queries); srv := &http.Server{Handler: slow(mux)}; srv.ListenAndServe()`,
			rest: `func routes(m *http.ServeMux, queries any) { m.Handle("/posts", posts.Handler(queries)) }`, want: []string{"/posts everyone"}},
		"a function that makes the mux": {body: `srv := &http.Server{}; srv.Handler = routes(queries); srv.ListenAndServe()`,
			rest: `func routes(queries any) http.Handler { mux := http.NewServeMux(); mux.Handle("/posts", posts.Handler(queries)); return slow(mux) }`, want: []string{"/posts everyone"}},
	} {
		t.Run(name, func(t *testing.T) {
			app := ReadApp(writeApp(t, tt.body, tt.rest))
			if app.err != nil || app.noSign != nil {
				t.Fatal(app.err, app.noSign)
			}
			var got []string
			for _, page := range append(app.Pages("posts"), app.Uploads()...) {
				got = append(got, page.Path+" "+names[page.Access])
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// TestReadApp_OtherLine: the other line changes only who can open the page.
func TestReadApp_OtherLine(t *testing.T) {
	const guard = `auth.NewUserController(queries, nil, "").RequireAuth(`
	for line, want := range map[string]string{
		`http.Handle("/posts", posts.Handler(queries))`:                     `http.Handle("/posts", ` + guard + `posts.Handler(queries)))`,
		`http.Handle("/posts", ` + guard + `slow(posts.Handler(queries))))`: `http.Handle("/posts", slow(posts.Handler(queries)))`,
		`http.Handle("/posts", slow(posts.Handler(queries)))`:               `http.Handle("/posts", ` + guard + `slow(posts.Handler(queries))))`,
		`http.HandleFunc("/posts", posts.Handler(queries).ServeHTTP)`:       `http.Handle("/posts", ` + guard + `http.HandlerFunc(posts.Handler(queries).ServeHTTP)))`,
	} {
		pages := ReadApp(writeApp(t, line+"\n\thttp.ListenAndServe(\":8080\", nil)", "")).Pages("posts")
		if len(pages) != 1 || pages[0].Line != line || pages[0].Other != want {
			t.Errorf("%s: got %+v, want the other line %s", line, pages, want)
		}
	}
}

// TestAddRoute_Mux: a new route goes to the mux that the app serves. If lvt cannot tell
// which one that is, or if a name does not fit, main.go does not change.
func TestAddRoute_Mux(t *testing.T) {
	const todo = "\n\t// TODO: Add routes here\n"
	const admin = `admin := http.NewServeMux(); admin.HandleFunc("/stats", index); `
	for name, tt := range map[string]struct{ body, rest, want string }{
		"another name":                           {body: `router := http.NewServeMux()` + todo + `http.ListenAndServe(":8080", slow(router))`, want: "\trouter.Handle("},
		"a mux for metrics":                      {body: `mux := http.NewServeMux(); mux.HandleFunc("/metrics", nil); go http.ListenAndServe(":9090", mux); http.Handle("/", home.Handler())` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"a debug server, and the mux comes late": {body: `go http.ListenAndServe(":6060", nil)` + todo + `mux := http.NewServeMux(); mux.Handle("/", home.Handler()); http.ListenAndServe(":8080", mux)`},
		"mux in a comment":                       {body: `// mux.Handle("/", home.Handler())` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"two muxes":                              {body: `a, b := http.NewServeMux(), http.NewServeMux()` + todo + `go http.ListenAndServe(":9090", a); http.ListenAndServe(":8080", b)`},
		"the mux comes late":                     {body: todo + `router := http.NewServeMux(); http.ListenAndServe(":8080", router)`},
		"a function":                             {body: `mux := http.NewServeMux(); routes(mux, queries); http.ListenAndServe(":8080", mux)`, rest: "func routes(m *http.ServeMux, queries any) {" + todo + "}", want: "\tm.Handle("},
		"a TODO in a text":                       {body: `println("TODO: Add routes here"); http.ListenAndServe(":8080", nil)`},
		"the name is a variable":                 {body: `notes := 1; _ = notes` + todo + `http.ListenAndServe(":8080", nil)`},
		"a route of the developer":               {body: `http.HandleFunc("/notes", mine)` + todo + `http.ListenAndServe(":8080", nil)`},

		// The server of the app is in a different package, and a debug server is in main.go. The
		// route goes to the mux with the pages.
		"a server lvt does not see":                    {body: `mux := http.NewServeMux(); mux.Handle("/", home.Handler())` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"the same, and metrics":                        {body: `mux := http.NewServeMux(); mux.Handle("/", home.Handler()); http.Handle("/metrics", prom.Handler())` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"the same, no page":                            {body: `mux := http.NewServeMux(); mux.HandleFunc("/", index)` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"the same, only an API":                        {body: `mux := http.NewServeMux(); api.RegisterRoutes(mux, queries)` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"the same, a mux in a mux":                     {body: `mux, admin := http.NewServeMux(), http.NewServeMux(); admin.Handle("/board", board.Handler()); mux.Handle("/", home.Handler()); mux.Handle("/admin/", slow(admin))` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"the same, a function":                         {body: `mux := http.NewServeMux(); routes(mux, queries); go http.ListenAndServe(":6060", nil); server.Run(mux)`, rest: "func routes(m *http.ServeMux, queries any) {\nm.Handle(\"/\", home.Handler())" + todo + "}", want: "\tm.Handle("},
		"no server in main.go":                         {body: `mux := http.NewServeMux(); mux.Handle("/", home.Handler())` + todo + `server.Run(page(mux))`, rest: "func page(m *http.ServeMux) http.Handler { return m }", want: "\tmux.Handle("},
		"routes elsewhere, a debug server beside it":   {body: `mux := http.NewServeMux(); api.Register(mux)` + todo + `go http.ListenAndServe(":6060", nil); http.ListenAndServe(":8080", mux)`, want: "\tmux.Handle("},
		"the same, and a route of lvt":                 {body: `mux := http.NewServeMux(); api.Register(mux); mux.Handle("/auth", auth.Handler(queries))` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"a check around the page":                      {body: `mux, page := http.NewServeMux(), limit.New(5).Wrap(home.Handler()); mux.Handle("/", page)` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`, want: "\tmux.Handle("},
		"admin, and no home page":                      {body: admin + `go api.Run(admin); http.HandleFunc("/shop", index)` + todo + `http.ListenAndServe(":8080", nil)`},
		"two muxes with pages, no server":              {body: `a, b := http.NewServeMux(), http.NewServeMux(); a.Handle("/", home.Handler()); b.Handle("/", board.Handler())` + todo + `go http.ListenAndServe(":6060", nil); server.Run(a, b)`},
		"a home page of the developer on both servers": {body: `mux := http.NewServeMux(); mux.HandleFunc("/", index); http.HandleFunc("/", index)` + todo + `go http.ListenAndServe(":6060", nil); server.Run(slow(mux))`},

		// A second mux whose server lvt does not see changes nothing.
		"admin in a closure":               {body: admin + `go func(h http.Handler) { http.ListenAndServe(":9090", h) }(admin); http.Handle("/", home.Handler())` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"admin in a different package":     {body: admin + `go server.Run(admin); http.Handle("/", home.Handler())` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"admin in a map":                   {body: admin + `hosts["admin"] = admin; http.Handle("/", home.Handler())` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"admin, and a home page of my own": {body: admin + `go server.Run(admin); http.HandleFunc("/", index)` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},

		// lvt does not know this router. The mux beside it has no page.
		"a router of a library":              {body: `r := chi.NewRouter(); r.Handle("/", home.Handler())` + todo + `go http.ListenAndServe(":6060", nil); server.Run(r)`},
		"a router without Handle":            {body: `r := chi.NewRouter(); r.Mount("/", slow(home.Handler()))` + todo + `go http.ListenAndServe(":6060", nil); http.ListenAndServe(":8080", r)`},
		"a router, the page in a variable":   {body: `r, page := chi.NewRouter(), home.Handler(); r.With(slow).Get("/", page.ServeHTTP)` + todo + `go http.ListenAndServe(":6060", nil); http.ListenAndServe(":8080", r)`},
		"a router, and metrics":              {body: `r := chi.NewRouter(); r.Mount("/", home.Handler()); metrics := http.NewServeMux(); metrics.Handle("/metrics", nil)` + todo + `go http.ListenAndServe(":9090", metrics); http.ListenAndServe(":8080", r)`},
		"a router, http goes to the new url": {body: `r := chi.NewRouter(); r.Mount("/", home.Handler()); http.HandleFunc("/", index)` + todo + `go http.ListenAndServe(":80", nil); http.ListenAndServeTLS(":443", "c", "k", r)`},
		"a method of main.go":                {body: `s := &shop{}; s.page("/", home.Handler())` + todo + `http.ListenAndServe(":8080", nil)`, rest: `type shop struct{}; func (s *shop) page(path string, h http.Handler) { http.Handle(path, h) }`, want: "\thttp.Handle("},

		// lvt does not know the path of each page, but all of them are on the served mux.
		"the home page in a closure":      {body: `page := home.Handler(); http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { page.ServeHTTP(w, r) })` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"all pages in a loop":             {body: `for path, page := range map[string]http.Handler{"/": home.Handler()} { http.Handle(path, page) }` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"a function for each page":        {body: `page("/", home.Handler()); page("/posts", posts.Handler(queries))` + todo + `http.ListenAndServe(":8080", nil)`, rest: `func page(path string, h http.Handler) { http.Handle(path, slow(h)) }`, want: "\thttp.Handle("},
		"a function with the mux":         {body: `mux := http.NewServeMux(); page(mux, "/", home.Handler()); page(mux, "/posts", posts.Handler(queries))` + todo + `http.ListenAndServe(":8080", mux)`, rest: `func page(m *http.ServeMux, path string, h http.Handler) { m.Handle(path, slow(h)) }`, want: "\tmux.Handle("},
		"a variable with the other's mux": {body: `a, b := http.NewServeMux(), http.NewServeMux(); a, b = b, a; a.Handle("/", home.Handler())` + todo + `http.ListenAndServe(":8080", a)`},

		// A mux behind a route of the app has the same server.
		"a mux in middleware":         {body: `admin := http.NewServeMux(); admin.HandleFunc("/admin/", index); http.Handle("/admin/", check(slow(admin)))` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"a mux in a closure":          {body: `admin := http.NewServeMux(); admin.HandleFunc("/admin/", index); http.HandleFunc("/admin/", func(w http.ResponseWriter, r *http.Request) { admin.ServeHTTP(w, r) })` + todo + `http.ListenAndServe(":8080", nil)`, want: "\thttp.Handle("},
		"a mux that a function gives": {body: `http.Handle("/admin/", check(adminRoutes()))` + todo + `http.ListenAndServe(":8080", nil)`, rest: `func adminRoutes() http.Handler { m := http.NewServeMux(); m.HandleFunc("/admin/", index); return m }`, want: "\thttp.Handle("},
		"a mux that a handler uses":   {body: `http.HandleFunc("/admin/", serveAdmin)` + todo + `http.ListenAndServe(":8080", nil)`, rest: `var admin = http.NewServeMux(); func init() { admin.HandleFunc("/admin/", index) }; func serveAdmin(w http.ResponseWriter, r *http.Request) { admin.ServeHTTP(w, r) }`, want: "\thttp.Handle("},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeApp(t, tt.body, tt.rest)
			before := readFile(t, root, "cmd/testapp/main.go")
			err := ReadApp(root).addRoute(RouteInfo{Path: "/notes", HandlerCall: "notes.Handler(queries)", ImportPath: "testapp/app/notes", Protected: true})
			after := readFile(t, root, "cmd/testapp/main.go")
			if tt.want == "" {
				if err == nil || before != after {
					t.Errorf("error %v, and main.go changed: %v", err, before != after)
				}
				return
			}
			line := tt.want + `"/notes", auth.NewUserController(queries, nil, "").RequireAuth(notes.Handler(queries)))` + "\n"
			if err != nil || !strings.Contains(after, line) {
				t.Errorf("error %v, want the line %s in:\n%s", err, line, after)
			}
		})
	}
}

// TestAddRoute_SecondFile: the place for routes is in a file that imports nothing for them.
func TestAddRoute_SecondFile(t *testing.T) {
	root := writeApp(t, "\taddRoutes(queries)\n\thttp.ListenAndServe(\":8080\", nil)", "")
	writeFile(t, root, "cmd/testapp/routes.go", "package main\n\nimport \"testapp/database/models\"\n\nfunc addRoutes(queries *models.Queries) {\n\t// TODO: Add routes here\n}\n")
	for range 2 { // the second time, the route is there
		if err := ReadApp(root).addRoute(RouteInfo{Path: "/notes", HandlerCall: "notes.Handler(queries)", ImportPath: "testapp/app/notes", Protected: true}); err != nil {
			t.Fatal(err)
		}
	}
	want := `package main

import "testapp/database/models"
import "testapp/app/notes"
import "net/http"
import "testapp/app/auth"

func addRoutes(queries *models.Queries) {
	// TODO: Add routes here
	http.Handle("/notes", auth.NewUserController(queries, nil, "").RequireAuth(notes.Handler(queries)))
}
`
	if got := readFile(t, root, "cmd/testapp/routes.go"); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestInjectAPIRegistration: the API gets its import and the mux that the app serves.
func TestInjectAPIRegistration(t *testing.T) {
	for name, tt := range map[string]struct{ body, want string }{
		"default mux": {body: "\t// TODO: Add routes here\n\thttp.ListenAndServe(\":8080\", nil)", want: "\tapi.RegisterRoutes(http.DefaultServeMux, queries)\n"},
		"own mux":     {body: "\trouter := http.NewServeMux()\n\t// TODO: Add routes here\n\thttp.ListenAndServe(\":8080\", router)", want: "\tapi.RegisterRoutes(router, queries)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeApp(t, tt.body, "")
			mainGo := strings.Replace(readFile(t, root, "cmd/testapp/main.go"), "\t\"testapp/app/api\"\n", "", 1)
			writeFile(t, root, "cmd/testapp/main.go", mainGo)
			for range 2 { // the second API of an app is on the same route
				if err := InjectAPIRegistration(root, "testapp/app/api"); err != nil {
					t.Fatal(err)
				}
			}
			got := readFile(t, root, "cmd/testapp/main.go")
			for _, line := range []string{tt.want, "\t\"testapp/app/api\"\n"} {
				if strings.Count(got, line) != 1 {
					t.Errorf("main.go does not have %q one time:\n%s", line, got)
				}
			}
		})
	}
}

// TestReadApp_OwnSignInFirst: a check of the developer with the name RequireAuth does not
// take the place of the sign-in in app/auth, if main.go uses that one or if lvt just made it.
func TestReadApp_OwnSignInFirst(t *testing.T) {
	const check = "package apikey\n\nimport \"net/http\"\n\nfunc RequireAuth(next http.Handler) http.Handler { return next }\n"
	for name, imported := range map[string]bool{"both in main.go": true, "only the check in main.go": false, "after lvt gen auth": false} {
		t.Run(name, func(t *testing.T) {
			root := writeApp(t, "\thttp.Handle(\"/metrics\", apikey.RequireAuth(nil))\n\thttp.ListenAndServe(\":8080\", nil)", "")
			writeFile(t, root, "internal/apikey/apikey.go", check)
			own := "\t\"testapp/app/auth\"\n"
			if !imported {
				own = ""
			}
			mainGo := readFile(t, root, "cmd/testapp/main.go")
			writeFile(t, root, "cmd/testapp/main.go", strings.Replace(mainGo, "\t\"testapp/app/auth\"\n", own+"\t\"testapp/internal/apikey\"\n", 1))
			app, ours := ReadApp(root), imported
			if name == "after lvt gen auth" { // its routes can still be missing in main.go
				app, ours = ReadAppWithAuth(root), true
				if app.noSign == nil {
					t.Error("lvt does not say that main.go has no login")
				}
				if err := app.write(nil); err != nil || !app.ownAuth {
					t.Error("lvt forgets that it made the sign-in", err)
				}
			} else if app.noSign != nil {
				t.Error(app.noSign)
			}
			want := filepath.Join(root, "internal", "apikey")
			if ours {
				want = filepath.Join(root, "app", "auth")
			}
			if app.signIn == nil || app.signIn.dir != want {
				t.Errorf("lvt uses %+v, want %s", app.signIn, want)
			}
		})
	}
}

// TestGenerateAuth_LinkedFolder: the folder app can be a link.
func TestGenerateAuth_LinkedFolder(t *testing.T) {
	root := writeApp(t, "\thttp.Handle(\"/posts\", posts.Handler(queries))\n\t// TODO: Add routes here\n\thttp.ListenAndServe(\":8080\", nil)", "")
	if err := os.RemoveAll(filepath.Join(root, "app", "auth")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "app"), filepath.Join(root, "pages")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("pages", filepath.Join(root, "app")); err != nil {
		t.Skip(err)
	}
	if err := GenerateAuth(root, &AuthConfig{ModuleName: "testapp", EnablePassword: true}); err != nil {
		t.Fatal(err)
	}
	if got, want := readFile(t, root, "cmd/testapp/main.go"), `http.Handle("/posts", auth.NewUserController(queries, nil, "").RequireAuth(posts.Handler(queries)))`; !strings.Contains(got, want) {
		t.Errorf("main.go has no %s:\n%s", want, got)
	}
}

// TestGenerateAuth_Pages: lvt gen auth puts all resources and their files behind the
// sign-in. It changes no other line, and a second look finds nothing to change.
func TestGenerateAuth_Pages(t *testing.T) {
	const guard = `auth.NewUserController(queries, nil, "").RequireAuth(`
	open := []string{
		`http.Handle("/", home.Handler())`, `http.Handle("/board", board.Handler())`, `http.Handle("/static/", http.FileServer(http.Dir("static")))`,
		`http.Handle("/uploads/own/", http.FileServer(http.Dir("mine")))`,
		`http.Handle("/payments", payments.Handler(queries))`, `http.Handle("/avatars/", avatars.FileServer())`,
		`http.Handle("/health/db", posts.Handler(queries, nil))`,
		`api.RegisterRoutes(http.DefaultServeMux, queries)`, `// http.Handle("/old", posts.Handler(queries))`,
	}
	resources := map[string]string{ // in the folder app
		`http.Handle("/posts", HANDLER)`:                 `posts.Handler(queries)`,
		`http.Handle("/posts/", HANDLER)`:                `slow(limit(posts.Handler(queries)))`,
		`http.Handle("/healthrecords", HANDLER)`:         `healthrecords.Handler(queries)`,
		`http.Handle("/photos", HANDLER)`:                `photos.Handler(queries, store)`,
		`http.Handle("/uploads/", HANDLER)`:              `http.StripPrefix("/uploads/", store.FileServer())`,
		`http.Handle("GET /uploads/{path...}", HANDLER)`: `http.StripPrefix("/uploads/", files.FileServer())`,
	}
	for _, n := range []int{0, 1, len(resources)} { // how many resources the app has
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			root := t.TempDir()
			setupMinimalProject(t, root)
			if err := os.Remove(filepath.Join(root, "go.mod")); err != nil {
				t.Fatal(err)
			}
			for _, pkg := range []string{"posts", "photos", "healthrecords", "board", "home", "api"} {
				writeFile(t, root, "app/"+pkg+"/"+pkg+".go", "package "+pkg+"\n")
			}
			lines, want := append([]string{}, open...), []string{}
			for route, handler := range resources {
				if len(want) < n {
					lines = append(lines, strings.Replace(route, "HANDLER", handler, 1))
					want = append(want, strings.Replace(route, "HANDLER", guard+handler+")", 1))
				}
			}
			writeFile(t, root, "internal/payments/payments.go", "package payments\n")
			src := readFile(t, root, "cmd/testapp/main.go")
			src = strings.Replace(src, "\t\"testapp/database\"\n", "\t\"testapp/internal/payments\"\n\t\"testapp/app/api\"\n\t\"testapp/app/board\"\n\t\"testapp/app/healthrecords\"\n\t\"testapp/app/home\"\n\t\"testapp/app/photos\"\n\t\"testapp/app/posts\"\n\t\"testapp/database\"\n", 1)
			src = strings.Replace(src, "\t// TODO", "\t"+strings.Join(lines, "\n\t")+"\n\n\t// TODO", 1)
			writeFile(t, root, "cmd/testapp/main.go", strings.Replace(src, "_, err", "queries, err", 1))
			if err := GenerateAuth(root, &AuthConfig{ModuleName: "testapp", EnablePassword: true}); err != nil {
				t.Fatal(err)
			}
			after := readFile(t, root, "cmd/testapp/main.go")
			for _, line := range append(want, open[1:]...) {
				if strings.Count(after, "\t"+line+"\n") != 1 {
					t.Errorf("main.go has no line %s:\n%s", line, after)
				}
			}
			if got := strings.Count(after, "RequireAuth"); got != n {
				t.Errorf("%d routes are protected, want %d", got, n)
			}
			app := ReadApp(root)
			listed := map[string]string{} // each open page with its other line
			for _, page := range app.Pages("") {
				if page.Access == Everyone {
					listed[page.Path] = page.Other
				}
			}
			for path, handler := range map[string]string{"/payments": "payments.Handler(queries)", "/avatars/": "avatars.FileServer()"} {
				if want := fmt.Sprintf("http.Handle(%q, %s%s))", path, guard, handler); listed[path] != want {
					t.Errorf("%s has the other line %q, want %q", path, listed[path], want)
				}
			}
			if err := app.protectPages(); err != nil || readFile(t, root, "cmd/testapp/main.go") != after {
				t.Errorf("the second time changed main.go, error %v", err)
			}
		})
	}
}
