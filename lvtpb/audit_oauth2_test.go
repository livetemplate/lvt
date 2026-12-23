package lvtpb

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"github.com/livetemplate/lvt/lvtpb/internal/fakeoidc"
)

// fakeOIDC runs a fakeoidc.Provider for a test.
type fakeOIDC struct {
	*httptest.Server
	*fakeoidc.Provider
}

func newFakeOIDC(t *testing.T) *fakeOIDC {
	p := fakeoidc.New()
	f := &fakeOIDC{httptest.NewServer(p), p}
	t.Cleanup(f.Close)
	return f
}

// enable turns OAuth2 on for users with f as the "oidc" provider.
func (f *fakeOIDC) enable(t *testing.T, app core.App) {
	t.Helper()
	users, err := app.FindCollectionByNameOrId("users")
	if err != nil {
		t.Fatal(err)
	}
	users.OAuth2.Enabled = true
	users.OAuth2.Providers = []core.OAuth2ProviderConfig{fakeoidc.Config(f.URL+"/authorize", f.URL)}
	if err := app.Save(users); err != nil {
		t.Fatal(err)
	}
}

// TestAudit_M3_OAuth2 pins what PocketBase's auth-methods and
// auth-with-oauth2 routes answer, which the two OAuth2 routes of lvtpb
// rely on (Phase 3 audit).
func TestAudit_M3_OAuth2(t *testing.T) {
	a := newAuditApp(t, "")
	users, _ := a.FindCollectionByNameOrId("users")
	users.MFA.Enabled = false
	users.OTP.Enabled = false
	_ = a.Save(users)
	f := newFakeOIDC(t)
	f.enable(t, a)
	mux := auditMux(t, a)
	const back = "http://app.test/signin/oauth2/return"

	type provider struct{ Name, DisplayName, State, AuthURL, CodeVerifier string }
	start := func() provider {
		t.Helper()
		code, body := auditWrite(t, mux, nil, http.MethodGet, "/api/collections/users/auth-methods", "")
		if code != http.StatusOK {
			t.Fatalf("auth-methods: %d %v", code, body)
		}
		raw, _ := json.Marshal(body["oauth2"].(map[string]any)["providers"])
		var ps []provider
		_ = json.Unmarshal(raw, &ps)
		if len(ps) != 1 {
			t.Fatalf("providers: %s", raw)
		}
		return ps[0]
	}
	// authorize follows the provider's authorize redirect and returns the
	// code and state that the browser would bring back.
	authorize := func(p provider) (code, state string) {
		t.Helper()
		if !strings.HasSuffix(p.AuthURL, "&redirect_uri=") {
			t.Fatalf("authURL does not end in an empty redirect_uri: %s", p.AuthURL)
		}
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := c.Get(p.AuthURL + url.QueryEscape(back))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		loc, _ := url.Parse(res.Header.Get("Location"))
		return loc.Query().Get("code"), loc.Query().Get("state")
	}
	exchange := func(p provider, code, verifier string, extra map[string]any) (int, map[string]any) {
		t.Helper()
		body := map[string]any{"provider": p.Name, "code": code, "codeVerifier": verifier, "redirectURL": back}
		for k, v := range extra {
			body[k] = v
		}
		raw, _ := json.Marshal(body)
		return auditWrite(t, mux, nil, http.MethodPost, "/api/collections/users/auth-with-oauth2", string(raw))
	}

	t.Run("auth-methods gives a fresh state and PKCE verifier each call", func(t *testing.T) {
		p1, p2 := start(), start()
		if p1.Name != "oidc" || p1.DisplayName != "Test ID" {
			t.Errorf("provider: %+v", p1)
		}
		if p1.State == "" || p1.CodeVerifier == "" || p1.State == p2.State || p1.CodeVerifier == p2.CodeVerifier {
			t.Errorf("state or verifier not fresh: %+v %+v", p1, p2)
		}
	})

	t.Run("a new provider account creates a verified user", func(t *testing.T) {
		f.SignInAs("sub-carol", "carol@audit.test", "Carol")
		p := start()
		code, state := authorize(p)
		if state != p.State {
			t.Fatalf("state came back as %q, want %q", state, p.State)
		}
		status, body := exchange(p, code, p.CodeVerifier, nil)
		if status != http.StatusOK || body["token"] == "" {
			t.Fatalf("exchange: %d %v", status, body)
		}
		rec, _ := body["record"].(map[string]any)
		meta, _ := body["meta"].(map[string]any)
		t.Logf("new: record=%v meta.isNew=%v", rec, meta["isNew"])
		if rec["email"] != "carol@audit.test" || rec["verified"] != true || meta["isNew"] != true {
			t.Errorf("new user: record=%v meta=%v", rec, meta)
		}
	})

	t.Run("a provider account with an existing user's email signs in as that user", func(t *testing.T) {
		f.SignInAs("sub-alice", a.alice.Email(), "Alice")
		p := start()
		code, _ := authorize(p)
		status, body := exchange(p, code, p.CodeVerifier, nil)
		rec, _ := body["record"].(map[string]any)
		if status != http.StatusOK || rec["id"] != a.alice.Id || rec["verified"] != true {
			t.Errorf("existing email: %d %v", status, body)
		}
		// Alice was unverified, so PocketBase reset her password: whoever
		// made the account before her may have chosen it.
		alice, _ := a.FindRecordById("users", a.alice.Id)
		if alice.ValidatePassword("1234567890") {
			t.Errorf("an unverified account linked by email kept its password")
		}
	})

	t.Run("a wrong code verifier is refused with 400", func(t *testing.T) {
		f.SignInAs("sub-alice", a.alice.Email(), "Alice")
		p := start()
		code, _ := authorize(p)
		status, body := exchange(p, code, start().CodeVerifier, nil)
		if status != http.StatusBadRequest {
			t.Errorf("wrong verifier: %d %v", status, body)
		}
		t.Logf("wrong verifier: %v", body["message"])
	})

	t.Run("a used code is refused with 400", func(t *testing.T) {
		f.SignInAs("sub-alice", a.alice.Email(), "Alice")
		p := start()
		code, _ := authorize(p)
		if status, _ := exchange(p, code, p.CodeVerifier, nil); status != http.StatusOK {
			t.Fatalf("first exchange: %d", status)
		}
		if status, _ := exchange(p, code, p.CodeVerifier, nil); status != http.StatusBadRequest {
			t.Errorf("replayed code: %d, want 400", status)
		}
	})

	t.Run("with MFA on, OAuth2 is a first step and a password finishes it", func(t *testing.T) {
		users, _ := a.FindCollectionByNameOrId("users")
		users.MFA.Enabled = true
		_ = a.Save(users)
		t.Cleanup(func() { users.MFA.Enabled = false; _ = a.Save(users) })
		dave := core.NewRecord(users)
		dave.SetEmail("dave@audit.test")
		dave.Set("username", "dave")
		dave.SetPassword("1234567890")
		dave.SetVerified(true)
		if err := a.Save(dave); err != nil {
			t.Fatal(err)
		}
		f.SignInAs("sub-dave", dave.Email(), "Dave")
		p := start()
		code, _ := authorize(p)
		status, body := exchange(p, code, p.CodeVerifier, nil)
		mfa, _ := body["mfaId"].(string)
		if status != http.StatusUnauthorized || mfa == "" {
			t.Fatalf("OAuth2 first: %d %v, want 401 with mfaId", status, body)
		}
		status, body = auditWrite(t, mux, nil, http.MethodPost, "/api/collections/users/auth-with-password",
			`{"identity":"`+dave.Email()+`","password":"1234567890","mfaId":"`+mfa+`"}`)
		if status != http.StatusOK {
			t.Errorf("password second: %d %v", status, body)
		}

		// And the other order: a password first, OAuth2 second.
		status, body = auditWrite(t, mux, nil, http.MethodPost, "/api/collections/users/auth-with-password",
			`{"identity":"`+dave.Email()+`","password":"1234567890"}`)
		mfa, _ = body["mfaId"].(string)
		if status != http.StatusUnauthorized || mfa == "" {
			t.Fatalf("password first: %d %v", status, body)
		}
		p = start()
		code, _ = authorize(p)
		if status, body = exchange(p, code, p.CodeVerifier, map[string]any{"mfaId": mfa}); status != http.StatusOK {
			t.Errorf("OAuth2 second: %d %v", status, body)
		}

		// A different provider account cannot finish someone else's MFA.
		status, body = auditWrite(t, mux, nil, http.MethodPost, "/api/collections/users/auth-with-password",
			`{"identity":"`+dave.Email()+`","password":"1234567890"}`)
		mfa, _ = body["mfaId"].(string)
		f.SignInAs("sub-bob", a.bob.Email(), "Bob")
		p = start()
		code, _ = authorize(p)
		status, body = exchange(p, code, p.CodeVerifier, map[string]any{"mfaId": mfa})
		t.Logf("other account finishing MFA: %d %v", status, body)
		if status == http.StatusOK {
			if rec, _ := body["record"].(map[string]any); rec["id"] == dave.Id {
				t.Errorf("bob's provider account finished dave's MFA")
			}
		}
	})

	t.Run("OAuth2 off is refused with 403", func(t *testing.T) {
		users, _ := a.FindCollectionByNameOrId("users")
		users.OAuth2.Enabled = false
		_ = a.Save(users)
		t.Cleanup(func() { users.OAuth2.Enabled = true; _ = a.Save(users) })
		status, _ := exchange(provider{Name: "oidc"}, "x", "y", nil)
		if status != http.StatusForbidden {
			t.Errorf("OAuth2 off: %d, want 403", status)
		}
		code, body := auditWrite(t, mux, nil, http.MethodGet, "/api/collections/users/auth-methods", "")
		if code != http.StatusOK || body["oauth2"].(map[string]any)["enabled"] != false {
			t.Errorf("auth-methods with OAuth2 off: %v", body["oauth2"])
		}
	})
}
