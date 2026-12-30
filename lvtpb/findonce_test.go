package lvtpb

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"github.com/livetemplate/livetemplate"
)

// TestFindOnce_KeepsNothing: a Find in an action and in its Async reads the
// database and keeps no list. In Mount, a Find with a copy of ctx keeps one.
func TestFindOnce_KeepsNothing(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		short, cancel := context.WithTimeout(ctx.WithData(nil), time.Minute)
		defer cancel()
		return showNotes(notes.Find(short))
	}
	found := make(chan string, 10)
	n := 0
	search := func(ctx context.Context) error {
		n++
		titles, err := showNotes(notes.Find(ctx, Filter("title ~ {:q}", dbx.Params{"q": fmt.Sprintf("n%%%d", n)})))
		found <- fmt.Sprintf("%v, %v; want [n-%d]", titles, err, n)
		return err
	}
	c.act = func(ctx *livetemplate.Context) error {
		if err := search(ctx); err != nil {
			return err
		}
		livetemplate.Async(ctx, func(ctx context.Context) (int, error) { return 0, search(ctx) },
			func(s listState, _ int, err error) (listState, error) { return s, err })
		return search(ctx.WithData(nil))
	}
	b := newStoreApp(t, "", map[string]any{"rows": c})
	for i := range 5 {
		b.note(t, "title", fmt.Sprintf("n-%d", i+1))
	}
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[n-1 n-2 n-3 n-4 n-5]", "the first load")
	page.act(t, `{"action":"do","data":{}}`)
	for i := range 3 {
		select {
		case got := <-found:
			if want := fmt.Sprintf("[n-%d], <nil>", i+1); !strings.HasPrefix(got, want) {
				t.Errorf("a search gives %s", got)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d searches have an answer", i)
		}
	}
	wantLists(t, b.s, 1, "after the searches")
	b.note(t, "title", "later")
	frameWith(t, page.frames, "n-5 later]", "the list of Mount after them")
}

// TestFindOnce_SeesSQL: an action writes with SQL, which sends no signal, and
// then reads what it wrote.
func TestFindOnce_SeesSQL(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx)) }
	b := newStoreApp(t, "", map[string]any{"rows": c})
	typed, plain := make(chan int, 1), make(chan any, 1)
	c.act = func(ctx *livetemplate.Context) error {
		if _, err := b.app.DB().NewQuery("UPDATE notes SET count = count - 1").Execute(); err != nil {
			return err
		}
		found, err := notes.Find(ctx)
		if err != nil {
			return err
		}
		typed <- found[0].Count
		rows, err := c.As(ctx).Find("notes", "")
		if err != nil {
			return err
		}
		plain <- rows[0]["count"]
		return nil
	}
	b.note(t, "title", "stock", "count", 3)
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[stock]", "the first load")
	page.act(t, `{"action":"do","data":{}}`)
	if one, two := <-typed, <-plain; one != 2 || two != 2.0 {
		t.Errorf("after the SQL, Table.Find gives %d and Records.Find gives %v, want 2", one, two)
	}
}

// TestFindOnce_PageLoad: the first load reads the database without a list,
// because its page has no connection that could follow one.
func TestFindOnce_PageLoad(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) { return showNotes(notes.Find(ctx)) }
	b := newStoreApp(t, "", map[string]any{"rows": c})
	b.note(t, "title", "one")
	before := b.s.lists.versions.Load()
	if got := b.get(t, "rows", ""); !strings.Contains(got, "rows[one]") {
		t.Errorf("the page has %q", got)
	}
	if opened := b.s.lists.versions.Load() - before; opened != 0 {
		t.Errorf("the page load opened %d lists", opened)
	}
}

// TestWrite_WaitsForItsPageOnly: the answer to a click has the own change,
// and the click does not read the lists of the other visitors.
func TestWrite_WaitsForItsPageOnly(t *testing.T) {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		return showNotes(notes.Find(ctx, Filter("count != {:n}", dbx.Params{"n": ctx.GetInt("n") + 10})))
	}
	waits := 0
	b := newStoreApp(t, "", map[string]any{"rows": c})
	c.act = func(ctx *livetemplate.Context) error {
		if _, err := notes.Create(ctx, note{Title: "mine"}); err != nil {
			return err
		}
		b.s.lists.mu.Lock()
		defer b.s.lists.mu.Unlock()
		for _, l := range b.s.lists.m {
			l.c.mu.Lock()
			if len(l.c.pending) > 0 {
				waits++
			}
			l.c.mu.Unlock()
		}
		return nil
	}
	var pages []*openPage
	for i := range 4 {
		pages = append(pages, b.openAt(t, fmt.Sprint("rows?n=", i), ""))
		frameWith(t, pages[i].frames, "rows[]", "the first load")
	}
	settleLists(t, b.s)
	for range cap(b.s.lists.reading) { // no list can read by itself now
		b.s.lists.reading <- struct{}{}
	}
	pages[0].act(t, `{"action":"do","data":{}}`)
	frameWith(t, pages[0].frames, "rows[mine]", "the answer to the click")
	if waits != 3 {
		t.Errorf("after the write, %d lists of other pages wait for their read, want 3", waits)
	}
	for range cap(b.s.lists.reading) {
		<-b.s.lists.reading
	}
	for _, p := range pages[1:] {
		frameWith(t, p.frames, "rows[mine]", "another page")
	}
}
