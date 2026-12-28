//go:build http

package e2e

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	e2etest "github.com/livetemplate/lvt/testing"
)

// TestGeneratedAppKeepsState runs an app with a counter view, a resource and
// auth. Each page has one handler for all requests: the counter keeps its value
// for each user, and requests do not leave goroutines behind.
func TestGeneratedAppKeepsState(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "stateapp", nil)
	for _, args := range [][]string{
		{"gen", "view", "counter"},
		{"gen", "resource", "items", "name:string"},
		{"gen", "resource", "posts", "title:string", "--edit-mode", "page"},
		{"gen", "auth"},
		{"migration", "up"},
	} {
		require.NoError(t, runLvtCommand(t, appDir, args...))
	}

	// The counter that a developer adds to the view, and a goroutine count.
	replaceInFile(t, filepath.Join(appDir, "app/counter/counter.go"),
		"\t\"net/http\"\n", "\t\"net/http\"\n\t_ \"net/http/pprof\"\n",
		"\t// Add your state fields here\n", "\tCount int `json:\"count\" lvt:\"persist\"`\n",
		"func formatTime()", `func (c *CounterController) Increment(state CounterState, ctx *livetemplate.Context) (CounterState, error) {
	state.Count++
	return state, nil
}

func formatTime()`)
	replaceInFile(t, filepath.Join(appDir, "app/counter/counter.tmpl"),
		"<!-- Add your content here -->", `<p>Count: {{.Count}}</p><form method="POST"><button name="increment">+</button></form>`)

	server := startApp(t, appDir)
	require.NotContains(t, server.Logs.String(), "Invalid lvt tag")

	newUser := func() *http.Client {
		jar, err := cookiejar.New(nil)
		require.NoError(t, err)
		return &http.Client{Jar: jar, Timeout: 10 * time.Second}
	}
	client := newUser()
	read := func(resp *http.Response, err error) string {
		t.Helper()
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", resp.Request.URL, body)
		return string(body)
	}
	get := func(path string) string {
		t.Helper()
		return read(client.Get(server.URL + path))
	}
	post := func(path string, form url.Values) string {
		t.Helper()
		return read(client.PostForm(server.URL+path, form))
	}

	require.Contains(t, get("/counter"), "Count: 0")
	for _, want := range []string{"Count: 1", "Count: 2", "Count: 3"} {
		require.Contains(t, post("/counter", url.Values{"lvt-action": {"increment"}}), want)
	}

	first := client
	client = newUser()
	require.Contains(t, get("/counter"), "Count: 0", "another user")
	client = first

	pages := []string{"/", "/counter", "/items", "/posts", "/auth"}
	for _, page := range pages {
		get(page)
	}
	goroutines := func() int {
		t.Helper()
		total := regexp.MustCompile(`total (\d+)`).FindStringSubmatch(get("/debug/pprof/goroutine?debug=1"))
		require.NotNil(t, total)
		n, err := strconv.Atoi(total[1])
		require.NoError(t, err)
		return n
	}
	before := goroutines()
	for i := range 50 {
		get(pages[i%len(pages)])
	}
	after := goroutines()
	for wait := 0; after > before && wait < 50; wait++ { // a finished request needs a moment to end
		time.Sleep(100 * time.Millisecond)
		after = goroutines()
	}
	require.LessOrEqual(t, after, before, "50 requests left goroutines behind")

	const message = "Invalid email or password"
	page := post("/auth/login", url.Values{"email": {"nobody@example.com"}, "password": {"wrong-password"}})
	require.Equal(t, 1, strings.Count(page, message), "the page after a wrong password:\n%s", page)
	require.NotContains(t, get("/auth"), message, "the message should not come back on a reload")
}

// startApp builds a generated app and starts it on a free port.
func startApp(t *testing.T, appDir string) *e2etest.Server {
	t.Helper()
	injectComponentsForTest(t, appDir)
	runSqlc(t, appDir)
	binary, mainDir := filepath.Join(appDir, "server"), "./cmd/..."
	if _, err := os.Stat(filepath.Join(appDir, "main.go")); err == nil {
		mainDir = "." // kit simple
	}
	build := exec.Command("go", "build", "-o", binary, mainDir)
	build.Dir, build.Env = appDir, append(os.Environ(), "GOWORK=off")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return e2etest.StartServer(t, e2etest.ServerOptions{BinaryPath: binary, Dir: appDir, ReadyPath: "/health/live"})
}

// replaceInFile replaces text in a file. pairs holds the old text and the new
// text in turns, and each old text must be there.
func replaceInFile(t *testing.T, path string, pairs ...string) {
	t.Helper()
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	src := string(content)
	for i := 0; i < len(pairs); i += 2 {
		require.Contains(t, src, pairs[i], "%s", path)
		src = strings.Replace(src, pairs[i], pairs[i+1], 1)
	}
	require.NoError(t, os.WriteFile(path, []byte(src), 0o644))
}
