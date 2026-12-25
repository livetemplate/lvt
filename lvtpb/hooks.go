package lvtpb

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// bindHooks ends a user's open pages when their token stops being valid: a
// new tokenKey (a password change or reset), a deleted account, or a new
// token secret or the deletion of the collection that they signed in to. The
// pages reconnect and the authenticator signs them out. It also rechecks rows
// that an update or delete may hide from a page, and keeps the user and the
// rules of the open lists current. PocketBase runs these hooks only after
// the change commits.
func (s *server) bindHooks() {
	s.app.OnRecordAfterUpdateSuccess(s.cfg.AuthCollection).BindFunc(func(e *core.RecordEvent) error {
		if e.Record.TokenKey() != e.Record.Original().TokenKey() {
			s.closeUser(e.Record.Id)
		}
		return e.Next()
	})
	s.app.OnRecordAfterDeleteSuccess(s.cfg.AuthCollection).BindFunc(func(e *core.RecordEvent) error {
		s.closeUser(e.Record.Id)
		return e.Next()
	})
	// A page that loses a row gets nothing from the broker, so the update
	// and delete hooks queue a recheck for every page that holds the row.
	// They make no queries; the page reads the row itself.
	s.app.OnModelAfterUpdateSuccess().BindFunc(func(e *core.ModelEvent) error {
		if rec := recordOf(e.Model); rec != nil {
			s.refreshUser(rec, false)
			s.recheckHolders(rec, false)
		}
		return e.Next()
	})
	// The broker sends nothing for a view, so a new record in a collection
	// that a view reads reads the view again too.
	s.app.OnModelAfterCreateSuccess().BindFunc(func(e *core.ModelEvent) error {
		if rec := recordOf(e.Model); rec != nil {
			s.recheckViews(rec)
			s.recheckRouted(rec)
		}
		return e.Next()
	})
	s.app.OnModelAfterDeleteSuccess().BindFunc(func(e *core.ModelEvent) error {
		if rec := recordOf(e.Model); rec != nil {
			s.refreshUser(rec, true)
			s.recheckHolders(rec, true)
		}
		return e.Next()
	})
	// A collection's rules decide which rows a user may see, so a changed
	// collection reads its open lists again. A new token secret ends every
	// sign-in of an auth collection, and so does deleting the collection:
	// the lists of its users read as a visitor, and their pages close.
	s.app.OnCollectionAfterUpdateSuccess().BindFunc(func(e *core.CollectionEvent) error {
		s.signOutCollection(e.Collection, false)
		if s.newSecret(e.Collection) {
			ids, err := s.signedInIDs(s.app, e.Collection)
			if err != nil {
				s.app.Logger().Error("lvtpb: close pages after a new token secret", "collection", e.Collection.Name, "error", err)
			}
			s.closeUsers(ids)
		}
		s.rereadCollection(e.Collection)
		return e.Next()
	})
	// The ids of a deleted collection's records are gone with it, so they
	// are read before the delete.
	s.app.OnCollectionDelete().BindFunc(func(e *core.CollectionEvent) error {
		ids, idsErr := s.signedInIDs(e.App, e.Collection)
		if err := e.Next(); err != nil {
			return err
		}
		if idsErr != nil {
			s.app.Logger().Error("lvtpb: close pages of a deleted collection", "collection", e.Collection.Name, "error", idsErr)
		}
		s.secrets.Delete(e.Collection.Id)
		s.closeUsers(ids)
		return nil
	})
	s.app.OnCollectionAfterDeleteSuccess().BindFunc(func(e *core.CollectionEvent) error {
		s.signOutCollection(e.Collection, true)
		return e.Next()
	})
}

// recheckHolders queues a recheck of rec for every live list that holds
// it or, for a routed list, that it can be a row of now. It queues the rows
// that point at rec for every list that expands it. A deleted record is
// dropped without a read; a row whose related record was deleted is read
// again.
func (s *server) recheckHolders(rec *core.Record, deleted bool) {
	s.recheckViews(rec)
	colID := rec.Collection().Id
	s.live.each(&s.live.shows, colID, func(c *liveClient) {
		if !deleted && c.routed && c.mayShow(rec) || c.holds(rec.Id) {
			c.signal(rec.Id, deleted)
		}
	})
	s.live.each(&s.live.expands, colID, func(c *liveClient) {
		c.signalRelated(rec.Id)
	})
}

// recheckRouted queues a recheck of the new record rec for every routed
// list that it can be a row of. The broker tells the other lists.
func (s *server) recheckRouted(rec *core.Record) {
	s.live.each(&s.live.shows, rec.Collection().Id, func(c *liveClient) {
		if c.routed && c.mayShow(rec) {
			c.signal(rec.Id, false)
		}
	})
}

// recheckViews reads again every open view that reads rec's collection.
func (s *server) recheckViews(rec *core.Record) {
	s.live.each(&s.live.reads, rec.Collection().Id, (*liveClient).resyncAll)
}

// recordOf returns the record behind m, or nil.
func recordOf(m core.Model) *core.Record {
	switch v := m.(type) {
	case *core.Record:
		return v
	case core.RecordProxy:
		return v.ProxyRecord()
	}
	return nil
}

// newSecret reports whether col's token secret is another one than the
// one that its open sign-ins were made under, and remembers it. A
// collection that nobody signed in to since the server started has no open
// sign-ins: lookupToken notes the secret before a page gets its user, and
// a page that connects while the secret changes is closed by signInEnded.
func (s *server) newSecret(col *core.Collection) bool {
	if !col.IsAuth() {
		return false
	}
	old, had := s.secrets.Swap(col.Id, col.AuthToken.Secret)
	return had && old != col.AuthToken.Secret
}

// signedInIDs returns the user ID of every record of col, as lookupToken
// gives it to a page, or none when col signs nobody in.
func (s *server) signedInIDs(app core.App, col *core.Collection) ([]string, error) {
	prefix := ""
	switch col.Name {
	case s.cfg.AuthCollection:
	case s.cfg.GuestCollection:
		prefix = s.guestPrefix()
	default:
		return nil, nil
	}
	var ids []string
	if err := app.DB().Select("id").From(col.Name).Column(&ids); err != nil {
		return nil, err
	}
	for i, id := range ids {
		ids[i] = prefix + id
	}
	return ids, nil
}

// closeUser ends every open page of the user, so each reconnects and runs
// the authenticator again.
func (s *server) closeUser(id string) { s.closeUsers([]string{id}) }

// closeUsers ends every open page of each user in ids.
func (s *server) closeUsers(ids []string) {
	if len(ids) == 0 {
		return
	}
	handlers := s.allHandlers()
	for _, id := range ids {
		topic := livetemplate.UserTopic(id)
		for _, h := range handlers {
			if err := h.Close(topic, "signed out"); err != nil {
				s.app.Logger().Error("lvtpb: close pages", "user", id, "error", err)
			}
		}
	}
}
