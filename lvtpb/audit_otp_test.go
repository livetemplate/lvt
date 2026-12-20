package lvtpb

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// otpAuditApp is an audit app whose users sign in with emailed codes,
// with template as the code email's body unless it is "".
func otpAuditApp(t *testing.T, template string) *auditApp {
	t.Helper()
	a := newAuditApp(t, "")
	users, _ := a.FindCollectionByNameOrId("users")
	users.OTP.Enabled = true
	if template != "" {
		users.OTP.EmailTemplate.Body = template
	}
	if err := a.Save(users); err != nil {
		t.Fatal(err)
	}
	return a
}

// requestOTP posts to PocketBase's request-otp route and returns the otpId.
func requestOTP(t *testing.T, a *auditApp, email string) string {
	t.Helper()
	status, out := auditWrite(t, auditMux(t, a), nil, http.MethodPost, "/api/collections/users/request-otp", `{"email":"`+email+`"}`)
	if status != http.StatusOK {
		t.Fatalf("request-otp answered %d: %v", status, out)
	}
	id, _ := out["otpId"].(string)
	return id
}

// waitFor polls cond for up to 5 seconds: PocketBase sends OTP emails in
// the background.
func waitFor(cond func() bool) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// TestAudit_OTPMail pins what an app can do with PocketBase's OTP email:
// the template fills the otpId and the code, a hook that stops the mail
// keeps the OTP, and a request hook can give an unknown email a record.
func TestAudit_OTPMail(t *testing.T) {
	t.Run("template placeholders", func(t *testing.T) {
		a := otpAuditApp(t, `<a href="{APP_URL}/x?otp={OTP_ID}&code={OTP}">go</a>`)
		var meta map[string]any
		a.OnMailerRecordOTPSend().BindFunc(func(e *core.MailerRecordEvent) error {
			meta = e.Meta
			return e.Next()
		})
		id := requestOTP(t, a, a.alice.Email())
		if !waitFor(func() bool { return len(a.TestMailer.Messages()) == 1 }) {
			t.Fatal("no OTP email")
		}
		html := a.TestMailer.Messages()[0].HTML
		code, _ := meta["password"].(string)
		if meta["otpId"] != id || code == "" || !strings.Contains(html, "otp="+id+"&code="+code) {
			t.Errorf("the email does not hold the otpId and the code: meta=%v html=%s", meta, html)
		}
	})

	t.Run("the default email holds the code line", func(t *testing.T) {
		if body := defaultOTPTemplate().Body; !strings.Contains(body, pbOTPLine) {
			t.Errorf("PocketBase's default code email no longer holds %q, so it gets no sign-in link:\n%s", pbOTPLine, body)
		}
	})

	t.Run("a stopped mail keeps the OTP", func(t *testing.T) {
		a := otpAuditApp(t, "")
		stopped := make(chan struct{}, 1)
		a.OnMailerRecordOTPSend().BindFunc(func(e *core.MailerRecordEvent) error {
			stopped <- struct{}{}
			return nil
		})
		id := requestOTP(t, a, a.alice.Email())
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Fatal("the OTP mail hook did not run")
		}
		time.Sleep(200 * time.Millisecond) // a failed send would delete the OTP after the hook
		if n := len(a.TestMailer.Messages()); n != 0 {
			t.Errorf("a stopped mail was sent (%d)", n)
		}
		if _, err := a.FindOTPById(id); err != nil {
			t.Errorf("a stopped mail deleted the OTP: %v", err)
		}
	})

	t.Run("a request hook can give an unknown email a record", func(t *testing.T) {
		a := otpAuditApp(t, "")
		const email = "new@audit.test"
		a.OnRecordRequestOTPRequest("users").BindFunc(func(e *core.RecordCreateOTPRequestEvent) error {
			if e.Record == nil {
				r := core.NewRecord(e.Collection)
				r.SetEmail(email)
				r.SetRandomPassword()
				if err := e.App.Save(r); err != nil {
					return err
				}
				e.Record = r
			}
			return e.Next()
		})
		id := requestOTP(t, a, email)
		if !waitFor(func() bool { return len(a.TestMailer.Messages()) == 1 }) {
			t.Fatal("no OTP email for the new record")
		}
		if to := a.TestMailer.Messages()[0].To[0].Address; to != email || id == "" {
			t.Errorf("the email went to %q with otpId %q, want %q and an id", to, id, email)
		}
	})
}
