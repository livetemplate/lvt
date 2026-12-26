package ratelimit

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// withAuthLimiter runs f with a clock that jumps, so a test can wait for a refill.
func withAuthLimiter(t *testing.T, f func(t *testing.T, a *AuthLimiter)) {
	synctest.Test(t, func(t *testing.T) {
		f(t, NewAuthLimiterFromEnv())
	})
}

func allowed(n int, allow func(i int) bool) (count int) {
	for i := range n {
		if allow(i) {
			count++
		}
	}
	return count
}

func manyIPs(i int) *http.Request {
	return reqFromIP(fmt.Sprintf("192.0.%d.%d", i/250, i%250+1))
}

func wantAllowed(t *testing.T, what string, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("%s: %d allowed, want %d", what, got, want)
	}
}

func TestAuthLimiter_Mail(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		forms := []string{"a@example.com", "A@Example.COM", " a@example.com ", "\ta@example.com\n"}
		mail := func(i int) bool { return a.AllowMail(manyIPs(i), "magic_link", forms[i%len(forms)]) }
		wantAllowed(t, "14 mails at once from 14 addresses", allowed(14, mail), 5)
		wantAllowed(t, "a different mailbox", allowed(14, func(i int) bool { return a.AllowMail(manyIPs(i), "magic_link", "b@example.com") }), 5)
		wantAllowed(t, "a different kind of mail", allowed(14, func(i int) bool { return a.AllowMail(manyIPs(i), "forgot_password", forms[0]) }), 5)

		time.Sleep(10 * time.Second)
		wantAllowed(t, "10 seconds later", allowed(14, mail), 1)
		time.Sleep(50 * time.Second)
		wantAllowed(t, "a minute later", allowed(14, mail), 5)
	})
}

func TestAuthLimiter_Password(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		attacker, owner := reqFromIP("192.0.2.1"), reqFromIP("192.0.2.2")
		wantAllowed(t, "guesses of one address", allowed(40, func(int) bool { return a.AllowPassword(attacker, "a@example.com") }), 5)
		wantAllowed(t, "the owner at a different address", allowed(5, func(int) bool { return a.AllowPassword(owner, "A@example.com") }), 5)
		wantAllowed(t, "a different person at the first address", allowed(5, func(int) bool { return a.AllowPassword(attacker, "b@example.com") }), 5)
		wantAllowed(t, "mails to the owner", allowed(5, func(int) bool { return a.AllowMail(owner, "magic_link", "a@example.com") }), 5)
	})
}

// TestAuthLimiter_OneAttackerForever: one address that tries passwords for an
// hour does not close the login at a different address.
func TestAuthLimiter_OneAttackerForever(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		for range 3600 {
			a.AllowPassword(reqFromIP("192.0.2.1"), "a@example.com")
			time.Sleep(time.Second)
		}
		if !a.AllowPassword(reqFromIP("192.0.2.2"), "a@example.com") {
			t.Error("the owner cannot log in")
		}
	})
}

func TestAuthLimiter_ManyAddressesOneAccount(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		guess := func(i int) bool { return a.AllowPassword(manyIPs(i), "a@example.com") }
		wantAllowed(t, "guesses of 500 addresses", allowed(500, guess), 50)
		if !a.AllowMail(manyIPs(0), "magic_link", "a@example.com") {
			t.Error("the owner cannot get a mail")
		}
	})
}

func TestAuthLimiter_Address(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		office := reqFromIP("192.0.2.1")
		login := func(i int) bool { return a.AllowPassword(office, fmt.Sprintf("p%d@example.com", i)) }
		wantAllowed(t, "people of one office", allowed(80, login), 50)
		if a.AllowMail(office, "magic_link", "p@example.com") || a.AllowToken(office) {
			t.Error("mails and tokens use the same count for the address")
		}
		time.Sleep(3 * time.Second)
		wantAllowed(t, "3 seconds later", allowed(80, func(int) bool { return a.AllowToken(office) }), 3)

		one := func(i int) *http.Request { return reqFromIP(fmt.Sprintf("[2001:db8:0:1::%x]", i+1)) }
		wantAllowed(t, "one IPv6 network", allowed(80, func(i int) bool { return a.AllowToken(one(i)) }), 50)
		if !a.AllowToken(reqFromIP("[2001:db8:0:2::1]")) {
			t.Error("a different IPv6 network is refused")
		}
	})
}

func TestAuthLimiter_NoRequest(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		wantAllowed(t, "a context without a request", allowed(14, func(int) bool { return a.AllowPassword(nil, "a@example.com") }), 5)
	})
}

// TestAuthLimiter_NeverForgets: an attacker with many addresses cannot make the
// limiter forget an email, however many other emails they send.
func TestAuthLimiter_NeverForgets(t *testing.T) {
	const victim, others = "a@example.com", 100_000
	network := func(i int) *http.Request { return reqFromIP(fmt.Sprintf("[2001:db8:%x:%x::1]", i>>16, i&0xffff)) }
	for name, tt := range map[string]struct {
		allow func(a *AuthLimiter, r *http.Request, email string) bool
		limit int
	}{
		"mails":     {func(a *AuthLimiter, r *http.Request, email string) bool { return a.AllowMail(r, "magic_link", email) }, 5},
		"passwords": {(*AuthLimiter).AllowPassword, 50},
	} {
		t.Run(name, func(t *testing.T) {
			withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
				sent, got := 0, 0
				for i := range others {
					if i%(others/200) == 0 {
						sent++
						if tt.allow(a, network(others+sent), victim) {
							got++
						}
					}
					tt.allow(a, network(i), fmt.Sprintf("p%d@example.com", i))
				}
				wantAllowed(t, "200 tries between 100000 other emails", got, tt.limit)
			})
		})
	}
}

// TestAuthLimiter_OtherPeople: a flood of other emails, 1000 each second for a
// minute, does not refuse people who try for the first time.
func TestAuthLimiter_OtherPeople(t *testing.T) {
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		people := 0
		for i := range 60_000 {
			a.email.allow(countKey{email: fmt.Sprint("junk", i)})
			if i%60 == 0 && a.email.allow(countKey{email: fmt.Sprint("person", i)}) {
				people++
			}
			time.Sleep(time.Millisecond)
		}
		wantAllowed(t, "people in the flood", people, 1000)
	})
}

func TestAuthLimiter_AtTheSameMoment(t *testing.T) {
	a := NewAuthLimiterFromEnv()
	var wg sync.WaitGroup
	var count atomic.Int32
	for i := range 500 {
		wg.Go(func() {
			if a.AllowMail(manyIPs(i), "magic_link", "a@example.com") {
				count.Add(1)
			}
		})
	}
	wg.Wait()
	wantAllowed(t, "500 goroutines", int(count.Load()), 5)
}

func TestAuthLimiter_Environment(t *testing.T) {
	t.Setenv("RATE_LIMIT_AUTH_BURST", "7")
	t.Setenv("RATE_LIMIT_AUTH_RPS", "0.001")
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		office := reqFromIP("192.0.2.1")
		token := func(int) bool { return a.AllowToken(office) }
		wantAllowed(t, "one address", allowed(20, token), 7)
		wantAllowed(t, "one mailbox keeps its count", allowed(20, func(i int) bool { return a.AllowMail(manyIPs(i+10), "magic_link", "a@example.com") }), 5)
		time.Sleep(30 * time.Minute)
		wantAllowed(t, "a slow limit does not start again after a pause", allowed(20, token), 1)
	})
	t.Setenv("RATE_LIMIT_AUTH_RPS", "1e-300")
	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		wantAllowed(t, "a very slow limit", allowed(20, func(int) bool { return a.AllowToken(reqFromIP("192.0.2.1")) }), 7)
	})
	t.Setenv("RATE_LIMIT_AUTH_RPS", "")
	for _, wrong := range []string{"many", "0", "-1"} {
		t.Setenv("RATE_LIMIT_AUTH_BURST", wrong)
		withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
			wantAllowed(t, "the wrong value "+wrong+" gives the default", allowed(80, func(int) bool { return a.AllowToken(reqFromIP("192.0.2.1")) }), 50)
		})
	}
}

// TestAuthLimiter_SpellingsOfOneMailbox: a different spelling of an email gives
// no new count, if the mails reach the same mailbox.
func TestAuthLimiter_SpellingsOfOneMailbox(t *testing.T) {
	quoted := func(i int) string { // each letter with or without a backslash
		email := `"`
		for bit, letter := range "victim" {
			if i>>bit&1 == 1 {
				email += `\`
			}
			email += string(letter)
		}
		return email + `"@example.com`
	}
	list := func(emails ...string) func(int) string {
		return func(i int) string { return emails[i%len(emails)] }
	}
	for name, spelling := range map[string]func(i int) string{
		"quotes":           quoted,
		"domain":           list("a@example.com", "a@EXAMPLE.com", "a@example.com\u200b", "a@exam\u200bple.com", "a@\uff45xample.com", "a@example\u3002com", "a@example.com\u3002", "a@exa\u00admple.com"),
		"domain with ü":    list("a@müller.example", "a@MÜLLER.example", "a@mu\u0308ller.example", "a@xn--mller-kva.example"),
		"tags":             func(i int) string { return fmt.Sprintf("a+%d@example.com", i) },
		"quoted tags":      func(i int) string { return fmt.Sprintf(`"a+%d"@example.com`, i) },
		"dots at Gmail":    list("first.last@gmail.com", "f.irstlast@gmail.com", "firstlast@googlemail.com", `"first.last"@gmail.com`),
		"only with quotes": func(i int) string { return fmt.Sprintf(`"a> %d"@example.com`, i) },
		"wrong domain":     func(i int) string { return fmt.Sprintf("a@xn--%d-\u00fc.com", i) },
		"no email":         func(i int) string { return fmt.Sprint("a", i) },
	} {
		t.Run(name, func(t *testing.T) {
			withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
				wantAllowed(t, "64 mails", allowed(64, func(i int) bool { return a.AllowMail(manyIPs(i), "magic_link", spelling(i)) }), 5)
			})
		})
	}

	withAuthLimiter(t, func(t *testing.T, a *AuthLimiter) {
		for _, other := range []string{"a+1@example.com", `"a b"@example.com`, "aa@example.com", "a@example.org", "jörg@example.com"} {
			allowed(64, func(i int) bool { return a.AllowMail(manyIPs(i), "magic_link", other) })
		}
		for _, email := range []string{"a@example.com", "first.last@example.com", "firstlast@example.com", "jorg@example.com", "a@fussball.example", "a@fußball.example", "+@example.com"} {
			if !a.AllowMail(manyIPs(0), "magic_link", email) {
				t.Errorf("mails to other people use up the count of %s", email)
			}
		}
	})
}
