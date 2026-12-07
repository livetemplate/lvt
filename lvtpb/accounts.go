package lvtpb

import (
	"fmt"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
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

// RequestReset asks PocketBase's request-password-reset route to email a
// reset link. PocketBase sends it in the background and at most once per 2
// minutes for each account. The page shows the same message whether or not
// the email has an account.
func (c *authController) RequestReset(st State, ctx *livetemplate.Context) (State, error) {
	ans, err := c.s.authRoute(ctx.Request(), "request-password-reset", nil, map[string]any{
		"email": strings.TrimSpace(ctx.GetString("email")),
	})
	if err != nil {
		return st, err
	}
	if ans.Status == http.StatusTooManyRequests {
		ctx.SetFlash("error", errTooMany)
		return st, nil
	}
	if err := ans.fieldErrors(); err != nil {
		return st, err
	}
	ctx.SetFlash("success", "If that email has an account, a link to reset the password is on its way.")
	return st, nil
}

// ResetPassword sets the new password through PocketBase's
// confirm-password-reset route, then asks the user to sign in with it. It
// never signs in by itself: the reset link could be for an account that
// someone else owns, sent to trick this browser into using it. The new
// password changes the tokenKey, so the account's open pages sign out.
func (c *authController) ResetPassword(st State, ctx *livetemplate.Context) (State, error) {
	cookie, err := ctx.GetCookie(resetCookie)
	if err != nil {
		ctx.SetFlash("error", "Open the link in the email again.")
		return st, nil
	}
	password, err := confirmedPassword(ctx)
	if err != nil {
		return st, err
	}
	ans, err := c.s.authRoute(ctx.Request(), "confirm-password-reset", nil, map[string]any{
		"token":           cookie.Value,
		"password":        password,
		"passwordConfirm": password,
	})
	if err != nil {
		return st, err
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.resetTokenCookie("", -1))
		ctx.SetFlash("success", "Your password is saved. Sign in with it.")
		return st, ctx.Redirect("/signin", http.StatusSeeOther)
	case ans.Status == http.StatusTooManyRequests:
		ctx.SetFlash("error", errTooMany)
		return st, nil
	case badField(ans, "token"):
		ctx.SetFlash("error", "The link has expired. Ask for a new one.")
		return st, nil
	}
	if err := ans.fieldErrors(); err != nil {
		return st, err
	}
	return st, fmt.Errorf("lvtpb: password reset answered %d", ans.Status)
}

// badField reports whether a 400 answer has an error for field.
func badField(ans routeAnswer, field string) bool {
	data, _ := ans.Body["data"].(map[string]any)
	_, bad := data[field]
	return ans.Status == http.StatusBadRequest && bad
}
