package authz

import (
	"context"
	"net/http"

	"github.com/livetemplate/livetemplate"
	"github.com/livetemplate/lvt/pkg/cookie"
)

// CookieAuthenticator implements livetemplate.Authenticator by reading
// the auth session cookie to identify the user during WebSocket setup.
// This enables ctx.UserID() to return the real authenticated user ID
// in LiveTemplate controller actions.
type CookieAuthenticator struct {
	cookieName string
	lookupFn   func(ctx context.Context, token string) (userID string, err error)
}

// NewCookieAuthenticator creates an authenticator that reads the auth session
// cookie and looks up the user ID. The lookupFn should query the tokens table
// to resolve a session token to a user ID.
//
// Example:
//
//	authz.NewCookieAuthenticator("users_token", func(ctx context.Context, token string) (string, error) {
//	    row, err := queries.GetUserToken(ctx, models.GetUserTokenParams{
//	        Token:     token,
//	        ExpiresAt: sql.NullTime{Time: time.Now(), Valid: true},
//	    })
//	    if err != nil { return "", err }
//	    if row.Context != "session" { return "", sql.ErrNoRows } // the token of a link in a mail is no login
//	    return row.UserID, nil
//	})
func NewCookieAuthenticator(cookieName string, lookupFn func(ctx context.Context, token string) (string, error)) *CookieAuthenticator {
	return &CookieAuthenticator{
		cookieName: cookieName,
		lookupFn:   lookupFn,
	}
}

// Identify returns the user ID from the auth session cookie.
// Returns "" for unauthenticated requests (no cookie or invalid token).
func (a *CookieAuthenticator) Identify(r *http.Request) (string, error) {
	token := cookie.Get(r, a.cookieName)
	if token == "" {
		return "", nil
	}
	userID, err := a.lookupFn(r.Context(), token)
	if err != nil {
		return "", nil // Invalid/expired token — treat as unauthenticated
	}
	return userID, nil
}

// GetSessionGroup returns the user ID as the session group so that
// all tabs for the same authenticated user share LiveTemplate state.
// Signed-out requests get livetemplate's anonymous group: the
// livetemplate-id cookie when it holds an "anon-" group, otherwise a fresh
// random one. A cookie set to anything else, such as a user's ID, is
// ignored, so it can't join that user's group.
func (a *CookieAuthenticator) GetSessionGroup(r *http.Request, userID string) (string, error) {
	if userID != "" {
		return userID, nil
	}
	return anonymous.GetSessionGroup(r, "")
}

var anonymous = &livetemplate.AnonymousAuthenticator{}
