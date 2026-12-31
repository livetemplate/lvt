//go:build http

package e2e

import (
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// slowAction gives the controller of a page an action that needs 2 seconds. Its
// files have the name that the browser sends.
const slowAction = `package %[1]s

import (
	"os"
	"time"

	"github.com/livetemplate/livetemplate"
)

func (c *%[2]sController) Slow(state %[2]sState, ctx *livetemplate.Context) (%[2]sState, error) {
	if err := os.WriteFile(ctx.GetString("page")+".started", nil, 0o644); err != nil {
		return state, err
	}
	time.Sleep(2 * time.Second)
	return state, os.WriteFile(ctx.GetString("page")+".saved", nil, 0o644)
}
`

// TestGeneratedAppShutdown sends SIGTERM to an app of each kit while an action
// runs on each of its pages. The actions end, and each WebSocket gets the close
// code 1001. A page can be behind RequireAuth, or have detail URLs.
func TestGeneratedAppShutdown(t *testing.T) {
	type page struct{ name, path, source string }
	home := page{"home", "/", "app/home/home.go"}
	items := page{"items", "/items", "app/items/items.go"}
	posts := page{"posts", "/posts", "app/posts/posts.go"}
	postsURL := page{"posts-url", "/posts/", "app/posts/posts.go"} // a handler of its own
	board := page{"board", "/board", "app/board/board.go"}
	login := page{"auth", "/auth", "app/auth/auth.go"}
	resources := [][]string{
		{"gen", "resource", "items", "name:string"},
		{"gen", "resource", "posts", "title:string", "--edit-mode", "page"},
		{"gen", "view", "board"},
	}
	for kit, app := range map[string]struct {
		gen   [][]string
		pages []page
	}{
		"simple": {nil, []page{{"main", "/", "main.go"}}},
		"single": {resources, []page{home, items, posts, postsURL, board}},
		"multi":  {append(resources, []string{"gen", "auth", "--no-email-confirm"}), []page{home, items, posts, postsURL, board, login}},
	} {
		t.Run(kit, func(t *testing.T) {
			appDir := createTestApp(t, t.TempDir(), "stopapp", &AppOptions{Kit: kit})
			for _, args := range app.gen {
				require.NoError(t, runLvtCommand(t, appDir, args...))
			}
			if app.gen != nil {
				require.NoError(t, runLvtCommand(t, appDir, "migration", "up"))
			}
			for _, p := range app.pages {
				source, err := os.ReadFile(filepath.Join(appDir, p.source))
				require.NoError(t, err)
				controller := regexp.MustCompile(`type (\w+)Controller struct`).FindSubmatch(source)
				require.NotNil(t, controller, p.source)
				pkg := regexp.MustCompile(`(?m)^package (\w+)`).FindSubmatch(source)
				slow := fmt.Sprintf(slowAction, pkg[1], controller[1])
				require.NoError(t, os.WriteFile(filepath.Join(appDir, filepath.Dir(p.source), "slow.go"), []byte(slow), 0o644))
			}
			server := startApp(t, appDir)

			jar, err := cookiejar.New(nil)
			require.NoError(t, err)
			client := &http.Client{Jar: jar, Timeout: 5 * time.Second}
			if kit == "multi" {
				user := url.Values{"lvt-action": {"Register"}, "email": {"ann@example.com"}, "password": {"TestPassword123!"}}
				for _, path := range []string{"/auth", "/auth/login"} {
					resp, err := client.PostForm(server.URL+path, user)
					require.NoError(t, err)
					resp.Body.Close()
					user.Del("lvt-action")
				}
			}

			ends := make(chan string)
			for _, p := range app.pages {
				for _, act := range []bool{true, false} {
					conn, resp, err := (&websocket.Dialer{Jar: jar}).Dial(strings.Replace(server.URL, "http", "ws", 1)+p.path, nil)
					require.NoError(t, err, "%s: %v", p.path, resp)
					defer conn.Close()
					_, _, err = conn.ReadMessage()
					require.NoError(t, err)
					if act {
						require.NoError(t, conn.WriteMessage(websocket.TextMessage, []byte(`{"action":"slow","data":{"page":"`+p.name+`"}}`)))
					}
					go func() {
						for err == nil {
							_, _, err = conn.ReadMessage()
						}
						if websocket.IsCloseError(err, websocket.CloseGoingAway) {
							err = nil
						}
						ends <- fmt.Sprintf("%s (act %v): %v", p.path, act, err)
					}()
				}
			}
			for _, p := range app.pages {
				require.Eventually(t, func() bool {
					_, err := os.Stat(filepath.Join(appDir, p.name+".started"))
					return err == nil
				}, 5*time.Second, 10*time.Millisecond, "the action of %s did not start", p.path)
			}

			require.NoError(t, server.Cmd.Process.Signal(syscall.SIGTERM))
			for range 2 * len(app.pages) {
				select {
				case end := <-ends:
					if !strings.HasSuffix(end, ": <nil>") {
						t.Errorf("a page did not get the close code 1001: %s", end)
					}
				case <-time.After(15 * time.Second):
					t.Fatal("a page stays open after SIGTERM")
				}
			}
			require.Eventually(t, func() bool { return strings.Contains(server.Logs.String(), "Server exited cleanly") }, 15*time.Second, 10*time.Millisecond)
			for _, p := range app.pages {
				if _, err := os.Stat(filepath.Join(appDir, p.name+".saved")); err != nil {
					t.Errorf("the action of %s did not end: %v", p.path, err)
				}
			}
			require.NotContains(t, server.Logs.String(), "has no Shutdown")
		})
	}
}
