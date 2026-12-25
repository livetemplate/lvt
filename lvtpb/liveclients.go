package lvtpb

import (
	"sync"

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
	reads   clientSets // for a view: by a collection that its query reads
	users   clientSets // the lists of a signed-in user, by userKey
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
	s.live.each(&s.live.users, userKey(rec), func(c *liveClient) { c.refreshUser(rec, deleted) })
}

// refreshUser replaces c's user with rec, or with no user when rec is
// deleted or has another token key than the user c reads as, and queues a
// read of the whole list. PocketBase's broker replaces the user of its own
// clients the same way, but in a hook of its own that may run after the
// read, and a routed list is no client of it.
//
// The key is compared as it was when c took its user: the app may save one
// record object again and again, so the record that c holds can be rec
// itself.
func (c *liveClient) refreshUser(rec *core.Record, deleted bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.tokenKey == "":
		return
	case deleted || c.tokenKey != rec.TokenKey():
		c.tokenKey = ""
		c.Unset(apis.RealtimeClientAuthKey)
	default:
		// A copy: what the app does to rec next is not saved yet.
		c.Set(apis.RealtimeClientAuthKey, rec.Fresh())
	}
	c.all = true
	c.wake()
}

// rereadCollection reads again every open list that shows or expands col:
// its rules may have changed, and with them the rows a user may see.
func (s *server) rereadCollection(col *core.Collection) {
	s.live.each(&s.live.shows, col.Id, (*liveClient).resyncAll)
	s.live.each(&s.live.expands, col.Id, (*liveClient).resyncAll)
}
