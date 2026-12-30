package lvtpb

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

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
func (p *pageBase) SignInGuest(ctx *livetemplate.Context) (Records, error) {
	s := p.s
	if s.cfg.GuestCollection == "" {
		return Records{}, errors.New("lvtpb: SignInGuest needs Config.GuestCollection")
	}
	if recs := p.As(ctx); recs.auth != nil || recs.err != nil {
		return recs, recs.err
	}
	if !ctx.IsHTTP() {
		return Records{}, ErrGuestNeedsHTTP
	}
	col, err := s.app.FindCachedCollectionByNameOrId(s.cfg.GuestCollection)
	if err != nil {
		return Records{}, fmt.Errorf("lvtpb: guest collection: %w", err)
	}
	if inTransaction() {
		return Records{}, errors.New("lvtpb: call SignInGuest before app.RunInTransaction: it saves the guest itself")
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
	return Records{s: s, auth: guest, from: ctx.ConnectRequest(), ctx: ctx}, nil
}

// ClaimLink adds a mark to the address, with the time, on each of its two
// redirects: claimMark when it signed the visitor in, claimedMark when it
// handed the record over. A browser that keeps no cookie comes back with the
// first, and the mark stops it from being redirected for ever; the second
// does the same for a claim that did not take. A mark counts for claimTime
// only, so an address saved or shared with one still works.
const (
	claimMark   = "claim"
	claimedMark = "claimed"
	claimTime   = time.Minute
)

// ClaimLink makes the record that a page's address leads to the visitor's,
// with no tap: an order behind the QR code on its slip, or a place on a
// waiting list. Call it from Mount, after Page.Mount. holder is the ID of
// the guest that holds the record now, "" for none. On a page load by
// anyone else it signs the visitor in as a guest, if they are not one yet,
// and calls claim, which writes the new holder:
//
//	err := p.ClaimLink(ctx, order.GetString("guest"), func(guest lvtpb.Records) error {
//		order.Set("guest", guest.Me()["id"])
//		return app.Save(order)
//	})
//
// Then it redirects, so the next load's rules show the guest the record.
// The address has to be the secret: whoever opens it last holds the record,
// so a second phone takes it over, and a guest whose sign-in ran out gets it
// back as a new guest.
//
// It claims only for a browser that came back with the sign-in cookie.
// Crawlers and the link previews of messengers keep none, so sending someone
// the address takes the record from nobody.
//
// A signed-in user claims nothing, so staff can open the address too. A
// browser that keeps no cookie gets the page signed out after one redirect;
// let the page say why it shows nothing. An error from claim comes back as
// it is, without a redirect.
func (p *pageBase) ClaimLink(ctx *livetemplate.Context, holder string, claim func(guest Records) error) error {
	if !ctx.IsInitialMount() {
		return nil
	}
	here := *ctx.ConnectRequest().URL
	query := here.Query()
	marked := func(mark string) bool {
		at, err := strconv.ParseInt(query.Get(mark), 10, 64)
		return err == nil && time.Since(time.Unix(at, 0)).Abs() < claimTime
	}
	redirect := func(mark string) error {
		query.Del(claimMark)
		query.Del(claimedMark)
		if mark != "" {
			query.Set(mark, strconv.FormatInt(time.Now().Unix(), 10))
		}
		to := url.URL{Path: here.Path, RawPath: here.RawPath, RawQuery: query.Encode()}
		return ctx.Redirect(to.String(), http.StatusSeeOther)
	}

	visitor := p.As(ctx)
	switch me := visitor.auth; {
	case visitor.err != nil:
		return visitor.err
	case me == nil:
		if marked(claimMark) {
			return nil
		}
		if _, err := p.SignInGuest(ctx); err != nil {
			return err
		}
		return redirect(claimMark)
	case me.Collection().Name != p.s.cfg.GuestCollection:
		return nil
	case me.Id == holder:
		if !query.Has(claimMark) && !query.Has(claimedMark) {
			return nil
		}
		return redirect("")
	case marked(claimedMark):
		return nil
	}
	if err := claim(visitor); err != nil {
		return err
	}
	return redirect(claimedMark)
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
