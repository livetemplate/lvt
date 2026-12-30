package lvtpb

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// inAction runs f in an action of the page of token, and gives its error. A
// call that waits without end fails the test.
func (b *boardServer) inAction(t *testing.T, c *listPage, page *openPage, f func(*livetemplate.Context) error) error {
	t.Helper()
	done := make(chan error, 1)
	c.act = func(ctx *livetemplate.Context) error {
		err := f(ctx)
		done <- err
		return err
	}
	page.act(t, `{"action":"do","data":{}}`)
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the action has no end")
		return nil
	}
}

// TestTransaction: the calls of a page in a transaction see what it wrote.
// The page gets the changes at the end of it, or never.
func TestTransaction(t *testing.T) {
	c := notesPage()
	b := newStoreApp(t, "@request.auth.verified = true", map[string]any{"rows": c})
	user, token := b.user(t)
	user = loaded(t, b.app, user)
	page := b.openAt(t, "rows", token)
	frameWith(t, page.frames, "rows[]", "the first load")

	stop := errors.New("the shop is closed")
	for _, end := range []error{stop, nil} {
		var inside []string
		err := b.inAction(t, c, page, func(ctx *livetemplate.Context) error {
			recs := c.As(ctx)
			return b.app.RunInTransaction(func(tx core.App) error {
				// The rule needs a change that only this transaction has.
				rec, err := tx.FindRecordById("users", user.Id)
				if err != nil {
					return err
				}
				rec.SetVerified(true)
				if err := tx.Save(rec); err != nil {
					return err
				}
				ctx := InTransaction(ctx, tx)
				made, err := notes.Create(ctx, note{Title: "one"})
				if err != nil {
					return err
				}
				if _, err := notes.Update(ctx, made.ID, notes.Title.To("ONE")); err != nil {
					return err
				}
				recs := recs.InTransaction(tx)
				two, err := recs.Create("notes", map[string]any{"title": "two"})
				if err != nil {
					return err
				}
				if _, err := recs.Create("notes", map[string]any{"title": "three"}); err != nil {
					return err
				}
				if err := recs.Delete("notes", two["id"].(string)); err != nil {
					return err
				}
				typed, err := showNotes(notes.Find(ctx))
				if err != nil {
					return err
				}
				rows, err := recs.Find("notes", "")
				inside = append(typed, titlesOf(rows)...)
				return errors.Join(err, end)
			})
		})
		if !errors.Is(err, end) {
			t.Fatalf("the action gives %v, want %v", err, end)
		}
		if got := fmt.Sprint(inside); got != "[ONE three ONE three]" {
			t.Errorf("in the transaction, the notes are %s", got)
		}
		if end == nil {
			frameWith(t, page.frames, "rows[ONE three]", "the end of the transaction")
		} else if got := lastRows(t, page, 300*time.Millisecond); got != "" {
			t.Errorf("after a transaction without an effect, the page got %q", got)
		}
	}
	n := 0
	b.s.writing.Range(func(any, any) bool { n++; return true })
	if n != 0 {
		t.Errorf("%d writes stay in the memory", n)
	}
}

// TestTransaction_Refused: without the transaction, a call in it gives an
// error at once and names the way. The app writes again afterwards.
func TestTransaction_Refused(t *testing.T) {
	c := notesPage()
	b := newStoreApp(t, "", map[string]any{"rows": c})
	page := b.openAt(t, "rows", "")
	frameWith(t, page.frames, "rows[]", "the first load")
	calls := map[string]func(*livetemplate.Context) error{
		"Table.Create":   func(ctx *livetemplate.Context) error { _, err := notes.Create(ctx, note{Title: "x"}); return err },
		"Table.Update":   func(ctx *livetemplate.Context) error { _, err := notes.Update(ctx, "x"); return err },
		"Table.Delete":   func(ctx *livetemplate.Context) error { return notes.Delete(ctx, "x") },
		"Table.Find":     func(ctx *livetemplate.Context) error { _, err := notes.Find(ctx); return err },
		"Records.Create": func(ctx *livetemplate.Context) error { _, err := c.As(ctx).Create("notes", nil); return err },
		"Records.Delete": func(ctx *livetemplate.Context) error { return c.As(ctx).Delete("notes", "x") },
	}
	for name, call := range calls {
		for _, with := range []string{"no app", "the app outside"} {
			err := b.inAction(t, c, page, func(ctx *livetemplate.Context) error {
				return b.app.RunInTransaction(func(core.App) error {
					if with == "the app outside" && name == "Table.Create" {
						_, err := notes.Create(InTransaction(ctx, b.app), note{Title: "x"})
						return err
					}
					return call(ctx)
				})
			})
			if err == nil || !strings.Contains(err.Error(), "lvtpb.InTransaction(ctx, tx)") {
				t.Errorf("%s in a transaction with %s gives %v", name, with, err)
			}
		}
	}
	err := b.inAction(t, c, page, func(ctx *livetemplate.Context) error {
		_, err := notes.Create(ctx, note{Title: "after"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	frameWith(t, page.frames, "rows[after]", "a write after the refused ones")
}

// TestInTransaction: only the transaction of the data holds the connection
// that a write needs. Its end has none any more.
func TestInTransaction(t *testing.T) {
	b := newStoreApp(t, "", map[string]any{"rows": notesPage()})
	got := map[string]bool{"outside": inTransaction()}
	b.app.OnRecordAfterCreateSuccess("notes").BindFunc(func(e *core.RecordEvent) error {
		got["after the end"] = inTransaction()
		return e.Next()
	})
	err := b.app.RunInTransaction(func(tx core.App) error {
		got["inside"] = inTransaction()
		return tx.RunInTransaction(func(tx core.App) error {
			got["nested"] = inTransaction()
			col, err := tx.FindCollectionByNameOrId("notes")
			if err != nil {
				return err
			}
			rec := core.NewRecord(col)
			rec.Set("title", "x")
			return tx.Save(rec)
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	err = b.app.AuxRunInTransaction(func(core.App) error {
		got["of the logs"] = inTransaction()
		return b.app.RunInTransaction(func(core.App) error {
			got["inside the one of the logs"] = inTransaction()
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"outside": false, "inside": true, "nested": true, "after the end": false, "of the logs": false, "inside the one of the logs": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("inTransaction is %v, want %v", got, want)
	}
}

func BenchmarkInTransaction(b *testing.B) {
	for b.Loop() {
		inTransaction()
	}
}
