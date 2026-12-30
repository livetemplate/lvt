package lvtpb

import (
	"encoding/json"
	"math"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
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
	first := func(changed func(*core.Record, *write)) *hook.Handler[*core.ModelEvent] {
		return &hook.Handler[*core.ModelEvent]{
			// Before the hooks of the app: a slow one must not keep a row on
			// the page of a user who lost it.
			Priority: math.MinInt,
			Func: func(e *core.ModelEvent) error {
				if rec := recordOf(e.Model); rec != nil {
					s.writes.Add(1)
					changed(rec, s.writeOf(rec))
				}
				return e.Next()
			},
		}
	}
	s.bindUpdates()
	s.app.OnModelAfterUpdateSuccess().Bind(first(func(rec *core.Record, by *write) {
		s.refreshUser(rec, by)
		s.recheckReaders(rec, s.updates.take(rec), by)
		s.recheckHolders(rec, false, by)
	}))
	s.app.OnModelAfterCreateSuccess().Bind(first(func(rec *core.Record, by *write) {
		s.recheckReaders(rec, nil, by)
		s.recheckRouted(rec, by)
	}))
	s.app.OnModelAfterDeleteSuccess().Bind(first(func(rec *core.Record, by *write) {
		s.refreshUser(rec, by)
		s.recheckReaders(rec, nil, by)
		s.recheckHolders(rec, true, by)
	}))
	// PocketBase does not hand the write of a page on to the hooks above, so
	// its record leads them to it.
	link := func(e *core.RecordRequestEvent) error {
		if w, ok := e.Request.Context().Value(writeKey{}).(*write); ok {
			s.writing.Store(e.Record, w)
			err := e.Next()
			if err != nil || w.tx == nil {
				s.writing.Delete(e.Record)
				return err
			}
			if w.saved, err = json.Marshal(e.Record); err != nil {
				return err
			}
			// The hooks above run at the end of the transaction, before this.
			w.tx.TxInfo().OnComplete(func(error) error {
				s.writing.Delete(e.Record)
				return nil
			})
			return nil
		}
		return e.Next()
	}
	s.app.OnRecordCreateRequest().BindFunc(link)
	s.app.OnRecordUpdateRequest().BindFunc(link)
	s.app.OnRecordDeleteRequest().BindFunc(link)
	// A collection's rules decide which rows a user may see, so a changed
	// collection reads its open lists again. A new token secret ends every
	// sign-in of an auth collection, and so does deleting the collection:
	// the lists of its users read as a visitor, and their pages close.
	s.app.OnCollectionAfterUpdateSuccess().BindFunc(func(e *core.CollectionEvent) error {
		s.signOutCollection(e.Collection, false)
		if s.newSecret(e.Collection) {
			s.closePages(signInTopic(e.Collection.Id))
		}
		s.rereadCollection(e.Collection)
		return e.Next()
	})
	s.app.OnCollectionAfterDeleteSuccess().BindFunc(func(e *core.CollectionEvent) error {
		s.signOutCollection(e.Collection, true)
		s.secrets.Delete(e.Collection.Id)
		s.closePages(signInTopic(e.Collection.Id))
		return e.Next()
	})
}

// recheckHolders queues a recheck of rec for every live list that holds
// it or, for a routed list, that it can be a row of now. It queues the rows
// that point at rec for every list that expands it. A deleted record is
// dropped without a read; a row whose related record was deleted is read
// again.
func (s *server) recheckHolders(rec *core.Record, deleted bool, by *write) {
	colID, brokerSees := rec.Collection().Id, s.brokerSees(rec)
	s.live.each(&s.live.shows, colID, func(c *liveClient) {
		if !deleted && (c.routed || !brokerSees) && c.mayShow(rec) || c.holds(rec.Id) {
			c.signal(rec.Id, deleted, by)
		}
	})
	s.live.each(&s.live.expands, colID, func(c *liveClient) {
		c.signalRelated(rec.Id, by)
	})
}

// brokerSees reports whether PocketBase's broker tells the lists of rec. It
// checks rec with the list rule that rec was loaded with. So it can leave out
// a record that a job kept while the rule changed.
func (s *server) brokerSees(rec *core.Record) bool {
	now, err := s.app.FindCachedCollectionByNameOrId(rec.Collection().Id)
	if err != nil {
		return true
	}
	was, is := rec.Collection().ListRule, now.ListRule
	return was == is || was != nil && is != nil && *was == *is
}

// recheckRouted queues a recheck of the new record rec for every routed
// list that it can be a row of. The broker tells the other lists.
func (s *server) recheckRouted(rec *core.Record, by *write) {
	brokerSees := s.brokerSees(rec)
	s.live.each(&s.live.shows, rec.Collection().Id, func(c *liveClient) {
		if (c.routed || !brokerSees) && c.mayShow(rec) {
			c.signal(rec.Id, false, by)
		}
	})
}

// recheckReaders tells every open list whose rules read rec: a view, or a
// list with a rule such as team.members.id ?= @request.auth.id. saved says
// what the update of rec changed, and is nil for a new or a deleted record.
//
// A rule that decides which rows show mostly gives the same rows as before,
// so the list looks only at their ids first.
func (s *server) recheckReaders(rec *core.Record, saved *savedFields, by *write) {
	id := rec.Collection().Id
	for _, key := range []string{id, anyCollection} {
		s.live.each(&s.live.reads, key, func(c *liveClient) {
			switch {
			case c.watch.content.concerns(id, saved):
				c.resyncAll(by)
			case c.watch.rows.concerns(id, saved):
				c.compareRows(by)
			}
		})
	}
}

// writeOf returns the write of a page that saves rec, or nil.
func (s *server) writeOf(rec *core.Record) *write {
	w, _ := s.writing.Load(rec)
	by, _ := w.(*write)
	return by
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
// a page that connects while the secret changes has no user (pageUser).
func (s *server) newSecret(col *core.Collection) bool {
	if !col.IsAuth() {
		return false
	}
	old, had := s.secrets.Swap(col.Id, col.AuthToken.Secret)
	return had && old != col.AuthToken.Secret
}

// closeUser ends every open page of the user, so each reconnects and runs
// the authenticator again.
func (s *server) closeUser(id string) { s.closePages(livetemplate.UserTopic(id)) }

// closePages ends every open page that holds topic: a user's topic, which
// each of the user's pages holds, or the topic of a sign-in collection
// (signInTopic).
func (s *server) closePages(topic string) {
	for _, h := range s.allHandlers() {
		if err := h.Close(topic, "signed out"); err != nil {
			s.app.Logger().Error("lvtpb: close pages", "topic", topic, "error", err)
		}
	}
}
