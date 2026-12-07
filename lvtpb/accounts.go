package lvtpb

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/hook"
	"github.com/livetemplate/livetemplate"
)

// emailLink is a link in an account email that opens a lvtpb page instead
// of PocketBase's dashboard.
type emailLink struct {
	page        string // the lvtpb page that the link opens
	defaultPath string // the start of the link in PocketBase's default email
	cookie      string // holds the link's token for the page
	mailHook    func(core.App, ...string) *hook.TaggedHook[*core.MailerRecordEvent]
}

var (
	resetLink = emailLink{"reset-password", "/_/#/auth/confirm-password-reset/", "lvtpb_reset",
		core.App.OnMailerRecordPasswordResetSend}
	verifyLink = emailLink{"confirm-verification", "/_/#/auth/confirm-verification/", "lvtpb_verify",
		core.App.OnMailerRecordVerificationSend}
	emailChangeLink = emailLink{"confirm-email-change", "/_/#/auth/confirm-email-change/", "lvtpb_email_change",
		core.App.OnMailerRecordEmailChangeSend}
	emailLinks = []emailLink{resetLink, verifyLink, emailChangeLink}
)

// emailLinkFor returns the email link that opens page, if any.
func emailLinkFor(page string) (emailLink, bool) {
	for _, l := range emailLinks {
		if l.page == page {
			return l, true
		}
	}
	return emailLink{}, false
}

// bindAccountHooks points the links in PocketBase's reset, verification
// and email change emails at lvtpb's pages. A custom email template keeps
// its own links.
func (s *server) bindAccountHooks() {
	for _, l := range emailLinks {
		l.mailHook(s.app, s.cfg.AuthCollection).BindFunc(func(e *core.MailerRecordEvent) error {
			if token, _ := e.Meta["token"].(string); token != "" {
				e.Message.HTML = strings.ReplaceAll(e.Message.HTML,
					l.defaultPath+token, "/"+l.page+"?token="+token)
			}
			return e.Next()
		})
	}
}

// openLink moves the token of an emailed link into a short-lived cookie
// and reloads the page without it, so the token is not in the page or in
// the browser history. Opening the link changes nothing: the page has a
// button, because mail scanners open links. A page's Mount cannot read the
// URL query.
func (s *server) openLink(l emailLink, page func(*core.RequestEvent) error) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		token := e.Request.URL.Query().Get("token")
		if e.Request.Method != http.MethodGet || token == "" {
			return page(e)
		}
		http.SetCookie(e.Response, s.linkCookie(l, token, 30*60))
		return redirect(e, "/"+l.page)
	}
}

// linkCookie holds the token of l for its page only, or deletes it when
// maxAge is negative.
func (s *server) linkCookie(l emailLink, token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: l.cookie, Value: token, Path: "/" + l.page, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookies(),
	}
}

// linkToken returns the token of l that openLink kept, or "".
func linkToken(ctx *livetemplate.Context, l emailLink) string {
	cookie, err := ctx.GetCookie(l.cookie)
	if err != nil {
		return ""
	}
	return cookie.Value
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
	token := linkToken(ctx, resetLink)
	if token == "" {
		ctx.SetFlash("error", "Open the link in the email again.")
		return st, nil
	}
	password, err := confirmedPassword(ctx)
	if err != nil {
		return st, err
	}
	ans, err := c.s.authRoute(ctx.Request(), "confirm-password-reset", nil, map[string]any{
		"token":           token,
		"password":        password,
		"passwordConfirm": password,
	})
	if err != nil {
		return st, err
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.linkCookie(resetLink, "", -1))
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

// SendVerification asks PocketBase's request-verification route to email
// the signed-in user a verification link.
func (c *authController) SendVerification(st State, ctx *livetemplate.Context) (State, error) {
	auth := c.s.authRecord(ctx.UserID())
	if auth == nil {
		ctx.SetFlash("error", "Sign in first.")
		return st, nil
	}
	ans, err := c.s.authRoute(ctx.Request(), "request-verification", nil, map[string]any{"email": auth.Email()})
	if err != nil {
		return st, err
	}
	if ans.Status == http.StatusTooManyRequests {
		ctx.SetFlash("error", errTooMany)
		return st, nil
	}
	if ans.Status != http.StatusNoContent {
		return st, fmt.Errorf("lvtpb: request-verification answered %d", ans.Status)
	}
	ctx.SetFlash("success", "A verification link is on its way to "+auth.Email()+".")
	return st, nil
}

// ConfirmVerification verifies the email of the link's account, through
// PocketBase's confirm-verification route.
func (c *authController) ConfirmVerification(st State, ctx *livetemplate.Context) (State, error) {
	token := linkToken(ctx, verifyLink)
	if token == "" {
		ctx.SetFlash("error", "Open the link in the email again.")
		return st, nil
	}
	ans, err := c.s.authRoute(ctx.Request(), "confirm-verification", nil, map[string]any{"token": token})
	if err != nil {
		return st, err
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.linkCookie(verifyLink, "", -1))
		ctx.SetFlash("success", "Your email is verified.")
		return st, ctx.Redirect("/account", http.StatusSeeOther)
	case ans.Status == http.StatusTooManyRequests:
		ctx.SetFlash("error", errTooMany)
		return st, nil
	case ans.Status == http.StatusBadRequest:
		ctx.SetFlash("error", "The link has expired. Ask for a new one on your account page.")
		return st, nil
	}
	return st, fmt.Errorf("lvtpb: confirm-verification answered %d", ans.Status)
}

// ChangeEmail asks PocketBase's request-email-change route to email a
// confirmation link to the new address. The email changes only when the
// user opens that link and enters their password.
func (c *authController) ChangeEmail(st State, ctx *livetemplate.Context) (State, error) {
	auth := c.s.authRecord(ctx.UserID())
	if auth == nil {
		ctx.SetFlash("error", "Sign in first.")
		return st, nil
	}
	newEmail := strings.TrimSpace(ctx.GetString("newEmail"))
	ans, err := c.s.authRoute(ctx.Request(), "request-email-change", auth, map[string]any{"newEmail": newEmail})
	if err != nil {
		return st, err
	}
	switch ans.Status {
	case http.StatusNoContent:
		ctx.SetFlash("success", "A link to confirm the change is on its way to "+newEmail+".")
		return st, nil
	case http.StatusTooManyRequests:
		ctx.SetFlash("error", errTooMany)
		return st, nil
	}
	if err := ans.fieldErrors(); err != nil {
		return st, err
	}
	return st, fmt.Errorf("lvtpb: request-email-change answered %d", ans.Status)
}

// ConfirmEmailChange changes the email through PocketBase's
// confirm-email-change route, which needs the account's password. The new
// email changes the tokenKey, so every page of the account signs out,
// this one too.
func (c *authController) ConfirmEmailChange(st State, ctx *livetemplate.Context) (State, error) {
	token := linkToken(ctx, emailChangeLink)
	if token == "" {
		ctx.SetFlash("error", "Open the link in the email again.")
		return st, nil
	}
	ans, err := c.s.authRoute(ctx.Request(), "confirm-email-change", nil, map[string]any{
		"token":    token,
		"password": ctx.GetString("password"),
	})
	if err != nil {
		return st, err
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.linkCookie(emailChangeLink, "", -1))
		_ = ctx.SetCookie(c.s.authCookie("", -1))
		ctx.SetFlash("success", "Your email is changed. Sign in with the new one.")
		return st, ctx.Redirect("/signin", http.StatusSeeOther)
	case ans.Status == http.StatusTooManyRequests:
		ctx.SetFlash("error", errTooMany)
		return st, nil
	case badField(ans, "token"):
		ctx.SetFlash("error", "The link has expired. Ask for a new one on your account page.")
		return st, nil
	case badField(ans, "password"):
		return st, livetemplate.NewFieldError("password", errors.New("Wrong password."))
	}
	return st, fmt.Errorf("lvtpb: confirm-email-change answered %d", ans.Status)
}
