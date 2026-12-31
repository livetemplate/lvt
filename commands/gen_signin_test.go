package commands

import (
	"os"
	"path/filepath"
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
		says(posts, login+" can open /posts and /posts/.\n",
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
