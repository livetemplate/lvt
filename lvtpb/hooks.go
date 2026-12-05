package lvtpb

import (
	"encoding/json"

	"ganigeorgiev.com/pocketbase/pocketbase/apis"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/subscriptions"
	"github.com/livetemplate/livetemplate"
)

// bindHooks ends a user's open pages when their token stops being valid: a
// new tokenKey (a password change or reset) or a deleted account. The pages
// reconnect and the authenticator signs them out. It also removes rows that
// an update hides from a page. PocketBase runs these hooks only after the
// change commits.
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
	s.app.OnRecordAfterUpdateSuccess().BindFunc(func(e *core.RecordEvent) error {
		s.dropLostRows(e.Record)
		return e.Next()
	})
}

// dropLostRows sends a delete for rec to every live page that can no
// longer see it. PocketBase's broker sends an update only to clients that
// pass the list rule, so a page that just lost access to a row would
// otherwise keep showing it. A delete for a row the page never had changes
// nothing.
func (s *server) dropLostRows(rec *core.Record) {
	col := rec.Collection()
	topic := col.Name + "/*"
	var msg subscriptions.Message
	for _, client := range s.app.SubscriptionsBroker().Clients() {
		if client.Get(liveClientKey) == nil || !client.HasSubscription(topic) {
			continue
		}
		auth, _ := client.Get(apis.RealtimeClientAuthKey).(*core.Record)
		if ok, _ := s.app.CanAccessRecord(rec, requestInfo(auth), col.ListRule); ok {
			continue
		}
		if msg.Name == "" {
			data, _ := json.Marshal(Event{Action: "delete", Record: Row{"id": rec.Id}})
			msg = subscriptions.Message{Name: col.Name + "/" + rec.Id, Data: data}
		}
		// Sent in line, as PocketBase's own broadcast does, so this delete
		// cannot overtake a later update of the same row. The page's reader
		// drains the channel at once, and Send returns for a discarded client.
		client.Send(msg)
	}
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
