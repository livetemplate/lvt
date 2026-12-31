package lvtpb

import (
	"sync"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// liveClients holds the clients of the open lists by the collections whose
// records can change them. A write looks only at the lists it can concern,
// and a write to a collection that no page shows looks at none.
type liveClients struct {
	mu      sync.RWMutex
	shows   clientSets // by the collection of the list's rows
	expands clientSets // by a collection that the list's expand paths reach
	reads   clientSets // by a collection that its view or a manage rule reads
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

// register adds c, whose relatedCols, sourceCols and routed are set and
// never change.
func (lc *liveClients) register(c *liveClient) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.shows.add(c.src.col.Id, c)
	for id := range c.relatedCols {
		lc.expands.add(id, c)
	}
	for id := range c.sourceCols {
		lc.reads.add(id, c)
	}
	if c.auth != nil {
		lc.users.add(userKey(c.auth), c)
		lc.signins.add(c.auth.Collection().Id, c)
	}
}

func (lc *liveClients) unregister(c *liveClient) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.shows.remove(c.src.col.Id, c)
	for id := range c.relatedCols {
		lc.expands.remove(id, c)
	}
	for id := range c.sourceCols {
		lc.reads.remove(id, c)
	}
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
func (s *server) refreshUser(rec *core.Record, deleted bool) {
	if !rec.Collection().IsAuth() {
		return
	}
	var out []*liveClient
	s.live.each(&s.live.users, userKey(rec), func(c *liveClient) {
		if c.refreshUser(rec, deleted) {
			out = append(out, c)
		}
	})
	s.lists.retire(out)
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
// reports whether c is signed out afterwards. If the database does not
// answer, c keeps its user and shows no rows until it has read the user.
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
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.userSeq != seq: // a hook brought the user
	case noAnswer(err):
		c.unsure = true
	default:
		if err != nil {
			rec = c.auth
		}
		c.setUser(rec, err != nil)
	}
	return c.tokenKey == ""
}

// userRetry is the time between two tries to read the user of a list.
var userRetry = 2 * time.Second // a test changes it

// askUser reads the user of c if the database did not answer for it before.
// If it still does not answer, c tries again later, and askUser gives an error.
func (s *server) askUser(c *liveClient) error {
	if !c.isUnsure() {
		return nil
	}
	if s.reloadUser(c) {
		s.lists.retire([]*liveClient{c})
	}
	if !c.isUnsure() {
		return nil
	}
	if c.retry == nil {
		c.retry = time.AfterFunc(userRetry, c.resyncAll)
	} else {
		c.retry.Reset(userRetry)
	}
	return errNoAnswer{}
}

func (c *liveClient) isUnsure() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.unsure
}

// refreshUser replaces c's user with rec and queues a read of the whole
// list. When rec is deleted, or its tokens are not the ones that c's user
// signed in with, it signs c out and reports that. PocketBase's broker
// replaces the user of its own clients the same way, but in a hook of its
// own that may run after the read, and a routed list is no client of it.
//
// The token key and the collection's token secret are compared as they
// were when c took its user: the app may save one record object again and
// again, so the record that c holds can be rec itself.
func (c *liveClient) refreshUser(rec *core.Record, deleted bool) (signedOut bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.userSeq++
	return c.setUser(rec, deleted)
}

// setUser is refreshUser for a caller that holds mu.
func (c *liveClient) setUser(rec *core.Record, deleted bool) (signedOut bool) {
	c.unsure = false
	if c.tokenKey == "" {
		return false
	}
	if deleted || c.tokenKey != rec.TokenKey() || c.secret != rec.Collection().AuthToken.Secret {
		c.endUser()
		return true
	}
	// A copy: what the app does to rec next is not saved yet.
	c.Set(apis.RealtimeClientAuthKey, rec.Fresh())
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

// rereadCollection reads again every open list that shows or expands col:
// its rules may have changed, and with them the rows a user may see.
func (s *server) rereadCollection(col *core.Collection) {
	s.live.each(&s.live.shows, col.Id, (*liveClient).resyncAll)
	s.live.each(&s.live.expands, col.Id, (*liveClient).resyncAll)
}
