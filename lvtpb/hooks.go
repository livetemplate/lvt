package lvtpb

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// bindHooks ends a user's open pages when their token stops being valid: a
// new tokenKey (a password change or reset) or a deleted account. The pages
// reconnect and the authenticator signs them out. It also rechecks rows
// that an update or delete may hide from a page. PocketBase runs these hooks
// only after the change commits.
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
		s.recheckHolders(e.Model, false)
		return e.Next()
	})
	// The broker sends nothing for a view, so a new record in a collection
	// that a view reads reads the view again too.
	s.app.OnModelAfterCreateSuccess().BindFunc(func(e *core.ModelEvent) error {
		if rec := recordOf(e.Model); rec != nil {
			s.recheckViews(rec)
		}
		return e.Next()
	})
	s.app.OnModelAfterDeleteSuccess().BindFunc(func(e *core.ModelEvent) error {
		s.recheckHolders(e.Model, true)
		return e.Next()
	})
}

// recheckHolders queues a recheck of the record behind m for every live
// page that holds it, and of the rows that point at it for every page that
// expands it. A deleted record is dropped without a read; a row whose
// related record was deleted is read again.
func (s *server) recheckHolders(m core.Model, deleted bool) {
	rec := recordOf(m)
	if rec == nil {
		return
	}
	s.recheckViews(rec)
	if !s.liveCols.has(rec.Collection().Id) {
		return // no page shows or expands this collection; most writes end here
	}
	colID := rec.Collection().Id
	for _, client := range s.app.SubscriptionsBroker().Clients() {
		c, ok := client.(*liveClient)
		if !ok {
			continue
		}
		if c.src.col.Id == colID && c.holds(rec.Id) {
			c.signal(rec.Id, deleted)
		}
		if c.relatedCols[colID] {
			c.signalRelated(rec.Id)
		}
	}
}

// recheckViews reads again every open view that reads rec's collection.
func (s *server) recheckViews(rec *core.Record) {
	colID := rec.Collection().Id
	if !s.viewCols.has(colID) {
		return // no open page shows a view of this collection
	}
	for _, client := range s.app.SubscriptionsBroker().Clients() {
		if c, ok := client.(*liveClient); ok && c.sourceCols[colID] {
			c.resyncAll()
		}
	}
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

// joinUserTopic subscribes a signed-in page to its user's topic, which is
// where closeUser reaches it.
func joinUserTopic(ctx *livetemplate.Context) error {
	if ctx.UserID() == "" {
		return nil
	}
	return ctx.Subscribe(ctx.SelfTopic())
}

func (s *server) closeUser(id string) {
	for _, h := range s.allHandlers() {
		if err := h.Close(livetemplate.UserTopic(id), "signed out"); err != nil {
			s.app.Logger().Error("lvtpb: close pages", "user", id, "error", err)
		}
	}
}
