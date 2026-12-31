package lvtpb

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// shop is a server with one product. Each buyer has an open page of it.
type shop struct {
	*boardServer
	c    *listPage
	cup  *core.Record
	page *openPage
}

// newShop uses the notes: a note is a product, and its count is the stock.
func newShop(t *testing.T, stock int) *shop {
	c := &listPage{}
	c.read = func(ctx *livetemplate.Context) ([]string, error) {
		found, err := notes.Find(ctx, notes.List.Is("shop"))
		var out []string
		for _, n := range found {
			out = append(out, fmt.Sprint(n.Title, ":", n.Count))
		}
		return out, err
	}
	s := &shop{boardServer: newStoreApp(t, "", map[string]any{"rows": c}), c: c}
	s.cup = s.note(t, "title", "cup", "list", "shop", "count", stock)
	s.page = s.openAt(t, "rows", "")
	frameWith(t, s.page.frames, fmt.Sprintf("rows[cup:%d]", stock), "the first load")
	return s
}

func (s *shop) do(t *testing.T, f func(ctx *livetemplate.Context) error) error {
	t.Helper()
	return s.inAction(t, s.c, s.page, f)
}

func (s *shop) stock(t *testing.T) float64 {
	t.Helper()
	return loaded(t, s.app, s.cup).GetFloat("count")
}

// TestNumber_Buyers: 20 buyers want one of 5 cups at the same time. Each cup is
// sold once, also if the order and the stock are in one transaction, and if
// each third order fails.
func TestNumber_Buyers(t *testing.T) {
	const buyers, cups = 20, 5
	orderFails := errors.New("the order fails")
	for _, way := range []string{"one update", "with the order", "some orders fail"} {
		for run := range 3 {
			t.Run(fmt.Sprint(way, run), func(t *testing.T) {
				var mu sync.Mutex
				var sold, out, failed int
				var other []error
				c := &listPage{read: notesPage().read}
				ready := make(chan struct{})
				var id string
				var app core.App
				c.act = func(ctx *livetemplate.Context) error {
					<-ready
					n := ctx.GetInt("n")
					var err error
					if way == "one update" {
						_, err = notes.Update(ctx, id, notes.Count.Add(-1), notes.Count.AtLeast(0))
					} else {
						err = app.RunInTransaction(func(tx core.App) error {
							ctx := InTransaction(ctx, tx)
							if _, err := notes.Update(ctx, id, notes.Count.Add(-1), notes.Count.AtLeast(0)); err != nil {
								return err
							}
							if _, err := notes.Create(ctx, note{Title: fmt.Sprint("order", n), List: "orders"}); err != nil {
								return err
							}
							if way == "some orders fail" && n%3 == 0 {
								return orderFails
							}
							return nil
						})
					}
					mu.Lock()
					defer mu.Unlock()
					switch {
					case err == nil:
						sold++
					case errors.Is(err, ErrTooSmall):
						out++
					case errors.Is(err, orderFails):
						failed++
					default:
						other = append(other, err)
					}
					return nil
				}
				b := newStoreApp(t, "", map[string]any{"rows": c})
				cup := b.note(t, "title", "cup", "count", cups)
				id, app = cup.Id, b.app
				for n := range buyers {
					page := b.openAt(t, "rows", "")
					page.act(t, fmt.Sprintf(`{"action":"do","data":{"n":%d}}`, n))
				}
				close(ready)
				for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
					mu.Lock()
					done := sold+out+failed+len(other) == buyers
					mu.Unlock()
					if done || time.Now().After(end) {
						break
					}
				}
				mu.Lock()
				defer mu.Unlock()
				orders, err := b.app.CountRecords("notes", dbx.HashExp{"list": "orders"})
				if err != nil {
					t.Fatal(err)
				}
				if way == "one update" {
					orders = int64(sold)
				}
				left := loaded(t, b.app, cup).GetInt("count")
				if sold != cups || orders != cups || left != 0 || sold+out+failed != buyers {
					t.Errorf("%d sold, %d orders, %d left, %d times nothing left, %d orders failed, errors %v", sold, orders, left, out, failed, other)
				}
			})
		}
	}
}

// TestNumber_Update: what one update with Add and AtLeast writes and answers.
func TestNumber_Update(t *testing.T) {
	s := newShop(t, 5)
	n := notes.Count
	for _, c := range []struct {
		name string
		set  []setter
		want float64
		err  error
	}{
		{"less", []setter{n.Add(-2), n.AtLeast(0)}, 3, nil},
		{"two times Add", []setter{n.Add(-2), n.AtLeast(0), n.Add(-1)}, 0, nil},
		{"too few for both", []setter{n.Add(3), n.Add(-4), n.AtLeast(0)}, 0, ErrTooSmall},
		{"nothing is left", []setter{n.Add(-1), n.AtLeast(0)}, 0, ErrTooSmall},
		{"no least value", []setter{n.Add(-1)}, -1, nil},
		{"more, and still too few", []setter{n.Add(3), n.AtLeast(3)}, -1, ErrTooSmall},
		{"the largest of two", []setter{n.Add(3), n.AtLeast(3), n.AtLeast(0)}, -1, ErrTooSmall},
		{"exactly enough", []setter{n.Add(4), n.AtLeast(3)}, 3, nil},
		{"only AtLeast", []setter{notes.Title.To("mug"), n.AtLeast(3)}, 3, nil},
		{"only AtLeast, too few", []setter{notes.Title.To("jug"), n.AtLeast(4)}, 3, ErrTooSmall},
		{"To with AtLeast", []setter{n.To(2), n.AtLeast(3)}, 3, ErrTooSmall},
		{"a large number", []setter{n.Add(1 << 50)}, 3 + 1<<50, nil},
	} {
		var got note
		err := s.do(t, func(ctx *livetemplate.Context) (err error) {
			got, err = notes.Update(ctx, s.cup.Id, c.set...)
			return err
		})
		if !errors.Is(err, c.err) || (err != nil) != (c.err != nil) {
			t.Errorf("%s: the error is %v, want %v", c.name, err, c.err)
		}
		if left := s.stock(t); left != c.want || err == nil && float64(got.Count) != c.want {
			t.Errorf("%s: %v in the database and %v in the answer, want %v", c.name, left, got.Count, c.want)
		}
	}
	if title := loaded(t, s.app, s.cup).GetString("title"); title != "mug" {
		t.Errorf("the title is %q, want mug", title)
	}
	frameWith(t, s.page.frames, fmt.Sprintf("rows[mug:%d]", 3+1<<50), "the last change")

	empty := s.note(t, "title", "new", "list", "other") // without a count
	err := s.do(t, func(ctx *livetemplate.Context) error {
		if _, err := notes.Update(ctx, empty.Id, n.Add(-1), n.AtLeast(0)); !errors.Is(err, ErrTooSmall) {
			t.Errorf("a number without a value: %v", err)
		}
		got, err := notes.Update(ctx, empty.Id, n.Add(2))
		if got.Count != 2 {
			t.Errorf("a number without a value is %d after Add(2)", got.Count)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
	s.change(t, "notes", func(col *core.Collection) { col.Fields.GetByName("count").(*core.NumberField).OnlyInt = false })
	part := Number[float64]{"count"}
	_ = s.do(t, func(ctx *livetemplate.Context) error { _, err := notes.Update(ctx, s.cup.Id, part.To(2.5)); return err })
	err = s.do(t, func(ctx *livetemplate.Context) error {
		_, err := notes.Update(ctx, s.cup.Id, part.Add(-0.25), part.AtLeast(2.25))
		return err
	})
	if left := s.stock(t); err != nil || left != 2.25 {
		t.Errorf("a part of a number: %v left, %v", left, err)
	}
	// strconv.ParseFloat reads these from a form.
	for _, by := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		err := s.do(t, func(ctx *livetemplate.Context) error {
			_, err := notes.Update(ctx, s.cup.Id, part.Add(by), part.AtLeast(0))
			return err
		})
		if left := s.stock(t); err == nil || left != 2.25 {
			t.Errorf("Add(%v): %v left, %v", by, left, err)
		}
	}
}

// TestNumber_Refused: an update that cannot be right gives an error and
// changes nothing.
func TestNumber_Refused(t *testing.T) {
	s := newShop(t, 5)
	n := notes.Count
	calls := map[string]func(ctx *livetemplate.Context) error{
		"both To and Add": func(ctx *livetemplate.Context) error {
			_, err := notes.Update(ctx, s.cup.Id, n.To(1), n.Add(1))
			return err
		},
		"no field with a number": func(ctx *livetemplate.Context) error {
			_, err := notes.Update(ctx, s.cup.Id, Number[int]{"title"}.Add(1))
			return err
		},
		"runs in app.RunInTransaction": func(ctx *livetemplate.Context) error {
			return s.app.RunInTransaction(func(core.App) error { _, err := notes.Update(ctx, s.cup.Id, n.Add(1)); return err })
		},
	}
	for want, call := range calls {
		if err := s.do(t, call); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	status := func(want int, id string) {
		t.Helper()
		err := s.do(t, func(ctx *livetemplate.Context) error {
			_, err := notes.Update(ctx, id, n.Add(-1), n.AtLeast(0))
			return err
		})
		if we := (*WriteError)(nil); !errors.As(err, &we) || we.Status != want {
			t.Errorf("the error is %v, want the status %d", err, want)
		}
	}
	status(404, "nosuchrecord123")
	rule := func(text string) {
		s.change(t, "notes", func(col *core.Collection) { col.UpdateRule = &text })
	}
	for _, text := range []string{"title = 'x'", "@request.body.count > 4"} { // of the new count, 4
		rule(text)
		status(404, s.cup.Id)
	}
	rule("")
	// The limits of the collection count for the new value.
	s.change(t, "notes", func(col *core.Collection) {
		low := 5.0
		col.Fields.GetByName("count").(*core.NumberField).Min = &low
	})
	err := s.do(t, func(ctx *livetemplate.Context) error { _, err := notes.Update(ctx, s.cup.Id, n.Add(-1)); return err })
	if err == nil || !strings.Contains(err.Error(), "count") {
		t.Errorf("a number below the limit of the collection: %v", err)
	}
	if left := s.stock(t); left != 5 {
		t.Errorf("%v left, want 5", left)
	}
}

// TestNumber_Hooks: AtLeast looks at the value that goes into the database,
// after the hooks of the app. A refused update runs no hook after the write.
func TestNumber_Hooks(t *testing.T) {
	s := newShop(t, 5)
	var ran []string
	s.app.OnRecordUpdate("notes").BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetInt("count") == 4 {
			e.Record.Set("count", -4) // the app takes more
		}
		return e.Next()
	})
	s.app.OnRecordAfterUpdateSuccess("notes").BindFunc(func(e *core.RecordEvent) error {
		ran = append(ran, fmt.Sprint(e.Record.GetInt("count")))
		return e.Next()
	})
	buy := func(ctx *livetemplate.Context) error {
		_, err := notes.Update(ctx, s.cup.Id, notes.Count.Add(-1), notes.Count.AtLeast(0))
		return err
	}
	if err := s.do(t, buy); !errors.Is(err, ErrTooSmall) {
		t.Errorf("a hook makes the number too small: %v", err)
	}
	// An action that goes on after the error keeps the rest of its transaction.
	err := s.do(t, func(ctx *livetemplate.Context) error {
		return s.app.RunInTransaction(func(tx core.App) error {
			if _, err := notes.Create(InTransaction(ctx, tx), note{Title: "wish", List: "shop"}); err != nil {
				return err
			}
			for range 2 {
				if _, err := notes.Update(InTransaction(ctx, tx), s.cup.Id, notes.Count.Add(-1), notes.Count.AtLeast(0)); !errors.Is(err, ErrTooSmall) {
					t.Errorf("in a transaction: %v", err)
				}
			}
			_, err := notes.Update(InTransaction(ctx, tx), s.cup.Id, notes.Count.Add(-3), notes.Count.AtLeast(0))
			return err
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	frameWith(t, s.page.frames, "rows[cup:2 wish:0]", "the end of the transaction")
	if !slices.Equal(ran, []string{"2"}) {
		t.Errorf("the hooks after a write ran for %v, want only 2", ran)
	}
	// A hook that saves a different record in place of the one of the update.
	id := s.app.OnRecordUpdateRequest("notes").BindFunc(func(e *core.RecordRequestEvent) error {
		e.Record = loaded(t, e.App, e.Record)
		e.Record.Set("count", -9)
		return e.Next()
	})
	if err := s.do(t, buy); err == nil || s.stock(t) != 2 {
		t.Errorf("a hook with a record of its own: %v, and %v left", err, s.stock(t))
	}
	s.app.OnRecordUpdateRequest("notes").Unbind(id)
}

// TestNumber_BesideAProgram: a second program changes the number for some time.
// The update waits for it and counts from its value.
func TestNumber_BesideAProgram(t *testing.T) {
	s := newShop(t, 5)
	other, err := dbx.Open("sqlite", s.app.DataDir()+"/data.db")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	held, end := make(chan struct{}), make(chan error, 1)
	go func() {
		end <- other.Transactional(func(tx *dbx.Tx) error {
			_, err := tx.NewQuery("UPDATE notes SET count = 1").Execute()
			close(held)
			time.Sleep(500 * time.Millisecond)
			return err
		})
	}()
	<-held
	for _, want := range []error{nil, ErrTooSmall} {
		err := s.do(t, func(ctx *livetemplate.Context) error {
			_, err := notes.Update(ctx, s.cup.Id, notes.Count.Add(-1), notes.Count.AtLeast(0))
			return err
		})
		if !errors.Is(err, want) || err != nil && want == nil {
			t.Errorf("the error is %v, want %v", err, want)
		}
	}
	if err := <-end; err != nil {
		t.Fatal(err)
	}
	if left := s.stock(t); left != 0 {
		t.Errorf("%v left, want 0", left)
	}
}
