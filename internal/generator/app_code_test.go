package generator

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	testTodo  = "\n\t// TODO: Add routes here\n\t"
	testServe = `http.ListenAndServe(":8080", nil)`
	testLogin = "http.Handle(\"/auth\", auth.Handler(queries))\n\t"
	testGuard = `auth.NewUserController(queries, nil, "").RequireAuth(`
	testMain  = "cmd/testapp/main.go"
)

// writeApp writes an app with the sign-in of lvt, the pages posts, board and home, an API and
// this code in the function main. Each name in own is an import from internal/.
func writeApp(t *testing.T, body, rest string, own ...string) string {
	t.Helper()
	root := t.TempDir()
	setupMinimalProject(t, root)
	if err := os.Remove(filepath.Join(root, "go.mod")); err != nil { // else lvt gen auth loads modules
		t.Fatal(err)
	}
	if err := GenerateAuth(root, &AuthConfig{ModuleName: "testapp", EnablePassword: true}); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"posts", "board", "home"} {
		writeFile(t, root, "app/"+pkg+"/"+pkg+".go", "package "+pkg+"\n")
	}
	writeFile(t, root, "app/api/news.go", testAPI("/api/v1/news"))
	imports := ""
	for _, spec := range own {
		imports += "\t" + spec + "\n"
	}
	writeFile(t, root, testMain, `package main

import (
	"net/http"

	"testapp/app/api"
	"testapp/app/auth"
	"testapp/app/board"
	"testapp/app/home"
	"testapp/app/posts"
	"testapp/database"
	"testapp/database/models"
`+imports+`)

func main() {
	queries, err := database.InitDB("app.db")
	`+body+`
}
`+rest)
	return root
}

func testAPI(path string) string {
	return "package api\n\nimport \"net/http\"\n\nfunc RegisterRoutes(mux *http.ServeMux, queries any) {\n\tmux.HandleFunc(\"GET " + path + "\", nil)\n}\n"
}

// TestReadApp_Known: lvt knows an app with its own shape and with the free changes of a
// developer. For each other app it says why not, and changes nothing.
func TestReadApp_Known(t *testing.T) {
	const (
		own    = "mux := http.NewServeMux()\n\tmux.Handle(\"/auth\", auth.Handler(queries))\n\t"
		served = "\n\t" + `http.ListenAndServe(":8080", mux)`
		web    = "package web\n\nimport \"net/http\"\n\n"
	)
	type files map[string]string
	for name, tt := range map[string]struct {
		body, rest string
		imports    []string
		files      files
		change     [3]string // a file, and its old and new code
		want       string    // a part of the reason; "" if lvt knows the app
	}{
		// What a developer can change.
		"the default mux":       {body: testLogin + testServe},
		"a mux in a variable":   {body: own + served},
		"var":                   {body: "var " + strings.Replace(own, ":=", "=", 1) + served},
		"a server and its stop": {body: testLogin + `srv := &http.Server{Handler: slow(http.DefaultServeMux)}; go stop(srv); srv.ListenAndServe()`, rest: "func stop(srv *http.Server) {}"},
		"middleware":            {body: own + `handler := chain(mux, slow, limit.New(5)); handler = slow(handler); http.ListenAndServe(":8080", http.TimeoutHandler(cors.Default().Handler(handler), 5, ""))`},
		"middleware in steps":   {body: own + "var handler http.Handler = mux\n\thandler = slow(handler)\n\tif false { handler = quick(slow(handler)) }\n\t" + `http.ListenAndServe(":8080", handler)`},
		"routes of its own": {body: testLogin + `http.HandleFunc("GET /hello/{name}", hello); http.Handle(path+"x", promhttp.Handler()); http.Handle("/ws", hub)
	http.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.Dir("static")))); ` + testServe, rest: "const path = \"/x/\"\nvar hub = &room{}\nfunc hello(w http.ResponseWriter, r *http.Request) {}"},
		"the API":                {body: testLogin + "api.RegisterRoutes(http.DefaultServeMux, queries)\n\t" + testServe},
		"the API behind a check": {body: testLogin + "apiMux := http.NewServeMux()\n\tapi.RegisterRoutes(apiMux, queries)\n\t" + `http.Handle("/api/", yourCheck(apiMux)); ` + testServe},
		"other code of the app": {body: testLogin + testTodo + testServe, files: files{
			"internal/shop/shop.go":      "package shop\n\nimport \"example.com/client\"\n\nfunc Load(c *client.Client) error { return c.Get(\"/v1/items\", nil) }\n",
			"internal/shop/shop_test.go": web + "var _ = http.NewServeMux()\n",
			"internal/jobs/jobs.go":      "package jobs\n\nimport \"example.com/queue\"\n\nfunc Add(q *queue.Mux) { q.HandleFunc(\"email:deliver\", nil) }\n\nconst folder = \"uploads/avatars\"\n",
			"testdata/x/x.go":            web + "var _ = http.NewServeMux()\n",
			"tools/go.mod":               "module tools\n", "tools/x.go": web + "var _ = http.NewServeMux()\n",
			"cmd/worker/main.go": "package main\n\nimport \"net/http\"\n\nfunc main() { http.HandleFunc(\"/healthz\", nil); http.ListenAndServe(\":9090\", nil) }\n",
		}},

		// 1. One mux and one server.
		"a second server":          {body: testLogin + `go http.ListenAndServe(":6060", nil)` + "\n\t" + testServe, want: testMain + ":19 is a second server"},
		"no server":                {body: testLogin + "server.Run()", want: "has no http.Server in main()"},
		"a server in a function":   {body: testLogin + "run()", rest: `func run() { http.ListenAndServe(":8080", nil) }`, want: "has no http.Server in main()"},
		"a server without a mux":   {body: testLogin + `r := chi.NewRouter(); http.ListenAndServe(":8080", r)`, want: "a handler that is not a mux"},
		"a mux in a closure":       {body: own + `http.ListenAndServe(":8080", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { mux.ServeHTTP(w, r) }))`, want: "a handler that is not a mux"},
		"a handler set later":      {body: testLogin + `srv := &http.Server{}; srv.Handler = other; srv.ListenAndServe()`, want: "gives a server its handler later"},
		"new(http.Server)":         {body: testLogin + `srv := new(http.Server); go srv.ListenAndServe(); ` + testServe, want: "uses http.Server"},
		"a second mux":             {body: own + `admin := http.NewServeMux(); admin.HandleFunc("/stats", nil)` + served, want: "adds a route that is not a line of its own in main()"},
		"a mux in a route":         {body: testLogin + `inner := http.NewServeMux(); http.Handle("/a/", check(inner)); ` + testServe, want: "uses the mux inner"},
		"two muxes, one variable":  {body: own + `mux = other` + served, want: "a handler that is not a mux"},
		"an API mux with a page":   {body: testLogin + `m := http.NewServeMux(); api.RegisterRoutes(m, queries); m.Handle("/posts", posts.Handler(queries)); http.Handle("/api/", m); ` + testServe, want: "adds a route that is not a line of its own"},
		"an API mux on /":          {body: testLogin + `m := http.NewServeMux(); api.RegisterRoutes(m, queries); http.Handle("/", m); ` + testServe, want: "uses the mux m"},
		"the other mux too":        {body: own + `http.HandleFunc("/debug", nil)` + served, want: "adds a route that is not a line of its own"},
		"a mux of the package":     {body: `mux.Handle("/auth", auth.Handler(queries))` + served, rest: "var mux = http.NewServeMux()", want: "a handler that is not a mux"},
		"the login around the mux": {body: own + `http.ListenAndServe(":8080", ` + testGuard + "mux))", want: "uses RequireAuth outside a route"},

		// 2. Each route is a line of main() with a constant path.
		"a route in a loop":      {body: testLogin + `for _, p := range paths { http.Handle(p, page) }; ` + testServe, want: testMain + ":18 uses http.Handle,"},
		"a route in a block":     {body: testLogin + `if debug { http.HandleFunc("/debug", nil) }; ` + testServe, want: "adds a route that is not a line of its own"},
		"a route in a function":  {body: testLogin + "routes(); " + testServe, rest: `func routes() { http.HandleFunc("/x", nil) }`, want: testMain + ":20 adds a route that is not a line of its own"},
		"a route in init":        {body: testLogin + testServe, rest: `func init() { http.HandleFunc("/x", nil) }`, want: "adds a route that is not a line of its own"},
		"a route in a goroutine": {body: testLogin + `go http.HandleFunc("/x", nil); ` + testServe, want: "adds a route that is not a line of its own"},
		"a helper for pages":     {body: testLogin + `page("/posts", posts.Handler(queries)); ` + testServe, rest: `func page(path string, h http.Handler) {}`, want: "uses posts.Handler outside a route"},
		"a page in a variable":   {body: testLogin + `page := posts.Handler(queries); http.Handle("/posts", page); ` + testServe, want: "uses posts.Handler outside a route"},
		"a page in a closure":    {body: testLogin + `http.HandleFunc("/posts", func(w http.ResponseWriter, r *http.Request) { posts.Handler(queries).ServeHTTP(w, r) }); ` + testServe, want: "uses posts.Handler outside a route"},
		"a guard in a variable":  {body: testLogin + `protect := auth.NewUserController(queries, nil, "").RequireAuth; ` + testServe, want: "uses RequireAuth outside a route"},
		"a path from a variable": {body: testLogin + `p := "/x"; http.HandleFunc(p, nil); ` + testServe, want: "a route whose path is not a constant"},
		"Handle as a value":      {body: testLogin + `h := http.Handle; h("/x", nil); ` + testServe, want: "uses http.Handle,"},

		// 3. The mux goes nowhere else.
		"a mux for a function":          {body: own + "routes(mux)" + served, rest: "func routes(m any) {}", want: "uses the mux mux for more than"},
		"a mux for a package":           {body: own + "web.Routes(mux)" + served, imports: []string{`"testapp/internal/web"`}, want: "uses the mux mux for more than"},
		"the default mux for a package": {body: testLogin + "statsviz.Register(http.DefaultServeMux); " + testServe, want: "uses http.DefaultServeMux,"},
		"a method of the mux":           {body: own + "add := mux.Handle; add(p, nil)" + served, want: "uses the mux mux for more than"},
		"a mux in a type":               {body: testLogin + testServe, rest: "type server struct{ *http.ServeMux }", want: "uses http.ServeMux,"},
		"a mux for a different API":     {body: own + "api.Extra(mux)" + served, want: "uses the mux mux for more than"},
		"a mux with a new name":         {body: own + "m := mux; m.Handle(p, nil)" + served, want: "uses the mux mux for more than"},

		// 4. No route and no router elsewhere.
		"a route in a package":           {body: testLogin + testServe, files: files{"internal/web/web.go": web + "func init() { http.HandleFunc(\"/x\", nil) }\n"}, want: "internal/web/web.go:5 adds a route"},
		"a mux in a package":             {body: testLogin + testServe, files: files{"internal/web/web.go": web + "func Routes() http.Handler { return http.NewServeMux() }\n"}, want: "internal/web/web.go:5 uses http.NewServeMux,"},
		"a server in a package":          {body: testLogin + testServe, files: files{"internal/web/web.go": web + "func Run(h http.Handler) { http.ListenAndServe(\":9090\", h) }\n"}, want: "uses http.ListenAndServe,"},
		"a renamed import":               {body: testLogin + testServe, files: files{"internal/web/web.go": strings.Replace(web, `"net/http"`, `web "net/http"`, 1) + "var _ = web.NewServeMux()\n"}, want: "uses web.NewServeMux,"},
		"a dot import":                   {body: testLogin + testServe, files: files{"internal/web/web.go": strings.Replace(web, `"net/http"`, `. "net/http"`, 1)}, want: "imports a package without its name"},
		"a dot import of a page":         {body: testLogin + testServe, imports: []string{`. "testapp/app/board"`}, want: "imports a package without its name"},
		"a file with a build tag":        {body: testLogin + testServe, files: files{"cmd/testapp/debug.go": "//go:build debug\n\npackage main\n\nimport \"net/http\"\n\nfunc init() { http.HandleFunc(\"/x\", nil) }\n"}, want: "cmd/testapp/debug.go:7 adds a route"},
		"chi":                            {body: testLogin + testServe, files: files{"internal/web/web.go": "package web\n\nimport \"github.com/go-chi/chi/v5\"\n"}, want: "internal/web/web.go:3 imports a router"},
		"gorilla/mux":                    {body: testLogin + testServe, imports: []string{`"github.com/gorilla/mux"`}, want: "imports a router"},
		"middleware of chi":              {body: testLogin + testServe, imports: []string{`"github.com/go-chi/chi/v5/middleware"`, `"github.com/x/go-openrouter"`}},
		"an unknown router":              {body: testLogin + `r := fast.New(); r.Handle("/x", nil); http.Handle("/", r); ` + testServe, want: "adds a route that is not a line of its own"},
		"pprof":                          {body: testLogin + testServe, imports: []string{`_ "net/http/pprof"`}, want: "imports net/http/pprof"},
		"pprof on the unused mux":        {body: own + served, imports: []string{`_ "net/http/pprof"`}},
		"a page in a package":            {body: testLogin + testServe, files: files{"internal/web/web.go": "package web\n\nimport \"testapp/app/posts\"\n\nvar Page = posts.Handler(nil)\n"}, want: "uses posts.Handler outside a route"},
		"a page in a second program":     {body: testLogin + testTodo + testServe, files: files{"cmd/admin/main.go": "package main\n\nimport \"testapp/app/posts\"\n\nvar page = posts.Handler(nil)\n"}, want: "cmd/admin/main.go:5 uses posts.Handler"},
		"an API with more":               {body: testLogin + testServe, files: files{"app/api/files.go": strings.Replace(testAPI("/uploads/"), "RegisterRoutes", "files", 1)}, want: "app/api/files.go:6 adds a route"},
		"an API that gives the mux away": {body: testLogin + testServe, files: files{"app/api/more.go": "package api\n\nimport \"net/http\"\n\nfunc more(m *http.ServeMux) { other(m) }\n"}, want: "app/api/more.go:5 uses the mux m"},
		"a copy of LiveTemplate":         {body: testLogin + testServe, files: files{"go.work": "use ./livetemplate\n", "livetemplate/go.mod": "module github.com/livetemplate/livetemplate\n", "livetemplate/x.go": web + "var _ = http.NewServeMux()\n"}},
		"a module with a similar name":   {body: testLogin + testServe, files: files{"go.work": "use ./x\n", "x/go.mod": "module github.com/livetemplate/x\n", "x/x.go": web + "func init() { http.HandleFunc(\"/x\", nil) }\n"}, want: "x/x.go:5 adds a route"},
		"a module that the app can use":  {body: testLogin + testServe, files: files{"go.work": "use ./shared\n", "shared/go.mod": "module shared\n", "shared/x.go": web + "var _ = http.NewServeMux()\n"}, want: "shared/x.go:5 uses http.NewServeMux"},

		"two programs": {body: testLogin + testServe, files: files{"cmd/admin/main.go": "package main\n"}, want: "which program in cmd has the pages: 0 of them"},

		// 5. One sign-in, and lvt can read all code.
		"a second sign-in":        {body: testLogin + testServe, files: files{"internal/apikey/x.go": web + "func RequireAuth(next http.Handler) http.Handler { return next }\n"}, want: "internal/apikey/x.go:5 has a sign-in that lvt did not write"},
		"a different RequireAuth": {body: testLogin + testServe, files: files{"app/auth/middleware.go": web + "func (c *UserController) RequireAuth(next http.Handler) http.Handler { return next }\n"}, want: "app/auth/middleware.go:5 has a RequireAuth that lvt did not write"},
		"the sign-in of an older lvt": {body: testLogin + testServe, change: [3]string{"app/auth/auth.go", "\tuserID, err := c.tokenOwner(tok, \"session\")\n\tif err != nil {\n\t\treturn nil, err\n\t}\n\n\tuser, err := c.queries.GetUserByID(context.Background(), userID)", `	userToken, err := c.queries.GetUserToken(context.Background(), models.GetUserTokenParams{
		Token:     tok,
		ExpiresAt: sql.NullTime{Time: time.Now(), Valid: true},
	})
	if err != nil {
		return nil, err
	}

	user, err := c.queries.GetUserByID(context.Background(), userToken.UserID)`}},
		"a sign-in with a guest":   {body: testLogin + testServe, change: [3]string{"app/auth/auth.go", "\tuserID, err := c.tokenOwner(tok, \"session\")\n\tif err != nil {\n\t\treturn nil, err\n", "\tuserID, err := c.tokenOwner(tok, \"session\")\n\tif err != nil {\n\t\tuserID = guest\n"}, want: "has a GetCurrentUser that lvt did not write"},
		"a sign-in with any token": {body: testLogin + testServe, change: [3]string{"app/auth/auth.go", "\tif row.Context != kind {", "\tif row.Context == \"\" {"}, want: "has a tokenOwner that lvt did not write"},
		"a sign-in without a user": {body: testLogin + testServe, change: [3]string{"app/auth/auth.go", ") GetCurrentUser(", ") CurrentUser("}, want: "app/auth has no GetCurrentUser"},
		"a sign-in with a header":  {body: testLogin + testServe, files: files{"app/auth/key.go": web + "func (c *UserController) GetCurrentUser(r *http.Request) (*models.User, error) {\n\tuser, err := c.byKey(r.Header.Get(\"key\"))\n\treturn user, err\n}\n"}, want: "app/auth/key.go:5 has a GetCurrentUser that lvt did not write"},
		"a sign-in in main":        {body: testLogin + testServe, rest: "func LogoutHandler() {}", want: "has a sign-in that lvt did not write"},
		"main in a second file":    {body: testLogin + testServe, files: files{"cmd/testapp/server.go": "package main\n\nfunc main() {}\n"}, change: [3]string{testMain, "func main() {", "func run() {"}, want: testMain + " has no function main"},
		"a variable auth":          {body: testLogin + "if auth := smtp(); auth != nil {\n\t}\n\t" + testServe, want: testMain + ":18 has a variable auth."},
		"a variable http":          {body: testLogin + testServe + "\n\thttp := 1\n\t_ = http", want: "has a variable http."},
		"a field auth":             {body: testLogin + "mail := struct{ auth string }{auth: \"x\"}\n\t_ = mail\n\t" + testServe},
		"no route for the login":   {body: testServe, want: "has no route for the login"},
		"a file with an error":     {body: testLogin + testServe, files: files{"internal/web/web.go": "package web\nfunc {"}, want: "lvt cannot read internal/web/web.go"},
		"a closed file":            {body: testLogin + testServe, files: files{"app/posts/more.go": "->nothing"}, want: "lvt cannot read app/posts/more.go"},
		"a closed import":          {body: testLogin + testServe, imports: []string{`"testapp/internal/web"`}, files: files{"internal/web/more.go": "->nothing"}, want: "lvt cannot read internal/web/more.go"},
		"a closed folder of data":  {body: testLogin + testServe, files: files{"data/x.go": "->nothing"}},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeApp(t, tt.body, tt.rest, tt.imports...)
			for name, src := range tt.files {
				if target, link := strings.CutPrefix(src, "->"); link { // a file that nobody can read
					path := filepath.Join(root, filepath.FromSlash(name))
					if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, path); err != nil {
						t.Skip(err)
					}
					continue
				}
				writeFile(t, root, name, src)
			}
			if file := tt.change[0]; file != "" {
				src := readFile(t, root, file)
				if !strings.Contains(src, tt.change[1]) {
					t.Fatalf("%s has no %q", file, tt.change[1])
				}
				writeFile(t, root, file, strings.Replace(src, tt.change[1], tt.change[2], 1))
			}
			app, before := ReadApp(root), readFile(t, root, testMain)
			if got := fmt.Sprint(app.Unknown()); tt.want == "" && app.Unknown() != nil || !strings.Contains(got, tt.want) {
				t.Errorf("got %q, want %q", got, tt.want)
			}
			if tt.want == "" {
				return
			}
			err := app.addRoute(RouteInfo{Path: "/notes", HandlerCall: "notes.Handler(queries)", ImportPath: "testapp/app/notes", Protected: true})
			if err == nil || readFile(t, root, testMain) != before || len(app.Pages("")) > 0 || app.HasUploads() {
				t.Errorf("lvt uses an app that it does not know: %v", err)
			}
		})
	}
}

// TestReadApp_Pages: lvt reads in the route what is around a page.
func TestReadApp_Pages(t *testing.T) {
	names := map[Around]string{OwnCode: "own code", Nothing: "nothing", RequireAuth: "sign-in"}
	for line, want := range map[string][]string{ // path of the page posts, and what is around it
		`http.Handle("/posts", posts.Handler(queries))`:                                                                            {"/posts nothing"},
		`http.Handle("/posts", ` + testGuard + `posts.Handler(queries)))`:                                                          {"/posts sign-in"},
		"http.Handle(\"/posts\",\n" + testGuard + "\nposts.Handler(queries)))":                                                     {"/posts sign-in"},
		`http.Handle("/posts", posts.Handler(first(queries)))`:                                                                     {"/posts nothing"},
		`http.Handle("/posts", posts.Handler(queries)) // before: ` + testGuard:                                                    {"/posts nothing"},
		`// http.Handle("/posts", posts.Handler(queries))`:                                                                         nil,
		`http.Handle("/posts", posts.Feed(queries))`:                                                                               {"/posts nothing"},
		`http.HandleFunc("/posts", posts.Feed)`:                                                                                    {"/posts nothing"},
		`http.Handle("/posts", slow(posts.Feed(queries)))`:                                                                         {"/posts own code"},
		`http.Handle("/posts", home.Wrap(posts.Handler(queries)))`:                                                                 {"/posts own code"},
		`http.Handle("/posts", tls.RequireTLS(posts.Handler(queries)))`:                                                            {"/posts own code"},
		`http.Handle("/posts", other.RequireAuth(posts.Handler(queries)))`:                                                         {"/posts own code"},
		`http.Handle("/posts", slow(` + testGuard + `posts.Handler(queries))))`:                                                    {"/posts sign-in"},
		`http.Handle("/posts", either(` + testGuard + `posts.Handler(queries)), posts.Handler(queries)))`:                          {"/posts own code"},
		`c := auth.NewUserController(queries, nil, url); http.Handle("/posts", c.RequireAuth(slow(posts.Handler(queries))))`:       {"/posts sign-in"},
		`c := auth.NewUserController(queries, nil, url); http.Handle("/posts", c.RequireConfirmed(posts.Handler(queries)))`:        {"/posts sign-in"},
		`c := auth.NewUserController(queries, nil, url); c = nobody; http.Handle("/posts", c.RequireAuth(posts.Handler(queries)))`: {"/posts own code"},
		`http.Handle("/posts", auth.Nobody().RequireAuth(posts.Handler(queries)))`:                                                 {"/posts own code"},
		`http.Handle(path+"/", posts.Handler(queries))`:                                                                            {"/posts/ nothing"},
		`http.HandleFunc("/posts", posts.Handler(queries).ServeHTTP)`:                                                              {"/posts nothing"},
		`http.HandleFunc("/posts", ` + testGuard + `posts.Handler(queries)).ServeHTTP)`:                                            {"/posts sign-in"},
	} {
		t.Run(line, func(t *testing.T) {
			app := ReadApp(writeApp(t, testLogin+line+"\n\t"+testServe, `const path = "/posts"`))
			if app.Unknown() != nil {
				t.Fatal(app.Unknown())
			}
			var got []string
			for _, page := range app.Pages("posts") {
				got = append(got, page.Path+" "+names[page.Around])
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// TestApp_OwnRoutes: lvt names a route of the developer that can answer in place of a page,
// if its line has no RequireAuth.
func TestApp_OwnRoutes(t *testing.T) {
	line := func(route string) string { return fmt.Sprintf("http.HandleFunc(%q, mine)", route) }
	for code, named := range map[string]bool{
		line("GET /posts/export.csv"): true, line("POST /posts/{id}/like"): true, line("GET /posts/{id}"): true, line("/posts/{$}"): true,
		line("GET /posts"): true, line("files.example.com/"): true, line("GET files.example.com/posts/{id}"): true, line("GET /uploads/"): true, line("/uploads/{name}"): true, line("/uploads/{path...}"): true,
		line("/"): false, line("/hello"): false, line("/postsearch"): false, line("GET /health/{$}"): false, line("/{name}"): false, line("GET /{a}/{b}/{c}"): false,
		`http.Handle("GET /posts/new", ` + testGuard + `mine))`:                                                 false,
		`http.Handle("GET /posts/new", slow(` + testGuard + `mine)))`:                                           false,
		`http.Handle("GET /posts/new", slow(mine))`:                                                             true,
		`http.Handle("/posts/files/", http.StripPrefix("/posts/files/", http.FileServer(http.Dir("private"))))`: true,
		`http.Handle("/posts/login", auth.PasswordLoginHandler(queries))`:                                       false,
		`http.Handle("/posts/csv", web.Handler(queries))`:                                                       true,
		`http.Handle("/posts/csv", ` + testGuard + `web.Handler(queries)))`:                                     false,
		`http.Handle("/posts/board", board.Handler())`:                                                          false, // in shown
	} {
		t.Run(code, func(t *testing.T) {
			root := writeApp(t, testLogin+code+"\n\t"+testServe, "", `"testapp/internal/web"`)
			writeFile(t, root, "internal/web/web.go", "package web\n")
			app := ReadApp(root)
			if app.Unknown() != nil {
				t.Fatal(app.Unknown())
			}
			got := app.OwnRoutes(app.Pages("board"), "/posts", "/posts/", "/uploads/")
			if named && (len(got) != 1 || !strings.HasSuffix(got[0], " (main.go:19)") || !strings.Contains(code, strings.TrimSuffix(got[0], " (main.go:19)"))) || !named && len(got) > 0 {
				t.Errorf("got %q", got)
			}
		})
	}
}

// TestReadApp_OtherLine: the other line changes only RequireAuth.
func TestReadApp_OtherLine(t *testing.T) {
	for line, want := range map[string]string{
		`http.Handle("/posts", posts.Handler(queries))`:                         `http.Handle("/posts", ` + testGuard + `posts.Handler(queries)))`,
		`http.Handle("/posts", ` + testGuard + `slow(posts.Handler(queries))))`: `http.Handle("/posts", slow(posts.Handler(queries)))`,
		`http.Handle("/posts", slow(posts.Handler(queries)))`:                   `http.Handle("/posts", ` + testGuard + `slow(posts.Handler(queries))))`,
		`http.HandleFunc("/posts", posts.Handler(queries).ServeHTTP)`:           `http.Handle("/posts", ` + testGuard + `http.HandlerFunc(posts.Handler(queries).ServeHTTP)))`,
	} {
		pages := ReadApp(writeApp(t, testLogin+line+"\n\t"+testServe, "")).Pages("posts")
		if len(pages) != 1 || pages[0].Line != line || pages[0].Other != want {
			t.Errorf("%s: got %+v, want the other line %s", line, pages, want)
		}
	}
}

// TestAddRoute: a new route stands after the TODO or after the last route, with the names of
// main.go. If a name does not fit, main.go does not change.
func TestAddRoute(t *testing.T) {
	const line = `.Handle("/notes", ` + testGuard + "notes.Handler(queries)))\n"
	last := strings.TrimSuffix(testLogin, "\t")
	for name, tt := range map[string]struct{ body, old, new, want string }{
		"after the TODO":            {body: testLogin + testTodo + testServe, want: "// TODO: Add routes here\n\thttp" + line},
		"after its example":         {body: testLogin + "// TODO: Add routes here\n\t// Example: x\n\t" + testServe, want: "// Example: x\n\thttp" + line},
		"no TODO":                   {body: testLogin + testServe, want: last + "\thttp" + line},
		"a TODO in a block":         {body: testLogin + "if err != nil {" + testTodo + "}\n\t" + testServe, want: last + "\thttp" + line},
		"a TODO in a text":          {body: testLogin + "println(\"TODO: Add routes here\")\n\t" + testServe, want: last + "\thttp" + line},
		"a TODO before the mux":     {body: "// TODO: Add routes here\n\tmux := http.NewServeMux()\n\tmux.Handle(\"/auth\", auth.Handler(queries))\n\thttp.ListenAndServe(\":8080\", mux)", want: "auth.Handler(queries))\n\tmux" + line},
		"a TODO after the server":   {body: testLogin + testServe + testTodo, want: last + "\thttp" + line},
		"a route after the server":  {body: testLogin + testServe + "\n\thttp.HandleFunc(\"/late\", nil)", want: last + "\thttp" + line},
		"a mux with its own name":   {body: "router := http.NewServeMux()\n\trouter.Handle(\"/auth\", auth.Handler(queries))" + testTodo + `http.ListenAndServe(":8080", router)`, want: "\trouter" + line},
		"other import names":        {body: strings.Replace(testLogin, "auth.", "login.", 1) + testServe, old: `"testapp/app/auth"`, new: `login "testapp/app/auth"`, want: "\thttp" + strings.Replace(line, "auth.", "login.", 1)},
		"queries without a name":    {body: "http.Handle(\"/auth\", auth.Handler(nil))\n\t" + testServe, old: "queries, err :=", new: "_, err :=", want: "\tqueries, err := database.InitDB("},
		"the name is a variable":    {body: testLogin + "notes := 1\n\t_ = notes" + testTodo + testServe},
		"the route is there":        {body: testLogin + "http.HandleFunc(\"/notes\", mine)\n\t" + testServe},
		"queries and an older err":  {body: "http.Handle(\"/auth\", auth.Handler(nil))\n\t" + testServe, old: "queries, err := database", new: "err := load()\n\t_, err = database", want: "\tqueries, err := database.InitDB("},
		"err of the package":        {body: "http.Handle(\"/auth\", auth.Handler(nil))\n\t" + testServe + "\n}\n\nvar err error\n\nfunc more() {", old: "queries, err := database", new: "_, err = database"},
		"err in a struct":           {body: "http.Handle(\"/auth\", auth.Handler(nil))\n\t" + testServe, old: "queries, err := database", new: "_, s.err = database"},
		"queries is something else": {body: testLogin + testServe, old: "queries, err := database.InitDB(\"app.db\")", new: "_, err := database.InitDB(\"app.db\")\n\tqueries := 5"},
		"queries of its own":        {body: testLogin + testServe, old: "queries, err := database.InitDB(\"app.db\")", new: "queries := models.New(db)", want: "\thttp" + line},
		"two variables queries":     {body: "http.Handle(\"/auth\", auth.Handler(nil))\n\t" + testServe + "\n\tqueries := 5", old: "queries, err :=", new: "_, err :="},
		"a different queries":       {body: testLogin + testServe, old: "queries, err := database.InitDB", new: "queries, err := cache.InitDB"},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeApp(t, tt.body, "")
			if tt.old != "" {
				src := readFile(t, root, testMain)
				if !strings.Contains(src, tt.old) {
					t.Fatalf("main.go has no %q", tt.old)
				}
				writeFile(t, root, testMain, strings.Replace(src, tt.old, tt.new, 1))
			}
			before := readFile(t, root, testMain)
			app := ReadApp(root)
			if app.Unknown() != nil {
				t.Fatal(app.Unknown())
			}
			route := RouteInfo{Path: "/notes", HandlerCall: "notes.Handler(queries)", ImportPath: "testapp/app/notes", Protected: true}
			err := app.addRoute(route)
			after := readFile(t, root, testMain)
			if tt.want == "" {
				if err == nil || before != after {
					t.Errorf("error %v, and main.go changed: %v", err, before != after)
				}
				if name == "the name is a variable" && !strings.Contains(fmt.Sprint(err), `Import "testapp/app/notes" with a name of your own`) {
					t.Errorf("no advice for the name: %v", err)
				}
				return
			}
			if err != nil || !strings.Contains(after, tt.want) || !strings.Contains(after, "\t\"testapp/app/notes\"\n") {
				t.Errorf("error %v, want %s in:\n%s", err, tt.want, after)
			}
			if err := ReadApp(root).addRoute(route); err != nil || readFile(t, root, testMain) != after {
				t.Errorf("the second time changed main.go, error %v", err)
			}
		})
	}
}

// TestGenerateAuth_VariableAuth: a variable with the name auth changes nothing in an app
// without a sign-in. lvt gen auth then prints its lines, because they do not build below it.
func TestGenerateAuth_VariableAuth(t *testing.T) {
	root := writeApp(t, testTodo+"auth := smtp()\n\t_ = auth\n\thttp.Handle(\"/posts\", posts.Handler(queries))\n\t"+testServe, "")
	if err := os.RemoveAll(filepath.Join(root, "app", "auth")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, testMain, strings.Replace(readFile(t, root, testMain), "\t\"testapp/app/auth\"\n", "", 1))
	if err := ReadApp(root).addRoute(RouteInfo{Path: "/notes", HandlerCall: "notes.Handler(queries)", ImportPath: "testapp/app/notes"}); err != nil {
		t.Fatal(err)
	}
	before := readFile(t, root, testMain)
	if err := GenerateAuth(root, &AuthConfig{ModuleName: "testapp", EnablePassword: true}); err != nil {
		t.Fatal(err)
	}
	if after := readFile(t, root, testMain); after != before {
		t.Errorf("lvt gen auth changed main.go:\n%s", after)
	}
}

// TestProtectPages: a route with two pages gets one RequireAuth.
func TestProtectPages(t *testing.T) {
	const both = "pick(posts.Handler(queries), board.Handler(queries))"
	root := writeApp(t, testLogin+`http.Handle("/both", `+both+")\n\t"+testServe, "")
	if err := ReadApp(root).protectPages(); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, root, testMain); !strings.Contains(got, `http.Handle("/both", `+testGuard+both+"))\n") {
		t.Errorf("main.go is\n%s", got)
	}
}

// TestUploadRoutes: the lines have the names of main.go.
func TestUploadRoutes(t *testing.T) {
	root := writeApp(t, testLogin+testServe, "")
	writeFile(t, root, testMain, strings.NewReplacer(`"net/http"`, `web "net/http"`, "http.", "web.").Replace(readFile(t, root, testMain)))
	want := []string{
		`store := storage.NewLocalStore("uploads", "/uploads")`,
		`web.Handle("/uploads/", ` + testGuard + `web.StripPrefix("/uploads/", store.FileServer())))`,
		`web.Handle("/photos", ` + testGuard + `photos.Handler(queries, store)))`,
	}
	if got := ReadApp(root).UploadRoutes("photos", false); !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestInjectAPIRegistration: the API gets its import and the mux that the app serves.
func TestInjectAPIRegistration(t *testing.T) {
	for name, tt := range map[string]struct{ body, want string }{
		"default mux": {body: testLogin + testTodo + testServe, want: "\tapi.RegisterRoutes(http.DefaultServeMux, queries)\n"},
		"own mux":     {body: "router := http.NewServeMux()\n\trouter.Handle(\"/auth\", auth.Handler(queries))" + testTodo + `http.ListenAndServe(":8080", router)`, want: "\tapi.RegisterRoutes(router, queries)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			root := writeApp(t, tt.body, "")
			writeFile(t, root, testMain, strings.Replace(readFile(t, root, testMain), "\t\"testapp/app/api\"\n", "", 1))
			for range 2 { // the second API of an app is on the same route
				InjectAPIRegistration(root, "testapp/app/api")
			}
			got := readFile(t, root, testMain)
			for _, line := range []string{tt.want, "\t\"testapp/app/api\"\n"} {
				if strings.Count(got, line) != 1 {
					t.Errorf("main.go does not have %q one time:\n%s", line, got)
				}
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
				t.Errorf("%d routes have RequireAuth, want %d", got, n)
			}
			app := ReadApp(root)
			listed := map[string]string{} // each open page with its other line
			for _, page := range app.Pages("") {
				if page.Around == Nothing {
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
