package lvtpb

import (
	"net/http"
	"strings"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/mails"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/routine"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/livetemplate/livetemplate"
	"github.com/spf13/cast"
)

const resetCookie = "lvtpb_reset"

// defaultResetLink is the link in PocketBase's default reset email, which
// opens the dashboard. lvtpb points it at its own reset page.
const defaultResetLink = "/_/#/auth/confirm-password-reset/"

// bindAccountHooks points the password reset email at /reset-password. A
// custom email template keeps its own link.
func (s *server) bindAccountHooks() {
	s.app.OnMailerRecordPasswordResetSend(s.cfg.AuthCollection).BindFunc(func(e *core.MailerRecordEvent) error {
		if token, _ := e.Meta["token"].(string); token != "" {
			e.Message.HTML = strings.ReplaceAll(e.Message.HTML,
				defaultResetLink+token, "/reset-password?token="+token)
		}
		return e.Next()
	})
}

// openResetLink moves the token of a reset link into a short-lived cookie
// and reloads the page without it, so the token is not in the page or in
// the browser history. A page's Mount cannot read the URL query.
func (s *server) openResetLink(page func(*core.RequestEvent) error) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		token := e.Request.URL.Query().Get("token")
		if e.Request.Method != http.MethodGet || token == "" {
			return page(e)
		}
		http.SetCookie(e.Response, s.resetTokenCookie(token, 30*60))
		return redirect(e, "/reset-password")
	}
}

// resetTokenCookie holds a reset token for the reset page only, or deletes
// it when maxAge is negative.
func (s *server) resetTokenCookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: resetCookie, Value: token, Path: "/reset-password", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookies(),
	}
}

// resetResendKey is PocketBase's own throttle key for reset emails, so
// this page and the REST API share one limit of one email per 2 minutes.
func resetResendKey(rec *core.Record) string {
	return "@limitPasswordResetEmail_" + rec.Collection().Id + rec.Id
}

// RequestReset emails a reset link in the background, at most once per 2
// minutes for each account. It shows the same message whether or not the
// email has an account, and the email goes out after the reply, so the
// reply time barely differs.
func (c *authController) RequestReset(st State, ctx *livetemplate.Context) (State, error) {
	ctx.SetFlash("success", "If that email has an account, a link to reset the password is on its way.")
	col, err := c.s.authCollection()
	if err != nil || !col.PasswordAuth.Enabled {
		return st, err
	}
	rec, err := c.s.app.FindAuthRecordByEmail(col, strings.TrimSpace(ctx.GetString("email")))
	if err != nil {
		return st, nil
	}
	app, key := c.s.app, resetResendKey(rec)
	first := false // GetOrSet runs the func under the store's write lock, at most once per key
	app.Store().GetOrSet(key, func() any { first = true; return struct{}{} })
	if !first {
		return st, nil
	}
	time.AfterFunc(2*time.Minute, func() { app.Store().Remove(key) })
	routine.FireAndForget(func() {
		if err := mails.SendRecordPasswordReset(app, rec); err != nil {
			app.Logger().Error("lvtpb: send reset email", "error", err)
		}
	})
	return st, nil
}

// resetProvesEmail reports whether a reset token was sent to the record's
// current email, which proves the address. PocketBase's own confirm-reset
// makes the same check before it marks the account verified: after an
// email change, the old link no longer proves the new address.
func resetProvesEmail(rec *core.Record, token string) bool {
	claims, err := security.ParseUnverifiedJWT(token)
	return err == nil && rec.Email() == cast.ToString(claims[core.TokenClaimEmail])
}

// ResetPassword sets the new password, then asks the user to sign in with
// it. It never signs in by itself: the reset link could be for an account
// that someone else owns, sent to trick this browser into using it. The new
// password changes the tokenKey, so the account's open pages sign out.
func (c *authController) ResetPassword(st State, ctx *livetemplate.Context) (State, error) {
	cookie, err := ctx.GetCookie(resetCookie)
	if err != nil {
		ctx.SetFlash("error", "Open the link in the email again.")
		return st, nil
	}
	rec, err := c.s.app.FindAuthRecordByToken(cookie.Value, core.TokenTypePasswordReset)
	if err != nil || rec.Collection().Name != c.s.cfg.AuthCollection {
		ctx.SetFlash("error", "The link has expired. Ask for a new one.")
		return st, nil
	}
	password, err := confirmedPassword(ctx)
	if err != nil {
		return st, err
	}
	rec.SetPassword(password)
	if !rec.Verified() && resetProvesEmail(rec, cookie.Value) {
		rec.SetVerified(true)
	}
	if err := c.s.app.Save(rec); err != nil {
		return st, err
	}
	c.s.app.Store().Remove(resetResendKey(rec))
	_ = ctx.SetCookie(c.s.resetTokenCookie("", -1))
	ctx.SetFlash("success", "Your password is saved. Sign in with it.")
	return st, nil
}
