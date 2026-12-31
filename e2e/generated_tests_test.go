//go:build http

package e2e

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestGeneratedTestsPassAfterAuth runs the tests that lvt writes for a resource,
// a view and an API, in an app where "lvt gen auth" then protects the resource. The app
// then gets a resource with detail pages and a view, which sign in too.
func TestGeneratedTestsPassAfterAuth(t *testing.T) {
	for name, tt := range map[string]struct {
		module string // default: the name of the app
		auth   []string
	}{
		"password with a confirmation mail": {auth: []string{"gen", "auth"}},
		"password only":                     {auth: []string{"gen", "auth", "Account", "accounts", "--no-magic-link", "--no-email-confirm"}},
		"magic link only":                   {module: "example.com/other", auth: []string{"gen", "auth", "--no-password"}},
	} {
		t.Run(name, func(t *testing.T) {
			appDir := createTestApp(t, t.TempDir(), "signinapp", &AppOptions{Module: tt.module})
			for _, args := range [][]string{
				{"gen", "resource", "posts", "title:string", "published:bool"},
				{"gen", "view", "counter"},
				{"gen", "api", "news", "name:string"},
				tt.auth,
				{"gen", "resource", "notes", "title:string", "--edit-mode", "page"},
				{"gen", "view", "board"},
				{"migration", "up"},
			} {
				require.NoError(t, runLvtCommand(t, appDir, args...))
			}
			injectComponentsForTest(t, appDir)
			runSqlc(t, appDir)
			database := filepath.Join(appDir, "app.db")
			require.NoError(t, os.Remove(database))
			out, err := goTest(t, appDir, "./app/posts", "./app/counter", "./app/api", "./app/notes", "./app/board")
			require.NoError(t, err, "%s", out)
			require.NoFileExists(t, database, "the tests use the database of the app")
		})
	}

	t.Run("a resource with roles", func(t *testing.T) {
		appDir := createTestApp(t, t.TempDir(), "rolesapp", nil)
		for _, args := range [][]string{
			{"gen", "auth"},
			{"gen", "authz"},
			{"gen", "resource", "posts", "title:string", "--with-authz", "--skip-validation"},
			{"migration", "up"},
		} {
			require.NoError(t, runLvtCommand(t, appDir, args...))
		}
		injectComponentsForTest(t, appDir)
		runSqlc(t, appDir)
		out, err := goTest(t, appDir, "./app/posts")
		require.NoError(t, err, "%s", out)
	})
}

// TestFailedGeneratedTestStopsItsServer makes the test of a resource and of a
// view fail, and looks for the server at its port.
func TestFailedGeneratedTestStopsItsServer(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "failapp", nil)
	require.NoError(t, runLvtCommand(t, appDir, "gen", "resource", "posts", "title:string"))
	require.NoError(t, runLvtCommand(t, appDir, "gen", "view", "counter"))
	require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))
	injectComponentsForTest(t, appDir)
	runSqlc(t, appDir)

	for _, name := range []string{"posts", "counter"} {
		t.Run(name, func(t *testing.T) {
			replaceInFile(t, filepath.Join(appDir, "app", name, name+"_test.go"),
				"\tdefer conn.Close()\n", "\tdefer conn.Close()\n\tt.Fatal(\"on purpose\", conn.RemoteAddr())\n")
			out, err := goTest(t, appDir, "./app/"+name)
			require.Error(t, err)
			address := regexp.MustCompile(`on purpose (\S+)`).FindStringSubmatch(out)
			require.NotNil(t, address, "the test failed for another reason:\n%s", out)
			conn, err := net.DialTimeout("tcp", address[1], time.Second)
			if err == nil {
				conn.Close()
				t.Errorf("the server of the failed test still answers at %s", address[1])
			}
		})
	}
}

// goTest runs tests of a generated app. They keep the server that they build in
// the folder of this test, not in the user's cache.
func goTest(t *testing.T, appDir string, packages ...string) (string, error) {
	t.Helper()
	goCache, err := exec.Command("go", "env", "GOCACHE").Output()
	require.NoError(t, err)
	cmd := exec.Command("go", append([]string{"test", "-count=1", "-timeout=2m"}, packages...)...)
	cmd.Dir = appDir
	cmd.Env = append(os.Environ(), "GOWORK=off", "XDG_CACHE_HOME="+t.TempDir(), "GOCACHE="+string(goCache[:len(goCache)-1]))
	cmd.WaitDelay = 5 * time.Second // a server that is left over keeps the output open
	out, err := cmd.CombinedOutput()
	return string(out), err
}
