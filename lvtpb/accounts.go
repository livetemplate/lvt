package lvtpb

import (
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/mails"
	"github.com/livetemplate/livetemplate"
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
		http.SetCookie(e.Response, resetTokenCookie(token, 30*60))
		return redirect(e, "/reset-password")
	}
}

// resetTokenCookie holds a reset token for the reset page only, or deletes
// it when maxAge is negative.
func resetTokenCookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: resetCookie, Value: token, Path: "/reset-password", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
}

// RequestReset emails a reset link. It shows the same message whether or
// not the email has an account.
func (c *authController) RequestReset(st State, ctx *livetemplate.Context) (State, error) {
	email := strings.TrimSpace(ctx.GetString("email"))
	if rec, err := c.s.app.FindAuthRecordByEmail(c.s.cfg.AuthCollection, email); err == nil {
		if err := mails.SendRecordPasswordReset(c.s.app, rec); err != nil {
			c.s.app.Logger().Error("lvtpb: send reset email", "error", err)
		}
	}
	ctx.SetFlash("success", "If that email has an account, a link to reset the password is on its way.")
	return st, nil
}

// ResetPassword sets the new password. The new password changes the
// tokenKey, so the user's other pages sign out.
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
	if !rec.Verified() {
		rec.SetVerified(true) // the email link proves the address
	}
	if err := c.s.app.Save(rec); err != nil {
		return st, err
	}
	_ = ctx.SetCookie(resetTokenCookie("", -1))
	return st, c.signInAs(ctx, rec)
}
