package lvtpb

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// TestPageWriteInTransaction: a write of a page inside app.RunInTransaction
// gives an error at once. A usual write works during it and after it.
func TestPageWriteInTransaction(t *testing.T) {
	a, p := writeApp(t)
	p.s.cfg.GuestCollection = "guests"
	if err := a.Save(core.NewAuthCollection("guests")); err != nil {
		t.Fatal(err)
	}
	visitor := act(nil, "", nil).WithHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
	recs := p.As(act(a.alice, "", nil))
	data := map[string]any{"title": "one", "owner": a.alice.Id}
	row, err := recs.Create(a.tasks.Name, data)
	if err != nil {
		t.Fatal(err)
	}
	id := row["id"].(string)
	for name, write := range map[string]func() error{
		"Create":      func() error { _, err := recs.Create(a.tasks.Name, data); return err },
		"Update":      func() error { _, err := recs.Update(a.tasks.Name, id, data); return err },
		"Delete":      func() error { return recs.Delete(a.tasks.Name, id) },
		"SignInGuest": func() error { _, err := p.SignInGuest(visitor); return err },
	} {
		done := make(chan error, 1)
		go func() {
			done <- a.RunInTransaction(func(core.App) error { return write() })
		}()
		select {
		case err := <-done:
			if got := new(WriteError); !errors.As(err, &got) {
				t.Errorf("%s in a transaction gives %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s in a transaction has no end", name)
		}
	}
	if err := a.RunInTransaction(func(core.App) error { return p.s.checkTransaction() }); err == nil {
		t.Error("a transaction is not seen")
	}

	// A write that only happens at the same time waits for the transaction.
	started, written := make(chan bool), make(chan error, 1)
	go func() {
		<-started
		_, err := recs.Create(a.tasks.Name, data)
		written <- err
	}()
	err = a.RunInTransaction(func(core.App) error {
		started <- true
		time.Sleep(100 * time.Millisecond)
		return nil
	})
	if err := errors.Join(err, <-written); err != nil {
		t.Errorf("a write beside a transaction: %v", err)
	}
	if err := recs.Delete(a.tasks.Name, id); err != nil {
		t.Errorf("a write after the transactions: %v", err)
	}
}

// TestInTransaction: only the transaction of the data holds the connection
// that a write needs. Its end has none any more.
func TestInTransaction(t *testing.T) {
	a, _ := writeApp(t)
	got := map[string]bool{"outside": inTransaction()}
	a.OnRecordAfterCreateSuccess(a.tasks.Name).BindFunc(func(e *core.RecordEvent) error {
		got["after the end"] = inTransaction()
		return e.Next()
	})
	err := a.RunInTransaction(func(tx core.App) error {
		got["inside"] = inTransaction()
		return tx.RunInTransaction(func(tx core.App) error {
			got["nested"] = inTransaction()
			rec := core.NewRecord(a.tasks)
			rec.Set("title", "x")
			return tx.Save(rec)
		})
	})
	err = errors.Join(err, a.AuxRunInTransaction(func(core.App) error {
		got["of the logs"] = inTransaction()
		return a.RunInTransaction(func(core.App) error {
			got["inside the one of the logs"] = inTransaction()
			return nil
		})
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"outside": false, "inside": true, "nested": true, "after the end": false, "of the logs": false, "inside the one of the logs": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("inTransaction is %v, want %v", got, want)
	}
}
