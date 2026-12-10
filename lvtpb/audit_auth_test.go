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

// TestAudit_M3_Routes pins what PocketBase's auth routes answer, which the
// account pages map to messages (Phase 1 audit). A PocketBase upgrade that
// changes an answer fails here.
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
	expect := func(what string, want, code int, body string) {
		t.Helper()
		t.Logf("%-46s %d %s", what, code, body)
		if code != want {
			t.Errorf("%s: status %d, want %d", what, code, want)
		}
	}
	pw := func(email, password string) (int, string) {
		return call("auth-with-password", "", `{"identity":"`+email+`","password":"`+password+`"}`)
	}

	c, b := pw(a.alice.Email(), "1234567890")
	expect("password ok", 200, c, b)
	c, b = pw(a.alice.Email(), "wrong")
	expect("password wrong", 400, c, b)
	wrongBody := b
	c, b = pw("nobody@audit.test", "wrong")
	expect("password unknown email", 400, c, b)
	if b != wrongBody {
		t.Errorf("an unknown email answers differently from a wrong password: %s vs %s", b, wrongBody)
	}

	users.AuthRule = types.Pointer("verified = true")
	_ = a.Save(users)
	c, b = pw(a.alice.Email(), "1234567890")
	expect("password, auth rule refuses", 403, c, b)
	if !strings.Contains(b, pbAuthRuleRefusal) {
		t.Errorf("the auth rule's refusal no longer says %q, which verifyFirst relies on: %s", pbAuthRuleRefusal, b)
	}
	c, b = pw(a.alice.Email(), "wrong")
	expect("wrong password, auth rule refuses", 400, c, b)
	users.AuthRule = types.Pointer("")
	users.PasswordAuth.Enabled = false
	_ = a.Save(users)
	c, b = pw(a.alice.Email(), "1234567890")
	expect("password auth turned off", 403, c, b)
	users.PasswordAuth.Enabled = true
	users.OTP.Enabled = true
	_ = a.Save(users)

	// A3: a code request for an unknown email looks like one for a real one.
	c, b = call("request-otp", "", `{"email":"`+a.alice.Email()+`"}`)
	expect("request-otp known email", 200, c, b)
	for deadline := time.Now().Add(5 * time.Second); len(a.TestMailer.Messages()) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
	}
	known := len(a.TestMailer.Messages())
	if known != 1 {
		t.Errorf("a code request for a known email sent %d emails, want 1", known)
	}
	c, b = call("request-otp", "", `{"email":"nobody@audit.test"}`)
	expect("request-otp unknown email", 200, c, b)
	time.Sleep(300 * time.Millisecond) // the email would go out in the background
	if n := len(a.TestMailer.Messages()); n != known {
		t.Errorf("a code request for an unknown email sent an email (%d, was %d)", n, known)
	}
	c, b = call("auth-with-otp", "", `{"otpId":"nope","password":"123456"}`)
	expect("auth-with-otp bad id", 400, c, b)

	users.MFA.Enabled = true
	_ = a.Save(users)
	c, b = pw(a.alice.Email(), "1234567890")
	expect("password with MFA on (first factor)", 401, c, b)
	if !strings.Contains(b, `"mfaId"`) {
		t.Errorf("the first MFA step has no mfaId: %s", b)
	}
	users.MFA.Enabled = false
	_ = a.Save(users)

	// Verification and R1: does confirming change the tokenKey (and so end sessions)?
	c, b = call("request-verification", "", `{"email":"`+a.alice.Email()+`"}`)
	expect("request-verification", 204, c, b)
	c, b = call("request-verification", "", `{"email":"nobody@audit.test"}`)
	expect("request-verification unknown", 204, c, b)
	before := a.alice.TokenKey()
	vtok, _ := a.alice.NewVerificationToken()
	c, b = call("confirm-verification", "", `{"token":"`+vtok+`"}`)
	expect("confirm-verification", 204, c, b)
	fresh, _ := a.FindRecordById("users", a.alice.Id)
	if !fresh.Verified() || fresh.TokenKey() != before {
		t.Errorf("after verification: verified=%v, tokenKey changed=%v; want true, false", fresh.Verified(), fresh.TokenKey() != before)
	}

	atok, _ := fresh.NewAuthToken()
	c, b = call("request-email-change", atok, `{"newEmail":"alice2@audit.test"}`)
	expect("request-email-change", 204, c, b)
	c, b = call("request-email-change", "", `{"newEmail":"alice2@audit.test"}`)
	expect("request-email-change signed out", 401, c, b)
	etok, _ := fresh.NewEmailChangeToken("alice2@audit.test")
	c, b = call("confirm-email-change", "", `{"token":"`+etok+`","password":"wrong"}`)
	expect("confirm-email-change wrong password", 400, c, b)
	c, b = call("confirm-email-change", "", `{"token":"`+etok+`","password":"1234567890"}`)
	expect("confirm-email-change", 204, c, b)
	after, _ := a.FindRecordById("users", a.alice.Id)
	if after.Email() != "alice2@audit.test" || after.TokenKey() == fresh.TokenKey() {
		t.Errorf("after the email change: email=%s, tokenKey changed=%v; want alice2@audit.test, true", after.Email(), after.TokenKey() != fresh.TokenKey())
	}
}
