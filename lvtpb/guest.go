package lvtpb

import (
	"errors"
	"fmt"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// ErrGuestNeedsHTTP is SignInGuest called where no HTTP response can carry
// the cookie: an action that came over the WebSocket, or Mount on anything
// but a page load. So sign a guest in from Mount on a page load, or from a
// form that posts over HTTP: give it lvt-form:no-intercept.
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
// Called from Mount on a page load (ctx.IsInitialMount()), it signs the
// visitor in with no tap. The cookie only counts from the next request, so
// a page that renders now shows the visitor signed out. Redirect to the
// page with ctx.Redirect instead; the next load shows the guest's rows.
// Crawlers and link previews load links too and keep no cookie, so each of
// their loads makes a guest.
//
// Collection rules tell guests from users with @request.auth.collectionName.
// Nothing deletes guests: the app does, for example in a cron job. Each post
// without a sign-in cookie makes a new guest, so two posts sent at once
// before the first answer make two; the browser keeps the last cookie.
func (p *Page) SignInGuest(ctx *livetemplate.Context) (Records, error) {
	s := p.s
	if s.cfg.GuestCollection == "" {
		return Records{}, errors.New("lvtpb: SignInGuest needs Config.GuestCollection")
	}
	if recs := p.As(ctx); recs.auth != nil {
		return recs, nil
	}
	if !ctx.IsHTTP() {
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
	// The cookie lasts as long as the guest's token, so a visitor who
	// closes the tab keeps their place; a user's cookie lasts the session.
	if err := ctx.SetCookie(s.authCookie(token, int(col.AuthToken.Duration))); err != nil {
		return Records{}, err
	}
	return Records{s: s, auth: guest, from: ctx.ConnectRequest()}, nil
}

// Me is the signed-in user or guest the Records act as, or nil, also for
// the empty Records that SignInGuest returns with an error.
func (r Records) Me() Row {
	if r.s == nil {
		return nil
	}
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
