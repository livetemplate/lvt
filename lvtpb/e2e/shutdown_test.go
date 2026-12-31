package e2e_test

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	e2etest "github.com/livetemplate/lvt/testing"
)

// slowPage gives the index page an action that writes to the database after
// 2 seconds. PocketBase waits only 1 second for its server.
const slowPage = `package main

import (
	"os"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	m "ganigeorgiev.com/pocketbase/pocketbase/migrations"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/lvtpb"
)

type slowPage struct {
	lvtpb.Page
	app core.App
}

func newSlowPage(app core.App) *slowPage {
	// Before PocketBase stops its server, and so before each hook that stores data.
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: -10000, Func: func(e *core.TerminateEvent) error {
		for _, by := range []string{"socket", "form"} {
			if _, err := os.Stat(by + ".result"); err != nil {
				_ = os.WriteFile("too-early", []byte(by), 0o644)
			}
		}
		return e.Next()
	}})
	return &slowPage{app: app}
}

func (c *slowPage) Slow(st lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	by := ctx.GetString("by")
	if err := os.WriteFile(by+".started", nil, 0o644); err != nil {
		return st, err
	}
	time.Sleep(2 * time.Second)
	notes, err := c.app.FindCollectionByNameOrId("notes")
	if err == nil {
		err = c.app.Save(core.NewRecord(notes))
	}
	if err != nil {
		return st, os.WriteFile(by+".result", []byte(err.Error()), 0o644)
	}
	return st, os.WriteFile(by+".result", []byte("saved"), 0o644)
}

func init() {
	m.Register(func(app core.App) error {
		notes := core.NewBaseCollection("notes")
		notes.ListRule = types.Pointer("")
		return app.Save(notes)
	}, nil, "1_notes.go")
}
`

// TestGeneratedAppShutdown sends SIGTERM to a starter app while two actions run,
// one over a WebSocket and one over HTTP. Each writes to the database, which is
// still open then. Each WebSocket gets the close code 1001, also the one of a
// page without a file.
func TestGeneratedAppShutdown(t *testing.T) {
	app := newStarter(t)
	mainGo := filepath.Join(app, "main.go")
	src, err := os.ReadFile(mainGo)
	if err != nil {
		t.Fatal(err)
	}
	const config = "lvtpb.Config{Pages: pages}"
	if !strings.Contains(string(src), config) {
		t.Fatalf("main.go has no %q", config)
	}
	withPage := strings.Replace(string(src), config, `lvtpb.Config{Pages: pages, Controllers: map[string]any{"index": newSlowPage(app)}}`, 1)
	if err := os.WriteFile(mainGo, []byte(withPage), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app, "slow.go"), []byte(slowPage), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := goCmd(t, app, "build", "-o", "todos", ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	port, _ := e2etest.GetFreePort()
	cmd := exec.Command("./todos", "serve", fmt.Sprintf("--http=127.0.0.1:%d", port))
	cmd.Dir = app
	s := runApp(t, cmd, port)

	ends, posted := make(chan string), make(chan error, 1)
	pages := []string{"/", "/", "/notes"}
	for i, path := range pages {
		c, resp, err := websocket.DefaultDialer.Dial(strings.Replace(s.url(path), "http", "ws", 1), nil)
		if err != nil {
			t.Fatalf("%s: %v %v", path, err, resp)
		}
		defer c.Close()
		if _, _, err := c.ReadMessage(); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := c.WriteMessage(websocket.TextMessage, []byte(`{"action":"slow","data":{"by":"socket"}}`)); err != nil {
				t.Fatal(err)
			}
		}
		go func() {
			var err error
			for err == nil {
				_, _, err = c.ReadMessage()
			}
			if websocket.IsCloseError(err, websocket.CloseGoingAway) {
				ends <- ""
				return
			}
			ends <- fmt.Sprintf("page %d, %s: %v", i, path, err)
		}()
	}
	go func() { // a page without a WebSocket
		// The answer is a redirect, and the server is gone then.
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.PostForm(s.url("/"), url.Values{"lvt-action": {"slow"}, "by": {"form"}})
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				err = fmt.Errorf("status %d", resp.StatusCode)
			}
		}
		posted <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if started, _ := filepath.Glob(filepath.Join(app, "*.started")); len(started) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the two actions did not start")
		}
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	for range pages {
		select {
		case end := <-ends:
			if end != "" {
				t.Errorf("a page did not get the close code 1001: %s", end)
			}
		case <-time.After(15 * time.Second):
			t.Fatal("a page stays open after SIGTERM")
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Errorf("the app ended with %v", err)
	}
	if err := <-posted; err != nil {
		t.Errorf("the form got no answer: %v", err)
	}
	for _, by := range []string{"socket", "form"} {
		if result, _ := os.ReadFile(filepath.Join(app, by+".result")); string(result) != "saved" {
			t.Errorf("the action over the %s wrote %q, want %q", by, result, "saved")
		}
	}
	if by, err := os.ReadFile(filepath.Join(app, "too-early")); err == nil {
		t.Errorf("the other hooks ran before the action over the %s ended", by)
	}
}
