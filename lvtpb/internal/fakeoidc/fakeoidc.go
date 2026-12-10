// Package fakeoidc is an OpenID Connect provider for lvtpb's tests. Its
// authorize page signs in at once as the account that SignInAs set and
// redirects back with a code. Its token endpoint checks the PKCE verifier
// and the redirect URL, as a real provider does.
package fakeoidc

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/security"
)

// Config is PocketBase's "oidc" provider config for a Provider whose
// authorize page the browser opens at authURL, and whose token and
// userinfo endpoints PocketBase reaches at base.
func Config(authURL, base string) core.OAuth2ProviderConfig {
	return core.OAuth2ProviderConfig{
		Name: "oidc", ClientId: "test-client", ClientSecret: "test-secret", DisplayName: "Test ID",
		AuthURL: authURL, TokenURL: base + "/token", UserInfoURL: base + "/userinfo",
	}
}

// Provider serves /authorize, /token and /userinfo under any path prefix.
type Provider struct {
	mu     sync.Mutex
	user   map[string]any            // what userinfo answers for the next sign-in
	codes  map[string]url.Values     // code -> the query of its authorize request
	tokens map[string]map[string]any // access token -> account
	n      int
}

// New returns a provider with no account: authorize refuses until SignInAs.
func New() *Provider {
	return &Provider{codes: map[string]url.Values{}, tokens: map[string]map[string]any{}}
}

// SignInAs sets the account that the next authorize signs in, with a
// verified email.
func (p *Provider) SignInAs(sub, email, name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.user = map[string]any{"sub": sub, "email": email, "email_verified": true, "name": name}
}

func (p *Provider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/authorize"):
		p.authorize(w, r)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/token"):
		p.token(w, r)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/userinfo"):
		p.userinfo(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	back, err := url.Parse(q.Get("redirect_uri"))
	if err != nil || back.Scheme == "" {
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	p.n++
	code := "code-" + strconv.Itoa(p.n)
	p.codes[code] = q
	p.mu.Unlock()
	bq := back.Query()
	bq.Set("code", code)
	bq.Set("state", q.Get("state"))
	back.RawQuery = bq.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	p.mu.Lock()
	defer p.mu.Unlock()
	code := r.Form.Get("code")
	q, ok := p.codes[code]
	delete(p.codes, code)
	switch {
	case !ok || p.user == nil:
		http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
		return
	case security.S256Challenge(r.Form.Get("code_verifier")) != q.Get("code_challenge"):
		http.Error(w, `{"error":"invalid_grant","error_description":"code_verifier"}`, http.StatusBadRequest)
		return
	case r.Form.Get("redirect_uri") != q.Get("redirect_uri"):
		http.Error(w, `{"error":"invalid_grant","error_description":"redirect_uri"}`, http.StatusBadRequest)
		return
	}
	token := "access-" + code
	p.tokens[token] = p.user
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": token, "token_type": "Bearer", "expires_in": 3600})
}

func (p *Provider) userinfo(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	u, ok := p.tokens[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	p.mu.Unlock()
	if !ok {
		http.Error(w, "unknown token", http.StatusUnauthorized)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(u)
}
