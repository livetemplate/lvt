package lvtpb

import (
	"context"
	"errors"
	"math"
	"runtime"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
)

type txKey struct{}

// InTransaction returns the ctx for calls of the store in app.RunInTransaction.
// They see what the transaction wrote, and their writes end with it:
//
//	err := app.RunInTransaction(func(tx core.App) error {
//		ctx := lvtpb.InTransaction(ctx, tx)
//		if _, err := store.Products.Update(ctx, id, store.Products.Stock.Add(-1), store.Products.Stock.AtLeast(0)); err != nil {
//			return err
//		}
//		_, err := store.Orders.Create(ctx, order) // an error gives the product back
//		return err
//	})
//
// The pages get the changes after the transaction. A write of the store in a
// transaction needs this ctx, and gives an error with another one.
func InTransaction(ctx context.Context, tx core.App) context.Context {
	return context.WithValue(ctx, txKey{}, tx)
}

// InTransaction returns r for calls in app.RunInTransaction, see the function
// InTransaction. A write of r in a transaction needs it.
func (r Records) InTransaction(tx core.App) Records {
	if tx == nil || tx.TxInfo() == nil {
		return r
	}
	r.tx = tx
	if r.err != nil || r.auth == nil {
		return r
	}
	auth, err := tx.FindRecordById(r.auth.Collection().Id, r.auth.Id)
	if err != nil && failureOf(err) == broken {
		r.err = r.s.readError(r.auth.Collection().Name, err)
	}
	r.auth = auth
	return r
}

var errInTransaction = errors.New("lvtpb: this call runs in app.RunInTransaction and would wait for the end of it without end: call lvtpb.InTransaction(ctx, tx) first, or Records.InTransaction(tx)")

// inTransaction reports whether the caller runs in app.RunInTransaction. A
// write of the app then waits for the only connection that writes, which the
// transaction holds. PocketBase says nowhere that a transaction runs, so the
// stack tells it. A goroutine that the transaction starts does not show there.
func inTransaction() bool {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(2, pcs)
	for n == len(pcs) {
		pcs = make([]uintptr, 2*len(pcs))
		n = runtime.Callers(2, pcs)
	}
	open := false
	for frames := runtime.CallersFrames(pcs[:n]); ; {
		frame, more := frames.Next()
		switch {
		case strings.HasSuffix(frame.Function, "/dbx.(*DB).Transactional"):
			open = true
		case strings.HasSuffix(frame.Function, "/core.(*BaseApp).AuxRunInTransaction"):
			open = false // of the database for the logs
		case open && strings.HasSuffix(frame.Function, "/core.(*BaseApp).RunInTransaction"):
			return true
		}
		if !more {
			return false
		}
	}
}

// useTransaction makes PocketBase's routes run a write of a page in its
// transaction, as they do for a batch request.
func useTransaction() *hook.Handler[*core.RequestEvent] {
	return &hook.Handler[*core.RequestEvent]{
		Priority: math.MinInt, // before PocketBase reads the user
		Func: func(e *core.RequestEvent) error {
			if w, ok := e.Request.Context().Value(writeKey{}).(*write); ok && w.tx != nil {
				e.App = w.tx
			}
			return e.Next()
		},
	}
}
