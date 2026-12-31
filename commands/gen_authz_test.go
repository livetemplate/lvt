package commands

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/livetemplate/lvt/internal/generator"
)

// TestGenResource_WithAuthzNeedsAuthz: a resource with --with-authz reads the
// role of a user, which only lvt gen authz adds. Without it, lvt names the
// command and writes nothing. A column "role" of another table does not count.
func TestGenResource_WithAuthzNeedsAuthz(t *testing.T) {
	appDir := newTestApp(t)
	refusesGen(t, appDir, postsWithAuthz, "lvt gen auth")
	if err := Gen([]string{"resource", "members", "role:string", "--skip-validation"}); err != nil {
		t.Fatal(err)
	}
	genAuth(t, appDir, "users")
	refusesGen(t, appDir, postsWithAuthz, "lvt gen authz")

	if err := Gen([]string{"authz"}); err != nil {
		t.Fatal(err)
	}
	if err := Gen(postsWithAuthz); err != nil {
		t.Fatalf("after lvt gen authz: %v", err)
	}
	schema := readTree(t, appDir)["database/schema.sql"]
	if n := strings.Count(schema, "role TEXT NOT NULL DEFAULT 'user'"); n != 1 {
		t.Errorf("the schema has the role of a user %d times:\n%s", n, schema)
	}
}

// TestGenAuthz_EditedSchema: lvt gen authz finds the users table however the
// developer wrote it, and a second run changes nothing.
func TestGenAuthz_EditedSchema(t *testing.T) {
	generated := newTestApp(t)
	genAuth(t, generated, "users")
	const line = "    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,\n    updated_at"
	for name, edit := range map[string]*strings.Replacer{
		"as generated":        strings.NewReplacer(),
		"tabs":                strings.NewReplacer("    ", "\t"),
		"CRLF":                strings.NewReplacer("\n", "\r\n"),
		"space before );":     strings.NewReplacer("\n);", "\n  );"),
		"no line before );":   strings.NewReplacer("\n);", ");"),
		"two spaces":          strings.NewReplacer("CREATE TABLE", "CREATE  TABLE"),
		"a quoted name":       strings.NewReplacer("EXISTS users (", `EXISTS "users"(`),
		"all on one line":     strings.NewReplacer("\n    ", " ", "\n);", ");"),
		"brackets in a table": strings.NewReplacer(line, "    name TEXT DEFAULT ')' CHECK (length(name) < 9), -- a ) here, role too\n"+line),
	} {
		t.Run(name, func(t *testing.T) {
			appDir := t.TempDir()
			if err := os.CopyFS(appDir, os.DirFS(generated)); err != nil {
				t.Fatal(err)
			}
			t.Chdir(appDir)
			path := filepath.Join(appDir, "database", "schema.sql")
			// The next table has a role: it must not count for the users.
			schema := edit.Replace(readTree(t, appDir)["database/schema.sql"]) + "\nCREATE TABLE members (\n    role TEXT,\n    created_at TIMESTAMP\n);\n"
			if err := os.WriteFile(path, []byte(schema), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := Gen([]string{"authz"}); err != nil {
				t.Fatal(err)
			}
			after := readTree(t, appDir)
			const role = "role TEXT NOT NULL DEFAULT 'user',"
			before, rest, found := strings.Cut(after["database/schema.sql"], role)
			if !found || strings.Contains(rest, role) {
				t.Fatalf("want the role one time in:\n%s", after["database/schema.sql"])
			}
			if strings.Contains(before, "users_tokens") || !strings.HasPrefix(strings.TrimSpace(rest), "created_at") {
				t.Errorf("the role is not in the users table before created_at:\n%s", after["database/schema.sql"])
			}
			if err := Gen([]string{"authz"}); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(after, readTree(t, appDir)) {
				t.Error("the second lvt gen authz changed a file")
			}
			if err := Gen(postsWithAuthz); err != nil {
				t.Errorf("after lvt gen authz: %v", err)
			}
		})
	}
}

// TestGenAuthz_Refused: a refused lvt gen authz changes no file. The table of
// the users has another name here, which --with-authz does not support.
func TestGenAuthz_Refused(t *testing.T) {
	appDir := newTestApp(t)
	genAuth(t, appDir, "accounts")
	refusesGen(t, appDir, []string{"authz"}, "could not find the table users")
	err := refusesGen(t, appDir, postsWithAuthz, "only with the table users")
	if strings.Contains(err.Error(), "gen authz") {
		t.Errorf("the message sends the developer to a command that does not help: %v", err)
	}
	path := filepath.Join(appDir, "database", "schema.sql")
	schema := strings.ReplaceAll(readTree(t, appDir)["database/schema.sql"], "created_at", "made_at")
	if err := os.WriteFile(path, []byte(schema), 0o644); err != nil {
		t.Fatal(err)
	}
	refusesGen(t, appDir, []string{"authz", "accounts"}, "has no column created_at")
}

var postsWithAuthz = []string{"resource", "posts", "title:string", "--with-authz", "--skip-validation"}

func newTestApp(t *testing.T, flags ...string) string {
	t.Helper()
	appDir := filepath.Join(t.TempDir(), "testapp")
	t.Chdir(filepath.Dir(appDir))
	if err := New(append([]string{"testapp"}, flags...)); err != nil {
		t.Fatal(err)
	}
	t.Chdir(appDir)
	return appDir
}

func genAuth(t *testing.T, appDir, table string) {
	t.Helper()
	if err := generator.GenerateAuth(appDir, &generator.AuthConfig{ModuleName: "testapp", TableName: table, EnablePassword: true}); err != nil {
		t.Fatal(err)
	}
}

// refusesGen checks that lvt gen stops with an error that has want in it, and
// that no file of the app changes.
func refusesGen(t *testing.T, appDir string, args []string, want string) error {
	t.Helper()
	before := readTree(t, appDir)
	err := Gen(args)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("lvt gen %s: the error is %v, want one that names %q", args[0], err, want)
	}
	if !maps.Equal(before, readTree(t, appDir)) {
		t.Errorf("the refused lvt gen %s changed a file", args[0])
	}
	return err
}

func readTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(filepath.Join(dir, path))
		files[path] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
