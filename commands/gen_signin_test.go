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
)

// TestGen_SaysWhoCanOpenThePage reads what lvt gen prints in an app with a sign-in, and in
// one without it.
func TestGen_SaysWhoCanOpenThePage(t *testing.T) {
	const (
		login    = "🔒 Only signed-in users"
		everyone = "⚠️  Everyone can"
		guard    = `auth.NewUserController(queries, nil, "").RequireAuth(`
	)
	posts := []string{"resource", "posts", "title:string", "--edit-mode", "page"}
	comments := []string{"resource", "comments", "text:string", "posts_id:references:posts", "--parent", "posts"}
	files := []string{"resource", "photos", "title:string", "photo:image", "--edit-mode", "page"}
	board, api := []string{"view", "board"}, []string{"api", "news", "title:string"}

	t.Run("no sign-in", func(t *testing.T) {
		newTestApp(t)
		for _, args := range [][]string{posts, comments, files, board, api} {
			out := printed(t, args)
			for _, never := range []string{login, everyone, "RequireAuth"} {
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
			for _, one := range []string{login, everyone} {
				if strings.Contains(out, one) && !strings.Contains(strings.Join(want, "\n"), one) {
					t.Errorf("lvt gen %s says %q:\n%s", strings.Join(args, " "), one, out)
				}
			}
		}
		says(posts, login+" can open /posts and /posts/.\n", "\nRequireAuth is from app/auth.\n",
			`  http.Handle("/posts", `+guard+"posts.Handler(queries)))\n", `  http.Handle("/posts/", `+guard+"posts.Handler(queries)))\n",
			"  http.Handle(\"/posts\", posts.Handler(queries))\n", "  http.Handle(\"/posts/\", posts.Handler(queries))\n")
		says(comments, login, "parent's detail page")
		says([]string{"resource", "albums", "title:string", "cover:image", "--edit-mode", "page"})
		says([]string{"resource", "songs", "albums_id:references:albums", "--parent", "albums"}, "lvt finds no route for albums in main.go")
		says(files, `http.Handle("/uploads/", `+guard+`http.StripPrefix("/uploads/", store.FileServer())))`,
			`http.Handle("/photos", `+guard+"photos.Handler(queries, store)))", `http.Handle("/photos/", `+guard+"photos.Handler(queries, store)))")
		says(board, everyone, "  http.Handle(\"/board\", board.Handler())\n", `  http.Handle("/board", `+guard+"board.Handler()))\n")
		says(api, everyone, "api.RegisterRoutes(")

		// The developer makes one address of the parent public, then both. A child on it is
		// public too.
		mainGo := filepath.Join(appDir, "cmd", "testapp", "main.go")
		src := readTree(t, appDir)["cmd/testapp/main.go"]
		one := strings.Replace(src, `"/posts/", `+guard+"posts.Handler(queries))", `"/posts/", posts.Handler(queries)`, 1)
		if err := os.WriteFile(mainGo, []byte(one), 0o644); err != nil {
			t.Fatal(err)
		}
		says([]string{"resource", "votes", "posts_id:references:posts", "--parent", "posts"}, login+" can open /posts.\n", everyone+" open /posts/, also")
		src = strings.ReplaceAll(src, guard+"posts.Handler(queries))", "posts.Handler(queries)")
		if err := os.WriteFile(mainGo, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		says([]string{"resource", "likes", "posts_id:references:posts", "--parent", "posts"}, everyone)

		// lvt has no place for a route, and names the lines.
		if err := os.WriteFile(mainGo, []byte(strings.Replace(src, "TODO: Add routes here", "", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		says([]string{"resource", "notes", "title:string"}, "main.go has no route for notes", `http.Handle("/notes", `+guard+"notes.Handler(queries)))")
		says([]string{"view", "help"}, everyone[len("⚠️  "):], "main.go has no route for help", `http.Handle("/help", help.Handler())`, `http.Handle("/help", `+guard+"help.Handler()))")

		// lvt does not know how the developer makes the controller.
		middleware := filepath.Join(appDir, "app", "auth", "middleware.go")
		src = strings.ReplaceAll(readTree(t, appDir)["app/auth/middleware.go"], "RequireAuth(next", "RequireAuth(role string, next")
		if err := os.WriteFile(middleware, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		const own = "authController is your controller"
		says([]string{"resource", "tasks", "title:string"}, own, "main.go has no route for tasks", `http.Handle("/tasks", authController.RequireAuth(tasks.Handler(queries)))`)
		says([]string{"resource", "images", "title:string", "image:image"}, own, `http.Handle("/images", authController.RequireAuth(images.Handler(queries, store)))`)
	})

	// The files are behind the sign-in already. The lines still have the name authController.
	t.Run("a changed constructor", func(t *testing.T) {
		appDir := newTestApp(t)
		genAuth(t, appDir, "users")
		authGo := filepath.Join(appDir, "app", "auth", "auth.go")
		src := strings.Replace(readTree(t, appDir)["app/auth/auth.go"], "baseURL string) *UserController", "baseURL string, trial bool) *UserController", 1)
		if err := os.WriteFile(authGo, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		editMain(t, appDir, "\t// TODO: Add routes here", "\t"+`http.Handle("/uploads/", auth.NewUserController(queries, nil, "", true).RequireAuth(http.FileServer(http.Dir("files"))))`+"\n\t// TODO: Add routes here")
		out := printed(t, files)
		for _, line := range []string{login + " can open /uploads/.", "authController is your controller", "authController.RequireAuth(photos.Handler(queries, store))"} {
			if !strings.Contains(out, line) {
				t.Errorf("lvt does not say %q:\n%s", line, out)
			}
		}
	})
}

// TestAuth_SaysWhoCanOpenThePages: the answer that a script gives to lvt gen auth changes
// nothing. All resources are behind the sign-in, and lvt names each page that is not.
func TestAuth_SaysWhoCanOpenThePages(t *testing.T) {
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
		for _, line := range []string{"🔒 Only signed-in users can open /posts, /posts/ and /tags.\n", "⚠️  Everyone can open / and /board, also", "lvt finds no route for /photos in main.go"} {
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
// and says who can open the files.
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
			if out := printed(t, []string{"auth"}); !strings.Contains(out, "Everyone can open / and /uploads/, also") {
				t.Errorf("lvt gen auth does not say who can open the files:\n%s", out)
			}
			src = strings.Replace(readTree(t, appDir)["cmd/testapp/main.go"], "\t"+own+"\n", "", 1)
		}
		out := printed(t, []string{"resource", "photos" + fmt.Sprint(len(route)), "title:string", "photo:image"})
		if strings.Contains(out, "store.FileServer()") || !strings.Contains(out, "Everyone can open "+route+", also") || strings.Contains(out, "its files are then behind the sign-in") {
			t.Errorf("%s: lvt gen resource says:\n%s", route, out)
		}
	}

	// lvt prints its line, and names the open route for a part of the files.
	for i, route := range []string{"/uploads/own/", "localhost/uploads/"} {
		if err := os.WriteFile(mainGo, []byte(strings.Replace(src, todo, "\t"+strings.Replace(own, "/uploads/", route, 1)+"\n"+todo, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		out := printed(t, []string{"resource", "files" + fmt.Sprint(i), "title:string", "photo:image"})
		if !strings.Contains(out, "store.FileServer()") || !strings.Contains(out, "Everyone can open "+route+", also") {
			t.Errorf("%s: lvt gen resource says:\n%s", route, out)
		}
	}
}

// TestGen_RouteForUploads: only a route for /uploads/ takes the place of the printed line,
// on each mux of main.go.
func TestGen_RouteForUploads(t *testing.T) {
	for name, tt := range map[string]struct {
		code string
		line bool
	}{
		"a different folder":     {code: `http.Handle("/avatars/", http.StripPrefix("/avatars/", avatars.FileServer()))`, line: true},
		"a part of it":           {code: `http.Handle("/uploads/own/", http.FileServer(http.Dir("own")))`, line: true},
		"with a method":          {code: `http.Handle("GET /uploads/", http.FileServer(http.Dir("own")))`},
		"a wildcard":             {code: `http.Handle("/uploads/{path...}", http.FileServer(http.Dir("own")))`},
		"a name":                 {code: `http.HandleFunc("GET /uploads/{name}", nil)`},
		"only the folder":        {code: `http.HandleFunc("/uploads/{$}", nil)`, line: true},
		"a form":                 {code: `http.HandleFunc("POST /uploads/", nil)`, line: true},
		"a mux without a server": {code: `files := http.NewServeMux(); files.Handle("/uploads/", http.FileServer(http.Dir("own")))`},
		"an unknown router":      {code: `router.Handle("/uploads/", http.FileServer(http.Dir("own")))`},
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

// TestAuth_LinesForTheLogin: if lvt cannot add the routes of the login, it prints them open.
// With RequireAuth, nobody could reach the login page.
func TestAuth_LinesForTheLogin(t *testing.T) {
	const todo = "\t// TODO: Add routes here"
	for name, tt := range map[string]struct{ code, mux string }{
		"no place for routes":           {"\t// Routes", "http"},
		"two servers":                   {"\tadmin := http.NewServeMux()\n\tadmin.Handle(\"/\", home.Handler())\n\tgo http.ListenAndServe(\":9090\", admin)\n" + todo, "http"},
		"no place, and a second server": {"\tadmin := http.NewServeMux()\n\tadmin.HandleFunc(\"/\", nil)\n\tgo server.Run(admin)\n\t// Routes", "http"},
		"a mux with a different name":   {"\t// Routes", "web"},
		"a router of a library":         {todo, "router"},
	} {
		t.Run(name, func(t *testing.T) {
			appDir := newTestApp(t)
			printed(t, []string{"resource", "posts", "title:string"})
			editMain(t, appDir, todo, tt.code)
			api := "http.DefaultServeMux"
			if tt.mux != "http" {
				api = tt.mux
				src := strings.ReplaceAll(readTree(t, appDir)["cmd/testapp/main.go"], "http.Handle", tt.mux+".Handle")
				src = strings.ReplaceAll(src, "http.DefaultServeMux", tt.mux)
				made := map[string]string{"web": "http.NewServeMux()", "router": "chi.NewRouter()"}[tt.mux]
				src = strings.Replace(src, "\t// Health endpoints", "\t"+tt.mux+" := "+made+"\n\t// Health endpoints", 1)
				if err := os.WriteFile(filepath.Join(appDir, "cmd", "testapp", "main.go"), []byte(src), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out := printed(t, []string{"auth", "--skip-validation"})
			if (name == "two servers") != strings.Contains(out, "which mux the app serves: http or admin.") {
				t.Errorf("lvt does not name the two muxes, or names them without need:\n%s", out)
			}
			if strings.Contains(out, "cannot read main.go") {
				t.Fatalf("this test writes a broken main.go:\n%s", out)
			}
			for _, line := range []string{tt.mux + `.Handle("/auth", auth.Handler(queries))`, tt.mux + `.Handle("/auth/login", auth.PasswordLoginHandler(queries))`} {
				if !strings.Contains(out, "     "+line+"\n") {
					t.Errorf("lvt does not print %s:\n%s", line, out)
				}
			}
			if strings.Contains(out, "RequireAuth(auth.") {
				t.Errorf("lvt prints the login behind the login:\n%s", out)
			}
			if tt.mux == "router" { // it is not an *http.ServeMux
				api = "apiMux"
			}
			out = printed(t, []string{"api", "news", "title:string", "--skip-validation"})
			lines := []string{"     api.RegisterRoutes(" + api + ", queries)\n", "     " + tt.mux + ".Handle(\"/api/\", yourCheck(apiMux))\n"}
			if tt.mux == "router" {
				lines = append(lines, "     router.Handle(\"/api/\", apiMux)\n")
			}
			for _, line := range lines {
				if !strings.Contains(out, line) {
					t.Errorf("lvt gen api does not print %s:\n%s", line, out)
				}
			}
		})
	}
}

// TestAuth_HomePage: the home page shows the login if lvt can change home.go and each
// home.Handler() of the app. Else both stay as they are, so that the app still builds.
func TestAuth_HomePage(t *testing.T) {
	const (
		call   = `	http.Handle("/", home.Handler())`
		imp    = "\t\"testapp/app/home\"\n"
		homeGo = "app/home/home.go"
		method = "package main\n\nimport (\n\t\"net/http\"\n\n\t\"testapp/app/home\"\n)\n\ntype shop struct{}\n\nfunc (shop) routes() { http.Handle(\"/\", home.Handler()) }\n"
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
		file  string // with home.Handler(queries); "" if nothing changes
	}{
		"as generated":              {file: mainGo},
		"no place for routes":       {file: mainGo, edits: []func(*testing.T, string){edit(mainGo, todo, "// Routes")}},
		"two servers":               {file: mainGo, edits: []func(*testing.T, string){edit(mainGo, call, call+"\n\tadmin := http.NewServeMux()\n\tadmin.Handle(\"/\", home.Handler())\n\tgo http.ListenAndServe(\":9090\", admin)")}},
		"a function with queries":   {file: "cmd/testapp/routes.go", edits: []func(*testing.T, string){edit(mainGo, call, "\troutes(nil)"), edit(mainGo, imp, ""), write("cmd/testapp/routes.go", strings.Replace(method, "(shop) routes()", "routes(queries *models.Queries)", 1))}},
		"a method without queries":  {edits: []func(*testing.T, string){edit(mainGo, call, "\tshop{}.routes()"), edit(mainGo, imp, ""), write("cmd/testapp/routes.go", method)}},
		"queries has another name":  {edits: []func(*testing.T, string){edit(mainGo, "_, err := database", "db, err := database"), edit(mainGo, call, "\t_ = db\n"+call)}},
		"a different package":       {edits: []func(*testing.T, string){edit(mainGo, call, "\troutes.Add()"), edit(mainGo, imp, "\t\"testapp/internal/routes\"\n"), write("internal/routes/routes.go", strings.Replace(strings.Replace(method, "package main", "package routes", 1), "(shop) routes()", "Add()", 1))}},
		"a second program":          {edits: []func(*testing.T, string){write("cmd/worker/main.go", method+"\nfunc main() {}\n")}},
		"a test of the home page":   {edits: []func(*testing.T, string){write("app/home/more_test.go", "package home\n\nvar page = Handler()\n")}},
		"home.Handler as a value":   {edits: []func(*testing.T, string){edit(mainGo, call, "\tpage := home.Handler\n\thttp.Handle(\"/\", page())")}},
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
			if tt.file != "" {
				if src := after[tt.file]; strings.Contains(src, "home.Handler()") || !strings.Contains(src, "home.Handler(queries)") || strings.Contains(after[mainGo], "_, err := database.InitDB") != (tt.file != mainGo) && name != "a function with queries" {
					t.Errorf("%s is\n%s", tt.file, src)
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

// TestGen_FolderThatLvtCannotRead: lvt finds the sign-in without this folder. If it finds
// none, the page is open, and lvt says so and names the folder.
func TestGen_FolderThatLvtCannotRead(t *testing.T) {
	closed := func(t *testing.T, appDir string) string {
		dir := filepath.Join(appDir, "data")
		if err := os.Mkdir(dir, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := os.ReadDir(dir); err != nil {
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
			return "data"
		}
		// The administrator can read each folder. A link to nothing is a file that he cannot read.
		if err := errors.Join(os.Chmod(dir, 0o755), os.Symlink("nothing", filepath.Join(dir, "x.go"))); err != nil {
			t.Fatal(err)
		}
		return "data/x.go"
	}
	commands := map[string][]string{
		"/posts":    {"resource", "posts", "title:string", "--skip-validation"},
		"/board":    {"view", "board", "--skip-validation"},
		"the page":  {"resource", "photos", "title:string", "photo:image", "--skip-validation"},
		"endpoints": {"api", "news", "title:string", "--skip-validation"},
	}
	t.Run("no sign-in", func(t *testing.T) {
		appDir := newTestApp(t)
		name := closed(t, appDir)
		for page, args := range commands {
			out := printed(t, args)
			if !strings.Contains(out, "it cannot read "+name+".") || !strings.Contains(strings.ToLower(out), "everyone") || !strings.Contains(out, page) || strings.Contains(out, "RequireAuth(") {
				t.Errorf("lvt gen %v says:\n%s", args, out)
			}
		}
	})
	t.Run("sign-in", func(t *testing.T) {
		appDir := newTestApp(t)
		printed(t, []string{"resource", "tags", "name:string"})
		closed(t, appDir)
		if out := printed(t, []string{"auth", "--skip-validation"}); !strings.Contains(out, "Only signed-in users can open /tags.") {
			t.Errorf("lvt gen auth says:\n%s", out)
		}
		if out := printed(t, commands["/posts"]); !strings.Contains(out, "Only signed-in users can open /posts.") || strings.Contains(out, "cannot read") {
			t.Errorf("lvt gen resource says:\n%s", out)
		}
	})
	t.Run("a check with the name RequireAuth", func(t *testing.T) {
		appDir := newTestApp(t)
		if err := errors.Join(os.MkdirAll(filepath.Join(appDir, "internal", "apikey"), 0o755), os.WriteFile(filepath.Join(appDir, "internal", "apikey", "apikey.go"),
			[]byte("package apikey\n\nimport \"net/http\"\n\nfunc RequireAuth(next http.Handler) http.Handler { return next }\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
		editMain(t, appDir, "\t\"testapp/app/home\"\n", "\t\"testapp/app/home\"\n\t\"testapp/internal/apikey\"\n")
		editMain(t, appDir, "\t// TODO: Add routes here", "\thttp.Handle(\"/metrics\", apikey.RequireAuth(nil))\n\t// TODO: Add routes here")
		name := closed(t, appDir)
		for page, args := range commands {
			if out := printed(t, args); !strings.Contains(out, "lvt cannot read "+name+". If the sign-in is there") {
				t.Errorf("%s: lvt gen %v does not name the folder:\n%s", page, args, out)
			}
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
				if out := printed(t, args); !strings.Contains(out, want) || strings.Contains(out, "Only signed-in") {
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
