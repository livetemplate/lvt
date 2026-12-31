package lvtpb

import (
	"context"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"github.com/livetemplate/livetemplate"
)

// writer writes in the action, or in the work of an Async.
type writer struct{ Page }

func (c *writer) Now(st State, ctx *livetemplate.Context) (State, error) {
	recs := c.As(ctx)
	for _, title := range []string{"one", "two"} {
		if _, err := recs.Create("race_tasks", map[string]any{"title": title}); err != nil {
			return st, err
		}
	}
	return st, nil
}

func (c *writer) Later(st State, ctx *livetemplate.Context) (State, error) {
	recs := c.As(ctx)
	livetemplate.Async(ctx, func(context.Context) (Row, error) {
		time.Sleep(20 * time.Millisecond) // the action returns first
		return recs.Create("race_tasks", map[string]any{"title": "three"})
	}, func(st State, row Row, err error) (State, error) { return st, err })
	return st, nil
}

// TestWrite_HTTP: the answer to an action over HTTP has the rows that it wrote.
func TestWrite_HTTP(t *testing.T) {
	b := newBoardServer(t, "members", func(cfg *Config) { cfg.Controllers = map[string]any{"board": &writer{}} })
	tasks, err := b.app.FindCollectionByNameOrId("race_tasks")
	if err != nil {
		t.Fatal(err)
	}
	tasks.CreateRule = tasks.ListRule
	if err := b.app.Save(tasks); err != nil {
		t.Fatal(err)
	}
	router, err := apis.NewRouter(b.app)
	if err != nil {
		t.Fatal(err)
	}
	mux, err := router.BuildMux()
	if err != nil {
		t.Fatal(err)
	}
	b.s.srv = &http.Server{Handler: mux}
	_, token := b.user(t)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	do := func(method, body string) string {
		t.Helper()
		r, err := http.NewRequest(method, "http"+strings.TrimPrefix(b.url, "ws")+"board", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(&http.Cookie{Name: "pb_auth", Value: token})
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept", "application/json")
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		out, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != http.StatusOK {
			t.Fatalf("%d %v %s", res.StatusCode, err, out)
		}
		return string(out)
	}
	do(http.MethodGet, "")
	if got := do(http.MethodPost, `{"action":"now","data":{}}`); !strings.Contains(got, "one") || !strings.Contains(got, "two") {
		t.Errorf("the answer to the action has no new rows: %s", got)
	}
	do(http.MethodPost, `{"action":"later","data":{}}`) // a write after the action is no fault, but its rows show at the next load
	if got := do(http.MethodGet, ""); !strings.Contains(got, "three") {
		t.Errorf("a new page has no row from Async: %s", got)
	}
}
