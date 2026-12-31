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
// some seconds. PocketBase waits only 1 second for its server. The app also has
// a page of its own beside lvtpb, and closes it as the docs of lvtpb say.
const slowPage = `package main

import (
	"context"
	"os"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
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
	own := livetemplate.Must(livetemplate.New("own", livetemplate.WithParseText("<p>own page</p>"))).
		Handle(&ownPage{app}, livetemplate.AsState(&ownState{}))
	app.OnServe().BindFunc(func(se *core.ServeEvent) error {
		se.Router.Any("/own", apis.WrapStdHandler(own))
		return se.Next()
	})
	mustHaveEnded(app, -10001, "socket", "form", "late") // the pages of lvtpb come first
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{
		Priority: -10000,
		Func: func(e *core.TerminateEvent) error {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = own.Shutdown(ctx)
			return e.Next()
		},
	})
	// Directly before PocketBase stops its server, and so before each hook that
	// stores data. PocketBase adds its hook of this priority later.
	mustHaveEnded(app, -9999, "own")
	return &slowPage{app: app}
}

// mustHaveEnded notes an action that still runs when the hooks of priority run.
func mustHaveEnded(app core.App, priority int, actions ...string) {
	app.OnTerminate().Bind(&hook.Handler[*core.TerminateEvent]{Priority: priority, Func: func(e *core.TerminateEvent) error {
		for _, by := range actions {
			if _, err := os.Stat(by + ".result"); err != nil {
				_ = os.WriteFile("too-early", []byte(by), 0o644)
			}
		}
		return e.Next()
	}})
}

func (c *slowPage) Slow(st lvtpb.State, ctx *livetemplate.Context) (lvtpb.State, error) {
	return st, slow(c.app, ctx)
}

type ownPage struct{ app core.App }

type ownState struct{ N int }

func (c *ownPage) Slow(st ownState, ctx *livetemplate.Context) (ownState, error) {
	return st, slow(c.app, ctx)
}

func slow(app core.App, ctx *livetemplate.Context) error {
	by := ctx.GetString("by")
	if err := os.WriteFile(by+".started", nil, 0o644); err != nil {
		return err
	}
	needs, err := time.ParseDuration(ctx.GetString("for"))
	if err != nil {
		return err
	}
	time.Sleep(needs)
	notes, err := app.FindCollectionByNameOrId("notes")
	if err == nil {
		err = app.Save(core.NewRecord(notes))
	}
	if err != nil {
		return os.WriteFile(by+".result", []byte(err.Error()), 0o644)
	}
	return os.WriteFile(by+".result", []byte("saved"), 0o644)
}

func init() {
	m.Register(func(app core.App) error {
		notes := core.NewBaseCollection("notes")
		notes.ListRule = types.Pointer("")
		return app.Save(notes)
	}, nil, "1_notes.go")
}
`

// TestGeneratedAppShutdown sends SIGTERM to a starter app while actions run over
// WebSockets and over HTTP. One more comes over HTTP after the signal. Each writes
// to the database, which is still open then. Short ones come without a pause, and
// do not hold up the end. Each WebSocket gets the close code
// 1001, also the one of a page without a file.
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

	ends, posted := make(chan string), make(chan error, 2)
	pages := []string{"/", "/", "/notes", "/own"}
	for i, path := range pages {
		c, resp, err := websocket.DefaultDialer.Dial(strings.Replace(s.url(path), "http", "ws", 1), nil)
		if err != nil {
			t.Fatalf("%s: %v %v", path, err, resp)
		}
		defer c.Close()
		if _, _, err := c.ReadMessage(); err != nil {
			t.Fatal(err)
		}
		data := map[int]string{0: `"by":"socket","for":"2s"`, 3: `"by":"own","for":"5s"`}[i] // own runs longest
		if data != "" {
			if err := c.WriteMessage(websocket.TextMessage, []byte(`{"action":"slow","data":{`+data+`}}`)); err != nil {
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
	post := func(by, needs string) { // a page without a WebSocket
		// The answer is a redirect, and the server is gone then.
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.PostForm(s.url("/"), url.Values{"lvt-action": {"slow"}, "by": {by}, "for": {needs}})
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != http.StatusSeeOther {
				err = fmt.Errorf("status %d", resp.StatusCode)
			}
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", by, err)
		}
		if !strings.HasPrefix(by, "many") {
			posted <- err
		}
	}
	go post("form", "2s")
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if started, _ := filepath.Glob(filepath.Join(app, "*.started")); len(started) == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the three actions did not start")
		}
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	go post("late", "2500ms")
	ended := make(chan struct{})
	signalled := time.Now()
	go func() { // short forms without a pause
		for i := 0; ; i++ {
			select {
			case <-ended:
				return
			case <-time.After(50 * time.Millisecond):
				go post(fmt.Sprintf("many%d", i), "300ms")
			}
		}
	}()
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
	close(ended)
	if needs := time.Since(signalled); needs > 12*time.Second {
		t.Errorf("the app needed %v to end, because new forms held it up", needs)
	}
	for range 2 {
		if err := <-posted; err != nil {
			t.Errorf("a form got no answer: %v", err)
		}
	}
	many, _ := filepath.Glob(filepath.Join(app, "many*.started"))
	if len(many) == 0 {
		t.Error("no short form could start after the signal")
	}
	actions := []string{"socket", "form", "late", "own"}
	for _, file := range many {
		actions = append(actions, strings.TrimSuffix(filepath.Base(file), ".started"))
	}
	for _, by := range actions {
		if result, _ := os.ReadFile(filepath.Join(app, by+".result")); string(result) != "saved" {
			t.Errorf("the action %s wrote %q, want %q", by, result, "saved")
		}
	}
	if by, err := os.ReadFile(filepath.Join(app, "too-early")); err == nil {
		t.Errorf("the other hooks ran before the action %s ended", by)
	}
}
