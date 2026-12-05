package lvtpb

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/livetemplate"
)

// errSignIn is the one message for every refused sign-in, so the page never
// tells which emails have accounts.
const errSignIn = "Wrong email or password."

// lookupToken turns a pb_auth cookie into a user ID. A token for another
// collection, such as a superuser token, is refused.
func (s *server) lookupToken(_ context.Context, token string) (string, error) {
	rec, err := s.app.FindAuthRecordByToken(token, core.TokenTypeAuth)
	if err != nil {
		return "", err
	}
	if rec.Collection().Name != s.cfg.AuthCollection {
		return "", errors.New("token is not for the auth collection")
	}
	return rec.Id, nil
}

// authRecord returns the signed-in user, or nil when nobody is signed in.
func (s *server) authRecord(userID string) *core.Record {
	if userID == "" {
		return nil
	}
	rec, err := s.app.FindRecordById(s.cfg.AuthCollection, userID)
	if err != nil {
		return nil
	}
	return rec
}

// secureCookies reports whether cookies get the Secure flag: when
// Config.SecureCookies is set or the app URL in PocketBase's settings uses
// https. An action cannot see its request yet (livetemplate#587), so
// configuration decides, not the request.
func (s *server) secureCookies() bool {
	return s.cfg.SecureCookies || strings.HasPrefix(s.app.Settings().Meta.AppURL, "https://")
}

// authCookie is the cookie that holds the token, or deletes it when
// maxAge is negative.
// TODO(https://github.com/livetemplate/livetemplate/issues/584): replace
// with CookieAuthenticator.SignIn/SignOut.
func (s *server) authCookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: s.cfg.CookieName, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookies(),
	}
}

// decoyRecord is an account of col with a random password that nobody
// knows, hashed once as PocketBase hashes real ones.
func (s *server) decoyRecord(col *core.Collection) *core.Record {
	s.decoyOnce.Do(func() {
		s.decoy = core.NewRecord(col)
		s.decoy.SetRandomPassword()
	})
	return s.decoy
}

// signOut deletes the cookie and goes to the sign-in page. It is a plain
// POST, so it works from a form on any page. Core's origin check guards the
// page actions but not this route, so it refuses a post from another site.
func (s *server) signOut(e *core.RequestEvent) error {
	if crossSite(e.Request) {
		return e.ForbiddenError("Sign out from this site.", nil)
	}
	http.SetCookie(e.Response, s.authCookie("", -1))
	return redirect(e, "/signin")
}

// crossSite reports whether r came from a page on another origin. It
// trusts the browser's Sec-Fetch-Site header, which a proxy does not
// change, and otherwise compares the Origin header with the Host.
// "same-site" also covers sibling subdomains, so it gets the Origin check.
// A request with neither header (an old browser, curl) passes.
func crossSite(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site":
		return true
	case "same-origin", "none":
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err != nil || u.Host != r.Host
}

// authCollection is the collection users sign in to.
func (s *server) authCollection() (*core.Collection, error) {
	return s.app.FindCachedCollectionByNameOrId(s.cfg.AuthCollection)
}

// confirmedPassword returns the password when both password fields match.
func confirmedPassword(ctx *livetemplate.Context) (string, error) {
	password := ctx.GetString("password")
	if password != ctx.GetString("passwordConfirm") {
		return "", livetemplate.NewFieldError("passwordConfirm", errors.New("Passwords do not match."))
	}
	return password, nil
}

// authController serves the sign-in, sign-up and password reset pages. Their
// forms use lvt-form:no-intercept, so each action runs over HTTP and can set
// the cookie.
type authController struct{ s *server }

func (c *authController) Mount(st State, ctx *livetemplate.Context) (State, error) {
	st.Auth = c.s.authRow(c.s.authRecord(ctx.UserID()))
	return st, joinUserTopic(ctx)
}

// signInRefusal returns why rec cannot sign in, or "" when it can. Every
// path that hands out a token checks it: the collection must allow
// password sign-in, have MFA off (these pages cannot ask for a second
// factor yet), and its auth rule must pass for rec.
func (s *server) signInRefusal(col *core.Collection, rec *core.Record) string {
	switch {
	case col.MFA.Enabled:
		return "This app needs a second sign-in step, which these pages cannot do yet."
	case !col.PasswordAuth.Enabled:
		return "Signing in with a password is turned off."
	}
	if ok, _ := s.app.CanAccessRecord(rec, &core.RequestInfo{Method: http.MethodPost}, col.AuthRule); !ok {
		return "This account cannot sign in."
	}
	return ""
}

// SignIn checks the email and password, then signInRefusal.
func (c *authController) SignIn(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	email := strings.TrimSpace(ctx.GetString("email"))
	rec, err := c.s.app.FindAuthRecordByEmail(col, email)
	if err != nil {
		// Compare against a throwaway hash, so an unknown email takes as
		// long as a wrong password and the timing does not tell them apart.
		rec = c.s.decoyRecord(col)
	}
	passwordOK := rec.ValidatePassword(ctx.GetString("password")) // always runs, see above
	if err != nil || !passwordOK {
		ctx.SetFlash("error", errSignIn)
		return st, nil
	}
	if why := c.s.signInRefusal(col, rec); why != "" {
		ctx.SetFlash("error", why)
		return st, nil
	}
	return st, c.signInAs(ctx, rec)
}

// SignUp creates the account through PocketBase's own create route, so
// the create rule, field validation and request hooks of the auth
// collection apply as for the REST API. It then signs in when
// signInRefusal allows it. A taken email shows PocketBase's own "must be
// unique" error, as its REST API does; sign-in and reset do not tell which
// emails have accounts.
func (c *authController) SignUp(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	password, err := confirmedPassword(ctx)
	if err != nil {
		return st, err
	}
	row, err := c.s.writeRecord(nil, http.MethodPost, col.Name, "", map[string]any{
		"email":           strings.TrimSpace(ctx.GetString("email")),
		"password":        password,
		"passwordConfirm": password,
	})
	var refused *WriteError
	if errors.As(err, &refused) {
		c.s.visitorError(err)
		msg := refused.Message
		switch refused.Status {
		case http.StatusForbidden: // no create rule: only admins add accounts
			msg = "This app does not take new accounts here."
		case http.StatusBadRequest: // the create rule refused these details
			msg = "This email cannot sign up here."
		}
		ctx.SetFlash("error", msg)
		return st, nil
	}
	if err != nil {
		return st, err
	}
	id, _ := row["id"].(string)
	if id == "" {
		return st, errors.New("The account was created, but signing in failed. Try signing in.")
	}
	rec, err := c.s.app.FindRecordById(col, id)
	if err != nil {
		return st, err
	}
	if why := c.s.signInRefusal(col, rec); why != "" {
		ctx.SetFlash("success", "Your account is ready. "+why)
		return st, nil
	}
	return st, c.signInAs(ctx, rec)
}

func (c *authController) signInAs(ctx *livetemplate.Context, rec *core.Record) error {
	token, err := rec.NewAuthToken()
	if err != nil {
		return err
	}
	if err := ctx.SetCookie(c.s.authCookie(token, 0)); err != nil {
		return err
	}
	return ctx.Redirect("/", http.StatusSeeOther)
}
