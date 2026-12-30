package lvtpb

import (
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// liveClients holds the clients of the open lists by the collections whose
// records can change them. A write looks only at the lists it can concern,
// and a write to a collection that no page shows looks at none.
type liveClients struct {
	mu      sync.RWMutex
	shows   clientSets // by the collection of the list's rows
	expands clientSets // by a collection that the list's expand paths reach
	reads   clientSets // by another collection that decides which rows show
	users   clientSets // the lists of a signed-in user, by userKey
	signins clientSets // the lists of signed-in users, by auth collection
}

type clientSets map[string]map[*liveClient]struct{}

func (sets *clientSets) add(key string, c *liveClient) {
	if *sets == nil {
		*sets = clientSets{}
	}
	set := (*sets)[key]
	if set == nil {
		set = map[*liveClient]struct{}{}
		(*sets)[key] = set
	}
	set[c] = struct{}{}
}

func (sets clientSets) remove(key string, c *liveClient) {
	set := sets[key]
	delete(set, c)
	if len(set) == 0 {
		delete(sets, key)
	}
}

// watch is what the hooks look for on behalf of a list. It comes from the
// rules, so a list makes it again when a collection changed.
type watch struct {
	col     *core.Collection // as it was then; PocketBase makes new ones after a change
	user    string           // the id of the user then, or ""
	must    []equalTerm      // what each row has, for a routed list
	related map[string]bool  // the collections that the expand paths reach
	sources map[string]bool  // the other collections that decide which rows show
	timed   bool             // the rows also depend on the time
}

// register adds c, whose routed is set and never changes.
func (lc *liveClients) register(c *liveClient, w watch) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.shows.add(c.src.col.Id, c)
	lc.watch(c, w)
	if c.auth != nil {
		lc.users.add(userKey(c.auth), c)
		lc.signins.add(c.auth.Collection().Id, c)
	}
}

// watch gives c another watch. The caller holds mu.
func (lc *liveClients) watch(c *liveClient, w watch) {
	lc.unwatch(c)
	c.watch = w
	for id := range w.related {
		lc.expands.add(id, c)
	}
	for id := range w.sources {
		lc.reads.add(id, c)
	}
}

func (lc *liveClients) unwatch(c *liveClient) {
	for id := range c.watch.related {
		lc.expands.remove(id, c)
	}
	for id := range c.watch.sources {
		lc.reads.remove(id, c)
	}
}

// timed reports whether the rows of c also depend on the time.
func (lc *liveClients) timed(c *liveClient) bool {
	lc.mu.RLock()
	defer lc.mu.RUnlock()
	return c.watch.timed
}

func (lc *liveClients) unregister(c *liveClient) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.shows.remove(c.src.col.Id, c)
	lc.unwatch(c)
	if c.auth != nil {
		lc.users.remove(userKey(c.auth), c)
		lc.signins.remove(c.auth.Collection().Id, c)
	}
}

// each calls f for every client in the set of key. f must not register or
// unregister a client.
func (lc *liveClients) each(sets *clientSets, key string, f func(*liveClient)) {
	lc.mu.RLock()
	defer lc.mu.RUnlock()
	for c := range (*sets)[key] {
		f(c)
	}
}

// userKey names a user across auth collections.
func userKey(auth *core.Record) string {
	return auth.Collection().Id + "/" + auth.Id
}

// refreshUser makes the open lists of the user behind rec read again as
// the user is now, for example with a new role: the rows that the user may
// see can be other ones. A deleted user, or one whose tokens stopped being
// valid, leaves the lists reading as a visitor who is not signed in.
//
// The user comes from the database and not from rec, which is what one
// writer saved: a later change can be there already.
func (s *server) refreshUser(rec *core.Record, by *write) {
	if !rec.Collection().IsAuth() {
		return
	}
	var lists, out []*liveClient
	s.live.each(&s.live.users, userKey(rec), func(c *liveClient) {
		c.userChanged(by)
		lists = append(lists, c)
	})
	for _, c := range lists {
		if s.reloadUser(c) {
			out = append(out, c)
		}
	}
	s.lists.retire(out)
	livetemplate.Changed(by.context(), s.userSet, map[string]string{"id": rec.Id})
}

// signOutCollection signs out the open lists of the users of the auth
// collection col whose tokens stopped being valid: every list when col was
// deleted, else each one whose user signed in under another token secret
// than col has now. PocketBase does the same for the clients of its
// broker, which a routed list is not, and wakes none of them.
func (s *server) signOutCollection(col *core.Collection, deleted bool) {
	if !col.IsAuth() {
		return
	}
	var out []*liveClient
	s.live.each(&s.live.signins, col.Id, func(c *liveClient) {
		if (deleted || c.secret != col.AuthToken.Secret) && c.signOut() {
			out = append(out, c)
		}
	})
	s.lists.retire(out)
}

// reloadUser reads c's user from the database and applies it as
// refreshUser does, unless a hook brought a newer one during the read. It
// reports whether c is signed out afterwards. A user that cannot be read
// is signed out, whatever the error: the read decides whether the list may
// show the user's rows, so it fails closed, and the error is logged. The
// pages get the user back when they next mount.
//
// A list takes its user from the page that opens it, and that page signed
// in some time before. A change to the user in between reached no hook of
// c, so c reads the user itself once the hooks do reach it.
func (s *server) reloadUser(c *liveClient) (signedOut bool) {
	if c.auth == nil {
		return false
	}
	c.mu.Lock()
	seq := c.userSeq
	c.mu.Unlock()
	rec, err := s.app.FindRecordById(c.auth.Collection().Id, c.auth.Id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.app.Logger().Error("lvtpb: read the user of a live list", "user", c.auth.Id, "error", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSeq == seq {
		if err != nil {
			rec = c.auth
		}
		c.setUser(rec, err != nil)
	}
	return c.tokenKey == ""
}

// userChanged tells c that a hook reads its user again, so a read that
// began before does not count. by is the write behind it.
func (c *liveClient) userChanged(by *write) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.userSeq++
	c.causedBy(by)
}

// setUser replaces c's user with rec and queues a read of the whole list.
// When rec is deleted, or its tokens are not the ones that c's user signed
// in with, it signs c out and reports that. PocketBase's broker replaces
// the user of its own clients the same way, but in a hook of its own that
// may run after the read, and a routed list is no client of it.
//
// The token key and the collection's token secret are compared as they
// were when c took its user. The caller holds mu.
func (c *liveClient) setUser(rec *core.Record, deleted bool) (signedOut bool) {
	if c.tokenKey == "" {
		return false
	}
	if deleted || c.tokenKey != rec.TokenKey() || c.secret != rec.Collection().AuthToken.Secret {
		c.endUser()
		return true
	}
	c.Set(apis.RealtimeClientAuthKey, rec)
	c.all = true
	c.wake()
	return false
}

// signOut leaves c reading as a visitor who is not signed in, and reports
// whether it had a user until now.
func (c *liveClient) signOut() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.userSeq++
	if c.tokenKey == "" {
		return false
	}
	c.causedBy(nil)
	c.endUser()
	return true
}

// endUser takes c's user away and queues a read of the whole list. The
// caller holds mu.
func (c *liveClient) endUser() {
	c.tokenKey = ""
	c.Unset(apis.RealtimeClientAuthKey)
	c.all = true
	c.wake()
}

// signedOut reports whether c was opened for a user and reads as a
// visitor now.
func (c *liveClient) signedOut() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.auth != nil && c.tokenKey == ""
}

// rereadCollection reads again every open list whose rows col can decide:
// its rules may have changed, and with them the rows a user may see.
func (s *server) rereadCollection(col *core.Collection) {
	for _, sets := range []*clientSets{&s.live.shows, &s.live.expands, &s.live.reads} {
		s.live.each(sets, col.Id, func(c *liveClient) { c.resyncAll(nil) })
	}
}

// watchOf finds what the hooks look for on behalf of a list of src that
// auth sees.
func (s *server) watchOf(src source, auth *core.Record) (watch, error) {
	src, err := s.current(src)
	if err != nil {
		return watch{}, ruleError{err}
	}
	related, err := s.expandCollections(src.col, src.expand)
	if err != nil {
		return watch{}, ruleError{err}
	}
	w := watch{col: src.col, must: src.equalTerms(), related: map[string]bool{}, sources: map[string]bool{}, timed: usesTime(src.filter)}
	if auth != nil {
		w.user = auth.Id
	}
	if rule := src.col.ListRule; rule != nil {
		w.must = append(w.must, equalTerms(src.col, *rule, w.user)...)
	}
	// decides adds what rule reads to find the rows of src.
	decides := func(src source, rule *string) error {
		if rule == nil {
			return nil
		}
		w.timed = w.timed || usesTime(*rule)
		q := s.app.RecordQuery(src.col)
		if _, err := s.narrow(q, src, requestInfo(auth), rule); err != nil {
			return ruleError{err}
		}
		cols, err := s.joined(q, src.col)
		for _, col := range cols {
			w.sources[col.Id] = true
		}
		return err
	}
	if err := decides(src, src.col.ListRule); err != nil {
		return watch{}, err
	}
	if src.col.IsView() {
		cols, err := s.viewSources(src.col)
		if err != nil {
			return watch{}, err
		}
		for _, col := range cols {
			w.sources[col.Id] = true
		}
	}
	for _, col := range related {
		w.related[col.Id] = true
		if err := decides(source{col: col}, col.ViewRule); err != nil {
			return watch{}, err
		}
	}
	return w, nil
}

// rewatch makes the watch of c again, if a rule or its user changed since.
func (s *server) rewatch(c *liveClient) error {
	src, err := s.current(c.src)
	if err != nil {
		return ruleError{err}
	}
	auth, id := c.user(), ""
	if auth != nil {
		id = auth.Id
	}
	if src.col == c.watch.col && id == c.watch.user {
		return nil
	}
	w, err := s.watchOf(src, auth)
	if err != nil {
		return err
	}
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	if _, open := s.live.shows[c.src.col.Id][c]; open {
		s.live.watch(c, w)
	}
	return nil
}

// readTables finds each table that a query of PocketBase reads under a name
// of its own: a relation, a @collection, or the user.
var readTables = regexp.MustCompile("(?:FROM|JOIN) `([^`]+)` `([^`]+)`")

// quotedColumn is a column as PocketBase also writes it, [[table.column]].
var quotedColumn = regexp.MustCompile(`\[\[([^\].]+)\.([^\].]+)\]\]`)

// joined returns the collections that q reads beside the rows of col: a
// change in one of them can change which rows show. The user has a hook of
// its own (refreshUser).
func (s *server) joined(q *dbx.SelectQuery, col *core.Collection) ([]*core.Collection, error) {
	var out []*core.Collection
	sql := quotedColumn.ReplaceAllString(q.Build().SQL(), "`$1`.`$2`")
	for _, m := range readTables.FindAllStringSubmatch(sql, -1) {
		table, alias := m[1], "`"+m[2]+"`."
		if alias == "`__mm_"+col.Name+"`." || alias == "`__auth_"+table+"`." || alias == "`__mm___auth_"+table+"`." {
			continue
		}
		// A relation of which only the id counts, as in members.id: the
		// record that has the relation decides, and not the related one.
		if strings.Contains(sql, m[0]+" ON "+alias+"`id` = ") && strings.Count(sql, alias) == strings.Count(sql, alias+"`id`") {
			continue
		}
		read, err := s.app.FindCachedCollectionByNameOrId(table)
		if err != nil {
			continue // no collection, such as a json_each
		}
		out = append(out, read)
		if read.IsView() {
			cols, err := s.viewSources(read)
			if err != nil {
				return nil, err
			}
			out = append(out, cols...)
		}
	}
	return out, nil
}
