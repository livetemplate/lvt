package lvtpb

import (
	"context"
	"errors"
	"net/http"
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

// authCookie is the cookie that holds the token, or deletes it when
// maxAge is negative. It is Secure when the app URL in PocketBase's
// settings uses https.
// TODO(livetemplate#584): replace with CookieAuthenticator.SignIn/SignOut.
func (s *server) authCookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: s.cfg.CookieName, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: strings.HasPrefix(s.app.Settings().Meta.AppURL, "https://"),
	}
}

// signOut deletes the cookie and goes to the sign-in page. It is a plain
// POST, so it works from a form on any page.
func (s *server) signOut(e *core.RequestEvent) error {
	http.SetCookie(e.Response, s.authCookie("", -1))
	return redirect(e, "/signin")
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

// SignIn checks the email and password, then the collection's auth rule.
// Collections with MFA on are refused, because lvtpb cannot ask for the
// second factor yet.
func (c *authController) SignIn(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	if col.MFA.Enabled {
		ctx.SetFlash("error", "This app needs a second sign-in step, which these pages cannot do yet.")
		return st, nil
	}
	if !col.PasswordAuth.Enabled {
		ctx.SetFlash("error", "Signing in with a password is turned off.")
		return st, nil
	}
	email := strings.TrimSpace(ctx.GetString("email"))
	rec, err := c.s.app.FindAuthRecordByEmail(col, email)
	if err != nil || !rec.ValidatePassword(ctx.GetString("password")) {
		ctx.SetFlash("error", errSignIn)
		return st, nil
	}
	if ok, _ := c.s.app.CanAccessRecord(rec, &core.RequestInfo{Method: http.MethodPost}, col.AuthRule); !ok {
		ctx.SetFlash("error", "This account cannot sign in.")
		return st, nil
	}
	return st, c.signInAs(ctx, rec)
}

// SignUp creates the account through PocketBase's validation, then signs in.
func (c *authController) SignUp(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	if col.CreateRule == nil {
		ctx.SetFlash("error", "This app does not take new accounts.")
		return st, nil
	}
	password, err := confirmedPassword(ctx)
	if err != nil {
		return st, err
	}
	rec := core.NewRecord(col)
	rec.SetEmail(strings.TrimSpace(ctx.GetString("email")))
	rec.SetPassword(password)
	if err := c.s.app.Save(rec); err != nil {
		return st, err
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
