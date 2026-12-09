package lvtpb

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// TestAudit_M3_A1_AuthRouteCountsTheCopiedClient: an in-process call to
// PocketBase's auth route that carries a visitor's RemoteAddr and headers is
// rate limited as that visitor, also behind a trusted proxy.
func TestAudit_M3_A1_AuthRouteCountsTheCopiedClient(t *testing.T) {
	for _, tc := range []struct {
		name    string
		proxied bool
		spoofed bool // a forwarded-for header that changes per request, with no trusted proxy
	}{{"direct", false, false}, {"trusted proxy", true, false}, {"untrusted forwarded-for", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			a := newAuditApp(t, "")
			st := a.Settings()
			st.RateLimits.Enabled = true
			st.RateLimits.Rules = []core.RateLimitRule{{Label: "*:authWithPassword", MaxRequests: 2, Duration: 60}}
			if tc.proxied {
				st.TrustedProxy.Headers = []string{"X-Forwarded-For"}
			}
			if err := a.Save(st); err != nil {
				t.Fatal(err)
			}
			mux := auditMux(t, a)
			signIn := func(ip string) int {
				req := httptest.NewRequest(http.MethodPost, "/api/collections/users/auth-with-password",
					strings.NewReader(`{"identity":"`+a.alice.Email()+`","password":"wrong-password"}`))
				req.Header.Set("Content-Type", "application/json")
				if tc.proxied {
					req.RemoteAddr = "127.0.0.1:0"
					req.Header.Set("X-Forwarded-For", ip)
				} else if tc.spoofed {
					// Same client each time; a forged header must not change the key.
					req.RemoteAddr = "198.51.100.7:4000"
					req.Header.Set("X-Forwarded-For", ip)
				} else {
					req.RemoteAddr = ip + ":4000"
				}
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				return rec.Code
			}
			var got []int
			for range 4 {
				got = append(got, signIn("203.0.113.1"))
			}
			if got[0] != http.StatusBadRequest || got[3] != http.StatusTooManyRequests {
				t.Errorf("one client: %v, want 400 first and 429 last", got)
			}
			code := signIn("203.0.113.2")
			if tc.spoofed && code != http.StatusTooManyRequests {
				t.Errorf("a forged forwarded-for header dodged the limit: %d, want 429", code)
			}
			if !tc.spoofed && code != http.StatusBadRequest {
				t.Errorf("another client: %d, want 400 (not limited)", code)
			}
		})
	}
}

// TestAudit_M3_Routes lists what PocketBase's auth routes answer, so the
// account pages can map each answer to a message (Phase 1 audit).
func TestAudit_M3_Routes(t *testing.T) {
	a := newAuditApp(t, "")
	users, _ := a.FindCollectionByNameOrId("users")
	t.Logf("fixture: MFA=%v OTP=%v password=%v", users.MFA.Enabled, users.OTP.Enabled, users.PasswordAuth.Enabled)
	users.MFA.Enabled = false
	_ = a.Save(users)
	mux := auditMux(t, a)
	call := func(path, auth, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, "/api/collections/users/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = "203.0.113.9:4000"
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		b := rec.Body.String()
		if len(b) > 160 {
			b = b[:160]
		}
		return rec.Code, b
	}
	log := func(what string, code int, body string) { t.Logf("%-46s %d %s", what, code, body) }
	pw := func(email, password string) (int, string) {
		return call("auth-with-password", "", `{"identity":"`+email+`","password":"`+password+`"}`)
	}

	c, b := pw(a.alice.Email(), "1234567890")
	log("password ok", c, b)
	c, b = pw(a.alice.Email(), "wrong")
	log("password wrong", c, b)
	c, b = pw("nobody@audit.test", "wrong")
	log("password unknown email", c, b)

	users.AuthRule = types.Pointer("verified = true")
	_ = a.Save(users)
	c, b = pw(a.alice.Email(), "1234567890")
	log("password, auth rule refuses", c, b)
	users.AuthRule = types.Pointer("")
	users.PasswordAuth.Enabled = false
	_ = a.Save(users)
	c, b = pw(a.alice.Email(), "1234567890")
	log("password auth turned off", c, b)
	users.PasswordAuth.Enabled = true
	users.OTP.Enabled = true
	_ = a.Save(users)

	// A3: a code request for an unknown email looks like one for a real one.
	c, b = call("request-otp", "", `{"email":"`+a.alice.Email()+`"}`)
	log("request-otp known email", c, b)
	time.Sleep(300 * time.Millisecond)
	known := len(a.TestMailer.Messages())
	c, b = call("request-otp", "", `{"email":"nobody@audit.test"}`)
	log("request-otp unknown email", c, b)
	time.Sleep(300 * time.Millisecond)
	t.Logf("emails: %d after the known request, %d after the unknown one", known, len(a.TestMailer.Messages()))
	c, b = call("auth-with-otp", "", `{"otpId":"nope","password":"123456"}`)
	log("auth-with-otp bad id", c, b)

	users.MFA.Enabled = true
	_ = a.Save(users)
	c, b = pw(a.alice.Email(), "1234567890")
	log("password with MFA on (first factor)", c, b)
	users.MFA.Enabled = false
	_ = a.Save(users)

	// Verification and R1: does confirming change the tokenKey (and so end sessions)?
	c, b = call("request-verification", "", `{"email":"`+a.alice.Email()+`"}`)
	log("request-verification", c, b)
	c, b = call("request-verification", "", `{"email":"nobody@audit.test"}`)
	log("request-verification unknown", c, b)
	before := a.alice.TokenKey()
	vtok, _ := a.alice.NewVerificationToken()
	c, b = call("confirm-verification", "", `{"token":"`+vtok+`"}`)
	log("confirm-verification", c, b)
	fresh, _ := a.FindRecordById("users", a.alice.Id)
	t.Logf("verified=%v tokenKey changed by verification=%v", fresh.Verified(), fresh.TokenKey() != before)

	atok, _ := fresh.NewAuthToken()
	c, b = call("request-email-change", atok, `{"newEmail":"alice2@audit.test"}`)
	log("request-email-change", c, b)
	c, b = call("request-email-change", "", `{"newEmail":"alice2@audit.test"}`)
	log("request-email-change signed out", c, b)
	etok, _ := fresh.NewEmailChangeToken("alice2@audit.test")
	c, b = call("confirm-email-change", "", `{"token":"`+etok+`","password":"wrong"}`)
	log("confirm-email-change wrong password", c, b)
	c, b = call("confirm-email-change", "", `{"token":"`+etok+`","password":"1234567890"}`)
	log("confirm-email-change", c, b)
	after, _ := a.FindRecordById("users", a.alice.Id)
	t.Logf("email=%s tokenKey changed by email change=%v", after.Email(), after.TokenKey() != fresh.TokenKey())
}
