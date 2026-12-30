package lvtpb

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// liveList is one live list as one user sees it. The user's open pages
// that show the list share it: a change is read once, and each page takes
// a copy of the rows. Every visitor who is not signed in is the same user,
// so a public page costs one read for each change, however many are open.
//
// The list has one liveClient. Its goroutine rechecks the rows on each
// wake-up and tells the pages only when the rows are different afterwards.
// It wakes the Stream of each page. For a list that Mount reads (visit.find),
// it calls Changed instead, and core runs Mount of those pages.
type liveList struct {
	c    *liveClient
	stop context.CancelFunc // ends the list; the last page to leave calls it
	set  string             // the set of Reads and Changed, or "" for a list whose pages have a Stream

	work   sync.Mutex // held during a read, and before mu
	found  []Row      // of the last read; recheck changes it in place
	read   bool       // a Mount can have its rows
	failed bool       // the last read did not work, and the pages know it
	typed  sync.Map   // the rows as the types of the store, see typedRows

	mu      sync.Mutex
	rows    []Row  // as of the last read; replaced, never changed in place
	more    bool   // show-more has rows to show
	version uint64 // of rows; no two lists ever share one
	seats   map[*listSeat]struct{}
}

// listSeat is one page's place at a liveList.
type listSeat struct {
	kick    chan wakeup // holds at most one wake-up; the rows wait in the list
	version uint64      // of the list's rows that the page has or was woken for, or 0; the list's mu guards it
	list    atomic.Pointer[liveList]
}

func newListSeat() *listSeat { return &listSeat{kick: make(chan wakeup, 1)} }

// rows returns the page's own copy of the list's rows, and whether
// show-more has rows to show. The copy is the page's to change. A page
// calls it when it is woken, and a seat is woken only once join gave it
// its list.
func (seat *listSeat) rows() ([]Row, bool) {
	l := seat.list.Load()
	l.mu.Lock()
	rows, more := l.rows, l.more
	l.mu.Unlock()
	return copyRows(rows), more
}

// wake sends a wake-up unless one is already waiting.
func (seat *listSeat) wake() {
	select {
	case seat.kick <- wakeup{}:
	default:
	}
}

// liveLists holds the open live lists by key.
//
// Lock order: mu, then a list's mu. Code that holds a list's mu does not
// take mu, and neither lock is held while a page is woken or a record is
// read. A list's work is held during its read, and mu is not taken then.
type liveLists struct {
	mu sync.Mutex
	m  map[string]*liveList
	// opening holds, for each key whose list a page is opening now, a
	// channel that closes when it is open. Opening a list reads the
	// database, so it runs without mu: the other pages of the key wait for
	// the channel, and the pages of other keys do not wait at all.
	opening map[string]chan struct{}
	// reading has a place for each list that reads after a change. There are
	// as many as PocketBase keeps connections to the database: a new
	// connection costs more than the read of a changed row.
	reading chan struct{}
	// versions numbers the rows of every list from one counter, so no
	// version is 0, which is a seat that has none of the list's rows.
	versions atomic.Uint64
}

// listKey names the rows that a list shows to a user: pages with the same
// key show the same rows. It holds everything a read depends on: the
// collection, the query with its bound values, the window, and the user.
//
// The user's sign-in is part of the key, as a digest of the token key and
// the collection's token secret. After a password change or a new token
// secret, a page that read the user before shares no list with a page of
// the user's next sign-in.
func listKey(src source, auth *core.Record, window int) string {
	user := ""
	if auth != nil {
		signIn := sha256.Sum256([]byte(auth.TokenKey() + "\n" + auth.Collection().AuthToken.Secret))
		user = userKey(auth) + "/" + hex.EncodeToString(signIn[:8])
	}
	// encoding/json writes a map's keys in sorted order, so the same bound
	// values give the same key. The values are text and numbers, which
	// Marshal does not refuse.
	key, _ := json.Marshal([]any{src.col.Id, src.filter, src.params, src.sort, src.expand, window, user})
	return string(key)
}

// join returns a Stream source that seats a page at the list key, opening
// the list with start's client and rows when the page is the first one
// there. The page comes with the rows it read in Mount and with whether
// show-more has rows to show. It is woken when the list's rows change, and
// waits at its seat without a goroutine of its own.
//
// A page whose rows are not the list's makes the list read again, and is
// woken after that read. The list is never taken at its word there: its
// rows are as old as its last read, and a rule or a record that the rule
// reads may have changed since without a change to any row. So each page
// that connects checks the list against a read under the rules of that
// moment, and a difference corrects every page of the list.
//
// The seat is given up when the page closes, and the last page to leave
// closes the list, also a retired one.
func (s *server) join(key string, seat *listSeat, rows []Row, more bool, start func() (*liveClient, []Row)) func(context.Context) (<-chan wakeup, error) {
	return func(ctx context.Context) (<-chan wakeup, error) {
		ls := &s.lists
		l, first, err := ls.find(ctx, key, func() (*liveList, uint64, error) { return s.openList(start()) })
		if err != nil {
			return nil, err
		}
		// find returns with ls.mu held.
		differs := false
		seat.list.Store(l)
		l.mu.Lock()
		if l.version == first {
			seat.version = first // the list still has the rows it started with: this page's
		} else if differs = more != l.more || !sameRows(rows, l.rows); !differs {
			seat.version = l.version
		}
		l.seats[seat] = struct{}{}
		l.mu.Unlock()
		ls.mu.Unlock()
		if differs {
			// The difference can come from the list's user, so the list
			// reads the user again as well as the rows.
			if s.reloadUser(l.c) {
				ls.retire([]*liveClient{l.c})
			}
			l.c.resyncAll(nil)
		}
		context.AfterFunc(ctx, func() { ls.leave(key, l, seat) })
		return seat.kick, nil
	}
}

// leave gives up a seat at the list l of key. The last page to leave closes
// the list.
func (ls *liveLists) leave(key string, l *liveList, seat *listSeat) {
	ls.mu.Lock()
	l.mu.Lock()
	delete(l.seats, seat)
	empty := len(l.seats) == 0
	l.mu.Unlock()
	if empty {
		if ls.m[key] == l {
			delete(ls.m, key)
		}
		l.stop()
	}
	ls.mu.Unlock()
	if empty && l.set != "" {
		// A post over HTTP runs Mount for the open page of its session, and
		// its lists close with it. That page must open its own again.
		livetemplate.Changed(context.Background(), l.set)
	}
}

// find returns the open list of key, or the list that open opens when
// there is none, with the version that list started with (else 0). It
// returns with mu held, so that the caller takes its seat before another
// page can close the list.
//
// open runs without mu. A page that finds the key's list being opened
// waits for it. A list whose user is signed out as it opens takes no other
// page: it is returned to the page that opened it and not kept, and the
// next page opens another.
func (ls *liveLists) find(ctx context.Context, key string, open func() (*liveList, uint64, error)) (*liveList, uint64, error) {
	for {
		ls.mu.Lock()
		if l := ls.m[key]; l != nil {
			return l, 0, nil
		}
		wait, busy := ls.opening[key]
		if busy {
			ls.mu.Unlock()
			select {
			case <-wait:
				continue
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		}
		if ls.opening == nil {
			ls.opening = map[string]chan struct{}{}
		}
		done := make(chan struct{})
		ls.opening[key] = done
		ls.mu.Unlock()

		l, first, err := open()

		ls.mu.Lock()
		delete(ls.opening, key)
		close(done)
		if err != nil {
			ls.mu.Unlock()
			return nil, 0, err
		}
		if !l.c.signedOut() {
			if ls.m == nil {
				ls.m = map[string]*liveList{}
			}
			ls.m[key] = l
		}
		return l, first, nil
	}
}

// retire takes the lists of cs out of the open lists: a page that connects
// opens a new list, and the pages of a retired list keep it until they
// close. A list is retired when its user is signed out. The same user can
// sign in again, and must not join a list that reads as a visitor.
func (ls *liveLists) retire(cs []*liveClient) {
	if len(cs) == 0 {
		return
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	for key, l := range ls.m {
		if slices.Contains(cs, l.c) {
			delete(ls.m, key)
		}
	}
}

// openList starts a list on c, with the rows that c holds, and returns it
// with the version of those rows. The list's own goroutine can give it
// another version at once, so the caller reads the list's version only
// under the list's mu.
func (s *server) openList(c *liveClient, rows []Row) (*liveList, uint64, error) {
	ctx, stop := context.WithCancel(context.Background())
	first := s.lists.versions.Add(1)
	l := &liveList{c: c, stop: stop, rows: copyRows(rows), more: c.hasMore(), version: first, seats: map[*listSeat]struct{}{}}
	l.found = slices.Clone(l.rows)
	if c.mounted {
		l.set, c.list = fmt.Sprint("lvtpb/", listSets.Add(1)), l
	}
	kicks, err := s.subscribe(c)(ctx)
	if err != nil {
		stop()
		return nil, 0, err
	}
	go l.run(ctx, s, kicks)
	return l, first, nil
}

// listSets numbers the lists of every app of the process, because core has
// one index of sets for all of them.
var listSets atomic.Uint64

// run rechecks the rows on each wake-up of the list's client, until the
// last page leaves.
func (l *liveList) run(ctx context.Context, s *server, kicks <-chan wakeup) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-kicks:
			s.lists.reading <- struct{}{}
			_ = l.refresh(s)
			<-s.lists.reading
		}
	}
}

// refresh reads the changes that the list has waiting, and tells the pages.
// After it, the list has each change that was waiting when it began, also
// if another goroutine reads them.
//
// core gets the page behind each change: an action then has its own change
// in its answer, and a Mount that at each run changes what it reads stops.
func (l *liveList) refresh(s *server) error {
	l.work.Lock()
	defer l.work.Unlock()
	why, waits := l.c.takeCauses()
	if !waits {
		return nil
	}
	l.found = s.recheck(l.c, l.found)
	changed := l.publish(l.found, &s.lists.versions)
	if l.set == "" {
		return nil
	}
	err := l.c.err
	news := l.read && (changed || err != nil && !l.failed)
	l.read, l.failed = true, err != nil
	if news {
		for _, w := range why {
			livetemplate.Changed(w.context(), l.set)
		}
	}
	return err
}

// publish makes rows the list's rows and wakes the pages that do not have
// them: every page when the rows are new, else only a page that joined
// with other rows. A page is woken once for a version, however long it
// takes to render it: a second wake-up would render the same rows again.
// It reports whether the rows are new.
func (l *liveList) publish(rows []Row, versions *atomic.Uint64) bool {
	more := l.c.hasMore()
	l.mu.Lock()
	changed := more != l.more || !sameRows(l.rows, rows)
	if changed {
		l.rows, l.more = slices.Clone(rows), more
		l.version = versions.Add(1)
	}
	var behind []*listSeat
	for seat := range l.seats {
		if seat.version != l.version {
			seat.version = l.version
			behind = append(behind, seat)
		}
	}
	l.mu.Unlock()
	for _, seat := range behind {
		seat.wake()
	}
	return changed
}

// sameRows reports whether a and b are the same rows in the same order. No
// rows are the same as no rows, whichever read they came from.
func sameRows(a, b []Row) bool {
	return len(a) == len(b) && (len(a) == 0 || reflect.DeepEqual(a, b))
}

// copyRows returns rows with every map and slice in them copied. A row is
// plain JSON data (toRow), so that is the whole of it.
func copyRows(rows []Row) []Row {
	if rows == nil {
		return nil
	}
	out := make([]Row, len(rows))
	for i, row := range rows {
		out[i], _ = copyJSON(row).(Row)
	}
	return out
}

func copyJSON(v any) any {
	switch v := v.(type) {
	case map[string]any:
		if v == nil {
			return v
		}
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = copyJSON(x)
		}
		return out
	case []any:
		if v == nil {
			return v
		}
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = copyJSON(x)
		}
		return out
	}
	return v
}
