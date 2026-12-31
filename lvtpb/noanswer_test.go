package lvtpb

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/livetemplate"
)

// usersAway makes each read of the auth collection name fail, until back.
func usersAway(t *testing.T, app core.App, name string) (back func()) {
	t.Helper()
	rename := func(from, to string) {
		t.Helper()
		if _, err := app.DB().NewQuery("ALTER TABLE `" + from + "` RENAME TO `" + to + "`").Execute(); err != nil {
			t.Fatal(err)
		}
	}
	rename(name, "users_away")
	return func() { t.Helper(); rename("users_away", name) }
}

type actsAs struct {
	Page
	did chan error
}

func (c *actsAs) Act(st State, ctx *livetemplate.Context) (State, error) {
	recs := c.As(ctx)
	_, err := recs.Find("race_tasks", "")
	if err == nil && recs.Me() == nil {
		err = errors.New("a visitor")
	}
	c.did <- err
	return st, err
}

// TestNoAnswer: a database that does not answer for the user signs nobody out.
// The open page stays open and keeps its rows. Its action says that the server
// cannot answer. Later, all of it works again, also for a new page.
func TestNoAnswer(t *testing.T) {
	ctrl := &actsAs{did: make(chan error, 1)}
	b := newBoardServer(t, "members", func(cfg *Config) { cfg.Controllers = map[string]any{"board": ctrl} })
	_, token := b.user(t)
	page := b.open(t, token)
	frameWith(t, page.frames, "members-only", "the first load")
	act := func() error {
		t.Helper()
		if err := page.c.WriteMessage(websocket.TextMessage, []byte(`{"action":"act","data":{}}`)); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-ctrl.did:
			return err
		case <-time.After(3 * time.Second):
			t.Fatal("the action did not run")
			return nil
		}
	}
	load := func(token string) (int, string) {
		t.Helper()
		w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/board", nil)
		r.AddCookie(&http.Cookie{Name: "pb_auth", Value: token})
		r.Header.Set("Accept", "text/html")
		b.s.handlers["board"].ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}

	back := usersAway(t, b.app, "members")
	if err := act(); !errors.Is(err, errNoAnswer{}) {
		t.Errorf("without an answer, the action gives %v", err)
	}
	sent, err := page.sent(500 * time.Millisecond)
	if err != nil {
		t.Fatalf("the page closed: %v", err)
	}
	if !strings.Contains(string(sent), errNoAnswer{}.Error()) || strings.Contains(string(sent), "visitor") {
		t.Errorf("without an answer, the page got %s", sent)
	}
	// Core sends the status.
	if status, body := load(token); status < 400 || strings.Contains(body, "visitor") {
		t.Errorf("without an answer, a new page is %d %s", status, body)
	}
	if status, body := load("no.good.token"); status != http.StatusOK || !strings.Contains(body, "visitor") {
		t.Errorf("a bad token gives %d %s", status, body)
	}
	back()

	if err := act(); err != nil {
		t.Errorf("later, the action gives %v", err)
	}
	if _, body := load(token); !strings.Contains(body, "signed-in") || !strings.Contains(body, "members-only") {
		t.Errorf("later, a new page is %s", body)
	}
}

// TestNoAnswer_Guest: a guest whom the database cannot find now does not
// become a new guest, whose cookie would replace the old one.
func TestNoAnswer_Guest(t *testing.T) {
	a, s, guests := guestApp(t)
	ctx := livetemplate.NewContext(t.Context(), "", nil).WithUserID("guests:" + newGuest(t, a, guests).Id)
	w := httptest.NewRecorder()
	ctx = ctx.WithHTTP(w, httptest.NewRequest(http.MethodPost, "/", nil))
	back := usersAway(t, a, "guests")
	_, err := (&Page{s: s}).SignInGuest(ctx)
	back()
	if n, _ := a.CountRecords("guests"); n != 1 || !errors.Is(err, errNoAnswer{}) || w.Header().Get("Set-Cookie") != "" {
		t.Errorf("%d guests, the error %v and the cookie %q", n, err, w.Header().Get("Set-Cookie"))
	}
}

// TestNoAnswer_Required: a page with a Required query, which lvtpb answers
// itself, says that it cannot be loaded now.
func TestNoAnswer_Required(t *testing.T) {
	b := newBoardServer(t, "members", func(cfg *Config) {
		cfg.Pages = fstest.MapFS{"board.tmpl": {Data: []byte(`{{define "page"}}{{range .Live.board}}{{.title}}{{end}}{{end}}`)}}
		cfg.Live = Queries{"board": Query("race_tasks").Required()}
	})
	_, token := b.user(t)
	load := func() int {
		t.Helper()
		r, err := http.NewRequest(http.MethodGet, "http"+strings.TrimPrefix(b.url, "ws")+"board", nil)
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(&http.Cookie{Name: "pb_auth", Value: token})
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	back := usersAway(t, b.app, "members")
	during := load()
	back()
	if after := load(); during != http.StatusServiceUnavailable || after != http.StatusOK {
		t.Errorf("without an answer the page is %d, and later %d", during, after)
	}
}
