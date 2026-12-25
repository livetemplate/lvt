package lvtpb

import (
	"bufio"
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tests"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/livetemplate"
)

// beforeUpgrade runs a function when a WebSocket upgrade takes over the
// connection. livetemplate has read the cookie by then and has not yet
// registered the connection.
type beforeUpgrade struct {
	http.ResponseWriter
	run func()
}

func (w *beforeUpgrade) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	w.run()
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *beforeUpgrade) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// TestSignIn_EndsWhileThePageConnects: a sign-in that ends after the
// WebSocket read its cookie and before the connection is registered gets
// no rows of its user, and the page is closed.
func TestSignIn_EndsWhileThePageConnects(t *testing.T) {
	app, err := tests.NewTestApp()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Cleanup)

	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	tasks := core.NewBaseCollection("race_tasks")
	tasks.ListRule = types.Pointer("@request.auth.id != ''")
	tasks.Fields.Add(&core.TextField{Name: "title"})
	if err := app.Save(tasks); err != nil {
		t.Fatal(err)
	}
	task := core.NewRecord(tasks)
	task.Set("title", "members-only")
	if err := app.Save(task); err != nil {
		t.Fatal(err)
	}

	cfg := Config{
		Pages: fstest.MapFS{"board.tmpl": {Data: []byte(`{{define "title"}}Board{{end}}{{define "page"}}<p>{{if .Auth}}signed-in{{else}}visitor{{end}}</p><ul>{{range .Live.board}}<li data-key="{{.id}}">{{.title}}</li>{{end}}</ul>{{end}}`)}},
		Live:  Queries{"board": Query("race_tasks")},
	}
	router, err := apis.NewRouter(app)
	if err != nil {
		t.Fatal(err)
	}
	s, err := newServer(app, cfg.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.bindRoutes(&core.ServeEvent{App: app, Router: router}); err != nil {
		t.Fatal(err)
	}
	s.bindHooks()
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	var during atomic.Pointer[func()]
	var serving sync.WaitGroup // the server closes a page before its Mount returns
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serving.Add(1)
		defer serving.Done()
		mux.ServeHTTP(&beforeUpgrade{ResponseWriter: w, run: func() {
			if run := during.Swap(nil); run != nil {
				(*run)()
			}
		}}, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { // a list's last read must not outlive the app's database
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			stacks := make([]byte, 1<<20)
			if !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("lvtpb.(*liveList).run(")) {
				return
			}
		}
		t.Error("a list is still running after its page closed")
	})

	cases := []struct {
		name string
		end  func(t *testing.T, user *core.Record)
	}{
		{name: "the sign-in holds"},
		{name: "a new password", end: func(t *testing.T, user *core.Record) {
			rec, err := app.FindRecordById("users", user.Id)
			if err != nil {
				t.Error(err)
				return
			}
			rec.SetPassword("another-password")
			if err := app.Save(rec); err != nil {
				t.Error(err)
			}
		}},
		{name: "a deleted account", end: func(t *testing.T, user *core.Record) {
			rec, err := app.FindRecordById("users", user.Id)
			if err != nil {
				t.Error(err)
				return
			}
			if err := app.Delete(rec); err != nil {
				t.Error(err)
			}
		}},
		{name: "a new token secret", end: func(t *testing.T, _ *core.Record) {
			col, err := app.FindCollectionByNameOrId("users")
			if err != nil {
				t.Error(err)
				return
			}
			col.AuthToken.Secret = security.RandomString(50)
			if err := app.Save(col); err != nil {
				t.Error(err)
			}
		}},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			user := core.NewRecord(users)
			user.SetEmail("race" + string(rune('a'+i)) + "@example.com")
			user.Set("username", "race"+string(rune('a'+i)))
			user.SetPassword("1234567890")
			if err := app.Save(user); err != nil {
				t.Fatal(err)
			}
			token, err := user.NewAuthToken()
			if err != nil {
				t.Fatal(err)
			}
			if tc.end != nil {
				end := func() { tc.end(t, user) }
				during.Store(&end)
			}
			c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/board", http.Header{"Cookie": {"pb_auth=" + token}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = c.Close()
				serving.Wait()
				wantLists(t, s, 0, "after the page closed")
			}()
			if tc.end != nil && during.Load() != nil {
				t.Fatal("the upgrade did not run the change")
			}

			_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
			var frames [][]byte
			var closed error
			for closed == nil {
				_, frame, err := c.ReadMessage()
				if err != nil {
					closed = err
					break
				}
				frames = append(frames, frame)
			}
			all := bytes.Join(frames, []byte("\n"))
			if tc.end == nil {
				if !bytes.Contains(all, []byte("members-only")) || !bytes.Contains(all, []byte("signed-in")) {
					t.Errorf("a page that stays signed in got %s", all)
				}
				if nerr, ok := closed.(net.Error); !ok || !nerr.Timeout() {
					t.Errorf("a page that stays signed in was closed: %v", closed)
				}
				return
			}
			if bytes.Contains(all, []byte("members-only")) || bytes.Contains(all, []byte("signed-in")) {
				t.Errorf("the page got its user's rows after the sign-in ended: %s", all)
			}
			if !websocket.IsCloseError(closed, livetemplate.WSCloseByServer) {
				t.Errorf("the page was not closed by the server: %v", closed)
			}
		})
	}
}
