package lvtpb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/auth"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
	"github.com/livetemplate/livetemplate"
)

// OAuth2Provider is a site that the sign-in page offers to sign in with.
type OAuth2Provider struct {
	Name        string // PocketBase's name of the provider, such as "google"
	DisplayName string // such as "Google"
}

const (
	oauth2CookieName = "lvtpb_oauth2"
	oauth2Path       = "/signin/oauth2"
	oauth2ReturnPath = oauth2Path + "/return"
)

// oauth2Providers returns the providers that the dashboard turned on for
// col. Apple is left out: it returns with a cross-site POST, which does not
// carry lvtpb's SameSite=Lax cookie with the state.
func oauth2Providers(col *core.Collection) []OAuth2Provider {
	if !col.OAuth2.Enabled {
		return nil
	}
	var out []OAuth2Provider
	for _, c := range col.OAuth2.Providers {
		if c.Name == auth.NameApple {
			continue
		}
		p, err := c.InitProvider()
		if err != nil {
			continue // auth-methods skips it too
		}
		name := p.DisplayName()
		if name == "" {
			name = c.Name
		}
		out = append(out, OAuth2Provider{Name: c.Name, DisplayName: name})
	}
	return out
}

// oauth2ReturnURL is where the provider sends the browser back. It comes
// from the app URL in PocketBase's settings, not from the request, because
// the provider accepts only the URL registered with it.
func (s *server) oauth2ReturnURL() string {
	return s.appURL(oauth2ReturnPath)
}

// appURL is path on the app URL of PocketBase's settings.
func (s *server) appURL(path string) string {
	return strings.TrimSuffix(s.app.Settings().Meta.AppURL, "/") + path
}

// startOAuth2 sends the browser to the provider's sign-in page. It asks
// PocketBase's auth-methods route for the provider's URL with a fresh state
// and PKCE verifier, and keeps both in a cookie for the return.
func (s *server) startOAuth2(e *core.RequestEvent) error {
	if s.crossSite(e.Request) {
		return e.ForbiddenError("Sign in from this site.", nil)
	}
	r := newRouteReply(e)
	col, err := s.authCollection()
	if err != nil {
		return err
	}
	name := e.Request.PathValue("provider")
	if !slices.ContainsFunc(oauth2Providers(col), func(p OAuth2Provider) bool { return p.Name == name }) {
		s.flash(r, "error", "Signing in with that site is turned off.")
		return r.send()
	}
	status, raw, err := s.serveRoute(e.Request, nil, http.MethodGet, s.authPath("auth-methods"), nil, "")
	if err != nil {
		return err
	}
	if s.limited(r, routeAnswer{Status: status}) {
		return r.send()
	}
	if status != http.StatusOK {
		return fmt.Errorf("lvtpb: auth-methods answered %d", status)
	}
	var methods struct {
		OAuth2 struct {
			Providers []struct{ Name, State, AuthURL, CodeVerifier string }
		}
	}
	if err := json.Unmarshal(raw, &methods); err != nil {
		return err
	}
	for _, p := range methods.OAuth2.Providers {
		if p.Name == name {
			saved := url.Values{"provider": {p.Name}, "state": {p.State}, "verifier": {p.CodeVerifier}}
			http.SetCookie(e.Response, s.cookie(oauth2CookieName, saved.Encode(), oauth2Path, signInStepAge))
			return e.Redirect(http.StatusSeeOther, p.AuthURL+url.QueryEscape(s.oauth2ReturnURL()))
		}
	}
	return fmt.Errorf("lvtpb: auth-methods does not list the provider %q", name)
}

// finishOAuth2 is where the provider sends the browser back. The state in
// the URL must match the one in the cookie, so only the browser that
// started the sign-in can finish it. Then PocketBase's auth-with-oauth2
// route signs in, as the visitor, so its rate limits, MFA, auth rule and
// request hooks apply. The route is not checked with crossSite: the
// provider's site sends the browser here.
func (s *server) finishOAuth2(e *core.RequestEvent) error {
	r := newRouteReply(e)
	saved, _ := url.ParseQuery(requestCookie(e.Request, oauth2CookieName))
	http.SetCookie(e.Response, s.cookie(oauth2CookieName, "", oauth2Path, -1))
	q := e.Request.URL.Query()
	switch {
	case saved.Get("state") == "" || !security.Equal(q.Get("state"), saved.Get("state")):
		s.flash(r, "error", "That sign-in did not start in this browser, or it took too long. Try again.")
		return r.send()
	case q.Get("error") != "" || q.Get("code") == "":
		s.flash(r, "error", "Signing in with that site did not finish. Try again.")
		return r.send()
	}
	col, err := s.authCollection()
	if err != nil {
		return err
	}
	body := map[string]any{
		"provider":     saved.Get("provider"),
		"code":         q.Get("code"),
		"codeVerifier": saved.Get("verifier"),
		"redirectURL":  s.oauth2ReturnURL(),
	}
	mfa := signInStep(e.Request).Get("mfa")
	if mfa != "" {
		body["mfaId"] = mfa
	}
	ans, err := s.authRoute(e.Request, "auth-with-oauth2", nil, body)
	if err != nil {
		return err
	}
	if ans.Status == http.StatusBadRequest {
		s.app.Logger().Warn("lvtpb: OAuth2 sign-in refused", "provider", saved.Get("provider"), "message", ans.str("message"))
		// With a first step pending, the 400 may be its expired mfaId, so the
		// steps start over, as for a password; otherwise signedIn says so.
		if mfa != "" {
			if err := s.startOver(r); err != nil {
				return err
			}
			return r.send()
		}
	}
	err = signedIn(r, s, col, core.MFAMethodOAuth2, ans, "Signing in with that site did not work. Try again.", func(mfaID string) error {
		return s.anotherStep(r, mfaID)
	})
	if err != nil {
		return err
	}
	return r.send()
}

// anotherStep keeps the mfaId of a finished first sign-in step and sends
// the browser to the sign-in page for a second one, by another method.
func (s *server) anotherStep(r reply, mfaID string) error {
	if err := r.SetCookie(s.signInStepCookie(url.Values{"mfa": {mfaID}}, signInStepAge)); err != nil {
		return err
	}
	s.flash(r, "success", "One more step: sign in another way below to finish.")
	return r.Redirect("/signin", http.StatusSeeOther)
}

// reply is what a sign-in step answers through: a page action's
// *livetemplate.Context, or a routeReply on a plain route.
type reply interface {
	SetCookie(*http.Cookie) error
	SetFlash(key, message string, opts ...livetemplate.FlashOption)
	Redirect(url string, code int) error
	EndSession() error
}

// routeReply answers a plain route as a page action answers. Redirect only
// records where to go; send then redirects there, or to the sign-in page,
// and the flash messages reach that page.
type routeReply struct {
	e     *core.RequestEvent
	flash map[string]string
	to    string
}

func newRouteReply(e *core.RequestEvent) *routeReply {
	return &routeReply{e: e, flash: map[string]string{}, to: "/signin"}
}

func (r *routeReply) SetCookie(c *http.Cookie) error {
	http.SetCookie(r.e.Response, c)
	return nil
}

func (r *routeReply) EndSession() error {
	livetemplate.EndSession(r.e.Response, r.e.Request)
	return nil
}

func (r *routeReply) SetFlash(key, message string, _ ...livetemplate.FlashOption) {
	r.flash[key] = message
}

func (r *routeReply) Redirect(to string, _ int) error {
	r.to = to
	return nil
}

func (r *routeReply) send() error {
	livetemplate.SetFlashCookie(r.e.Response, r.flash)
	return redirect(r.e, r.to)
}
