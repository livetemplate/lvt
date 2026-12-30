package lvtpb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"

	"github.com/livetemplate/livetemplate"
)

// PageOf is a Page whose state has fields of the app too. The state embeds
// lvtpb.State, and the page's actions take and return the state of the app:
//
//	type TasksState struct {
//		lvtpb.State
//		Open string // the id of the open row
//	}
//
//	type TasksController struct{ lvtpb.PageOf[TasksState] }
//
//	func (c *TasksController) Show(s TasksState, ctx *livetemplate.Context) (TasksState, error) {
//		s.Open = ctx.GetString("id")
//		return s, nil
//	}
//
// The State in it is filled before each Mount, so a Mount of the app needs
// no call to the Mount of lvtpb. A Mount that writes a record and then
// shows it calls c.PageOf.Mount after the write.
type PageOf[S any] struct{ pageBase }

// pager is a controller that embeds a Page or a PageOf.
type pager interface {
	lvtpbPage() *pageBase
	// ownState reports whether the state has fields of the app.
	ownState() bool
	newState() livetemplate.State
	checkState(ctrl any) error
	// listen starts the stream that keeps the rows of the list name in the
	// state of the page.
	listen(ctx *livetemplate.Context, name string, source func(context.Context) (<-chan wakeup, error), seat *listSeat)
}

// stater is a pointer to a state with an lvtpb.State.
type stater interface{ lvtpbState() *State }

func (st *State) lvtpbState() *State { return st }

// partOf returns the lvtpb.State in the state of a page.
func partOf[S any](st *S) *State { return any(st).(stater).lvtpbState() }

func (p *PageOf[S]) newState() livetemplate.State { return livetemplate.AsState(new(S)) }

func (p *PageOf[S]) ownState() bool {
	_, plain := any(new(S)).(*State)
	return !plain
}

func (p *PageOf[S]) listen(ctx *livetemplate.Context, name string, source func(context.Context) (<-chan wakeup, error), seat *listSeat) {
	livetemplate.Stream(ctx, "live:"+name, source, func(st S, _ wakeup) (S, error) {
		part := partOf(&st)
		part.initMaps()
		part.Live[name], part.More[name] = seat.rows()
		return st, nil
	})
}

// Mount fills the State of the page. A page with a state of its own had
// that done before its Mount, so this reads again only after a write.
func (p *PageOf[S]) Mount(st S, ctx *livetemplate.Context) (S, error) {
	if v := visitOf(ctx); v != nil && p.ownState() && v.writes.Load() == p.s.writes.Load() {
		return st, nil
	}
	return st, p.load(partOf(&st), ctx)
}

// BeforeMount fills the State of a page with a state of its own. Core calls
// it before each Mount.
func (st *State) BeforeMount(ctx *livetemplate.Context) error {
	if probe, ok := ctx.Value(probeKey{}).(*bool); ok {
		*probe = true
		return errProbe
	}
	v := visitOf(ctx)
	if v == nil || !v.p.ownState() {
		return nil // Page.Mount does it
	}
	v.writes.Store(v.p.lvtpbPage().s.writes.Load())
	return v.p.lvtpbPage().load(st, ctx)
}

// visit is one request for a page. For a WebSocket, that is as long as the
// page stays open.
type visit struct {
	p      pager
	r      *http.Request
	writes atomic.Int64 // server.writes when BeforeMount read
}

type visitKey struct{}

// visitOf returns the visit that ctx belongs to, or nil outside a page.
// The contexts of Mount, the actions, Async and Stream all have it.
func visitOf(ctx context.Context) *visit {
	v, _ := ctx.Value(visitKey{}).(*visit)
	return v
}

type probeKey struct{}

var errProbe = errors.New("lvtpb: BeforeMount at the start of the app")

// checkState refuses a state that core or lvtpb would skip without a word:
// one without lvtpb.State, one that hides lvtpb's BeforeMount, and a
// method of the controller for the state of another page.
func (p *PageOf[S]) checkState(ctrl any) error {
	state := reflect.TypeFor[S]()
	if part, ok := any(new(S)).(stater); !ok || part.lvtpbState() == nil {
		return fmt.Errorf("the state %s must be a struct that embeds one lvtpb.State", state)
	}
	if !probed(new(S)) {
		return fmt.Errorf("the state %s hides BeforeMount of lvtpb.State: its own BeforeMount must call s.State.BeforeMount(ctx) first", state)
	}
	for m := range reflect.TypeOf(ctrl).Methods() {
		t := m.Type
		if t.NumIn() != 3 || t.NumOut() != 2 || t.In(1) != t.Out(0) || t.In(1) == state || t.In(2) != reflect.TypeFor[*livetemplate.Context]() {
			continue
		}
		if reflect.PointerTo(t.In(1)).Implements(reflect.TypeFor[stater]()) {
			return fmt.Errorf("the method %s takes the state %s, but the page has the state %s: embed lvtpb.PageOf[%s] in the controller", m.Name, t.In(1), state, t.In(1))
		}
	}
	return nil
}

// probed reports whether a call of BeforeMount on st reaches lvtpb's.
func probed(st any) (reached bool) {
	before, ok := st.(interface {
		BeforeMount(*livetemplate.Context) error
	})
	if !ok {
		return false // two embedded types have one
	}
	defer func() { _ = recover() }() // the app's own code has no page here
	_ = before.BeforeMount(livetemplate.NewContext(context.WithValue(context.Background(), probeKey{}, &reached), "", nil))
	return reached
}
