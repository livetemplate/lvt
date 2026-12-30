package lvtpb

import (
	"context"
	"errors"
	"math"
	"slices"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// allRows is the window of a list without a limit. The read asks for one row
// more.
const allRows = math.MaxInt - 1

// mountSeat is the place of a page at a list that its Mount reads.
type mountSeat struct {
	list *liveList
	seat *listSeat
	used int // the Mount that read the list last
}

// find returns the first n rows of src as auth sees them, and whether there
// are more. The caller copies the rows.
//
// If core runs Mount again for what ctx reads, the page sits at the live list
// l of these rows, and Mount runs again when they change. Else find reads the
// database once and keeps nothing, and l is nil.
func (v *visit) find(ctx context.Context, src source, auth *core.Record, n int) (l *liveList, rows []Row, more bool, err error) {
	s := v.p.lvtpbPage().s
	if !v.follows(ctx) {
		rows, more, err = s.readWindow(src, auth, n)
		return nil, rows, more, err
	}
	l, first, err := v.seat(ctx, src, auth, n)
	if err != nil {
		return nil, nil, false, err
	}
	livetemplate.Reads(ctx, l.set) // before the read, so no change gets lost
	if s.live.timed(l.c) {
		l.c.resyncAll(nil)
	}
	err = l.refresh(s)
	if err != nil && (first || failureOf(err) != notAllowed) {
		return nil, nil, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l, l.rows, l.more, nil
}

// follows reports whether core runs Mount again for a change in what ctx
// reads: in Mount and in the work that Mount starts with Async, but not in
// the Mount of a page load, which ends with the answer.
//
// A ctx that an action wrapped, as with context.WithTimeout, looks like the
// one of that work.
func (v *visit) follows(ctx context.Context) bool {
	reader := readerOf(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if reader == nil || v.mount == nil || v.mount.IsInitialMount() {
		return false
	}
	_, method := ctx.(*livetemplate.Context)
	return !method || reader == readerOf(v.mount)
}

// readerOf returns what livetemplate.Reads finds in ctx, or nil if it does
// nothing there. All copies of the ctx of one method have the same value.
func readerOf(ctx context.Context) any {
	asked := &askedContext{Context: ctx}
	livetemplate.Reads(asked, "")
	return asked.found
}

// askedContext notes the value that somebody looks for, and gives none.
type askedContext struct {
	context.Context
	found any
}

func (c *askedContext) Value(key any) any {
	c.found = c.Context.Value(key)
	return nil
}

// loadAgain makes Mount run again, which reads the list name of the page.
func (v *visit) loadAgain(ctx context.Context, name string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, at := range v.seats {
		if at.list.c.src.name == name {
			livetemplate.Changed(ctx, at.list.set)
		}
	}
}

// seat returns the list that find reads. first reports whether the page sits
// at it for the first time. The list then reads its user and all its rows
// again, so a page that opens shows also a change that sent no signal.
func (v *visit) seat(ctx context.Context, src source, auth *core.Record, n int) (l *liveList, first bool, err error) {
	s := v.p.lvtpbPage().s
	key, err := listKey(src, auth, n)
	if err != nil {
		return nil, false, err
	}
	key = "mount " + key
	v.mu.Lock()
	defer v.mu.Unlock()
	if at := v.seats[key]; at != nil && !at.list.c.signedOut() {
		at.used = v.mounts
		return at.list, false, nil
	}
	if v.closed {
		return nil, false, errors.New("lvtpb: the page is closed")
	}
	l, opened, err := s.lists.find(ctx, key, func() (*liveList, uint64, error) {
		c := newLiveClient(src, auth, nil)
		c.window, c.mounted = n, true
		return s.openList(c, nil)
	})
	if err != nil {
		return nil, false, err
	}
	at := &mountSeat{list: l, seat: newListSeat(), used: v.mounts}
	l.mu.Lock()
	l.seats[at.seat] = struct{}{}
	l.mu.Unlock()
	s.lists.mu.Unlock()
	if opened == 0 {
		if signedOut, _ := s.reloadUser(l.c); signedOut {
			s.lists.retire([]*liveClient{l.c})
		}
		l.c.resyncAll(nil)
	}
	old := v.seats[key]
	if v.seats == nil {
		v.seats = map[string]*mountSeat{}
	}
	v.seats[key] = at
	if old != nil {
		s.lists.leave(key, old.list, old.seat)
	}
	return l, true, nil
}

// nextMount gives up the seats at lists that the Mount before did not read.
// If core still waits for one of these lists, its end runs Mount.
func (v *visit) nextMount(ctx *livetemplate.Context) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.mount, v.auth, v.known = ctx, nil, 0
	v.leave(func(at *mountSeat) bool { return at.used < v.mounts })
	v.mounts++
}

// user is the user of the page now, for the ctx of a method and of Async. In
// one Mount, it reads the user again only after a write of a record.
func (v *visit) user(ctx context.Context) (*core.Record, error) {
	s := v.p.lvtpbPage().s
	v.mu.Lock()
	defer v.mu.Unlock()
	writes := s.writes.Load()
	c, ok := ctx.(*livetemplate.Context)
	if !ok {
		c = v.mount
	}
	if ok && c == v.mount {
		if v.known != writes+1 {
			auth, err := s.pageUser(c)
			if err != nil {
				return nil, err
			}
			v.auth, v.known = auth, writes+1
		}
		return v.auth, nil
	}
	return s.pageUser(c)
}

func (v *visit) close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
	v.leave(func(*mountSeat) bool { return true })
}

// leave gives up the seats that old reports. The caller holds mu.
func (v *visit) leave(old func(*mountSeat) bool) {
	for key, at := range v.seats {
		if old(at) {
			delete(v.seats, key)
			v.p.lvtpbPage().s.lists.leave(key, at.list, at.seat)
		}
	}
}

// write is one write of a page. PocketBase's hooks get it with the request.
type write struct {
	ctx context.Context // of the page
	tx  core.App        // its transaction, or nil

	// saved is the record of a write in a transaction, as JSON. PocketBase
	// answers such a request only at the end of the transaction.
	saved []byte

	mu      sync.Mutex
	touched []*liveClient // the lists that wait because of it
}

type writeKey struct{}

// context returns the context for Changed. A nil write is one of no page.
func (w *write) context() context.Context {
	if w == nil || w.ctx == nil {
		return context.Background()
	}
	return w.ctx
}

func (w *write) touch(c *liveClient) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Contains(w.touched, c) {
		w.touched = append(w.touched, c)
	}
}

// refresh reads the change in the lists of the page that wrote it, so that
// core knows it before the action ends. The other lists read by themselves.
func (w *write) refresh(s *server) {
	v := visitOf(w.context())
	if v == nil {
		return
	}
	w.mu.Lock()
	touched := w.touched
	w.mu.Unlock()
	var own []*liveList
	v.mu.Lock()
	for _, at := range v.seats {
		if slices.Contains(touched, at.list.c) {
			own = append(own, at.list)
		}
	}
	v.mu.Unlock()
	for _, l := range own {
		_ = l.refresh(s) // the page's next Mount gets the error
	}
}
