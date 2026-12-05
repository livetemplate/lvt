package lvtpb

import (
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// bindHooks ends a user's open pages when their token stops being valid: a
// new tokenKey (a password change or reset) or a deleted account. The pages
// reconnect and the authenticator signs them out. PocketBase runs these
// hooks only after the change commits.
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
