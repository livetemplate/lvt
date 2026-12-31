package lvtpb

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/livetemplate/livetemplate"
)

// errSignIn is the one message for every refused sign-in, so the page never
// tells which emails have accounts.
const errSignIn = "Wrong email or password."

// lookupToken turns a pb_auth cookie into a user ID: the record ID of a
// user, or guestPrefix plus the record ID of a guest. A token for any other
// collection, such as a superuser token, is refused.
func (s *server) lookupToken(_ context.Context, token string) (string, error) {
	_, id, err := s.tokenRecord(token)
	return id, err
}

// tokenRecord returns the record that token signs in, as the database has
// it now, with its user ID. If the database does not answer, the token can
// still be a good one, and the error is errNoAnswer.
func (s *server) tokenRecord(token string) (*core.Record, string, error) {
	rec, err := s.app.FindAuthRecordByToken(token, core.TokenTypeAuth)
	if noAnswer(err) {
		// A bad token gives such an error too. The read of its user tells
		// the two apart.
		claims, _ := security.ParseUnverifiedJWT(token)
		id, _ := claims[core.TokenClaimId].(string)
		col, _ := claims[core.TokenClaimCollectionId].(string)
		if _, err := s.app.FindRecordById(col, id); noAnswer(err) {
			return nil, "", s.noAnswerError(err)
		}
		rec, err = s.app.FindAuthRecordByToken(token, core.TokenTypeAuth)
	}
	if err != nil {
		return nil, "", err
	}
	if !s.signsIn(rec) {
		return nil, "", errors.New("token is not for a collection that signs in")
	}
	s.secrets.LoadOrStore(rec.Collection().Id, rec.Collection().AuthToken.Secret)
	if rec.Collection().Name == s.cfg.GuestCollection {
		return rec, s.guestPrefix() + rec.Id, nil
	}
	return rec, rec.Id, nil
}

// noAnswer reports whether err comes from a database that did not answer. No
// row and no collection are answers.
func noAnswer(err error) bool { return err != nil && !errors.Is(err, sql.ErrNoRows) }

// errNoAnswer says that the database did not answer for the user of a page, so
// nobody knows if the sign-in holds. It is no reason to sign the user out.
type errNoAnswer struct{}

func (errNoAnswer) Error() string { return "The server cannot answer now. Try again in a moment." }

// Unwrap tells core that the sign-in cannot be checked now.
func (errNoAnswer) Unwrap() error { return livetemplate.ErrAuthUnavailable }

func (s *server) noAnswerError(err error) error {
	s.app.Logger().Error("lvtpb: read the user of a page", "error", err)
	return errNoAnswer{}
}

// signsIn reports whether rec is a user or a guest, the records whose
// tokens sign a visitor in.
func (s *server) signsIn(rec *core.Record) bool {
	name := rec.Collection().Name
	return name == s.cfg.AuthCollection || (s.cfg.GuestCollection != "" && name == s.cfg.GuestCollection)
}

// guestPrefix starts the user ID of a guest, so an ID names its collection
// and a user whose record ID equals a guest's can never stand in for them.
// A user's ID is a bare record ID, which has no ":", so it never has the
// prefix.
func (s *server) guestPrefix() string { return s.cfg.GuestCollection + ":" }

// signInPrefix starts the topic that the pages signed in through one
// collection hold. The rest is the collection's id in hex (see
// remountPrefix). Closing the topic ends those pages and reads no record:
// a new token secret and a deleted collection end every sign-in at once.
const signInPrefix = "lvtpb-signin/"

func signInTopic(collectionID string) string {
	return signInPrefix + hex.EncodeToString([]byte(collectionID))
}

// pageUser returns the record that the page of ctx is signed in as, as the
// database has it now, or nil for a visitor. Mount, the actions and
// Page.As all ask it who the page's user is. If the database does not answer,
// it gives an error, and the page stays signed in.
//
// A WebSocket keeps the user ID that its cookie gave it when it connected,
// and no hook can be relied on to close it when the sign-in ends: a
// connection is closable only once it is registered, which is after the
// cookie was read, and an app's controller can have a Mount of its own.
// So the cookie that opened the connection is checked each time, against
// the user's token key and the collection's token secret of that moment.
// When it no longer signs the user in, the page has no user, and the
// user's pages are closed so that each runs the authenticator again. That
// closes the user's pages on other devices too, since only a user's pages
// as a whole can be closed: a page with a cookie that still holds
// reconnects and stays signed in.
//
// The check stands in for the read of the user by ID, so it makes the
// same one query and adds the check of the token's signature.
//
// A request over HTTP was identified a moment ago and keeps no connection.
func (s *server) pageUser(ctx *livetemplate.Context) (*core.Record, error) {
	id := ctx.UserID()
	if id == "" {
		return nil, nil
	}
	r := ctx.ConnectRequest()
	if ctx.IsHTTP() || r == nil {
		return s.authRecord(id)
	}
	if c, err := r.Cookie(s.cfg.CookieName); err == nil {
		rec, recID, err := s.tokenRecord(c.Value)
		if err == nil && recID == id {
			return rec, nil
		}
		if errors.Is(err, errNoAnswer{}) {
			return nil, err
		}
	}
	s.closeUser(id)
	return nil, nil
}

// pageAccount is pageUser for the account pages: a guest has no account.
func (s *server) pageAccount(ctx *livetemplate.Context) (*core.Record, error) {
	rec, err := s.pageUser(ctx)
	if rec != nil && rec.Collection().Name != s.cfg.AuthCollection {
		return nil, nil
	}
	return rec, err
}

// holdSignIn makes the page of ctx hold the topic of the collection that
// its user signs in through, which the hooks close for a new token secret
// and for a deleted collection. The topic comes from the user ID, not from
// the user's record, so a record that cannot be read leaves no page
// without it. Mount calls it before pageUser: an end that comes before
// the topic is held fails the cookie there.
func (s *server) holdSignIn(ctx *livetemplate.Context) error {
	id := ctx.UserID()
	if id == "" {
		return nil
	}
	name := s.cfg.AuthCollection
	if s.cfg.GuestCollection != "" && strings.HasPrefix(id, s.guestPrefix()) {
		name = s.cfg.GuestCollection
	}
	col, err := s.app.FindCachedCollectionByNameOrId(name)
	if err != nil {
		return nil // the collection is gone: pageUser finds no sign-in
	}
	return ctx.Subscribe(signInTopic(col.Id))
}

// authRecord returns the signed-in user or guest, or nil when nobody is
// signed in. Pages and their writes act as this record.
func (s *server) authRecord(userID string) (*core.Record, error) {
	col, id := s.cfg.AuthCollection, userID
	if s.cfg.GuestCollection != "" {
		if guest, ok := strings.CutPrefix(userID, s.guestPrefix()); ok {
			col, id = s.cfg.GuestCollection, guest
		}
	}
	if id == "" {
		return nil, nil
	}
	rec, err := s.app.FindRecordById(col, id)
	if noAnswer(err) {
		return nil, s.noAnswerError(err)
	}
	return rec, nil // nil without such a record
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
	return s.cookie(s.cfg.CookieName, token, "/", maxAge)
}

// cookie is an HttpOnly, SameSite=Lax cookie with the Secure flag when
// secureCookies says so, or a deletion when maxAge is negative. Every
// cookie lvtpb sets is one.
func (s *server) cookie(name, value, path string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: s.secureCookies(),
	}
}

// cookieValue returns the value of the cookie name of the action's
// request, or "" (always over a WebSocket).
func cookieValue(ctx *livetemplate.Context, name string) string {
	return requestCookie(ctx.Request(), name)
}

// requestCookie returns the value of r's cookie name, or "" when r is nil.
func requestCookie(r *http.Request, name string) string {
	if r == nil {
		return ""
	}
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

// signOut deletes the cookie, ends the session of the browser and goes to the
// sign-in page. So the other tabs of the browser load again without the user.
// It is a plain POST, so it works from a form on any page. Core's origin check
// guards the page actions but not this route, so it refuses a post from
// another site.
func (s *server) signOut(e *core.RequestEvent) error {
	if s.crossSite(e.Request) {
		return e.ForbiddenError("Sign out from this site.", nil)
	}
	http.SetCookie(e.Response, s.authCookie("", -1))
	livetemplate.EndSession(e.Response, e.Request)
	return redirect(e, "/signin")
}

// crossSite reports whether r came from a page on another origin. An
// origin listed in LVT_ALLOWED_ORIGINS, which core's origin check also
// accepts, is not another origin. Otherwise it trusts the browser's
// Sec-Fetch-Site header, which a proxy does not change, and then compares
// the Origin header with the Host. "same-site" also covers sibling
// subdomains, so it gets the Origin check. Browsers send Sec-Fetch-Site only
// to https and localhost, so a page served over plain http gets the Origin
// check too. A request with neither header (an old browser, curl) passes.
func (s *server) crossSite(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin != "" && slices.Contains(s.origins, origin) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site":
		return true
	case "same-origin", "none":
		return false
	}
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
func (s *server) confirmedPassword(ctx *livetemplate.Context) (string, error) {
	password := ctx.GetString("password")
	if password != ctx.GetString("passwordConfirm") {
		return "", livetemplate.NewFieldError("passwordConfirm", errors.New(s.trCtx(ctx, "Passwords do not match.")))
	}
	return password, nil
}

// authController serves the sign-in, sign-up and password reset pages. Their
// forms use lvt-form:no-intercept, so each action runs over HTTP and can set
// the cookie.
type authController struct{ s *server }

func (c *authController) Mount(st State, ctx *livetemplate.Context) (State, error) {
	if err := c.s.holdSignIn(ctx); err != nil {
		return st, err
	}
	auth, err := c.s.pageAccount(ctx)
	if err != nil {
		return st, err
	}
	st.Auth = c.s.authRow(auth)
	c.s.setLanguage(&st, ctx.ConnectRequest())
	if col, err := c.s.authCollection(); err == nil {
		st.CodeSignIn = col.OTP.Enabled
		st.OAuth2 = oauth2Providers(col)
	}
	if r := ctx.ConnectRequest(); ctx.Action() == "" && r != nil && r.URL.Path == "/signin/code" {
		if step := signInStep(r); step.Get("code") != "" {
			st.CodeFor = c.s.linkAccount(step)
		}
	}
	return c.s.mount(st, ctx.ConnectRequest()), nil
}

// openCodeLink moves the values of an emailed sign-in link into the
// sign-in cookie and reloads /signin/code without them. Opening the link
// signs nobody in: mail scanners open links, so the page names the account
// and has a button. The page checks no code: PocketBase's auth-with-otp
// route does, with its own limit on wrong codes. A link from another
// browser works too; an MFA step that this browser started stays when the
// link is for its code.
func (s *server) openCodeLink(page func(*core.RequestEvent) error) func(*core.RequestEvent) error {
	return func(e *core.RequestEvent) error {
		q := e.Request.URL.Query()
		if e.Request.Method != http.MethodGet || q.Get("otp") == "" || q.Get("code") == "" {
			return page(e)
		}
		step := url.Values{}
		for _, k := range []string{"otp", "code", "for", "sig"} {
			step.Set(k, q.Get(k))
		}
		if old := signInStep(e.Request); old.Get("otp") == q.Get("otp") && old.Get("mfa") != "" {
			step.Set("mfa", old.Get("mfa"))
		}
		http.SetCookie(e.Response, s.signInStepCookie(step, signInStepAge))
		return redirect(e, "/signin/code")
	}
}

// linkSignature signs the email that a sign-in link names, for the OTP
// otpID, with the account's tokenKey. Only the server can make it, so a
// link that someone else built names no account; a new password or email
// changes the tokenKey and ends it.
func linkSignature(rec *core.Record, otpID, email string) string {
	mac := hmac.New(sha256.New, []byte(rec.TokenKey()))
	mac.Write([]byte(otpID + "\n" + email))
	return hex.EncodeToString(mac.Sum(nil))
}

// linkAccount returns the email that the sign-in link in step names, when
// its signature holds, or "".
func (s *server) linkAccount(step url.Values) string {
	email := step.Get("for")
	col, err := s.authCollection()
	if err != nil || email == "" {
		return ""
	}
	rec, err := s.app.FindAuthRecordByEmail(col, email)
	if err != nil || !hmac.Equal([]byte(step.Get("sig")), []byte(linkSignature(rec, step.Get("otp"), email))) {
		return ""
	}
	return email
}

// errTooMany is the message for a sign-in step that PocketBase's rate
// limit refused.
const errTooMany = "Too many attempts. Wait a minute, then try again."

// collectionRefusal is the message for a sign-in step by method (one of
// PocketBase's MFA method names) that PocketBase refused with 403. It is
// chosen from the collection's settings, not from PocketBase's message:
// the method is off, or the auth rule refused the account.
func collectionRefusal(col *core.Collection, method string) string {
	switch {
	case method == core.MFAMethodPassword && !col.PasswordAuth.Enabled:
		return "Signing in with a password is turned off."
	case method == core.MFAMethodOTP && !col.OTP.Enabled:
		return "Signing in with a code is turned off."
	case method == core.MFAMethodOAuth2 && !col.OAuth2.Enabled:
		return "Signing in with another site is turned off."
	}
	return "This account cannot sign in."
}

// SignIn signs in through PocketBase's auth-with-password route, as the
// visitor, so its rate limits, MFA, auth rule, alerts and request hooks
// apply. PocketBase answers a wrong password and an unknown email alike,
// with the same timing. When the code step of MFA came first, the sign-in
// cookie holds its mfaId, and the password finishes the sign-in.
func (c *authController) SignIn(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	email := strings.TrimSpace(ctx.GetString("email"))
	body := map[string]any{"identity": email, "password": ctx.GetString("password")}
	mfa := signInStep(ctx.Request()).Get("mfa")
	if mfa != "" {
		body["mfaId"] = mfa
	}
	ans, err := c.s.authRoute(ctx.Request(), "auth-with-password", nil, body)
	if err != nil {
		return st, err
	}
	// PocketBase refuses an expired MFA step and a wrong password alike with
	// 400. Either way the steps start over, or a stale step would refuse
	// every later password.
	if mfa != "" && ans.Status == http.StatusBadRequest {
		return st, c.s.startOver(ctx)
	}
	if sent, err := c.verifyFirst(ctx, col, ans, email, ""); sent || err != nil {
		return st, err
	}
	return st, signedIn(ctx, c.s, col, core.MFAMethodPassword, ans, errSignIn, func(mfaID string) error {
		return c.sendCode(ctx, col, email, mfaID)
	})
}

// pbAuthRuleRefusal is the message of PocketBase's 403 when the auth rule
// refuses an account. PocketBase checks the password before the rule, so
// this answer means the password was right (TestAudit_M3_Routes pins it).
const pbAuthRuleRefusal = "The request doesn't satisfy the collection requirements to authenticate."

// verifyFirst answers a password sign-in whose answer is PocketBase's
// auth-rule refusal when the rule refuses the account only because its
// email is not verified yet: it emails a verification link and says so,
// after prefix. It reports whether it did. It acts on no other 403, such as
// one from an app's own auth hook, and never checks the password itself:
// only the account's owner gets the link, and the page tells nobody else
// which emails have accounts.
func (c *authController) verifyFirst(ctx *livetemplate.Context, col *core.Collection, ans routeAnswer, email, prefix string) (bool, error) {
	if ans.Status != http.StatusForbidden || ans.str("message") != pbAuthRuleRefusal {
		return false, nil
	}
	rec, err := c.s.app.FindAuthRecordByEmail(col, email)
	if err != nil || rec.Verified() || !c.s.passesOnceVerified(rec) {
		return false, nil
	}
	return true, c.s.sendVerification(ctx, rec.Email(), c.s.trCtx(ctx, prefix)+c.s.trCtx(ctx, "Verify your email to sign in: we sent a link to %s.", rec.Email()))
}

// passesOnceVerified reports whether the auth rule would let rec sign in
// with a verified email. PocketBase checks the rule in the database, so
// this marks rec verified in a transaction that it always rolls back, with
// a plain update that runs no hooks.
func (s *server) passesOnceVerified(rec *core.Record) bool {
	ok := false
	_ = s.app.RunInTransaction(func(tx core.App) error {
		if _, err := tx.DB().Update(rec.Collection().Name, dbx.Params{"verified": true}, dbx.HashExp{"id": rec.Id}).Execute(); err != nil {
			return err
		}
		var err error
		ok, err = tx.CanAccessRecord(rec, &core.RequestInfo{}, rec.Collection().AuthRule)
		if err != nil {
			s.app.Logger().Warn("lvtpb: check the auth rule as verified", "record", rec.Id, "error", err)
		}
		return errRollback
	})
	return ok // rec itself stays unverified
}

// errRollback ends a transaction whose changes must not stay.
var errRollback = errors.New("lvtpb: roll back")

// accountReady starts each message of a sign-up that made the account.
const accountReady = "Your account is ready. "

// EmailCode emails a sign-in code through PocketBase's request-otp route.
// PocketBase answers alike for an email with no account, and sends that
// one nothing. When another method was the first of two MFA steps, the
// code finishes the sign-in.
func (c *authController) EmailCode(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	return st, c.sendCode(ctx, col, strings.TrimSpace(ctx.GetString("email")), signInStep(ctx.Request()).Get("mfa"))
}

// sendCode asks PocketBase to email a code, keeps its otpId (and the mfaId
// of a step that came first) in the sign-in cookie, and opens the code
// page. With codes off, a first MFA step must finish with another site.
func (c *authController) sendCode(ctx *livetemplate.Context, col *core.Collection, email, mfaID string) error {
	if !col.OTP.Enabled {
		switch {
		case mfaID != "" && len(oauth2Providers(col)) > 0:
			return c.s.anotherStep(ctx, mfaID)
		case mfaID != "":
			c.s.flash(ctx, "error", "This app needs a second sign-in step, which these pages cannot do: it needs sign-in codes or another site turned on.")
		default:
			c.s.flash(ctx, "error", "Signing in with a code is turned off.")
		}
		return nil
	}
	ans, err := c.s.authRoute(ctx.Request(), "request-otp", nil, map[string]any{"email": email})
	if err != nil {
		return err
	}
	if c.s.limited(ctx, ans) {
		return nil
	}
	switch {
	case ans.Status != http.StatusOK || ans.str("otpId") == "":
		if err := ans.fieldErrors(); err != nil {
			return err
		}
		return fmt.Errorf("lvtpb: request-otp answered %d", ans.Status)
	}
	step := url.Values{"otp": {ans.str("otpId")}}
	if mfaID != "" {
		step.Set("mfa", mfaID)
		c.s.flash(ctx, "success", "Enter the code we emailed you to finish signing in.")
	} else {
		c.s.flash(ctx, "success", "If that email has an account, a sign-in code is on its way.")
	}
	if err := ctx.SetCookie(c.s.signInStepCookie(step, signInStepAge)); err != nil {
		return err
	}
	return ctx.Redirect("/signin/code", http.StatusSeeOther)
}

// SignInCode signs in with the emailed code, through PocketBase's
// auth-with-otp route. When the code is the first of two MFA steps, it
// keeps the mfaId and asks for the password.
func (c *authController) SignInCode(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	step := signInStep(ctx.Request())
	if step.Get("otp") == "" {
		c.s.flash(ctx, "error", "The code has expired. Ask for a new one.")
		return st, ctx.Redirect("/signin", http.StatusSeeOther)
	}
	code := strings.TrimSpace(ctx.GetString("code"))
	fromLink := code == ""
	if fromLink {
		code = step.Get("code")
	}
	body := map[string]any{"otpId": step.Get("otp"), "password": code}
	if mfa := step.Get("mfa"); mfa != "" {
		body["mfaId"] = mfa
	}
	ans, err := c.s.authRoute(ctx.Request(), "auth-with-otp", nil, body)
	if err != nil {
		return st, err
	}
	if fromLink && ans.Status == http.StatusBadRequest {
		// The link's code was refused: show the code field again.
		for _, k := range []string{"code", "for", "sig"} {
			step.Del(k)
		}
		if err := ctx.SetCookie(c.s.signInStepCookie(step, signInStepAge)); err != nil {
			return st, err
		}
	}
	return st, signedIn(ctx, c.s, col, core.MFAMethodOTP, ans, "That code is wrong or has expired.", func(mfaID string) error {
		if err := ctx.SetCookie(c.s.signInStepCookie(url.Values{"mfa": {mfaID}}, signInStepAge)); err != nil {
			return err
		}
		c.s.flash(ctx, "success", "Now enter your password to finish signing in.")
		return ctx.Redirect("/signin", http.StatusSeeOther)
	})
}

// signedIn finishes a sign-in step by method from PocketBase's answer: the
// cookie and a redirect on success, a message on the page for a refusal.
// wrong is the message for wrong details. secondStep runs when MFA asks for
// another method, with PocketBase's mfaId.
func signedIn(ctx reply, s *server, col *core.Collection, method string, ans routeAnswer, wrong string, secondStep func(mfaID string) error) error {
	if s.limited(ctx, ans) {
		return nil
	}
	switch ans.Status {
	case http.StatusOK:
		token := ans.str("token")
		if token == "" {
			return errors.New("lvtpb: the sign-in answer has no token")
		}
		if err := ctx.SetCookie(s.authCookie(token, 0)); err != nil {
			return err
		}
		if err := ctx.SetCookie(s.signInStepCookie(nil, -1)); err != nil {
			return err
		}
		if err := ctx.EndSession(); err != nil {
			return err
		}
		return ctx.Redirect("/", http.StatusSeeOther)
	case http.StatusUnauthorized:
		if id := ans.str("mfaId"); id != "" {
			return secondStep(id)
		}
		// A 401 without an mfaId is not a sign-in answer: report it.
	case http.StatusBadRequest:
		s.flash(ctx, "error", wrong)
		return nil
	case http.StatusForbidden:
		s.flash(ctx, "error", collectionRefusal(col, method))
		return nil
	}
	return fmt.Errorf("lvtpb: sign-in answered %d", ans.Status)
}

// signInStepCookie holds the ids of a sign-in that is between steps: the
// otpId of an emailed code and the mfaId of a finished first step. The ids
// are useless without the code or the password. It lives for 10 minutes
// on the sign-in pages only, or is deleted when maxAge is negative.
func (s *server) signInStepCookie(step url.Values, maxAge int) *http.Cookie {
	return s.cookie(signInStepCookieName, step.Encode(), "/signin", maxAge)
}

const (
	signInStepCookieName = "lvtpb_signin"
	signInStepAge        = 10 * 60
)

// signInStep reads the sign-in cookie of r, or returns empty values.
func signInStep(r *http.Request) url.Values {
	step, _ := url.ParseQuery(requestCookie(r, signInStepCookieName))
	return step
}

// startOver deletes the sign-in cookie and says to sign in from the
// start. It answers a second step that PocketBase refused: the first
// step's mfaId has expired, or the second step was wrong.
func (s *server) startOver(r reply) error {
	s.flash(r, "error", "That did not work. Sign in again from the start.")
	return r.SetCookie(s.signInStepCookie(nil, -1))
}

// SignUp creates the account through PocketBase's own create route, so
// the create rule, field validation and request hooks of the auth
// collection apply as for the REST API, then signs in through the
// auth-with-password route. A taken email shows PocketBase's own "must be
// unique" error, as its REST API does; sign-in and reset do not tell which
// emails have accounts.
func (c *authController) SignUp(st State, ctx *livetemplate.Context) (State, error) {
	col, err := c.s.authCollection()
	if err != nil {
		return st, err
	}
	password, err := c.s.confirmedPassword(ctx)
	if err != nil {
		return st, err
	}
	email := strings.TrimSpace(ctx.GetString("email"))
	_, err = c.s.writeRecord(ctx.Request(), nil, http.MethodPost, col.Name, "", map[string]any{
		"email":           email,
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
		c.s.flash(ctx, "error", msg)
		return st, nil
	}
	if err != nil {
		return st, err
	}
	ans, err := c.s.authRoute(ctx.Request(), "auth-with-password", nil, map[string]any{
		"identity": email,
		"password": password,
	})
	if err != nil {
		return st, err
	}
	if ans.Status == http.StatusForbidden {
		if sent, err := c.verifyFirst(ctx, col, ans, email, accountReady); sent || err != nil {
			return st, err
		}
		ctx.SetFlash("success", c.s.trCtx(ctx, accountReady)+c.s.trCtx(ctx, collectionRefusal(col, core.MFAMethodPassword)))
		return st, nil
	}
	return st, signedIn(ctx, c.s, col, core.MFAMethodPassword, ans, c.s.trCtx(ctx, accountReady)+c.s.trCtx(ctx, "Sign in with it."), func(mfaID string) error {
		return c.sendCode(ctx, col, email, mfaID)
	})
}
