package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/livetemplate/lvt/internal/parser"
)

// TestGenerateResource_SignIn adds resources to an app with a sign-in: all their routes
// get RequireAuth. If lvt cannot read how the app signs in, main.go does not change.
func TestGenerateResource_SignIn(t *testing.T) {
	const (
		mainGo  = "cmd/testapp/main.go"
		authGo  = "app/auth/auth.go"
		guarded = `auth.NewUserController(queries, nil, "").RequireAuth(posts.Handler(queries))`
	)
	list, detail := `http.Handle("/posts", `+guarded+`)`, `http.Handle("/posts/", `+guarded+`)`
	replace := func(file, old, new string) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			src := readFile(t, root, file)
			if !strings.Contains(src, old) {
				t.Fatalf("%s has no %q", file, old)
			}
			writeFile(t, root, file, strings.ReplaceAll(src, old, new))
		}
	}
	for name, tt := range map[string]struct {
		auth    *AuthConfig // nil: the app has no sign-in
		edit    func(t *testing.T, root string)
		noLogin bool     // the test of the resource cannot sign in
		want    []string // the routes of the resource. None: main.go does not change
	}{
		"as generated":  {auth: &AuthConfig{}, want: []string{list, detail}},
		"another table": {auth: &AuthConfig{StructName: "Admin", TableName: "admin_users"}, want: []string{strings.Replace(list, "NewUser", "NewAdmin", 1), strings.Replace(detail, "NewUser", "NewAdmin", 1)}},
		"no sign-in":    {want: []string{`http.Handle("/posts", posts.Handler(queries))`, `http.Handle("/posts/", posts.Handler(queries))`}},
		"a page with the name auth": {
			edit: func(t *testing.T, root string) {
				writeFile(t, root, authGo, "package auth\n\nimport \"net/http\"\n\nfunc Handler() http.Handler { return nil }\n")
			},
			want: []string{`http.Handle("/posts", posts.Handler(queries))`, `http.Handle("/posts/", posts.Handler(queries))`},
		},
		"a mux of its own": {
			auth: &AuthConfig{},
			edit: func(t *testing.T, root string) {
				replace(mainGo, "http.Handle(", "mux.Handle(")(t, root)
				replace(mainGo, "\t// TODO", "\tmux := http.NewServeMux()\n\t// TODO")(t, root)
				replace(mainGo, `":8080", nil`, `":8080", mux`)(t, root)
			},
			want: []string{"mux" + strings.TrimPrefix(list, "http"), "mux" + strings.TrimPrefix(detail, "http")},
		},
		"another import name": {
			auth: &AuthConfig{},
			edit: func(t *testing.T, root string) {
				replace(mainGo, "auth.", "login.")(t, root)
				replace(mainGo, `"testapp/app/auth"`, `login "testapp/app/auth"`)(t, root)
			},
			want: []string{strings.Replace(list, "auth.", "login.", 1), strings.Replace(detail, "auth.", "login.", 1)},
		},
		"another controller name": {
			auth: &AuthConfig{},
			edit: replace("app/auth/middleware.go", "*UserController", "*Guard"),
		},
		"a public page of the developer": {
			auth: &AuthConfig{},
			edit: replace(mainGo, "\thttp.ListenAndServe", "\thttp.Handle(\"/posts\", posts.Handler(queries))\n\thttp.ListenAndServe"),
			want: []string{`http.Handle("/posts", posts.Handler(queries))`, detail},
		},
		"no TODO":                   {auth: &AuthConfig{}, edit: replace(mainGo, "// TODO: Add routes here", ""), want: []string{list, detail}},
		"no route for the login":    {auth: &AuthConfig{}, edit: replace(mainGo, `http.Handle("/auth", auth.Handler(queries))`, "")},
		"RequireAuth lets some in":  {auth: &AuthConfig{}, edit: replace("app/auth/middleware.go", "user, err := c.GetCurrentUser(r)\n", "if trial {\n\t\t\tnext.ServeHTTP(w, r)\n\t\t}\n\t\tuser, err := c.GetCurrentUser(r)\n")},
		"RequireAuth asks for more": {auth: &AuthConfig{}, edit: replace("app/auth/middleware.go", "\t\t// Store user in context for downstream handlers\n", "\t\tif !user.IsAdmin { // mine\n\t\t\treturn\n\t\t}\n"), want: []string{list, detail}},
		"a changed constructor":     {auth: &AuthConfig{}, edit: replace(authGo, "baseURL string) *UserController", "baseURL string, trial bool) *UserController")},
		"a changed RequireAuth":     {auth: &AuthConfig{}, edit: replace("app/auth/middleware.go", "RequireAuth(next", "RequireAuth(role string, next")},
		"RequireAuth has gone":      {auth: &AuthConfig{}, edit: replace("app/auth/middleware.go", "RequireAuth(", "Guard(")},
		"files that do not read": {auth: &AuthConfig{}, noLogin: true, edit: func(t *testing.T, root string) {
			replace(authGo, "package auth", "package")(t, root)
			replace("app/auth/middleware.go", "package auth", "package")(t, root)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			setupMinimalProject(t, root)
			if err := os.Remove(filepath.Join(root, "go.mod")); err != nil { // else lvt gen auth loads modules
				t.Fatal(err)
			}
			if tt.auth != nil {
				tt.auth.ModuleName, tt.auth.EnablePassword = "testapp", true
				if err := GenerateAuth(root, tt.auth); err != nil {
					t.Fatal(err)
				}
			}
			if tt.edit != nil {
				tt.edit(t, root)
			}
			before := readFile(t, root, mainGo)
			fields := []parser.Field{{Name: "title", Type: "string", GoType: "string", SQLType: "TEXT"}}
			if err := GenerateResource(root, "testapp", "posts", fields, "multi", "tailwind", "tailwind", "infinite", 20, "page", "", false, false); err != nil {
				t.Fatal(err)
			}
			after := readFile(t, root, mainGo)
			if tt.want == nil && after != before {
				t.Errorf("main.go changed:\n%s", after)
			}
			if n := strings.Count(after, "posts.Handler("); n != len(tt.want) {
				t.Errorf("main.go has %d routes, want %d:\n%s", n, len(tt.want), after)
			}
			for _, line := range tt.want {
				if !strings.Contains(after, "\t"+line+"\n") {
					t.Errorf("main.go has no line %s:\n%s", line, after)
				}
			}
			signsIn := strings.Contains(readFile(t, root, "app/posts/posts_test.go"), "Jar: signIn(")
			if signsIn != (tt.auth != nil && !tt.noLogin) {
				t.Errorf("the test of the resource signs in: %v", signsIn)
			}
			if signsIn && !strings.Contains(readFile(t, root, "app/posts/posts_test.go"), `"`+tt.auth.TableName+`_token"`) {
				t.Errorf("the test does not look for the cookie of %s", tt.auth.TableName)
			}
		})
	}
}

func readFile(t *testing.T, root, name string) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(src)
}

func writeFile(t *testing.T, root, name, src string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}
