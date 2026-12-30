package lvtpb

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
	"github.com/livetemplate/livetemplate"
)

type ownState struct {
	State
	Open  string
	Later string
	Word  string
}

type ownPage struct {
	PageOf[ownState]
	word atomic.Value
}

func (c *ownPage) Mount(s ownState, ctx *livetemplate.Context) (ownState, error) {
	livetemplate.Reads(ctx, "own-state")
	s.Word, _ = c.word.Load().(string)
	livetemplate.Async(ctx, func(ctx context.Context) (string, error) {
		return fmt.Sprintf("page=%v", visitOf(ctx) != nil), nil
	}, func(s ownState, later string, err error) (ownState, error) {
		s.Later = later
		return s, err
	})
	return s, nil
}

func (c *ownPage) Show(s ownState, ctx *livetemplate.Context) (ownState, error) {
	s.Open = ctx.GetString("id")
	return s, nil
}

const ownText = `{{define "title"}}Own{{end}}{{define "page"}}<p>{{if .Auth}}as-{{.Auth.username}}{{else}}visitor{{end}}</p><p>open-{{.Open}}</p><p>later-{{.Later}}</p><p>word-{{.Word}}</p><ul>{{range .Live.race_tasks}}<li data-key="{{.id}}">{{.title}}</li>{{end}}</ul>{{end}}`

func ownConfig(ctrl any) func(*Config) {
	return func(cfg *Config) {
		cfg.Pages = fstest.MapFS{"race_tasks.tmpl": {Data: []byte(ownText)}}
		cfg.Live = nil
		cfg.Controllers = map[string]any{"race_tasks": ctrl}
	}
}

// get loads a page over HTTP.
func (b *boardServer) get(t *testing.T, page, token string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, "http"+strings.TrimPrefix(b.url, "ws")+page, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/html")
	if token != "" {
		req.Header.Set("Cookie", "pb_auth="+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (p *openPage) act(t *testing.T, message string) {
	t.Helper()
	if err := p.c.WriteMessage(websocket.TextMessage, []byte(message)); err != nil {
		t.Fatal(err)
	}
}

// openRules lets each signed-in user write the tasks.
func (b *boardServer) openRules(t *testing.T) *core.Collection {
	t.Helper()
	col, err := b.app.FindCollectionByNameOrId("race_tasks")
	if err != nil {
		t.Fatal(err)
	}
	col.CreateRule, col.UpdateRule, col.DeleteRule = col.ListRule, col.ListRule, col.ListRule
	col.ViewRule = col.ListRule
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
	return col
}

// TestPageOwnState: a page whose state has fields of the app gets its user,
// its lists and lvtpb's actions, and its Mount calls no method of lvtpb.
func TestPageOwnState(t *testing.T) {
	own := &ownPage{}
	b := newBoardServer(t, "users", ownConfig(own))
	b.openRules(t)
	user, token := b.user(t)
	name := "as-" + user.GetString("username")

	html := b.get(t, "race_tasks", token)
	for _, want := range []string{name, "members-only", "later-page=true"} {
		if !strings.Contains(html, want) {
			t.Errorf("the page load has no %q", want)
		}
	}
	if html := b.get(t, "race_tasks", ""); !strings.Contains(html, "visitor") || strings.Contains(html, "members-only") {
		t.Error("a visitor got the page of a user")
	}

	page := b.openAt(t, "race_tasks", token)
	frameWith(t, page.frames, user.GetString("username"), "a socket")
	page.act(t, `{"action":"show","data":{"id":"row7"}}`)
	frameWith(t, page.frames, "row7", "an action of the app")
	page.act(t, `{"action":"create","data":{"title":"milk"}}`)
	frameWith(t, page.frames, "milk", "the built-in create")

	// A refresh and a link run Mount again: the user and the rows stay.
	own.word.Store("refreshed")
	livetemplate.Changed(t.Context(), "own-state")
	frameWith(t, page.frames, "refreshed", "a refresh")
	own.word.Store("followed")
	page.act(t, `{"action":"__navigate__","data":{}}`)
	frameWith(t, page.frames, "followed", "a link")
	rec, err := b.app.FindFirstRecordByData("race_tasks", "title", "milk")
	if err != nil {
		t.Fatal(err)
	}
	rec.Set("title", "bread")
	if err := b.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "bread", "a write after the link")
	if html := b.get(t, "race_tasks", token); !strings.Contains(html, "bread") {
		t.Error("the next load has no new row")
	}
}

type hidesState struct{ State }

func (s *hidesState) BeforeMount(*livetemplate.Context) error { return nil }

type callsState struct{ State }

func (s *callsState) BeforeMount(ctx *livetemplate.Context) error {
	if err := s.State.BeforeMount(ctx); err != nil {
		return err
	}
	s.QueryParams["own"] = "ran"
	return nil
}

type plainPageOwnMethod struct{ Page }

func (*plainPageOwnMethod) Show(s ownState, _ *livetemplate.Context) (ownState, error) { return s, nil }

type ownPagePlainMethod struct{ PageOf[ownState] }

func (*ownPagePlainMethod) Show(s State, _ *livetemplate.Context) (State, error) { return s, nil }

type helperPage struct{ Page }

func (*helperPage) Count(n int, _ *livetemplate.Context) (int, error) { return n, nil }

// TestPageWrongState: the app does not start with a state or a method that
// core would leave out without a word.
func TestPageWrongState(t *testing.T) {
	a := newAuditApp(t, "")
	for _, c := range []struct {
		name string
		ctrl any
		want string // in the error, or "" for a start
	}{
		{"no lvtpb.State", &struct {
			PageOf[struct{ Open string }]
		}{}, "embeds one lvtpb.State"},
		{"a pointer to lvtpb.State", &struct{ PageOf[struct{ *State }] }{}, "embeds one lvtpb.State"},
		{"a hidden BeforeMount", &struct{ PageOf[hidesState] }{}, "hides BeforeMount"},
		{"its own BeforeMount calls lvtpb's", &struct{ PageOf[callsState] }{}, ""},
		{"a plain page with a method of an own state", &plainPageOwnMethod{}, "Show takes the state lvtpb.ownState"},
		{"an own state with a method of the plain one", &ownPagePlainMethod{}, "Show takes the state lvtpb.State"},
		{"a helper method", &helperPage{}, ""},
		{"an own state", &ownPage{}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			router, err := apis.NewRouter(a)
			if err != nil {
				t.Fatal(err)
			}
			cfg := Config{}
			ownConfig(c.ctrl)(&cfg)
			cfg.Pages = fstest.MapFS{"race_tasks.tmpl": {Data: []byte(`{{define "page"}}x{{end}}`)}}
			s, err := newServer(a, cfg.withDefaults())
			if err != nil {
				t.Fatal(err)
			}
			err = s.bindRoutes(&core.ServeEvent{App: a, Router: router})
			switch {
			case c.want == "" && err != nil:
				t.Errorf("the app does not start: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("the start gave %v, want an error with %q", err, c.want)
			}
		})
	}
}

type writesFirst struct{ PageOf[ownState] }

func (c *writesFirst) Mount(s ownState, ctx *livetemplate.Context) (ownState, error) {
	if _, err := c.As(ctx).Create("race_tasks", map[string]any{"title": "written-in-Mount"}); err != nil {
		return s, err
	}
	return c.PageOf.Mount(s, ctx)
}

type writesFirstPlain struct{ Page }

func (c *writesFirstPlain) Mount(s State, ctx *livetemplate.Context) (State, error) {
	if _, err := c.As(ctx).Create("race_tasks", map[string]any{"title": "written-in-Mount"}); err != nil {
		return s, err
	}
	return c.Page.Mount(s, ctx)
}

// TestMountWritesFirst: a Mount that writes a row and then calls the Mount
// of lvtpb shows the row on a page load.
func TestMountWritesFirst(t *testing.T) {
	text := strings.ReplaceAll(strings.ReplaceAll(ownText, "{{.Open}}", ""), "{{.Later}}", "")
	for name, ctrl := range map[string]any{"own state": &writesFirst{}, "plain": &writesFirstPlain{}} {
		t.Run(name, func(t *testing.T) {
			b := newBoardServer(t, "users", ownConfig(ctrl), func(cfg *Config) {
				cfg.Pages = fstest.MapFS{"race_tasks.tmpl": {Data: []byte(strings.ReplaceAll(text, "{{.Word}}", ""))}}
			})
			b.openRules(t)
			_, token := b.user(t)
			if html := b.get(t, "race_tasks", token); strings.Count(html, "written-in-Mount") != 1 {
				t.Errorf("the page load has the row %d times", strings.Count(html, "written-in-Mount"))
			}
		})
	}
}

// TestCollectionPageFirstRequests: the first requests for the page of a
// collection can come together, and each open page follows its rows.
func TestCollectionPageFirstRequests(t *testing.T) {
	b := newBoardServer(t, "users")
	col := core.NewBaseCollection("firsts")
	col.ListRule = types.Pointer("")
	col.Fields.Add(&core.TextField{Name: "title"})
	if err := b.app.Save(col); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { b.get(t, "firsts", "") })
	}
	one, two := b.openAt(t, "firsts", ""), b.openAt(t, "firsts", "")
	wg.Wait()
	rec := core.NewRecord(col)
	rec.Set("title", "first-row")
	if err := b.app.Save(rec); err != nil {
		t.Fatal(err)
	}
	frameWith(t, one.frames, "first-row", "one page")
	frameWith(t, two.frames, "first-row", "the other page")
}

type pagedPage struct{ PageOf[ownState] }

func (c *pagedPage) Mount(s ownState, ctx *livetemplate.Context) (ownState, error) {
	s.Word = fmt.Sprintf("rows%v more=%v", titlesOf(s.Live["paged"]), s.More["paged"])
	return s, nil
}

// TestPageOwnState_Actions: lvtpb's actions on a page with a state of its
// own. Mount shows their change in the answer, and the number of rows that
// the user asked for stays.
func TestPageOwnState_Actions(t *testing.T) {
	b := newBoardServer(t, "users", ownConfig(&pagedPage{}), func(cfg *Config) {
		cfg.Pages = fstest.MapFS{"race_tasks.tmpl": {Data: []byte(`{{define "title"}}Own{{end}}{{define "page"}}<p>{{.Word}}</p>{{end}}{{/* .Live.paged .Live.race_tasks */}}`)}}
		cfg.Live = Queries{"paged": Query("race_tasks").Filter("title != 'members-only'").Sort("title").PageSize(2)}
	})
	b.openRules(t)
	first := b.task(t, "a")
	for _, title := range []string{"b", "c", "d", "e"} {
		b.task(t, title)
	}
	_, token := b.user(t)
	page := b.openAt(t, "race_tasks", token)
	frameWith(t, page.frames, "rows[a b] more=true", "the first load")
	for _, step := range []struct{ action, data, want string }{
		{"show-more", `"list":"paged"`, "rows[a b c d] more=true"},
		{"update", `"id":"` + first.Id + `","title":"aa"`, "rows[aa b c d] more=true"},
		{"delete", `"id":"` + first.Id + `"`, "rows[b c d e] more=false"},
		{"create", `"title":"bb"`, "rows[b bb c d] more=true"},
		{"show-more", `"list":"paged"`, "rows[b bb c d e] more=false"},
	} {
		page.act(t, `{"action":"`+step.action+`","data":{`+step.data+`}}`)
		answerWith(t, page.frames, step.action, step.want)
	}
	b.task(t, "cc")
	frameWith(t, page.frames, "rows[b bb c cc d e] more=false", "a write of a job")
}

// answerWith fails if the answer to action does not have text.
func answerWith(t *testing.T, frames <-chan []byte, action, text string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame := <-frames:
			if !strings.Contains(string(frame), `"action":"`+action+`"`) {
				continue
			}
			if !strings.Contains(string(frame), text) {
				t.Fatalf("the answer to %s has no %q: %s", action, text, frame)
			}
			return
		case <-deadline:
			t.Fatalf("no answer to %s", action)
		}
	}
}
