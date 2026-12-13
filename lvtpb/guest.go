package lvtpb

import (
	"errors"
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// ErrGuestNeedsHTTP is SignInGuest called from an action that came over the
// WebSocket. A WebSocket cannot set a cookie, so the form that signs a guest
// in posts over HTTP: give it lvt-form:no-intercept.
var ErrGuestNeedsHTTP = errors.New("lvtpb: SignInGuest sets the sign-in cookie, so its form must post over HTTP: add lvt-form:no-intercept to the form")

// SignInGuest signs the visitor in as a guest: a record in
// Config.GuestCollection with no email and a random password, and the same
// sign-in cookie a user gets. A visitor who is already signed in, as a guest
// or a user, stays as they are.
//
// It returns Records that act as that visitor right away; Page.As acts as
// them from their next request on, once the browser sends the cookie:
//
//	recs, err := p.SignInGuest(ctx)
//	if err != nil { return st, err }
//	_, err = recs.Create("tickets", map[string]any{"guest": recs.Me()["id"]})
//
// Collection rules tell guests from users with @request.auth.collectionName.
// Nothing deletes guests: the app does, for example in a cron job.
func (p *Page) SignInGuest(ctx *livetemplate.Context) (Records, error) {
	s := p.s
	if s.cfg.GuestCollection == "" {
		return Records{}, errors.New("lvtpb: SignInGuest needs Config.GuestCollection")
	}
	if auth := s.authRecord(ctx.UserID()); auth != nil {
		return Records{s: s, auth: auth, from: ctx.ConnectRequest()}, nil
	}
	if ctx.Request() == nil {
		return Records{}, ErrGuestNeedsHTTP
	}
	col, err := s.app.FindCachedCollectionByNameOrId(s.cfg.GuestCollection)
	if err != nil {
		return Records{}, fmt.Errorf("lvtpb: guest collection: %w", err)
	}
	guest := core.NewRecord(col)
	guest.SetRandomPassword()
	if err := s.app.Save(guest); err != nil {
		return Records{}, fmt.Errorf("lvtpb: create guest: %w", err)
	}
	token, err := guest.NewAuthToken()
	if err != nil {
		return Records{}, fmt.Errorf("lvtpb: guest token: %w", err)
	}
	if err := ctx.SetCookie(s.authCookie(token, 0)); err != nil {
		return Records{}, err
	}
	return Records{s: s, auth: guest, from: ctx.ConnectRequest()}, nil
}

// Me is the signed-in user or guest the Records act as, or nil.
func (r Records) Me() Row {
	return r.s.authRow(r.auth)
}

// checkGuests stops the app at start when Config.GuestCollection cannot
// hold guests: it must be an auth collection other than AuthCollection,
// and its email field must not be required, since guests have none.
func (s *server) checkGuests() error {
	name := s.cfg.GuestCollection
	if name == "" {
		return nil
	}
	if name == s.cfg.AuthCollection {
		return fmt.Errorf("Config.GuestCollection %q is the AuthCollection; guests need a collection of their own", name)
	}
	col, err := s.app.FindCachedCollectionByNameOrId(name)
	if err != nil {
		return fmt.Errorf("Config.GuestCollection %q: no such collection; create it in a migration", name)
	}
	if !col.IsAuth() {
		return fmt.Errorf("Config.GuestCollection %q is a %s collection; it must be an auth collection", name, col.Type)
	}
	if f, ok := col.Fields.GetByName(core.FieldNameEmail).(*core.EmailField); ok && f.Required {
		return fmt.Errorf("Config.GuestCollection %q requires an email; guests have none, so make the email field optional", name)
	}
	return nil
}

// signInCollections are the collections whose tokens sign a visitor in:
// the users' and, when set, the guests'.
func (s *server) signInCollections() []string {
	if s.cfg.GuestCollection == "" {
		return []string{s.cfg.AuthCollection}
	}
	return []string{s.cfg.AuthCollection, s.cfg.GuestCollection}
}
