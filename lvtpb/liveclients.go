package lvtpb

import (
	"maps"
	"slices"
	"sync"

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
	reads   clientSets // by a collection of which a rule of the list reads other records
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
	col     *core.Collection   // as it was then; PocketBase makes new ones after a change
	user    *core.Record       // the user then, or nil
	must    []equalTerm        // what each row has, for a routed list
	related map[string]bool    // the collections that the expand paths reach
	cols    []*core.Collection // col and the related ones, whose rules decide what the user sees
	rows    *reads             // what decides which rows show
	content *reads             // what decides how the rows look
	timed   bool               // the list also depends on the time
}

// sources returns the keys in liveClients.reads of a list.
func (w watch) sources() []string {
	var ids []string
	for _, r := range []*reads{w.rows, w.content} {
		if r != nil {
			ids = slices.AppendSeq(ids, maps.Keys(r.fields))
		}
	}
	return ids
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
	for _, id := range w.sources() {
		lc.reads.add(id, c)
	}
}

func (lc *liveClients) unwatch(c *liveClient) {
	for id := range c.watch.related {
		lc.expands.remove(id, c)
	}
	for _, id := range c.watch.sources() {
		lc.reads.remove(id, c)
	}
}

// reading reports whether a rule of an open list reads other records of the
// collection id.
func (lc *liveClients) reading(id string) bool {
	lc.mu.RLock()
	defer lc.mu.RUnlock()
	return len(lc.reads[id]) > 0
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

// all calls f for every client. f must not register or unregister a client.
func (lc *liveClients) all(f func(*liveClient)) {
	lc.mu.RLock()
	defer lc.mu.RUnlock()
	for _, set := range lc.shows {
		for c := range set {
			f(c)
		}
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
		if signedOut, _ := s.reloadUser(c); signedOut {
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
// reports whether c is signed out afterwards. A database that does not
// answer says nothing about the user, so c keeps it, and reads it again
// before its next rows.
//
// A list takes its user from the page that opens it, and that page signed
// in some time before. A change to the user in between reached no hook of
// c, so c reads the user itself once the hooks do reach it.
func (s *server) reloadUser(c *liveClient) (signedOut bool, err error) {
	if c.auth == nil {
		return false, nil
	}
	c.mu.Lock()
	seq := c.userSeq
	c.mu.Unlock()
	rec, err := s.app.FindRecordById(c.auth.Collection().Id, c.auth.Id)
	unknown := err != nil && failureOf(err) == broken
	if unknown {
		s.app.Logger().Error("lvtpb: read the user of a live list", "user", c.auth.Id, "error", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.userSeq != seq: // the hook reads it
	case unknown:
		c.askUser = true
		c.readAll(nil)
		return false, err
	default:
		c.askUser = false
		if err != nil {
			rec = c.auth
		}
		c.setUser(rec, err != nil)
	}
	return c.tokenKey == "", nil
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

// rereadLists makes every open list read its rows again, because a rule or a
// field of a collection changed. lvtpb does not ask which lists this concerns:
// such a change is rare, and a list that kept its rows by mistake would show
// them to a user who lost the right to them.
func (s *server) rereadLists() {
	s.live.all(func(c *liveClient) { c.resyncAll(nil) })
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
	w := watch{col: src.col, user: auth, must: src.equalTerms(), related: map[string]bool{}, cols: append(related, src.col)}
	if w.rows, err = s.rowReads(src, auth); err != nil {
		return watch{}, err
	}
	if w.content, err = s.contentReads(src, related, auth); err != nil {
		return watch{}, err
	}
	w.timed = w.rows.timed || w.content.timed
	if rule := src.col.ListRule; rule != nil {
		id := ""
		if auth != nil {
			id = auth.Id
		}
		w.must = append(w.must, equalTerms(src.col, *rule, id)...)
	}
	for _, col := range related {
		w.related[col.Id] = true
	}
	return w, nil
}

// rewatch makes the watch of c again, if a collection or its user changed since.
// PocketBase makes a new object of each collection after a change of any.
func (s *server) rewatch(c *liveClient) error {
	src, err := s.current(c.src)
	if err != nil {
		return ruleError{err}
	}
	auth := c.user()
	if src.col == c.watch.col && auth == c.watch.user {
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
