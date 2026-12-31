package lvtpb

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
	"github.com/gorilla/websocket"
)

// seatedPage runs one page at a shared list the way Page.show does: it has
// its rows from Mount, takes a seat at the list, and takes the list's rows
// on each wake-up.
type seatedPage struct {
	mu    sync.Mutex
	rows  []Row
	wakes atomic.Int32
	leave context.CancelFunc // closes the page
}

// openSeat opens a page for auth on src that reads its own rows first.
func openSeat(t *testing.T, s *server, src source, auth *core.Record) *seatedPage {
	t.Helper()
	rows, err := s.read(src, auth)
	if err != nil {
		t.Fatal(err)
	}
	return seatRows(t, s, src, auth, rows)
}

// seatRows seats a page with the rows that its Mount read.
func seatRows(t *testing.T, s *server, src source, auth *core.Record, rows []Row) *seatedPage {
	t.Helper()
	p := &seatedPage{rows: rows}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	p.leave = cancel
	seat := newListSeat()
	key := listKey(src, auth, s.cfg.MaxRows)
	kicks, err := s.join(key, seat, rows, false, func() (*liveClient, []Row) { return newLiveClient(src, auth, rows), rows })(ctx)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-kicks:
				rows, _ := seat.rows()
				p.mu.Lock()
				p.rows = rows
				p.mu.Unlock()
				p.wakes.Add(1)
			}
		}
	}()
	settleLists(t, s)
	return p
}

// settleLists waits until no open list has a read waiting or running, so a
// test's next change is not swallowed by a read that was already due.
func settleLists(t *testing.T, s *server) {
	t.Helper()
	idle := func() bool {
		s.lists.mu.Lock()
		defer s.lists.mu.Unlock()
		for _, l := range s.lists.m {
			l.c.mu.Lock()
			busy := l.c.all || l.c.reading || len(l.c.pending) > 0 || len(l.c.inflight) > 0
			l.c.mu.Unlock()
			if busy {
				return false
			}
		}
		return true
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if idle() {
			time.Sleep(20 * time.Millisecond) // the last read's rows reach the pages
			if idle() {
				return
			}
		}
	}
	t.Fatal("the open lists did not finish their reads")
}

func (p *seatedPage) titles() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return fmt.Sprint(titlesOf(p.rows))
}

func (p *seatedPage) waitTitles(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if p.titles() == want {
			return
		}
	}
	t.Errorf("page = %s, want %s", p.titles(), want)
}

// listsApp is a test app with the hooks and the broker bound, as Register
// binds them.
func listsApp(t *testing.T, listRule string) (*auditApp, *server) {
	t.Helper()
	a := newAuditApp(t, listRule)
	// Registered after the app's clean-up, so it runs before it and after
	// the pages have closed.
	t.Cleanup(func() { listsEnd(t) })
	s, err := newServer(a, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	a.bindBroker(t)
	s.bindHooks()
	return a, s
}

// listsEnd waits until no list is running. A page that closes stops its
// list from a goroutine of its own, and the list may be reading then. That
// read must not outlive the app's database, which the test closes next.
func listsEnd(t testing.TB) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		stacks := make([]byte, 1<<20)
		if !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("lvtpb.(*liveList).run(")) {
			return
		}
	}
	t.Error("a list is still running after its pages closed")
}

// countReads counts the app's read queries from here on.
func countReads(t *testing.T, app core.App) *atomic.Int64 {
	t.Helper()
	db, ok := app.ConcurrentDB().(*dbx.DB)
	if !ok {
		t.Fatal("the test app's database does not log queries")
	}
	var n atomic.Int64
	db.QueryLogFunc = func(context.Context, time.Duration, string, *sql.Rows, error) { n.Add(1) }
	t.Cleanup(func() { db.QueryLogFunc = nil })
	return &n
}

// openLists counts the server's open lists and the clients registered for
// the hooks.
func openLists(s *server) (lists, clients int) {
	s.live.mu.RLock()
	for _, set := range s.live.shows {
		clients += len(set)
	}
	s.live.mu.RUnlock()
	s.lists.mu.Lock()
	defer s.lists.mu.Unlock()
	return len(s.lists.m), clients
}

// brokerLists counts the lists that are clients of PocketBase's broker.
func brokerLists(a *auditApp) (n int) {
	for _, c := range a.SubscriptionsBroker().Clients() {
		if _, ok := c.(*liveClient); ok {
			n++
		}
	}
	return n
}

// wantLists waits until the server has n open lists and as many registered
// clients; a closed list is unregistered a moment later.
func wantLists(t *testing.T, s *server, n int, when string) {
	t.Helper()
	var lists, clients int
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if lists, clients = openLists(s); lists == n && clients == n {
			return
		}
	}
	t.Fatalf("%s: %d open lists and %d registered clients, want %d of each", when, lists, clients, n)
}

// byTenant is a sorted list of the tasks of one tenant, as a page with the
// tenant in its path shows it.
func byTenant(a *auditApp, tenant string) source {
	return bind(source{name: "tasks", col: a.tasks, filter: "tenant = {:tenant}", sort: "title"}, map[string]string{"tenant": tenant})
}

// TestLiveList_RoutedByFilterValue: with many pages open on one collection,
// each for another value of its path parameter, a change wakes and reads
// only the list it can be a row of. A row whose value changes leaves one
// list and joins the other, and a deleted row leaves its list.
func TestLiveList_RoutedByFilterValue(t *testing.T) {
	a, s := listsApp(t, "")
	moving := a.addTask(t, a.alice, "a-1", "a")
	pa := openSeat(t, s, byTenant(a, "a"), nil)
	reads := countReads(t, a)

	// What one new row of tenant a costs while only a's page is open.
	a.addTask(t, a.alice, "a-2", "a")
	pa.waitTitles(t, "[a-1 a-2]")
	settleLists(t, s)
	alone := reads.Swap(0)

	pb := openSeat(t, s, byTenant(a, "b"), nil)
	pc := openSeat(t, s, byTenant(a, "c"), nil)
	reads.Store(0)
	a.addTask(t, a.alice, "a-3", "a")
	pa.waitTitles(t, "[a-1 a-2 a-3]")
	settleLists(t, s)
	if got := reads.Load(); got != alone {
		t.Errorf("a new row of tenant a made %d reads with the pages of b and c open, %d without", got, alone)
	}
	if pb.wakes.Load()+pc.wakes.Load() != 0 {
		t.Errorf("a new row of tenant a woke the pages of b (%d) and c (%d)", pb.wakes.Load(), pc.wakes.Load())
	}

	save(t, a, moving, "tenant", "b")
	pa.waitTitles(t, "[a-2 a-3]")
	pb.waitTitles(t, "[a-1]")

	if err := a.Delete(moving); err != nil {
		t.Fatal(err)
	}
	pb.waitTitles(t, "[]")
	settleLists(t, s)
	if pc.wakes.Load() != 0 {
		t.Errorf("the page of tenant c was woken %d times for rows of a and b", pc.wakes.Load())
	}
}

// TestLiveList_PagesShareOneRead: a user's pages on the same list share one
// list, so a change costs the same reads for two pages as for one, and the
// list closes when its last page does.
func TestLiveList_PagesShareOneRead(t *testing.T) {
	a, s := listsApp(t, "owner = @request.auth.id")
	task := a.addTask(t, a.alice, "t0", "")
	src := source{name: a.tasks.Name, col: a.tasks}
	p1 := openSeat(t, s, src, a.alice)
	p2 := openSeat(t, s, src, a.alice)
	wantLists(t, s, 1, "two pages of one user")
	reads := countReads(t, a)

	save(t, a, task, "title", "t1")
	p1.waitTitles(t, "[t1]")
	p2.waitTitles(t, "[t1]")
	settleLists(t, s)
	both := reads.Swap(0)

	p2.leave()
	save(t, a, task, "title", "t2")
	p1.waitTitles(t, "[t2]")
	settleLists(t, s)
	if one := reads.Load(); both != one {
		t.Errorf("a change made %d reads for two pages and %d for one", both, one)
	}
	wantLists(t, s, 1, "while one page still shows the list")

	p1.leave()
	wantLists(t, s, 0, "after the last page closed")
}

// TestLiveList_UsersDoNotShare: each signed-in user has their own list, read
// under the rule as that user, and all guests share one. A rule changed in
// the dashboard applies to an open list from its next read.
func TestLiveList_UsersDoNotShare(t *testing.T) {
	a, s := listsApp(t, "owner = @request.auth.id")
	first := a.addTask(t, a.alice, "alice-1", "")
	a.addTask(t, a.bob, "bob-1", "")
	src := source{name: a.tasks.Name, col: a.tasks}
	alice := openSeat(t, s, src, a.alice)
	bob := openSeat(t, s, src, a.bob)
	guest1 := openSeat(t, s, src, nil)
	guest2 := openSeat(t, s, src, nil)
	wantLists(t, s, 3, "alice, bob and two guests")
	if listKey(src, a.alice, 10) == listKey(src, a.bob, 10) || listKey(src, a.alice, 10) == listKey(src, nil, 10) {
		t.Error("two users have the same list key")
	}

	a.addTask(t, a.alice, "alice-2", "")
	alice.waitTitles(t, "[alice-1 alice-2]")
	settleLists(t, s)
	for name, p := range map[string]*seatedPage{"bob": bob, "guest1": guest1, "guest2": guest2} {
		want := "[]"
		if name == "bob" {
			want = "[bob-1]"
		}
		if got := p.titles(); got != want {
			t.Errorf("%s's page = %s after alice's new row, want %s", name, got, want)
		}
	}

	tasks, err := a.FindCollectionByNameOrId(a.tasks.Name)
	if err != nil {
		t.Fatal(err)
	}
	tasks.ListRule = types.Pointer("owner = @request.auth.id && title != 'alice-1'")
	if err := a.Save(tasks); err != nil {
		t.Fatal(err)
	}
	if first, err = a.FindRecordById(tasks, first.Id); err != nil {
		t.Fatal(err)
	}
	save(t, a, first, "tenant", "x")
	alice.waitTitles(t, "[alice-2]")
}

// TestLiveList_RoutedStaysOutOfBroker: a list whose filter takes a path
// value is no client of PocketBase's broker, which would look at it on
// every write to any collection. A list without such a value is one. Both
// are registered for lvtpb's hooks, and neither stays so after its page
// closes.
func TestLiveList_RoutedStaysOutOfBroker(t *testing.T) {
	a, s := listsApp(t, "")
	routed := openSeat(t, s, byTenant(a, "a"), nil)
	plain := openSeat(t, s, source{name: a.tasks.Name, col: a.tasks}, nil)
	wantLists(t, s, 2, "a routed and a plain list")
	if n := brokerLists(a); n != 1 {
		t.Errorf("%d lists are clients of the broker, want only the plain one", n)
	}

	a.addTask(t, a.alice, "a-1", "a")
	routed.waitTitles(t, "[a-1]")
	plain.waitTitles(t, "[a-1]")

	routed.leave()
	plain.leave()
	wantLists(t, s, 0, "both pages closed")
	for deadline := time.Now().Add(2 * time.Second); brokerLists(a) != 0 && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
	}
	if n := brokerLists(a); n != 0 {
		t.Errorf("%d lists are still clients of the broker after their pages closed", n)
	}
	s.live.mu.RLock()
	defer s.live.mu.RUnlock()
	if n := len(s.live.shows) + len(s.live.expands) + len(s.live.reads) + len(s.live.users); n != 0 {
		t.Errorf("%d sets of clients are left after every page closed", n)
	}
}

// TestLiveList_ListFollowsItsUser: a list reads as its user's record is
// now. A change to the record reads the list again at once, and a user
// whose tokens stopped being valid reads as a visitor who is not signed in.
func TestLiveList_ListFollowsItsUser(t *testing.T) {
	a, s := listsApp(t, "@request.auth.verified = true")
	a.addTask(t, a.bob, "task", "a")
	for name, src := range userSources(a) {
		user, err := a.FindRecordById("users", a.alice.Id)
		if err != nil {
			t.Fatal(err)
		}
		save(t, a, user, "verified", false)
		if user, err = a.FindRecordById("users", a.alice.Id); err != nil {
			t.Fatal(err)
		}
		p := openSeat(t, s, src, user)
		if got := p.titles(); got != "[]" {
			t.Fatalf("%s: an unverified user's page = %s, want no rows", name, got)
		}

		alice, err := a.FindRecordById("users", a.alice.Id)
		if err != nil {
			t.Fatal(err)
		}
		save(t, a, alice, "verified", true)
		p.waitTitles(t, "[task]")

		alice.RefreshTokenKey()
		if err := a.Save(alice); err != nil {
			t.Fatal(err)
		}
		p.waitTitles(t, "[]")
		p.leave()
		wantLists(t, s, 0, name+": the page closed")
	}
}

// userSources are a routed list and one that PocketBase's broker serves.
func userSources(a *auditApp) map[string]source {
	return map[string]source{
		"routed": byTenant(a, "a"),
		"plain":  {name: a.tasks.Name, col: a.tasks, sort: "title"},
	}
}

func loadAlice(t *testing.T, a *auditApp) *core.Record {
	t.Helper()
	rec, err := a.FindRecordById("users", a.alice.Id)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// TestLiveList_UserIsReadWhenTheListOpens: a page signs in some time before
// its list opens, and a change to the user in between reaches no hook of
// the list. The list reads the user itself when it opens. A list whose user
// is signed out by then takes no other page: the user's next sign-in gets
// a list of its own.
func TestLiveList_UserIsReadWhenTheListOpens(t *testing.T) {
	a, s := listsApp(t, "@request.auth.verified = true")
	a.addTask(t, a.bob, "task", "a")
	for name, src := range userSources(a) {
		save(t, a, loadAlice(t, a), "verified", true)
		signedIn := loadAlice(t, a)
		save(t, a, loadAlice(t, a), "verified", false)
		p := openSeat(t, s, src, signedIn)
		p.waitTitles(t, "[]")
		p.leave()
		wantLists(t, s, 0, name+": the page of the changed user closed")

		save(t, a, loadAlice(t, a), "verified", true)
		signedIn = loadAlice(t, a)
		reset := loadAlice(t, a)
		reset.RefreshTokenKey()
		if err := a.Save(reset); err != nil {
			t.Fatal(err)
		}
		p = openSeat(t, s, src, signedIn)
		p.waitTitles(t, "[]")
		again := openSeat(t, s, src, loadAlice(t, a))
		again.waitTitles(t, "[task]")
		if got := p.titles(); got != "[]" {
			t.Errorf("%s: the page of the old sign-in shows %s after the user signed in again", name, got)
		}
		p.leave()
		again.leave()
		wantLists(t, s, 0, name+": both sign-ins closed")
	}
}

// TestListKey_HoldsTheSignIn: a list's key names the sign-in that its user
// was read under, so pages share a list only under one token key and one
// token secret. The key holds neither of them in the clear.
func TestListKey_HoldsTheSignIn(t *testing.T) {
	a, s := listsApp(t, "")
	src := byTenant(a, "a")
	key := func(rec *core.Record) string { return listKey(src, rec, s.cfg.MaxRows) }
	before := loadAlice(t, a)
	if key(before) != key(loadAlice(t, a)) {
		t.Error("two reads of one user under one sign-in have different keys")
	}
	if strings.Contains(key(before), before.TokenKey()) || strings.Contains(key(before), before.Collection().AuthToken.Secret) {
		t.Error("the key holds the token key or the token secret in the clear")
	}
	reset := loadAlice(t, a)
	reset.RefreshTokenKey()
	if err := a.Save(reset); err != nil {
		t.Fatal(err)
	}
	if key(before) == key(loadAlice(t, a)) {
		t.Error("the key is the same after the user's token key changed")
	}
	before = loadAlice(t, a)
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.AuthToken.Secret = security.RandomString(50)
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	if key(before) == key(loadAlice(t, a)) {
		t.Error("the key is the same after the collection's token secret changed")
	}
	if key(nil) == key(before) {
		t.Error("a visitor's key is a user's key")
	}

	// Two auth collections can hold a record with the same id, the same
	// token key and the same token secret. Their users share no list.
	members := core.NewAuthCollection("members")
	members.AuthToken.Secret = users.AuthToken.Secret
	if err := a.Save(members); err != nil {
		t.Fatal(err)
	}
	user, member := core.NewRecord(users), core.NewRecord(members)
	for _, rec := range []*core.Record{user, member} {
		rec.Id = "sameid000000000"
		rec.Set("tokenKey", "the same token key")
	}
	if key(user) == key(member) {
		t.Error("users of two auth collections with the same record id share a key")
	}
}

// TestLiveLists_PagesWaitForAListThatOpensSignedOut: pages that ask for a
// list while another page opens it wait, and open no list of their own. A
// list whose user is signed out as it opens goes to the page that opened
// it and to no other: the pages that waited share one list that the next
// of them opens. A page that gives up while it waits holds no lock.
func TestLiveLists_PagesWaitForAListThatOpensSignedOut(t *testing.T) {
	var ls liveLists
	const key = "key"
	signedOut := &liveList{c: &liveClient{auth: core.NewRecord(core.NewAuthCollection("users"))}}
	kept := &liveList{c: &liveClient{}}
	release := make(chan struct{})
	var opens atomic.Int32
	open := func() (*liveList, uint64, error) {
		if opens.Add(1) == 1 {
			<-release
			return signedOut, 1, nil
		}
		return kept, 2, nil
	}

	const pages = 6
	type seat struct {
		l     *liveList
		first uint64
	}
	seats := make(chan seat, pages)
	for range pages {
		go func() {
			l, first, err := ls.find(context.Background(), key, open)
			if err != nil {
				t.Errorf("find: %v", err)
				seats <- seat{}
				return
			}
			ls.mu.Unlock()
			seats <- seat{l, first}
		}()
	}
	for deadline := time.Now().Add(2 * time.Second); opens.Load() == 0 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
	}
	time.Sleep(50 * time.Millisecond) // the other pages reach the list that is opening
	if n := opens.Load(); n != 1 {
		t.Fatalf("%d pages opened the list while one was opening it, want 1", n)
	}

	gaveUp, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := ls.find(gaveUp, key, open); !errors.Is(err, context.Canceled) {
		t.Errorf("a page that gave up while it waited: error %v, want %v", err, context.Canceled)
	}
	if !ls.mu.TryLock() {
		t.Fatal("a page that gave up while it waited still holds the lock")
	}
	ls.mu.Unlock()

	close(release)
	var gotSignedOut, gotKept, openedKept int
	for range pages {
		switch got := <-seats; {
		case got.l == signedOut && got.first == 1:
			gotSignedOut++
		case got.l == kept:
			gotKept++
			if got.first == 2 {
				openedKept++
			}
		default:
			t.Errorf("a page got the list %p as of version %d", got.l, got.first)
		}
	}
	if gotSignedOut != 1 || gotKept != pages-1 || openedKept != 1 {
		t.Errorf("%d pages got the signed-out list, %d the other, %d as the page that opened it; want 1, %d and 1",
			gotSignedOut, gotKept, openedKept, pages-1)
	}
	if n := opens.Load(); n != 2 {
		t.Errorf("%d lists were opened, want 2", n)
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.m[key] != kept || len(ls.opening) != 0 {
		t.Errorf("afterwards the key has the list %p and %d keys are opening, want %p and 0", ls.m[key], len(ls.opening), kept)
	}
}

// TestLiveList_PagesJoinAndLeaveWhileRowsChange: pages take and give up
// seats at one list while its rows change, some of them as the list opens
// or closes. Run under the race detector, it finds a read or a write of a
// list outside its locks. A page that joins afterwards has every row, and
// no list is left open.
func TestLiveList_PagesJoinAndLeaveWhileRowsChange(t *testing.T) {
	a, s := listsApp(t, "")
	src := byTenant(a, "a")
	key := listKey(src, nil, s.cfg.MaxRows)

	const rows = 40
	var work sync.WaitGroup
	work.Go(func() {
		for i := range rows {
			rec := core.NewRecord(a.tasks)
			rec.Set("title", fmt.Sprintf("t-%02d", i))
			rec.Set("tenant", "a")
			rec.Set("owner", a.alice.Id)
			if err := a.Save(rec); err != nil {
				t.Errorf("save row %d: %v", i, err)
				return
			}
		}
	})
	for range 8 {
		work.Go(func() {
			for range 25 {
				mine, err := s.read(src, nil)
				if err != nil {
					t.Errorf("read: %v", err)
					return
				}
				ctx, leave := context.WithCancel(context.Background())
				seat := newListSeat()
				kicks, err := s.join(key, seat, mine, false, func() (*liveClient, []Row) { return newLiveClient(src, nil, mine), mine })(ctx)
				if err != nil {
					leave()
					t.Errorf("join: %v", err)
					return
				}
				select {
				case <-kicks:
					seat.rows()
				case <-time.After(time.Millisecond):
				}
				leave()
			}
		})
	}
	work.Wait()

	last := openSeat(t, s, src, nil)
	var want []string
	for i := range rows {
		want = append(want, fmt.Sprintf("t-%02d", i))
	}
	last.waitTitles(t, fmt.Sprint(want))
	last.leave()
	wantLists(t, s, 0, "every page closed")
	s.lists.mu.Lock()
	opening := len(s.lists.opening)
	s.lists.mu.Unlock()
	if opening != 0 {
		t.Errorf("%d lists are still marked as opening", opening)
	}
}

// TestLiveList_UserThatCannotBeRead: if the database does not answer for the
// user as the list opens, the user stays signed in. The page shows no rows
// until the list has read the user, which it does by itself. A user who lost
// the right in the meantime gets no rows.
func TestLiveList_UserThatCannotBeRead(t *testing.T) {
	defer func(d time.Duration) { userRetry = d }(userRetry)
	userRetry = 50 * time.Millisecond
	a, s := listsApp(t, "@request.auth.id != '' && @request.auth.verified = false")
	a.addTask(t, a.bob, "task", "a")
	for name, src := range userSources(a) {
		for _, verified := range []bool{false, true} {
			alice := loadAlice(t, a)
			back := usersAway(t, a, "users") // a read of the user now fails, and not with "no rows"
			p := openSeat(t, s, src, alice)
			p.waitTitles(t, "[]")
			time.Sleep(3 * userRetry)
			if got := p.titles(); got != "[]" {
				t.Errorf("%s: without the user, the page shows %s", name, got)
			}
			back()
			want := "[task]"
			if verified {
				if _, err := a.DB().NewQuery("UPDATE users SET verified = true WHERE id = {:id}").Bind(dbx.Params{"id": alice.Id}).Execute(); err != nil {
					t.Fatal(err)
				}
				want = "[]"
				time.Sleep(3 * userRetry)
			}
			p.waitTitles(t, want)
			if _, err := a.DB().NewQuery("UPDATE users SET verified = false").Execute(); err != nil {
				t.Fatal(err)
			}
			p.leave()
			wantLists(t, s, 0, name+": the page closed")
		}
	}
}

// TestLiveList_NewTokenSecretSignsOutLists: a new token secret of an auth
// collection ends every sign-in of its users. Their open lists read as a
// visitor at once, also a routed list, which PocketBase's broker does not
// know. A user who signs in again gets a list of their own.
func TestLiveList_NewTokenSecretSignsOutLists(t *testing.T) {
	a, s := listsApp(t, "@request.auth.id != ''")
	a.addTask(t, a.bob, "task", "a")
	for name, src := range userSources(a) {
		p := openSeat(t, s, src, loadAlice(t, a))
		if got := p.titles(); got != "[task]" {
			t.Fatalf("%s: a signed-in user's page = %s", name, got)
		}
		users, err := a.FindCollectionByNameOrId("users")
		if err != nil {
			t.Fatal(err)
		}
		users.AuthToken.Secret = security.RandomString(50)
		if err := a.Save(users); err != nil {
			t.Fatal(err)
		}
		p.waitTitles(t, "[]")

		again := openSeat(t, s, src, loadAlice(t, a))
		again.waitTitles(t, "[task]")
		if got := p.titles(); got != "[]" {
			t.Errorf("%s: the page of the old sign-in shows %s after the user signed in again", name, got)
		}
		p.leave()
		again.leave()
		wantLists(t, s, 0, name+": both sign-ins closed")
	}
}

// TestLiveList_DeletedAuthCollectionSignsOutLists: the open lists of the
// users of a deleted auth collection read as a visitor at once.
func TestLiveList_DeletedAuthCollectionSignsOutLists(t *testing.T) {
	a, s := listsApp(t, "@request.auth.id != ''")
	a.addTask(t, a.bob, "task", "a")
	for name, src := range userSources(a) {
		members := core.NewAuthCollection("members")
		if err := a.Save(members); err != nil {
			t.Fatal(err)
		}
		member := core.NewRecord(members)
		member.SetEmail("member@example.com")
		member.SetPassword("a long password")
		if err := a.Save(member); err != nil {
			t.Fatal(err)
		}
		p := openSeat(t, s, src, member)
		if got := p.titles(); got != "[task]" {
			t.Fatalf("%s: a member's page = %s", name, got)
		}
		if err := a.Delete(members); err != nil {
			t.Fatal(err)
		}
		p.waitTitles(t, "[]")
		p.leave()
		wantLists(t, s, 0, name+": the member's page closed")
	}
}

// TestLiveList_SameRowsWakeNoPage: a new record that agrees with the terms
// of a list's filter is read, and when the read leaves the rows as they
// were, no page is woken: nothing is rendered and no frame is sent.
func TestLiveList_SameRowsWakeNoPage(t *testing.T) {
	a, s := listsApp(t, "")
	a.addTask(t, a.alice, "shown", "a")
	src := bind(source{name: "tasks", col: a.tasks, filter: "tenant = {:tenant} && title != 'hidden'"}, map[string]string{"tenant": "a"})
	p := openSeat(t, s, src, nil)
	reads := countReads(t, a)

	hidden := a.addTask(t, a.alice, "hidden", "a")
	settleLists(t, s)
	if reads.Load() == 0 {
		t.Error("a new record that the filter's tenant allows was not read")
	}
	if got := p.wakes.Load(); got != 0 || p.titles() != "[shown]" {
		t.Errorf("the page was woken %d times and shows %s; its rows did not change", got, p.titles())
	}

	save(t, a, hidden, "title", "shown-2")
	p.waitTitles(t, "[shown shown-2]")
}

// TestLiveList_JoinsWithCurrentRows: a page that read its rows before a
// change and joins the list after it is told once the list has read again.
// A page whose own read gave the list's rows is not woken and costs the
// list no read.
func TestLiveList_JoinsWithCurrentRows(t *testing.T) {
	a, s := listsApp(t, "")
	a.addTask(t, a.alice, "t1", "")
	src := source{name: a.tasks.Name, col: a.tasks, sort: "title"}
	p1 := openSeat(t, s, src, nil)

	stale, err := s.read(src, nil) // the second page's Mount
	if err != nil {
		t.Fatal(err)
	}
	a.addTask(t, a.alice, "t2", "")
	p1.waitTitles(t, "[t1 t2]")
	p2 := seatRows(t, s, src, nil, copyRows(stale))
	p2.waitTitles(t, "[t1 t2]")

	current, err := s.read(src, nil) // the third page's Mount
	if err != nil {
		t.Fatal(err)
	}
	reads := countReads(t, a)
	wakes := p1.wakes.Load()
	p3 := seatRows(t, s, src, nil, current)
	time.Sleep(100 * time.Millisecond)
	if got := p3.wakes.Load(); got != 0 || reads.Load() != 0 {
		t.Errorf("a page with the list's rows was woken %d times and cost %d reads", got, reads.Load())
	}
	if got := p1.wakes.Load(); got != wakes {
		t.Errorf("a page that joined with the list's rows woke another page %d times", got-wakes)
	}

	// A page's rows are its own copy: changing them changes no other page.
	p1.mu.Lock()
	p1.rows[0]["title"] = "scribbled"
	p1.mu.Unlock()
	p4 := seatRows(t, s, src, nil, copyRows(stale))
	p4.waitTitles(t, "[t1 t2]")

	// A list that closed and opened again is checked the same way.
	for _, p := range []*seatedPage{p1, p2, p3, p4} {
		p.leave()
	}
	wantLists(t, s, 0, "after every page closed")
	a.addTask(t, a.alice, "t3", "")
	openSeat(t, s, src, nil)
	late := seatRows(t, s, src, nil, stale)
	late.waitTitles(t, "[t1 t2 t3]")
}

// TestLiveList_OneWakePerVersion: a page is woken once for new rows. A
// later read that finds the same rows wakes no page again, also not one
// that has taken its wake-up and has yet to render: it would render the
// same rows twice.
func TestLiveList_OneWakePerVersion(t *testing.T) {
	a, s := listsApp(t, "")
	src := byTenant(a, "a")
	rows := []Row{{"id": "r1", "title": "one"}}
	seat := newListSeat()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	kicks, err := s.join(listKey(src, nil, s.cfg.MaxRows), seat, nil, false, func() (*liveClient, []Row) { return newLiveClient(src, nil, nil), nil })(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settleLists(t, s)
	l := seat.list.Load()
	woken := func() bool {
		select {
		case <-kicks:
			return true
		default:
			return false
		}
	}
	woken() // the read at the list's start
	l.publish(rows, &s.lists.versions)
	if !woken() {
		t.Fatal("new rows did not wake the page")
	}
	l.publish(copyRows(rows), &s.lists.versions)
	if woken() {
		t.Error("the same rows woke the page again before it rendered the first wake-up")
	}
	if !sameRows(nil, []Row{}) || sameRows(rows, nil) || !sameRows(rows, copyRows(rows)) {
		t.Error("sameRows: no rows must equal no rows, and rows only their copy")
	}
	if got, _ := seat.rows(); len(got) != 1 {
		t.Errorf("the page reads %d rows, want 1", len(got))
	}
	l.publish(copyRows(rows), &s.lists.versions)
	if woken() {
		t.Error("the same rows woke the page again after it rendered them")
	}
}

// TestLiveList_RuleChangeReachesOpenLists: when a collection's list rule
// changes, an open list reads again under the new rule at once, with no
// change to any row. A page that connects afterwards shows what the new
// rule allows, and never the rows that the list had before.
func TestLiveList_RuleChangeReachesOpenLists(t *testing.T) {
	a, s := listsApp(t, "")
	a.addTask(t, a.alice, "hidden", "a")
	a.addTask(t, a.alice, "public", "a")
	for name, src := range map[string]source{
		"routed": byTenant(a, "a"),
		"plain":  {name: a.tasks.Name, col: a.tasks, sort: "title"},
	} {
		setRule := func(rule string) {
			t.Helper()
			tasks, err := a.FindCollectionByNameOrId(a.tasks.Name)
			if err != nil {
				t.Fatal(err)
			}
			tasks.ListRule = types.Pointer(rule)
			if err := a.Save(tasks); err != nil {
				t.Fatal(err)
			}
		}
		setRule("")
		p1 := openSeat(t, s, src, nil)
		if got := p1.titles(); got != "[hidden public]" {
			t.Fatalf("%s: page = %s before the rule changed", name, got)
		}
		setRule("title != 'hidden'")
		p1.waitTitles(t, "[public]")

		p2 := openSeat(t, s, src, nil)
		settleLists(t, s)
		if got := p2.titles(); got != "[public]" {
			t.Errorf("%s: a page that connected after the rule changed shows %s", name, got)
		}
		p1.leave()
		p2.leave()
		wantLists(t, s, 0, name+": both pages closed")
	}
}

// TestLiveList_StaleListIsCorrectedOnJoin: a list can be out of date with
// no hook to tell it, for example when its rule reads a record of another
// collection. A page that connects reads for itself, never takes the list's
// rows unchecked, and makes the list read again for the pages already
// open.
func TestLiveList_StaleListIsCorrectedOnJoin(t *testing.T) {
	a, s := listsApp(t, "")
	a.addTask(t, a.alice, "t1", "a")
	src := byTenant(a, "a")
	p1 := openSeat(t, s, src, nil)
	s.lists.mu.Lock()
	for _, l := range s.lists.m {
		l.mu.Lock()
		l.rows = append(l.rows, Row{"id": "gone", "title": "no longer allowed"})
		l.mu.Unlock()
	}
	s.lists.mu.Unlock()

	p2 := openSeat(t, s, src, nil)
	settleLists(t, s)
	time.Sleep(50 * time.Millisecond)
	if got := p2.titles(); got != "[t1]" {
		t.Errorf("the page that connected shows %s, want only its own read", got)
	}
	a.addTask(t, a.alice, "t2", "a")
	p1.waitTitles(t, "[t1 t2]")
	p2.waitTitles(t, "[t1 t2]")
}

// TestLiveList_ExpandedRecordChange: a change to a record that the list's
// rows expand reaches every page of the list.
func TestLiveList_ExpandedRecordChange(t *testing.T) {
	a, s := listsApp(t, "")
	users, err := a.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	if users.Fields.GetByName("name") == nil {
		users.Fields.Add(&core.TextField{Name: "name"})
	}
	users.ViewRule = types.Pointer("")
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	if a.alice, err = a.FindRecordById(users, a.alice.Id); err != nil {
		t.Fatal(err)
	}
	save(t, a, a.alice, "name", "Alice")
	a.addTask(t, a.alice, "t1", "")
	src := source{name: "tasks", col: a.tasks, expand: []string{"owner"}}
	pages := []*seatedPage{openSeat(t, s, src, nil), openSeat(t, s, src, nil)}
	owner := func(p *seatedPage) string {
		p.mu.Lock()
		defer p.mu.Unlock()
		if len(p.rows) != 1 {
			return fmt.Sprint(len(p.rows), " rows")
		}
		expand, _ := p.rows[0]["expand"].(map[string]any)
		rec, _ := expand["owner"].(map[string]any)
		return fmt.Sprint(rec["name"])
	}

	save(t, a, a.alice, "name", "Alice B")
	for i, p := range pages {
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && owner(p) != "Alice B"; time.Sleep(10 * time.Millisecond) {
		}
		if got := owner(p); got != "Alice B" {
			t.Errorf("page %d shows the owner as %q, want Alice B", i, got)
		}
	}
}

// TestLiveList_RoutedValueDiffersInCase: the hooks compare a filter's value
// with a record's byte for byte, and so does the database: a record whose
// value differs in case only is a row of the other list, and the page of
// the list that it is no row of is not woken.
func TestLiveList_RoutedValueDiffersInCase(t *testing.T) {
	a, s := listsApp(t, "")
	lower := openSeat(t, s, byTenant(a, "a"), nil)
	upper := openSeat(t, s, byTenant(a, "A"), nil)
	settleLists(t, s)

	a.addTask(t, a.alice, "upper", "A")
	upper.waitTitles(t, "[upper]")
	settleLists(t, s)
	if got := lower.titles(); got != "[]" {
		t.Errorf("the list for a shows %s after a record for A was added", got)
	}
	if n := lower.wakes.Load(); n != 0 {
		t.Errorf("a record for A woke the page of the list for a %d times", n)
	}
	lower.leave()
	upper.leave()
	wantLists(t, s, 0, "both pages closed")
}

// TestSource_EqualTerms: the terms of a filter that route a record without
// a query are the top-level field = text terms of a filter joined with &&
// only, on fields that hold one plain text value.
func TestSource_EqualTerms(t *testing.T) {
	col := core.NewBaseCollection("tasks")
	col.Fields.Add(
		&core.TextField{Name: "tenant"},
		&core.TextField{Name: "title"},
		&core.NumberField{Name: "count"},
		&core.RelationField{Name: "owner", CollectionId: "users", MaxSelect: 1},
		&core.RelationField{Name: "watchers", CollectionId: "users", MaxSelect: 5},
		&core.SelectField{Name: "state", Values: []string{"open", "done"}, MaxSelect: 1},
		&core.SelectField{Name: "tags", Values: []string{"x", "y"}, MaxSelect: 2},
		&core.JSONField{Name: "meta"},
		&core.BoolField{Name: "done"},
		&core.DateField{Name: "due"},
	)
	odd := `it's "a" \ b`
	for _, c := range []struct {
		filter string
		values map[string]string
		want   string
	}{
		{"tenant = {:t}", map[string]string{"t": "a"}, "[{tenant a}]"},
		{"{:t} = tenant", map[string]string{"t": "a"}, "[{tenant a}]"},
		{"id = {:id}", map[string]string{"id": "r1"}, "[{id r1}]"},
		{"tenant = {:t} && owner = {:o} && title != 'x'", map[string]string{"t": "a", "o": "u1"}, "[{tenant a} {owner u1}]"},
		{"state = 'open' && tenant = {:t}", map[string]string{"t": "a"}, "[{state open} {tenant a}]"},
		{"tenant = {:t} && (title = 'x' || title = 'y')", map[string]string{"t": "a"}, "[{tenant a}]"},
		{"tenant = {:t}", map[string]string{"t": odd}, fmt.Sprint([]equalTerm{{"tenant", odd}})},
		{"tenant = {:t} || title = 'x'", map[string]string{"t": "a"}, "[]"},
		{"title = 'x' || tenant = {:t} && title = 'y'", map[string]string{"t": "a"}, "[]"},
		{"count = {:n}", map[string]string{"n": "5"}, "[]"},
		{"watchers = {:u}", map[string]string{"u": "u1"}, "[]"},
		{"tags = {:v}", map[string]string{"v": "x"}, "[]"},
		{"meta = {:v}", map[string]string{"v": "x"}, "[]"},
		{"done = {:v}", map[string]string{"v": "true"}, "[]"},
		{"done = true", nil, "[]"},
		{"due = {:v}", map[string]string{"v": "2026-12-25 10:00:00.000Z"}, "[]"},
		{"count = 5", nil, "[]"},
		{"count = 5.0 && tenant = {:t}", map[string]string{"t": "a"}, "[{tenant a}]"},
		{"tenant = 5", nil, "[]"},
		{"tenant = null", nil, "[]"},
		{"(tenant = {:t})", map[string]string{"t": "a"}, "[]"},
		{"tenant = {:t} && (owner = {:o} && title = 'x')", map[string]string{"t": "a", "o": "u1"}, "[{tenant a}]"},
		{"owner.email = {:e}", map[string]string{"e": "a@example.com"}, "[]"},
		{"tenant:lower = {:t}", map[string]string{"t": "a"}, "[]"},
		{"tenant ?= {:t}", map[string]string{"t": "a"}, "[]"},
		{"tenant != {:t}", map[string]string{"t": "a"}, "[]"},
		{"tenant ~ {:t}", map[string]string{"t": "a"}, "[]"},
		{"tenant = title", nil, "[]"},
		{"", nil, "[]"},
	} {
		src := bind(source{col: col, filter: c.filter}, c.values)
		if got := fmt.Sprint(src.equalTerms()); got != c.want {
			t.Errorf("%q with %v: terms %s, want %s", c.filter, c.values, got, c.want)
		}
	}

	number := source{col: col, filter: "tenant = {:t}", params: []dbx.Params{{"t": 5}}}
	if got := number.equalTerms(); got != nil {
		t.Errorf("a value that is not text gives the terms %v, want none", got)
	}

	c := &liveClient{must: []equalTerm{{"tenant", "a"}, {"owner", "u1"}}}
	rec := core.NewRecord(col)
	rec.Set("tenant", "a")
	rec.Set("owner", "u1")
	if !c.mayShow(rec) {
		t.Error("a record that agrees with every term cannot be a row")
	}
	rec.Set("owner", "u2")
	if c.mayShow(rec) {
		t.Error("a record that differs from a term can be a row")
	}
	rec.Set("owner", "U1")
	if c.mayShow(rec) {
		t.Error("a record that differs from a term in case only can be a row")
	}
	if !(&liveClient{}).mayShow(rec) {
		t.Error("with no terms, a record cannot be a row")
	}
}

// plainJSON reports the first value in v that is not plain JSON data: nil,
// a bool, a number, a string, a []any or a map[string]any of such values.
// copyRows copies those and shares anything else.
func plainJSON(path string, v any) string {
	switch v := v.(type) {
	case nil, bool, float64, string:
		return ""
	case []any:
		for i, x := range v {
			if bad := plainJSON(fmt.Sprintf("%s[%d]", path, i), x); bad != "" {
				return bad
			}
		}
		return ""
	case map[string]any:
		for k, x := range v {
			if bad := plainJSON(path+"."+k, x); bad != "" {
				return bad
			}
		}
		return ""
	}
	return fmt.Sprintf("%s is a %T", path, v)
}

// TestToRow_IsPlainJSON: a row holds plain JSON data only, whatever the
// record's fields hold, so that a copy of it shares nothing with it
// (copyRows). A row with another kind of slice or map would be shared by
// the pages of a list.
func TestToRow_IsPlainJSON(t *testing.T) {
	owners := core.NewBaseCollection("owners")
	owners.Fields.Add(&core.TextField{Name: "name"})
	col := core.NewBaseCollection("things")
	col.Fields.Add(
		&core.TextField{Name: "title"},
		&core.NumberField{Name: "count"},
		&core.BoolField{Name: "done"},
		&core.DateField{Name: "due"},
		&core.JSONField{Name: "meta"},
		&core.SelectField{Name: "tags", Values: []string{"x", "y"}, MaxSelect: 2},
		&core.RelationField{Name: "owner", CollectionId: owners.Id, MaxSelect: 1},
		&core.RelationField{Name: "watchers", CollectionId: owners.Id, MaxSelect: 5},
		&core.FileField{Name: "files", MaxSelect: 3},
		&core.GeoPointField{Name: "place"},
		&core.AutodateField{Name: "created", OnCreate: true},
	)
	owner := core.NewRecord(owners)
	owner.Id = "o1"
	owner.Set("name", "Alice")
	rec := core.NewRecord(col)
	rec.Id = "t1"
	rec.Set("title", "a")
	rec.Set("count", 3)
	rec.Set("done", true)
	rec.Set("due", "2026-12-25 10:00:00.000Z")
	rec.Set("meta", map[string]any{"list": []string{"p", "q"}, "nested": map[string]int{"n": 1}})
	rec.Set("tags", []string{"x", "y"})
	rec.Set("owner", "o1")
	rec.Set("watchers", []string{"o1", "o2"})
	rec.Set("files", []string{"a.png", "b.png"})
	rec.Set("place", map[string]float64{"lon": 1, "lat": 2})
	rec.SetExpand(map[string]any{"owner": owner, "watchers": []*core.Record{owner}})

	row, err := toRow(rec)
	if err != nil {
		t.Fatal(err)
	}
	if bad := plainJSON("row", row); bad != "" {
		t.Fatalf("a row holds a value that a copy would share: %s", bad)
	}
	for _, field := range []string{"tags", "watchers", "files", "meta", "place", "expand"} {
		if row[field] == nil {
			t.Errorf("the row has no %s, so this test does not cover it: %v", field, row)
		}
	}

	before := fmt.Sprint(row)
	cp := copyRows([]Row{row})[0]
	cp["tags"].([]any)[0] = "changed"
	cp["meta"].(map[string]any)["list"].([]any)[0] = "changed"
	cp["meta"].(map[string]any)["nested"].(map[string]any)["n"] = "changed"
	cp["expand"].(map[string]any)["owner"].(map[string]any)["name"] = "changed"
	cp["expand"].(map[string]any)["watchers"].([]any)[0].(map[string]any)["name"] = "changed"
	if after := fmt.Sprint(row); after != before {
		t.Errorf("a change to the copy changed the row:\n before %s\n after  %s", before, after)
	}
}

// TestCopyRows: a copy of rows shares no map or slice with the rows.
func TestCopyRows(t *testing.T) {
	rows := []Row{{"id": "a", "tags": []any{"x"}, "expand": map[string]any{"owner": map[string]any{"name": "Alice"}}}}
	got := copyRows(rows)
	got[0]["id"] = "b"
	got[0]["tags"].([]any)[0] = "y"
	got[0]["expand"].(map[string]any)["owner"].(map[string]any)["name"] = "Bob"
	if want := "[map[expand:map[owner:map[name:Alice]] id:a tags:[x]]]"; fmt.Sprint(rows) != want {
		t.Errorf("after changing the copy, rows = %v, want %s", rows, want)
	}
	if copyRows(nil) != nil {
		t.Error("a copy of no rows is not nil")
	}
}

// wsFrames reads the frames of a page's WebSocket into a channel.
func wsFrames(t *testing.T, url string) <-chan []byte {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	frames := make(chan []byte, 64)
	go func() {
		defer close(frames)
		for {
			_, frame, err := c.ReadMessage()
			if err != nil {
				return
			}
			frames <- frame
		}
	}()
	return frames
}

// frameWith waits for a frame that contains text.
func frameWith(t *testing.T, frames <-chan []byte, text, what string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case frame, ok := <-frames:
			if !ok {
				t.Fatalf("%s: the page closed", what)
			}
			if bytes.Contains(frame, []byte(text)) {
				return
			}
		case <-deadline:
			t.Fatalf("%s: no frame with %q", what, text)
		}
	}
}

// noFrame fails when a frame arrives within a short wait.
func noFrame(t *testing.T, frames <-chan []byte, what string) {
	t.Helper()
	select {
	case frame := <-frames:
		t.Errorf("%s: got the frame %s", what, frame)
	case <-time.After(300 * time.Millisecond):
	}
}

// TestLiveList_PagesOverWebSocket: real pages of two boards, b/{id}. A
// change to a row of one board sends a frame to that board's pages and
// nothing to the other board's page; a page that connects to an open board
// gets its first frame and no second one; a plain request reads the row as
// it is now; and a row that moves to the other board leaves one page and
// shows on the other.
func TestLiveList_PagesOverWebSocket(t *testing.T) {
	app, srv, boards, first := boardsApp(t, 2, 3)
	ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/b/"
	open := func(board int, what string) <-chan []byte {
		frames := wsFrames(t, ws+boards[board])
		frameWith(t, frames, "player 0", what+": first frame")
		return frames
	}
	one := open(0, "first page of board 0")
	two := open(0, "second page of board 0")
	other := open(1, "page of board 1")
	for what, frames := range map[string]<-chan []byte{"first page of board 0": one, "second page of board 0": two, "page of board 1": other} {
		noFrame(t, frames, what+" after it connected")
	}

	first[0].Set("name", "renamed")
	if err := app.Save(first[0]); err != nil {
		t.Fatal(err)
	}
	frameWith(t, one, "renamed", "first page of board 0")
	frameWith(t, two, "renamed", "second page of board 0")
	noFrame(t, other, "page of board 1 after a change to board 0")

	res, err := http.Get(srv.URL + "/b/" + boards[0])
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if !bytes.Contains(body, []byte("renamed")) {
		t.Errorf("a plain request for board 0 does not show the renamed row")
	}

	first[0].Set("board", boards[1])
	if err := app.Save(first[0]); err != nil {
		t.Fatal(err)
	}
	frameWith(t, other, "renamed", "page of board 1 after the row moved there")
	frameWith(t, one, first[0].Id, "first page of board 0 after its row moved away")
	frameWith(t, two, first[0].Id, "second page of board 0 after its row moved away")
}
