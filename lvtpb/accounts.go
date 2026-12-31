package lvtpb

import (
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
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

// opensLinks wraps the route of page so that it opens the emailed links
// that point at it.
func (s *server) opensLinks(page string, h func(*core.RequestEvent) error) func(*core.RequestEvent) error {
	if page == "signin-code" {
		return s.openCodeLink(h)
	}
	for _, l := range emailLinks {
		if l.page == page {
			return s.openLink(l, h)
		}
	}
	return h
}

// bindAccountHooks points the links in PocketBase's reset, verification
// and email change emails at lvtpb's pages, and adds a sign-in link to its
// code email. A custom email template keeps its own text; in a custom code
// email, the link {APP_URL}/signin/code?otp={OTP_ID}&code={OTP} gets the
// signature that names the account.
func (s *server) bindAccountHooks() {
	s.app.OnMailerRecordOTPSend(s.cfg.AuthCollection).BindFunc(func(e *core.MailerRecordEvent) error {
		id, _ := e.Meta["otpId"].(string)
		code, _ := e.Meta["password"].(string)
		if id == "" {
			return e.Next()
		}
		signed := html.EscapeString(s.appURL(codeLinkPath(e.Record, id, code)))
		if e.Record.Collection().OTP.EmailTemplate == defaultOTPTemplate {
			line := strings.ReplaceAll(pbOTPLine, core.EmailPlaceholderOTP, code)
			if !strings.Contains(e.Message.HTML, line) {
				e.App.Logger().Warn("lvtpb: PocketBase's code email changed, so it gets no sign-in link")
			}
			e.Message.HTML = strings.Replace(e.Message.HTML, line, line+
				"\n<p><a class=\"btn\" href=\""+signed+"\" target=\"_blank\" rel=\"noopener\">Sign in</a></p>", 1)
		} else {
			plain := s.appURL("/signin/code?otp=" + id + "&code=" + code)
			for _, p := range []string{html.EscapeString(plain), plain} {
				e.Message.HTML = strings.ReplaceAll(e.Message.HTML, p, signed)
			}
		}
		return e.Next()
	})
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

// pbOTPLine is the line of PocketBase's default code email that holds the
// code. The sign-in link goes after it.
const pbOTPLine = "<p>Your one-time password is: <strong>" + core.EmailPlaceholderOTP + "</strong></p>"

// defaultOTPTemplate is the code email of a new auth collection. PocketBase
// keeps it unexported.
var defaultOTPTemplate = core.NewAuthCollection("lvtpb").OTP.EmailTemplate

// codeLinkPath opens /signin/code with an emailed code for rec, and the
// signed email that the page names.
func codeLinkPath(rec *core.Record, otpID, code string) string {
	return "/signin/code?" + url.Values{
		"otp": {otpID}, "code": {code}, "for": {rec.Email()}, "sig": {linkSignature(rec, otpID, rec.Email())},
	}.Encode()
}

// openLink moves the token of an emailed link into a short-lived cookie
// and reloads the page without it, so the token is not in the page, the
// browser history or the Referer header. Opening the link changes nothing:
// the page has a button, because mail scanners open links.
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

// secretParams are the query parameters of the links that the account
// pages open: email links, sign-in links and the OAuth2 return.
var secretParams = []string{"token", "code", "otp", "state", "for", "sig"}

// hideSecrets removes secretParams from the address of each request after
// its route ran. PocketBase's request log, written after the route, then
// keeps no token or code. It acts on every route on purpose, PocketBase's
// own included: a code or a state in an address is a secret on any route.
// Only the log's copy changes, because the route has already run.
func hideSecrets(e *core.RequestEvent) error {
	err := e.Next()
	if q := e.Request.URL.Query(); len(q) > 0 {
		for _, p := range secretParams {
			q.Del(p)
		}
		e.Request.URL.RawQuery = q.Encode()
	}
	return err
}

// linkCookie holds the token of l for its page only, or deletes it when
// maxAge is negative.
func (s *server) linkCookie(l emailLink, token string, maxAge int) *http.Cookie {
	return s.cookie(l.cookie, token, "/"+l.page, maxAge)
}

// linkToken returns the token of l that openLink kept, or "".
func linkToken(ctx *livetemplate.Context, l emailLink) string {
	return cookieValue(ctx, l.cookie)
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
	if c.s.limited(ctx, ans) {
		return st, nil
	}
	if err := ans.fieldErrors(); err != nil {
		return st, err
	}
	c.s.flash(ctx, "success", "If that email has an account, a link to reset the password is on its way.")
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
		c.s.flash(ctx, "error", "Open the link in the email again.")
		return st, nil
	}
	password, err := c.s.confirmedPassword(ctx)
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
	if c.s.limited(ctx, ans) {
		return st, nil
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.linkCookie(resetLink, "", -1))
		c.s.flash(ctx, "success", "Your password is saved. Sign in with it.")
		return st, ctx.Redirect("/signin", http.StatusSeeOther)
	case badField(ans, "token"):
		c.s.flash(ctx, "error", "The link has expired. Ask for a new one.")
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
	auth, err := c.s.pageAccount(ctx)
	if err != nil {
		return st, err
	}
	if auth == nil {
		c.s.flash(ctx, "error", "Sign in first.")
		return st, nil
	}
	return st, c.s.sendVerification(ctx, auth.Email(), c.s.trCtx(ctx, "A verification link is on its way to %s.", auth.Email()))
}

// sendVerification asks PocketBase's request-verification route to email
// a verification link to email, and shows done.
func (s *server) sendVerification(ctx *livetemplate.Context, email, done string) error {
	ans, err := s.authRoute(ctx.Request(), "request-verification", nil, map[string]any{"email": email})
	if err != nil || s.limited(ctx, ans) {
		return err
	}
	if ans.Status != http.StatusNoContent {
		return fmt.Errorf("lvtpb: request-verification answered %d", ans.Status)
	}
	ctx.SetFlash("success", done)
	return nil
}

// ConfirmVerification verifies the email of the link's account, through
// PocketBase's confirm-verification route.
func (c *authController) ConfirmVerification(st State, ctx *livetemplate.Context) (State, error) {
	token := linkToken(ctx, verifyLink)
	if token == "" {
		c.s.flash(ctx, "error", "Open the link in the email again.")
		return st, nil
	}
	ans, err := c.s.authRoute(ctx.Request(), "confirm-verification", nil, map[string]any{"token": token})
	if err != nil {
		return st, err
	}
	if c.s.limited(ctx, ans) {
		return st, nil
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.linkCookie(verifyLink, "", -1))
		if ctx.UserID() == "" { // verified before the first sign-in
			c.s.flash(ctx, "success", "Your email is verified. Sign in.")
			return st, ctx.Redirect("/signin", http.StatusSeeOther)
		}
		c.s.flash(ctx, "success", "Your email is verified.")
		return st, ctx.Redirect("/account", http.StatusSeeOther)
	case badField(ans, "token"):
		c.s.flash(ctx, "error", "The link has expired. Ask for a new one on your account page.")
		return st, nil
	}
	return st, fmt.Errorf("lvtpb: confirm-verification answered %d", ans.Status)
}

// ChangeEmail asks PocketBase's request-email-change route to email a
// confirmation link to the new address. The email changes only when the
// user opens that link and enters their password.
func (c *authController) ChangeEmail(st State, ctx *livetemplate.Context) (State, error) {
	auth, err := c.s.pageAccount(ctx)
	if err != nil {
		return st, err
	}
	if auth == nil {
		c.s.flash(ctx, "error", "Sign in first.")
		return st, nil
	}
	newEmail := strings.TrimSpace(ctx.GetString("newEmail"))
	ans, err := c.s.authRoute(ctx.Request(), "request-email-change", auth, map[string]any{"newEmail": newEmail})
	if err != nil {
		return st, err
	}
	if c.s.limited(ctx, ans) {
		return st, nil
	}
	switch ans.Status {
	case http.StatusNoContent:
		c.s.flash(ctx, "success", "A link to confirm the change is on its way to %s.", newEmail)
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
		c.s.flash(ctx, "error", "Open the link in the email again.")
		return st, nil
	}
	ans, err := c.s.authRoute(ctx.Request(), "confirm-email-change", nil, map[string]any{
		"token":    token,
		"password": ctx.GetString("password"),
	})
	if err != nil {
		return st, err
	}
	if c.s.limited(ctx, ans) {
		return st, nil
	}
	switch {
	case ans.Status == http.StatusNoContent:
		_ = ctx.SetCookie(c.s.linkCookie(emailChangeLink, "", -1))
		_ = ctx.SetCookie(c.s.authCookie("", -1))
		if err := ctx.EndSession(); err != nil {
			return st, err
		}
		c.s.flash(ctx, "success", "Your email is changed. Sign in with the new one.")
		return st, ctx.Redirect("/signin", http.StatusSeeOther)
	case badField(ans, "token"):
		c.s.flash(ctx, "error", "The link has expired. Ask for a new one on your account page.")
		return st, nil
	case badField(ans, "password"):
		return st, livetemplate.NewFieldError("password", errors.New(c.s.trCtx(ctx, "Wrong password.")))
	}
	return st, fmt.Errorf("lvtpb: confirm-email-change answered %d", ans.Status)
}
