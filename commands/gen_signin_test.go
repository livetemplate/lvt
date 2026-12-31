package commands

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/livetemplate/lvt/internal/generator"
)

// caveat stands one time in what a command prints about RequireAuth.
const caveat = "Your own routes and middleware can still answer for a part of these addresses.\n"

// TestGen_SaysWhatHasRequireAuth reads what lvt gen prints in an app with a sign-in, and in
// one without it.
func TestGen_SaysWhatHasRequireAuth(t *testing.T) {
	const (
		login = "🔒 RequireAuth is around "
		none  = "⚠️  No RequireAuth is around "
		guard = `auth.NewUserController(queries, nil, "").RequireAuth(`
	)
	posts := []string{"resource", "posts", "title:string", "--edit-mode", "page"}
	comments := []string{"resource", "comments", "text:string", "posts_id:references:posts", "--parent", "posts"}
	files := []string{"resource", "photos", "title:string", "photo:image", "--edit-mode", "page"}
	board, api := []string{"view", "board"}, []string{"api", "news", "title:string"}

	t.Run("no sign-in", func(t *testing.T) {
		newTestApp(t)
		for _, args := range [][]string{posts, comments, files, board, api} {
			out := printed(t, args)
			for _, never := range []string{login, none, "RequireAuth", caveat} {
				if strings.Contains(out, never) {
					t.Errorf("lvt gen %s says %q:\n%s", args[0], never, out)
				}
			}
		}
	})

	t.Run("sign-in", func(t *testing.T) {
		appDir := newTestApp(t)
		genAuth(t, appDir, "users")
		says := func(args []string, want ...string) {
			t.Helper()
			out := printed(t, args)
			for _, line := range want {
				if !strings.Contains(out, line) {
					t.Errorf("lvt gen %s does not say %q:\n%s", strings.Join(args, " "), line, out)
				}
			}
			for _, one := range []string{login, none} {
				if strings.Contains(out, one) && !strings.Contains(strings.Join(want, "\n"), one) {
					t.Errorf("lvt gen %s says %q:\n%s", strings.Join(args, " "), one, out)
				}
			}
		}
		says(posts, login+"/posts and /posts/ in main.go.\n", caveat,
			`  http.Handle("/posts", `+guard+"posts.Handler(queries)))\n", `  http.Handle("/posts/", `+guard+"posts.Handler(queries)))\n",
			"  http.Handle(\"/posts\", posts.Handler(queries))\n", "  http.Handle(\"/posts/\", posts.Handler(queries))\n")
		says(comments, login, "parent's detail page")
		says([]string{"resource", "albums", "title:string", "cover:image", "--edit-mode", "page"})
		says([]string{"resource", "songs", "albums_id:references:albums", "--parent", "albums"}, "lvt finds no route for albums in main.go")
		says(files, "  RequireAuth is around each route in these lines.", caveat, `http.Handle("/uploads/", `+guard+`http.StripPrefix("/uploads/", store.FileServer())))`,
			`http.Handle("/photos", `+guard+"photos.Handler(queries, store)))", `http.Handle("/photos/", `+guard+"photos.Handler(queries, store)))")
		says(board, none+"/board in main.go.\n", caveat, "  http.Handle(\"/board\", board.Handler())\n", `  http.Handle("/board", `+guard+"board.Handler()))\n")
		says(api, "lvt writes no login check into these endpoints", "api.RegisterRoutes(")

		// The developer removes RequireAuth from one route of the parent, then from both.
		mainGo := filepath.Join(appDir, "cmd", "testapp", "main.go")
		src := readTree(t, appDir)["cmd/testapp/main.go"]
		one := strings.Replace(src, `"/posts/", `+guard+"posts.Handler(queries))", `"/posts/", posts.Handler(queries)`, 1)
		if err := os.WriteFile(mainGo, []byte(one), 0o644); err != nil {
			t.Fatal(err)
		}
		says([]string{"resource", "votes", "posts_id:references:posts", "--parent", "posts"}, login+"/posts in main.go.\n", none+"/posts/ in main.go.\n")
		src = strings.ReplaceAll(src, guard+"posts.Handler(queries))", "posts.Handler(queries)")
		if err := os.WriteFile(mainGo, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		says([]string{"resource", "likes", "posts_id:references:posts", "--parent", "posts"}, none+"/posts and /posts/ in main.go.\n")

		// lvt does not know this RequireAuth.
		middleware := filepath.Join(appDir, "app", "auth", "middleware.go")
		src = strings.ReplaceAll(readTree(t, appDir)["app/auth/middleware.go"], "RequireAuth(next", "RequireAuth(role string, next")
		if err := os.WriteFile(middleware, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		const own, reason = "authController is your controller", "app/auth/middleware.go:22 has a RequireAuth that lvt did not write"
		says([]string{"resource", "tasks", "title:string"}, own, reason, "lvt added no route for /tasks", `http.Handle("/tasks", authController.RequireAuth(tasks.Handler(queries)))`)
		says([]string{"resource", "images", "title:string", "image:image"}, own, reason, `http.Handle("/images", authController.RequireAuth(images.Handler(queries, store)))`)
		says([]string{"view", "help"}, reason, `http.Handle("/help", help.Handler())`, `http.Handle("/help", authController.RequireAuth(help.Handler()))`)
	})
}

// TestGen_KnownApps: lvt knows an app from each kit with its commands in each order, and an
// app from an older lvt. The developer has a route and middleware of his own.
func TestGen_KnownApps(t *testing.T) {
	posts, tags := []string{"resource", "posts", "title:string", "--edit-mode", "page"}, []string{"resource", "tags", "name:string"}
	board, api, auth := []string{"view", "board"}, []string{"api", "news", "title:string", "--skip-validation"}, []string{"auth", "--skip-validation"}
	notes := []string{"resource", "notes", "title:string"}
	edit := func(t *testing.T, appDir string) {
		editMain(t, appDir, "\t// Home page\n", "\thttp.Handle(\"/metrics\", metrics.Handler())\n\t// Home page\n")
		editMain(t, appDir, "\t\trecoveryMiddleware,\n", "\t\trecoveryMiddleware,\n\t\tcompress.Middleware(5),\n")
	}
	check := func(t *testing.T, appDir string, guarded int) {
		t.Helper()
		if app := generator.ReadApp(appDir); app.Unknown() != nil {
			t.Error(app.Unknown())
		}
		if src := readTree(t, appDir)["cmd/testapp/main.go"]; strings.Count(src, "RequireAuth(") != guarded {
			t.Errorf("main.go does not have RequireAuth %d times:\n%s", guarded, src)
		}
	}
	for name, commands := range map[string][][]string{
		"nothing": {}, "a resource": {posts}, "auth": {auth}, "auth at the end": {posts, board, api, tags, notes, auth},
		"auth first": {auth, api, board, posts, tags, notes}, "auth in the middle": {board, posts, auth, notes, tags, api}, "api first": {api, posts, auth, tags, board, notes},
	} {
		for _, kit := range []string{"multi", "single"} {
			t.Run(kit+" "+name, func(t *testing.T) {
				appDir := newTestApp(t, "--kit", kit)
				guarded := 0
				for i, args := range commands {
					if i == 1 {
						edit(t, appDir)
					}
					if args[0] == "auth" && kit == "single" { // this kit has no sign-in
						continue
					}
					if out := printed(t, args); strings.Contains(out, "lvt added no route") {
						t.Errorf("lvt gen %v says:\n%s", args, out)
					}
					if kit == "multi" && len(commands) > 1 && args[0] == "resource" {
						guarded++
						if args[1] == "posts" {
							guarded++
						}
					}
				}
				check(t, appDir, guarded)
			})
		}
	}

	// lvt v0.10.0 to v0.18.1 wrote the same lines.
	old, err := os.ReadFile(filepath.Join("testdata", "main-v0.18.1.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Run("an older lvt", func(t *testing.T) {
		appDir := newTestApp(t)
		for _, args := range [][]string{posts, board, api, auth} {
			printed(t, args)
		}
		for _, pkg := range []string{"tags", "photos"} {
			if err := os.CopyFS(filepath.Join(appDir, "app", pkg), os.DirFS(filepath.Join(appDir, "app", "board"))); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(appDir, "cmd", "testapp", "main.go"), old, 0o644); err != nil {
			t.Fatal(err)
		}
		edit(t, appDir)
		check(t, appDir, 2)
		out := printed(t, notes)
		for _, line := range []string{"RequireAuth is around /notes in main.go.\n", `  http.Handle("/notes", auth.NewUserController(queries, nil, "").RequireAuth(notes.Handler(queries)))`} {
			if !strings.Contains(out, line) {
				t.Errorf("lvt does not say %q:\n%s", line, out)
			}
		}
		check(t, appDir, 3)
	})
}

// TestGen_UnknownApp: lvt does not know an app with a second server. It leaves main.go and the
// home page as they are, prints the lines, and says nothing about the routes of main.go.
func TestGen_UnknownApp(t *testing.T) {
	const todo, serve = "\t// TODO: Add routes here", "\tgo http.ListenAndServe(\":6060\", nil)\n"
	guard := func(call string) string { return `auth.NewUserController(queries, nil, "").RequireAuth(` + call + ")" }
	for name, tt := range map[string]struct {
		auth     bool // before the change of the developer
		old, new string
		mux, api string
	}{
		"a second server":               {old: todo, new: serve + todo, mux: "http", api: "apiMux"},
		"a second server and a sign-in": {auth: true, old: todo, new: serve + todo, mux: "http", api: "apiMux"},
		"a route in a loop":             {auth: true, old: todo, new: "\tfor range 1 {\n\t\thttp.HandleFunc(\"/x\", nil)\n\t}\n" + todo, mux: "http", api: "http.DefaultServeMux"},
	} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			printed(t, []string{"resource", "posts", "title:string"})
			if tt.auth {
				printed(t, []string{"auth", "--skip-validation"})
			}
			editMain(t, appDir, tt.old, tt.new)
			before := readTree(t, appDir)
			notes := "notes.Handler(queries)"
			if tt.auth {
				notes = guard(notes)
			}
			steps := []struct {
				args []string
				want []string
			}{
				{[]string{"view", "board"}, []string{tt.mux + `.Handle("/board", board.Handler())`, `Import "testapp/app/board"`}},
				{[]string{"api", "news", "title:string", "--skip-validation"}, []string{"api.RegisterRoutes(" + tt.api + ", queries)"}},
				{[]string{"resource", "notes", "title:string"}, []string{tt.mux + `.Handle("/notes", ` + notes + ")"}},
				{[]string{"resource", "comments", "text:string", "posts_id:references:posts", "--parent", "posts"}, []string{"lvt does not know all routes of this app"}},
			}
			if !tt.auth {
				steps = append(steps, struct{ args, want []string }{[]string{"auth", "--skip-validation"}, []string{
					tt.mux + `.Handle("/auth", auth.Handler(queries))`, tt.mux + `.Handle("/auth/login", auth.PasswordLoginHandler(queries))`,
					"The login does not work before these lines are in main.go.", "The pages that the app has stay as they are.", guard("…"), `<a href="/auth">Login</a>`,
				}})
			}
			steps = append(steps, []struct{ args, want []string }{
				{[]string{"resource", "tags", "name:string"}, []string{tt.mux + `.Handle("/tags", ` + guard("tags.Handler(queries)") + ")"}},
				{[]string{"resource", "photos", "title:string", "photo:image"}, []string{tt.mux + `.Handle("/photos", ` + guard("photos.Handler(queries, store)") + ")", tt.mux + `.Handle("/uploads/", ` + guard(`http.StripPrefix("/uploads/", store.FileServer())`) + ")", "already, leave this line out"}},
			}...)
			for _, step := range steps {
				out := printed(t, step.args)
				if signIn := tt.auth || step.args[1] == "tags" || step.args[1] == "photos"; signIn && step.args[1] == "comments" {
					step.want = append(step.want, "Look in main.go if RequireAuth is around the page of posts.")
				} else if signIn {
					step.want = append(step.want, "lvt puts no sign-in around a line without RequireAuth.")
				}
				for _, line := range append(step.want, "cmd/testapp/main.go:") {
					if !strings.Contains(out, line) {
						t.Errorf("lvt gen %s does not say %q:\n%s", strings.Join(step.args, " "), line, out)
					}
				}
				for _, claim := range []string{"🔒", "No RequireAuth", caveat, "a resource that you add later", "RequireAuth(auth."} {
					if strings.Contains(out, claim) {
						t.Errorf("lvt gen %s says %q:\n%s", strings.Join(step.args, " "), claim, out)
					}
				}
			}
			after := readTree(t, appDir)
			for _, file := range []string{"cmd/testapp/main.go", "app/home/home.go", "app/home/home.tmpl", "app/posts/posts_test.go"} {
				if after[file] != before[file] {
					t.Errorf("lvt changed %s:\n%s", file, after[file])
				}
			}
		})
	}
}

// TestAuth_SaysWhatHasRequireAuth: the answer that a script gives to lvt gen auth changes
// nothing. RequireAuth is around all resources, and lvt names each page without it.
func TestAuth_SaysWhatHasRequireAuth(t *testing.T) {
	var mains []string
	for _, answer := range []string{"", "all\n", "none\n", "1\n"} {
		appDir := newTestApp(t)
		for _, args := range [][]string{
			{"resource", "posts", "title:string", "--edit-mode", "page"}, {"resource", "tags", "name:string"},
			{"resource", "photos", "title:string", "photo:image"}, {"view", "board"},
		} {
			printed(t, args)
		}
		stdin := filepath.Join(t.TempDir(), "in")
		if err := os.WriteFile(stdin, []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
		in, err := os.Open(stdin)
		if err != nil {
			t.Fatal(err)
		}
		before := os.Stdin
		os.Stdin = in
		out := printed(t, []string{"auth", "--skip-validation"})
		os.Stdin = before
		in.Close()
		for _, line := range []string{"🔒 RequireAuth is around /posts, /posts/ and /tags in main.go.\n", "⚠️  No RequireAuth is around / and /board in main.go.\n", caveat, "lvt finds no route for /photos in main.go."} {
			if !strings.Contains(out, line) {
				t.Errorf("the answer %q: lvt gen auth does not say %q:\n%s", answer, line, out)
			}
		}
		mains = append(mains, readTree(t, appDir)["cmd/testapp/main.go"])
		if mains[0] != mains[len(mains)-1] {
			t.Errorf("the answer %q changes main.go", answer)
		}
	}
}

// TestGen_NamesOwnRoutes: a route of the developer that can answer in place of a page has no
// RequireAuth. lvt gen resource and lvt gen auth name it, with its line.
func TestGen_NamesOwnRoutes(t *testing.T) {
	const (
		todo   = "\t// TODO: Add routes here"
		routes = "\thttp.HandleFunc(\"GET /posts/export.csv\", mine)\n\thttp.HandleFunc(\"GET /hello\", mine)\n"
		names  = "⚠️  Your route GET /posts/export.csv (main.go:"
		export = "\thttp.Handle(\"GET /posts/export.csv\", export.Handler(queries))\n" // a handler in the folder internal
	)
	posts, auth := []string{"resource", "posts", "title:string", "--edit-mode", "page"}, []string{"auth", "--skip-validation"}
	for name, steps := range map[string][2][]string{"lvt gen auth": {posts, auth}, "lvt gen resource": {auth, posts}, "a Handler": {auth, posts}} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			printed(t, steps[0])
			if name == "a Handler" {
				editMain(t, appDir, "import (\n", "import (\n\t\"testapp/internal/export\"\n")
				editMain(t, appDir, todo, export+todo)
			} else {
				editMain(t, appDir, todo, routes+todo)
			}
			out := printed(t, steps[1])
			_, line, _ := strings.Cut(out, names)
			var at int
			if n, _ := fmt.Sscanf(line, "%d) has no RequireAuth.\n", &at); n != 1 || !strings.Contains(strings.Split(readTree(t, appDir)["cmd/testapp/main.go"], "\n")[at-1], "export.csv") {
				t.Errorf("lvt does not name the route with its line:\n%s", out)
			}
			if strings.Count(out, "Your route") != 1 || strings.Count(out, caveat) != 1 {
				t.Errorf("lvt says too much or too little:\n%s", out)
			}
		})
	}
}

// TestGen_RefusesBeforeItWrites: lvt stops before it writes, if the name is in use or if it
// cannot change the parent.
func TestGen_RefusesBeforeItWrites(t *testing.T) {
	appDir := newTestApp(t)
	for _, args := range [][]string{{"resource", "posts", "title:string"}, {"view", "board"}} {
		printed(t, args)
	}
	refusesGen(t, appDir, []string{"resource", "home", "title:string"}, "exists. Take a different name")
	printed(t, []string{"view", "home"}) // a view can take the place of the first home page
	refusesGen(t, appDir, []string{"resource", "auth", "title:string"}, "the package of the sign-in")
	refusesGen(t, appDir, []string{"view", "auth"}, "the package of the sign-in")
	for _, name := range []string{"posts", "Board", "home"} {
		refusesGen(t, appDir, []string{"resource", name, "title:string"}, "exists. Take a different name")
		refusesGen(t, appDir, []string{"view", name}, "exists. Take a different name")
	}

	for file, edit := range map[string][2]string{
		"app/posts/posts.go":   {"livetemplate.WithParseFiles", "parse"},
		"app/posts/posts.tmpl": {"detail", "other"},
	} {
		path := filepath.Join(appDir, filepath.FromSlash(file))
		src := readTree(t, appDir)[file]
		if err := os.WriteFile(path, []byte(strings.ReplaceAll(strings.ReplaceAll(src, edit[0], edit[1]), "Detail Content", "")), 0o644); err != nil {
			t.Fatal(err)
		}
		comments := []string{"resource", "comments", "text:string", "posts_id:references:posts", "--parent", "posts"}
		refusesGen(t, appDir, comments, "lvt cannot put comments in "+filepath.Base(file))
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestGen_UploadsOfYourOwn: main.go serves /uploads/ already, so lvt prints no second route,
// and names this route.
func TestGen_UploadsOfYourOwn(t *testing.T) {
	appDir := newTestApp(t)
	mainGo := filepath.Join(appDir, "cmd", "testapp", "main.go")
	src := readTree(t, appDir)["cmd/testapp/main.go"]
	const todo = "\t// TODO: Add routes here"
	own := `http.Handle("/uploads/", http.StripPrefix("/uploads/", http.FileServer(http.Dir("files"))))`
	for _, route := range []string{"/uploads/", "/uploads/{name}", "/uploads/{path...}", "GET /uploads/", "GET /uploads/{path...}"} {
		if err := os.WriteFile(mainGo, []byte(strings.Replace(src, todo, "\t"+strings.Replace(own, "/uploads/", route, 1)+"\n"+todo, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if route == "/uploads/" {
			if out := printed(t, []string{"auth"}); !strings.Contains(out, "Your route /uploads/ (main.go:") {
				t.Errorf("lvt gen auth does not name the route for the files:\n%s", out)
			}
			src = strings.Replace(readTree(t, appDir)["cmd/testapp/main.go"], "\t"+own+"\n", "", 1)
		}
		out := printed(t, []string{"resource", "photos" + fmt.Sprint(len(route)), "title:string", "photo:image"})
		if strings.Contains(out, "store.FileServer()") || !strings.Contains(out, "Your route "+route+" (main.go:") {
			t.Errorf("%s: lvt gen resource says:\n%s", route, out)
		}
	}

	// lvt prints its line, and names the open route for a part of the files.
	for i, route := range []string{"/uploads/own/", "localhost/uploads/"} {
		if err := os.WriteFile(mainGo, []byte(strings.Replace(src, todo, "\t"+strings.Replace(own, "/uploads/", route, 1)+"\n"+todo, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		out := printed(t, []string{"resource", "files" + fmt.Sprint(i), "title:string", "photo:image"})
		if !strings.Contains(out, "store.FileServer()") || !strings.Contains(out, "Your route "+route+" (main.go:") {
			t.Errorf("%s: lvt gen resource says:\n%s", route, out)
		}
	}
}

// TestGen_RouteForUploads: only a route for /uploads/ takes the place of the printed line.
func TestGen_RouteForUploads(t *testing.T) {
	for name, tt := range map[string]struct {
		code string
		line bool
	}{
		"a different folder": {code: `http.Handle("/avatars/", http.StripPrefix("/avatars/", avatars.FileServer()))`, line: true},
		"a part of it":       {code: `http.Handle("/uploads/own/", http.FileServer(http.Dir("own")))`, line: true},
		"with a method":      {code: `http.Handle("GET /uploads/", http.FileServer(http.Dir("own")))`},
		"a wildcard":         {code: `http.Handle("/uploads/{path...}", http.FileServer(http.Dir("own")))`},
		"a name":             {code: `http.HandleFunc("GET /uploads/{name}", nil)`},
		"only the folder":    {code: `http.HandleFunc("/uploads/{$}", nil)`, line: true},
		"a form":             {code: `http.HandleFunc("POST /uploads/", nil)`, line: true},
	} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			editMain(t, appDir, "\t// TODO: Add routes here", "\t"+tt.code+"\n\t// TODO: Add routes here")
			out := printed(t, []string{"resource", "photos", "title:string", "photo:image"})
			if got := strings.Contains(out, "store.FileServer()"); got != tt.line || strings.Contains(out, "has a route for /uploads/ already") == tt.line {
				t.Errorf("lvt prints the line for /uploads/: %v\n%s", got, out)
			}
			if !strings.Contains(out, "give this name to the first result of database.InitDB") {
				t.Errorf("lvt does not say where queries is from:\n%s", out)
			}
		})
	}
}

// TestGen_ResourceWithFiles: RequireAuth is around the printed lines. lvt names a route of the
// developer for a part of the files. The next resource uses the store that main.go has.
func TestGen_ResourceWithFiles(t *testing.T) {
	const says = "RequireAuth is around each route in these lines."
	appDir := newTestApp(t)
	printed(t, []string{"auth", "--skip-validation"})
	if out := printed(t, []string{"resource", "photos", "title:string", "photo:image"}); !strings.Contains(out, says) || !strings.Contains(out, "store := ") {
		t.Errorf("lvt says:\n%s", out)
	}
	editMain(t, appDir, "\t// TODO: Add routes here", "\tstore := storage.NewLocalStore(\"uploads\", \"/uploads\")\n\t// TODO: Add routes here")
	if out := printed(t, []string{"resource", "docs", "title:string", "doc:file"}); !strings.Contains(out, says) || strings.Contains(out, "store := ") || strings.Contains(out, "pkg/storage") {
		t.Errorf("lvt prints a second store:\n%s", out)
	}

	editMain(t, appDir, "\t// TODO: Add routes here", "\thttp.Handle(\"/uploads/free/\", http.FileServer(http.Dir(\"free\")))\n\t// TODO: Add routes here")
	if out := printed(t, []string{"resource", "songs", "title:string", "song:file"}); !strings.Contains(out, "Your route /uploads/free/ (main.go:") {
		t.Errorf("lvt does not name the route for a part of the files:\n%s", out)
	}
}

// TestAuth_HomePage: the home page shows the login if lvt can change home.go and each
// home.Handler() of the app. Else both stay as they are, so that the app and its tests build.
func TestAuth_HomePage(t *testing.T) {
	const (
		call   = `	http.Handle("/", home.Handler())`
		homeGo = "app/home/home.go"
	)
	write := func(name, src string) func(*testing.T, string) {
		return func(t *testing.T, appDir string) {
			t.Helper()
			path := filepath.Join(appDir, filepath.FromSlash(name))
			if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(src), 0o644)); err != nil {
				t.Fatal(err)
			}
		}
	}
	edit := func(name, old, new string) func(*testing.T, string) {
		return func(t *testing.T, appDir string) {
			t.Helper()
			src := readTree(t, appDir)[name]
			if !strings.Contains(src, old) {
				t.Fatalf("%s has no %q", name, old)
			}
			write(name, strings.ReplaceAll(src, old, new))(t, appDir)
		}
	}
	const mainGo, todo = "cmd/testapp/main.go", "// TODO: Add routes here"
	for name, tt := range map[string]struct {
		edits []func(*testing.T, string)
		login bool // the home page gets it; else nothing changes
	}{
		"as generated":              {login: true},
		"no TODO":                   {login: true, edits: []func(*testing.T, string){edit(mainGo, todo, "// Routes")}},
		"a second home page":        {login: true, edits: []func(*testing.T, string){edit(mainGo, call, call+"\n\thttp.Handle(\"/home\", home.Handler())")}},
		"two handlers in a route":   {login: true, edits: []func(*testing.T, string){edit(mainGo, call, "\thttp.Handle(\"/\", pick(home.Handler(), home.Handler()))")}},
		"a different function":      {edits: []func(*testing.T, string){edit(mainGo, call, "\thttp.Handle(\"/\", home.Page())"), write("app/home/more.go", "package home\n\nimport \"net/http\"\n\nfunc Page() http.Handler { return nil }\n")}},
		"a second server":           {edits: []func(*testing.T, string){edit(mainGo, call, call+"\n\tgo http.ListenAndServe(\":9090\", nil)")}},
		"queries has another name":  {edits: []func(*testing.T, string){edit(mainGo, "_, err := database", "db, err := database"), edit(mainGo, call, "\t_ = db\n"+call)}},
		"a test of the home page":   {edits: []func(*testing.T, string){write("app/home/more_test.go", "package home\n\nvar page = Handler()\n")}},
		"a test in main":            {edits: []func(*testing.T, string){write("cmd/testapp/main_test.go", "package main\n\nimport \"testapp/app/home\"\n\nvar page = home.Handler()\n")}},
		"a Mount of the developer":  {edits: []func(*testing.T, string){write("app/home/more.go", "package home\n\nfunc (c *HomeController) Mount() {}\n")}},
		"no field LastUpdated":      {edits: []func(*testing.T, string){edit(homeGo, "LastUpdated", "Changed")}},
		"parameters of its own":     {edits: []func(*testing.T, string){edit(homeGo, "func Handler()", "func Handler(names ...string)")}},
		"IsLoggedIn of its own":     {edits: []func(*testing.T, string){edit(homeGo, "\tLastUpdated  string", "\tIsLoggedIn bool\n\tLastUpdated  string")}},
		"no block in the template":  {edits: []func(*testing.T, string){edit("app/home/home.tmpl", `{{define "content"}}`, `{{define "body"}}`)}},
		"a main.go with a mistake":  {edits: []func(*testing.T, string){edit(mainGo, "func main() {", "func main() {{")}},
		"a second file with a typo": {edits: []func(*testing.T, string){write("cmd/testapp/routes.go", "package main\nfunc {")}},
	} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			for _, edit := range tt.edits {
				edit(t, appDir)
			}
			if name != "as generated" { // without it, lvt loads no modules
				if err := os.Remove(filepath.Join(appDir, "go.mod")); err != nil {
					t.Fatal(err)
				}
			}
			before := readTree(t, appDir)
			out := printed(t, []string{"auth", "--skip-validation"})
			after := readTree(t, appDir)
			if tt.login {
				if src := after[mainGo]; strings.Contains(src, "home.Handler()") || !strings.Contains(src, "home.Handler(queries)") || strings.Contains(src, "_, err := database.InitDB") {
					t.Errorf("main.go is\n%s", src)
				}
				if !strings.Contains(after[homeGo], "func Handler(queries *models.Queries)") || !strings.Contains(after["app/home/home.tmpl"], "/auth/logout") || strings.Contains(out, "does not change the home page") {
					t.Errorf("the home page has no login:\n%s", out)
				}
				return
			}
			for file, src := range after {
				if strings.HasPrefix(file, "app/home/") && src != before[file] || strings.Contains(src, "home.Handler(queries)") {
					t.Errorf("lvt changed %s:\n%s", file, src)
				}
			}
			if name != "IsLoggedIn of its own" && !strings.Contains(out, "\n     <a href=\"/auth\">Login</a>\n") {
				t.Errorf("lvt does not print the link to the login:\n%s", out)
			}
		})
	}
}

// TestGen_FolderThatLvtCannotRead: a closed folder with the data of a database changes
// nothing. If it is a part of the app, lvt names it and changes nothing in main.go.
func TestGen_FolderThatLvtCannotRead(t *testing.T) {
	closed := func(t *testing.T, appDir, name string) string {
		dir := filepath.Join(appDir, filepath.FromSlash(name))
		if err := os.Mkdir(dir, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadDir(dir); err != nil {
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			return name
		}
		// The administrator can read each folder. A link to nothing is a file that he cannot read.
		if err := errors.Join(os.Chmod(dir, 0o755), os.Symlink("nothing", filepath.Join(dir, "x.go"))); err != nil {
			t.Fatal(err)
		}
		return name + "/x.go"
	}
	posts := []string{"resource", "posts", "title:string", "--skip-validation"}
	t.Run("data", func(t *testing.T) {
		appDir := newTestApp(t)
		closed(t, appDir, "data")
		printed(t, []string{"resource", "tags", "name:string"})
		if out := printed(t, []string{"auth", "--skip-validation"}); !strings.Contains(out, "RequireAuth is around /tags in main.go.") {
			t.Errorf("lvt gen auth says:\n%s", out)
		}
		if out := printed(t, posts); !strings.Contains(out, "RequireAuth is around /posts in main.go.") || strings.Contains(out, "cannot read") {
			t.Errorf("lvt gen resource says:\n%s", out)
		}
	})
	t.Run("app", func(t *testing.T) {
		appDir := newTestApp(t)
		name := closed(t, appDir, "app/shop")
		if out := printed(t, posts); !strings.Contains(out, "lvt cannot read "+name+".") || !strings.Contains(out, "lvt added no route for /posts") {
			t.Errorf("lvt gen resource says:\n%s", out)
		}
	})
}

// TestGen_ErrorInTheMiddle: after an error the app is as it was, and the same command works
// after the repair. A folder that was there before stays.
func TestGen_ErrorInTheMiddle(t *testing.T) {
	posts := []string{"resource", "posts", "title:string", "--skip-validation"}
	for name, tt := range map[string]struct {
		before [][]string
		block  string // lvt cannot write this file
		args   []string
	}{
		"resource": {block: "database/queries.sql", args: posts},
		"child":    {before: [][]string{posts}, block: "database/queries.sql", args: []string{"resource", "notes", "posts_id:references:posts", "--parent", "posts", "--skip-validation"}},
		"home":     {block: "app/home/home_test.go", args: []string{"view", "home", "--skip-validation"}},
	} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			for _, args := range tt.before {
				printed(t, args)
			}
			block := filepath.Join(appDir, filepath.FromSlash(tt.block))
			src, err := os.ReadFile(block)
			exists := err == nil
			if exists {
				err = os.Remove(block)
			} else {
				err = os.MkdirAll(filepath.Dir(block), 0o755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(block, 0o755); err != nil {
				t.Fatal(err)
			}
			folders := foldersIn(t, appDir)
			refusesGen(t, appDir, tt.args, "is a directory")
			if after := foldersIn(t, appDir); !slices.Equal(folders, after) {
				t.Errorf("folders before %v, after %v", folders, after)
			}
			if err := os.Remove(block); err != nil {
				t.Fatal(err)
			}
			if exists {
				if err := os.WriteFile(block, src, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			printed(t, tt.args)
		})
	}
}

func foldersIn(t *testing.T, root string) (folders []string) {
	t.Helper()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			folders = append(folders, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return folders
}

func editMain(t *testing.T, appDir, old, new string) {
	t.Helper()
	src := readTree(t, appDir)["cmd/testapp/main.go"]
	if !strings.Contains(src, old) {
		t.Fatalf("main.go has no %q", old)
	}
	if err := os.WriteFile(filepath.Join(appDir, "cmd", "testapp", "main.go"), []byte(strings.Replace(src, old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestGen_BrokenMain: if lvt cannot read main.go, it leaves the file as it is, and prints
// the lines to write.
func TestGen_BrokenMain(t *testing.T) {
	for name, edit := range map[string]func(appDir, mainGo, src string) error{
		"main.go does not parse": func(_, mainGo, src string) error { return os.WriteFile(mainGo, []byte(src+"\nfunc {"), 0o644) },
		"a second file does not parse": func(_, mainGo, _ string) error {
			return os.WriteFile(filepath.Join(filepath.Dir(mainGo), "routes.go"), []byte("package main\nfunc {"), 0o644)
		},
		"an empty main.go": func(_, mainGo, _ string) error { return os.WriteFile(mainGo, nil, 0o644) },
		"no main.go":       func(_, mainGo, _ string) error { return os.Remove(mainGo) },
	} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			printed(t, []string{"resource", "posts", "title:string"})
			mainGo := filepath.Join(appDir, "cmd", "testapp", "main.go")
			if err := edit(appDir, mainGo, readTree(t, appDir)["cmd/testapp/main.go"]); err != nil {
				t.Fatal(err)
			}
			before := readTree(t, appDir)["cmd/testapp/main.go"]
			for want, args := range map[string][]string{
				`http.Handle("/auth", auth.Handler(queries))`: {"auth"},
				`photos.Handler(queries, store)`:              {"resource", "photos", "title:string", "photo:image"},
				`tags.Handler(queries)`:                       {"resource", "tags", "name:string"},
				`board.Handler()`:                             {"view", "board"},
				`RegisterRoutes(`:                             {"api", "things", "name:string"},
				`Embedded in parent: posts`:                   {"resource", "comments", "posts_id:references:posts", "text:string", "--parent", "posts"},
			} {
				if out := printed(t, args); !strings.Contains(out, want) || strings.Contains(out, "🔒") {
					t.Errorf("lvt gen %v does not print %s:\n%s", args, want, out)
				}
			}
			if after := readTree(t, appDir)["cmd/testapp/main.go"]; after != before {
				t.Errorf("lvt changed main.go:\n%s", after)
			}
		})
	}
}

// TestAuth_OlderApp: in an app with older libraries, lvt gen auth writes nothing.
func TestAuth_OlderApp(t *testing.T) {
	appDir := newTestApp(t)
	mod := filepath.Join(appDir, "go.mod")
	src := readTree(t, appDir)["go.mod"] + "\nrequire github.com/livetemplate/lvt v0.18.1\n"
	if err := os.WriteFile(mod, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	refusesGen(t, appDir, []string{"auth"}, "go get github.com/livetemplate/livetemplate@latest github.com/livetemplate/lvt@")
}

// printed runs lvt gen and returns what it prints.
func printed(t *testing.T, args []string) string {
	t.Helper()
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	stdout := os.Stdout
	os.Stdout = file
	defer func() { os.Stdout = stdout }()
	if err := Gen(args); err != nil {
		t.Fatalf("lvt gen %s: %v", args[0], err)
	}
	out, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
