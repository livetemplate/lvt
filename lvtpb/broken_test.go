package lvtpb

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// failingReads makes each read of collection fail while the switch is on.
func (b *boardServer) failingReads(collection string) (down *atomic.Bool) {
	down = new(atomic.Bool)
	b.app.OnRecordEnrich(collection).BindFunc(func(e *core.RecordEnrichEvent) error {
		if down.Load() {
			return errors.New("the database does not answer")
		}
		return e.Next()
	})
	return down
}

// lastRows is the last list that the page sent before it was quiet for wait.
func lastRows(t testing.TB, p *openPage, wait time.Duration) string {
	t.Helper()
	sent, err := p.sent(wait)
	if err != nil {
		t.Fatalf("the page closed: %v", err)
	}
	at := strings.LastIndex(string(sent), "rows[")
	if at < 0 {
		return ""
	}
	list := string(sent[at:])
	return list[:strings.Index(list, "]")+1]
}

// TestBroken_AfterAChange: the reads fail right after a change. A page keeps
// its rows, except under a new rule, and it is right again afterwards.
func TestBroken_AfterAChange(t *testing.T) {
	for _, step := range []struct {
		name, first, down, after string
		change                   func(t *testing.T, b *boardServer, user *core.Record)
	}{
		{"a stricter rule", "rows[secret]", "rows[]", "rows[more]", func(t *testing.T, b *boardServer, _ *core.Record) { b.setRule(t, "title = 'more'") }},
		{"a wider rule", "rows[secret]", "rows[]", "rows[secret more]", func(t *testing.T, b *boardServer, _ *core.Record) { b.setRule(t, "") }},
		{"the user", "rows[]", "", "rows[secret]", func(t *testing.T, b *boardServer, user *core.Record) { save(t, b.app, user, "verified", true) }},
	} {
		t.Run(step.name, func(t *testing.T) {
			b := newStoreApp(t, "@request.auth.verified = true && title != 'more'", map[string]any{"rows": notesPage()})
			down := b.failingReads("notes")
			user, token := b.user(t)
			user = loaded(t, b.app, user)
			save(t, b.app, user, "verified", step.first != "rows[]")
			b.note(t, "title", "secret")
			b.note(t, "title", "more")
			page := b.openAt(t, "rows", token)
			frameWith(t, page.frames, step.first, "the first load")
			down.Store(true)
			step.change(t, b, user)
			if got := lastRows(t, page, 1500*time.Millisecond); got != step.down {
				t.Errorf("without a database, the page got %q, want %q", got, step.down)
			}
			down.Store(false)
			frameWith(t, page.frames, step.after, "the database is back")
		})
	}
}

// TestBroken_OtherCollection: PocketBase makes a new object of each
// collection when one changes. That is no new rule.
func TestBroken_OtherCollection(t *testing.T) {
	b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
	down := b.failingReads("notes")
	rec := b.note(t, "title", "one")
	b.note(t, "title", "two")
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[one two]", "the first load")
	other, err := b.app.FindCollectionByNameOrId("race_tasks")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.app.Save(other); err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	save(t, b.app, rec, "title", "ONE")
	if got := lastRows(t, page, 700*time.Millisecond); got != "" {
		t.Errorf("without a database, the page got %q", got)
	}
	down.Store(false)
	frameWith(t, page.frames, "rows[ONE two]", "the database is back")
}

// TestBroken_User: while the database does not answer for the user, an open
// page keeps its rows and its sign-in, and nobody opens a page as a visitor.
func TestBroken_User(t *testing.T) {
	b := newStoreApp(t, "@request.auth.id != ''", map[string]any{"rows": notesPage()})
	_, token := b.user(t)
	b.note(t, "title", "one")
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[one]", "the first load")
	run := func(sql string) {
		t.Helper()
		if _, err := b.app.DB().NewQuery(sql).Execute(); err != nil {
			t.Fatal(err)
		}
	}
	run("ALTER TABLE users RENAME TO away")
	b.note(t, "title", "two")
	if got := lastRows(t, page, time.Second); strings.Contains(got, "rows[]") {
		t.Errorf("without a database, the page got %q", got)
	}
	req, err := http.NewRequest(http.MethodGet, "http"+strings.TrimPrefix(b.url, "ws")+"rows", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", "pb_auth="+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("a new page answers %d without a database", resp.StatusCode)
	}
	run("ALTER TABLE away RENAME TO users")
	b.note(t, "title", "three")
	frameWith(t, page.frames, "rows[one two three]", "the database is back")
}

// TestBroken_BadToken: a token that is not good signs nobody in, and that is
// no fault of the database.
func TestBroken_BadToken(t *testing.T) {
	b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
	_, token := b.user(t)
	for _, bad := range []string{"x", token + "x", token[:len(token)-4] + "AAAA"} {
		if _, _, err := b.s.tokenRecord(bad); err == nil || errors.Is(err, livetemplate.ErrAuthUnavailable) {
			t.Errorf("the token %.10s... gives %v", bad, err)
		}
	}
}

// TestBroken_LiveList: a list in .Live hides rows that it could not check,
// and shows them again by itself.
func TestBroken_LiveList(t *testing.T) {
	b := newBoardServer(t, "users")
	down := b.failingReads("race_tasks")
	_, token := b.user(t)
	page := b.open(t, token)
	frameWith(t, page.frames, "members-only", "the first load")
	rec, err := b.app.FindFirstRecordByData("race_tasks", "title", "members-only")
	if err != nil {
		t.Fatal(err)
	}
	down.Store(true)
	save(t, b.app, rec, "title", "renamed")
	if _, err := page.sent(300 * time.Millisecond); err != nil {
		t.Fatal(err)
	}
	down.Store(false)
	frameWith(t, page.frames, "renamed", "the database is back")
}

// TestBroken_OtherReader: one page reads the rows of the list after a failed
// read, before the list tries again. The other pages get them too.
func TestBroken_OtherReader(t *testing.T) {
	b := newStoreApp(t, "title = 'none'", map[string]any{"rows": notesPage()})
	down := b.failingReads("notes")
	b.note(t, "title", "one")
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[]", "the first load")
	down.Store(true)
	b.setRule(t, "")
	if got := lastRows(t, page, 300*time.Millisecond); got != "" {
		t.Fatalf("without a database, the page got %q", got)
	}
	down.Store(false)
	b.s.lists.mu.Lock()
	lists := slices.Collect(maps.Values(b.s.lists.m))
	b.s.lists.mu.Unlock()
	for _, l := range lists {
		if err := l.refresh(b.s); err != nil {
			t.Fatal(err)
		}
	}
	frameWith(t, page.frames, "rows[one]", "a different page read the list")
}

// TestBroken_Async: the work of Mount keeps its error for itself, so core
// does not try again. The list tells the page when the database is back.
func TestBroken_Async(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		livetemplate.Async(ctx, func(ctx context.Context) ([]string, error) { return showNotes(notes.Find(ctx)) },
			func(s listState, texts []string, err error) (listState, error) {
				s.Shows = "work" + fmt.Sprint(texts, err != nil)
				return s, nil
			})
		return nil, nil
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	down := b.failingReads("notes")
	b.note(t, "title", "one")
	down.Store(true)
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "work[] true", "without a database")
	down.Store(false)
	frameWith(t, page.frames, "work[one] false", "the database is back")
}

// TestReadError_Text: an error of a read has no text of the filter, and its
// cause is there for the code of the app.
func TestReadError_Text(t *testing.T) {
	c := notesPage()
	got := make(chan error, 2)
	c.act = func(ctx *livetemplate.Context) error {
		_, err := c.As(ctx).Find("notes", "nofield = 'inner-secret'")
		got <- err
		_, err = notes.Find(ctx, Filter("nofield = 'inner-secret'"))
		got <- err
		return err
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[]", "the first load")
	page.act(t, `{"action":"do","data":{}}`)
	for _, how := range []string{"Records.Find", "Table.Find"} {
		err := <-got
		if err == nil || strings.Contains(err.Error(), "nofield") {
			t.Errorf("%s gives %v", how, err)
		} else if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "nofield") {
			t.Errorf("%s hides the cause: %v", how, cause)
		}
	}
}
