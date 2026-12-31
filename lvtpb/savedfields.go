package lvtpb

import (
	"context"
	"math"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

// bindUpdates finds what each update changes that can concern a list. The
// record of an update does not know: its Original is as it was when somebody
// loaded it, and this can be before a different update.
//
// So lvtpb reads the row before and after the write, in the transaction of the
// write. SQLite lets one transaction write at a time, and this one takes that
// right before it reads. Nothing can come between.
func (s *server) bindUpdates() {
	s.app.OnModelUpdateExecute().Bind(&hook.Handler[*core.ModelEvent]{
		Priority: math.MaxInt, // the last one before the write
		Func: func(e *core.ModelEvent) error {
			rec := recordOf(e.Model)
			if w, ok := e.Extra[writeNote].(*write); ok && rec != nil {
				if err := w.enough(rec); err != nil {
					return err
				}
			}
			if rec == nil || !s.live.reading(rec.Collection().Id) {
				return e.Next()
			}
			app := e.App
			defer func() { e.App = app }()
			wrote := false
			var failed error
			err := app.RunInTransaction(func(tx core.App) error {
				if tx != app { // a new one, which can only read until it writes
					if err := takeWrite(e.Context, tx, rec.TableName()); err != nil {
						return err
					}
				}
				before, err := rowNow(tx, rec)
				e.App, wrote = tx, true
				if failed = e.Next(); failed != nil || err != nil {
					return nil // as without the transaction: a hook can fail after the write
				}
				if after, err := rowNow(tx, rec); err == nil {
					attach(e, savedNote, different(before, after))
				}
				return nil
			})
			if !wrote { // a different program writes for long, and PocketBase tries again
				return e.Next()
			}
			if failed != nil {
				return failed
			}
			return err
		},
	})
}

// takeWrite gives tx the right to write, which only one transaction has. So
// what tx reads from then on stays as it is until its end.
func takeWrite(ctx context.Context, tx core.App, table string) error {
	_, err := tx.ConcurrentDB().NewQuery("UPDATE {{" + table + "}} SET [[id]] = [[id]] WHERE 0").WithContext(ctx).Execute()
	return err
}

// rowNow returns the row of rec as text.
func rowNow(tx core.App, rec *core.Record) (dbx.NullStringMap, error) {
	row := dbx.NullStringMap{}
	return row, tx.ConcurrentDB().Select("*").From(rec.TableName()).Where(dbx.HashExp{"id": rec.LastSavedPK()}).One(row)
}

// different returns the fields with a different value in a and b.
func different(a, b dbx.NullStringMap) map[string]bool {
	names := map[string]bool{}
	for name, value := range b {
		if a[name] != value {
			names[name] = true
		}
	}
	return names
}
