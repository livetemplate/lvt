//go:build http

package e2e

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// TestResourceAfterSignIn adds pages to an app that has a sign-in, and writes the lines
// that lvt prints into main.go. The app builds with them, and RequireAuth sends a visitor to the login.
func TestResourceAfterSignIn(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "guardapp", nil)
	mainGo := filepath.Join(appDir, "cmd", "guardapp", "main.go")
	gen := func(args ...string) (printed string) {
		t.Helper()
		printed, err := runLvtCommandWithOutput(t, appDir, append([]string{"gen"}, args...)...)
		require.NoError(t, err, "%s", printed)
		return printed
	}
	gen("auth", "Admin", "admin_users")
	posts := gen("resource", "posts", "title:string", "--edit-mode", "page")
	gen("resource", "comments", "text:string", "posts_id:references:posts", "--parent", "posts")
	photos := gen("resource", "photos", "title:string", "photo:image", "--edit-mode", "page")
	board := gen("view", "board")

	// The developer writes what lvt prints for the uploads and for the view.
	writeUploadRoutes(t, mainGo, photos)
	_, guarded, _ := strings.Cut(board, "write in main.go:\n")
	guarded, _, _ = strings.Cut(guarded, "\n")
	replaceInFile(t, mainGo, `http.Handle("/board", board.Handler())`, guarded)
	require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))

	server := startApp(t, appDir)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	pages := []string{"/posts", "/posts/", "/posts/1", "/posts/1/edit", "/photos", "/photos/", "/photos/1", "/uploads/photo.png", "/board"}
	onlySignedIn(t, server.URL, pages...)
	out, err := goTest(t, appDir, "./app/posts", "./app/photos", "./app/board")
	require.NoError(t, err, "%s", out)

	// For a public page, the developer writes the other lines that lvt prints.
	_, public, _ := strings.Cut(posts, "For a page without a sign-in, write in main.go:\n")
	public, _, _ = strings.Cut(public, "\n\n")
	src, err := os.ReadFile(mainGo)
	require.NoError(t, err)
	route := regexp.MustCompile(`(?m)^.*posts\.Handler\(.*\n`)
	require.Len(t, route.FindAll(src, -1), 2)
	src = route.ReplaceAll(src, nil)
	src = []byte(strings.Replace(string(src), "\t// TODO: Add routes here", public+"\n\t// TODO: Add routes here", 1))
	require.NoError(t, os.WriteFile(mainGo, src, 0o644))
	server = startApp(t, appDir)
	for page, want := range map[string]int{"/posts": http.StatusOK, "/posts/": http.StatusOK, "/photos": http.StatusSeeOther} {
		resp, err := client.Get(server.URL + page)
		require.NoError(t, err)
		resp.Body.Close()
		require.Equal(t, want, resp.StatusCode, page)
	}
}

// TestSignInAfterResources adds a sign-in to an app that has a page with files and one
// without. A visitor gets the login page for each of them, also for a file.
func TestSignInAfterResources(t *testing.T) {
	appDir := createTestApp(t, t.TempDir(), "laterapp", nil)
	gen := func(args ...string) string {
		t.Helper()
		printed, err := runLvtCommandWithOutput(t, appDir, append([]string{"gen"}, args...)...)
		require.NoError(t, err, "%s", printed)
		return printed
	}
	gen("resource", "posts", "title:string")
	writeUploadRoutes(t, filepath.Join(appDir, "cmd", "laterapp", "main.go"), gen("resource", "photos", "title:string", "photo:image", "--edit-mode", "page"))
	tests := filepath.Join(appDir, "app", "posts", "posts_test.go")
	src, err := os.ReadFile(tests)
	require.NoError(t, err)
	second := strings.ReplaceAll(string(src), "func Test", "func TestSecond") // a second file with tests, by the developer
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(tests), "second_test.go"), []byte(second), 0o644))
	require.Contains(t, gen("auth"), "RequireAuth is around /photos, /photos/, /posts and /uploads/ in main.go.")
	require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))

	server := startApp(t, appDir)
	onlySignedIn(t, server.URL, "/posts", "/photos", "/photos/", "/photos/1", "/uploads/photo.png")
	out, err := goTest(t, appDir, "./app/posts", "./app/photos")
	require.NoError(t, err, "%s", out)
}

// TestGenWithOlderErr: main() has a variable err before the line of the database, so this line
// is "_, err = database.InitDB(…)". The app builds after each command.
func TestGenWithOlderErr(t *testing.T) {
	for name, commands := range map[string][][]string{
		"resource": {{"resource", "tags", "name:string"}}, "api": {{"api", "news", "title:string"}}, "auth": {{"auth"}},
		"view": {{"view", "board"}, {"resource", "tags", "name:string"}}, // sqlc needs a query
	} {
		t.Run(name, func(t *testing.T) {
			appDir := createTestApp(t, t.TempDir(), "errapp", nil)
			replaceInFile(t, filepath.Join(appDir, "cmd", "errapp", "main.go"), "\t_, err := database.InitDB(", "\terr := os.Setenv(\"ERRAPP\", \"1\")\n\tif err != nil {\n\t\tpanic(err)\n\t}\n\t_, err = database.InitDB(")
			for _, args := range commands {
				require.NoError(t, runLvtCommand(t, appDir, append([]string{"gen"}, args...)...))
			}
			startApp(t, appDir)
		})
	}
}

// writeUploadRoutes writes the lines that lvt prints for a resource with files into main.go.
func writeUploadRoutes(t *testing.T, mainGo, printed string) {
	t.Helper()
	_, lines, found := strings.Cut(printed, "Add to main.go:\n")
	require.True(t, found, "%s", printed)
	lines, imports, _ := strings.Cut(lines, "  Add imports:\n")
	lines, _, _ = strings.Cut(lines, "\n\n")
	imports, _, _ = strings.Cut(imports, "\n\n")
	replaceInFile(t, mainGo, "import (\n", "import (\n"+imports+"\n", "\t// TODO: Add routes here", lines+"\n\t// TODO: Add routes here")
}

// onlySignedIn asks for each page as a visitor, who gets the login page.
func onlySignedIn(t *testing.T, server string, pages ...string) {
	t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, page := range pages {
		for method, ask := range map[string]func() (*http.Response, error){
			"GET": func() (*http.Response, error) { return client.Get(server + page) },
			"POST": func() (*http.Response, error) {
				return client.PostForm(server+page, url.Values{"lvt-action": {"add"}, "title": {"by a visitor"}})
			},
			"WebSocket": func() (*http.Response, error) {
				conn, resp, err := websocket.DefaultDialer.Dial(strings.Replace(server, "http", "ws", 1)+page, nil)
				if err == nil {
					conn.Close()
				}
				if resp != nil {
					err = nil
				}
				return resp, err
			},
		} {
			resp, err := ask()
			require.NoError(t, err, "%s %s", method, page)
			resp.Body.Close()
			require.Equal(t, http.StatusSeeOther, resp.StatusCode, "%s %s", method, page)
			require.Equal(t, "/auth", resp.Header.Get("Location"), "%s %s", method, page)
		}
	}
}
