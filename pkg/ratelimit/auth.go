package ratelimit

import (
	"hash/maphash"
	"log/slog"
	"math"
	"net/http"
	"net/mail"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/idna"
)

// AuthLimiter limits the actions of a login page: login, register, magic link
// and forgot password. Call it in the code that runs the action, so that the
// limit is the same over HTTP and over a WebSocket. A page load does not count.
//
// Each action counts for the address of the client: 50 at once, and then one
// each second. Many people can share one address. An IPv6 address counts
// together with its /64 network, because one computer can use all of it.
//
// Each action also counts for its email: 5 at once, and then one in 10 seconds.
// Capital letters and spaces around the email make no difference. A mail counts
// for its mailbox, also when the email has a different spelling. The limiter does
// not know if an account exists, so a refusal does not tell it.
//
// Somebody who only knows an email must not be able to lock its owner out:
//   - Passwords count for the email at one address. Wrong passwords from a
//     different address do not close the login for the owner.
//   - Mails count for the email from all addresses. This count is full only after
//     the mailbox got mails, and their links work.
//   - All addresses together have a wider count for the passwords of one email.
//     Many computers can fill it. A link from a mail logs the owner in then.
//
// Somebody at the same address can fill the count of the address, for all
// actions. A person there needs a different network, or a link from a mail.
//
// The counts are in the memory of one server, 6 MB for all of them. A restart
// empties them.
type AuthLimiter struct {
	address *counter // one address
	email   *counter // one email, for passwords at one address
	account *counter // the passwords of one email, from all addresses
}

// NewAuthLimiterFromEnv creates the limiter of an app. Keep one for the whole
// app, for example with sync.OnceValue. The environment can change the count for
// one address:
//
//	RATE_LIMIT_AUTH_RPS   - actions each second (default: 1)
//	RATE_LIMIT_AUTH_BURST - actions at once (default: 50)
func NewAuthLimiterFromEnv() *AuthLimiter {
	return &AuthLimiter{
		address: newCounter(
			fromEnv("RATE_LIMIT_AUTH_RPS", 1, func(s string) (float64, error) { return strconv.ParseFloat(s, 64) }),
			fromEnv("RATE_LIMIT_AUTH_BURST", 50, strconv.Atoi)),
		email:   newCounter(0.1, 5),
		account: newCounter(1, 50),
	}
}

// AllowPassword counts a login with a password, and reports whether it may go on.
func (a *AuthLimiter) AllowPassword(r *http.Request, email string) bool {
	address, email := clientNetwork(r), normalEmail(email)
	// A refused request does not go to the next count. So one address cannot
	// fill the count for all addresses.
	return a.address.allow(countKey{address: address}) &&
		a.email.allow(countKey{kind: "password", address: address, email: email}) &&
		a.account.allow(countKey{email: email})
}

// AllowMail counts a request to send a mail to email, and reports whether it
// may go on. Each kind of mail, such as "magic_link", has its own count. Also call
// it for a registration, because that can send a mail to confirm the email.
func (a *AuthLimiter) AllowMail(r *http.Request, kind, email string) bool {
	return a.address.allow(countKey{address: clientNetwork(r)}) &&
		a.email.allow(countKey{kind: kind, email: mailbox(email)})
}

// AllowToken counts a request with a wrong token, and reports whether it may go
// on. Do not call it for the token of a mail that is right, so that the link
// also works when other people at the address have used up its count.
func (a *AuthLimiter) AllowToken(r *http.Request) bool {
	return a.address.allow(countKey{address: clientNetwork(r)})
}

// countKey says what a count is for. Fields that do not matter are empty.
type countKey struct{ kind, address, email string }

// counter is a token bucket for each key, in a fixed amount of memory. It never
// forgets a key early. A list of keys has to drop one when it is full, and then
// an attacker can send other keys until the drop gives a new burst.
//
// A key has one cell in each of 4 rows, at places that a random seed selects.
// A cell holds the time when the bucket is full again. Two keys can share a
// cell, so a cell can show a later time than is right for a key, but never an
// earlier one. The earliest of the 4 is used. So a key gets at most its limit,
// and gets less only if other keys fill all 4 of its cells.
type counter struct {
	gap   time.Duration // the time that gives one event back
	burst time.Duration // the gaps of all events that are possible at once
	start time.Time
	seed  maphash.Seed

	mu   sync.Mutex
	full [4][1 << 16]time.Duration // since start
}

func newCounter(rps float64, burst int) *counter {
	const longest = 1e9 // seconds, so that a very slow limit does not overflow
	gap := time.Duration(min(1/rps, longest/float64(burst)) * float64(time.Second))
	return &counter{gap: gap, burst: gap * time.Duration(burst), start: time.Now(), seed: maphash.MakeSeed()}
}

// allow counts one event for key, and reports whether it is inside the limit.
// A refused event does not count.
func (c *counter) allow(key countKey) bool {
	hash := maphash.Comparable(c.seed, key)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Since(c.start)
	var cells [len(c.full)]*time.Duration
	earliest := time.Duration(math.MaxInt64)
	for i := range cells {
		cells[i] = &c.full[i][uint16(hash>>(16*i))]
		earliest = min(earliest, *cells[i])
	}
	full := max(earliest, now) + c.gap
	if full > now+c.burst {
		return false
	}
	for _, cell := range cells {
		*cell = max(*cell, full)
	}
	return true
}

// clientNetwork is the client's address, or the /64 network of an IPv6 address.
func clientNetwork(r *http.Request) string {
	if r == nil {
		return ""
	}
	ip := GetClientIP(r)
	if addr, err := netip.ParseAddr(ip); err == nil && addr.Is6() {
		if network, err := addr.Prefix(64); err == nil {
			return network.String()
		}
	}
	return ip
}

func normalEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// mailbox returns the same text for the spellings of an email that reach one
// mailbox. For example, a mail to "a"@example.com goes to a@example.com.
//
// All emails with a tag, such as a+1@example.com, share one count. The email
// without a tag has its own, because some servers have no tags. There, a mail to
// a+1 does not reach a, so it must not use up the count of a.
//
// Emails that no usual mailbox has, such as "a b"@example.com, share one count.
func mailbox(email string) string {
	const unusual = ""
	parsed, err := mail.ParseAddress(strings.TrimSpace(email))
	if err != nil {
		return unusual
	}
	bare := mail.Address{Address: parsed.Address}
	if strings.HasPrefix(bare.String(), `<"`) { // it does not work without quotes
		return unusual
	}
	at := strings.LastIndexByte(bare.Address, '@')
	name := strings.ToLower(bare.Address[:at])
	domain, err := idna.Lookup.ToASCII(bare.Address[at+1:])
	if err != nil {
		return unusual
	}
	domain = strings.TrimRight(domain, ".")
	name, _, tagged := strings.Cut(name, "+")
	if domain == "gmail.com" || domain == "googlemail.com" {
		// One mailbox has both domains, and dots in its name make no difference
		name, domain = strings.ReplaceAll(name, ".", ""), "gmail.com"
	}
	if tagged {
		name += "+"
	}
	return name + "@" + domain
}

// fromEnv reads a number that must be greater than 0.
func fromEnv[T int | float64](name string, fallback T, parse func(string) (T, error)) T {
	value := os.Getenv(name)
	if value == "" {
		return fallback
	}
	if parsed, err := parse(value); err == nil && parsed > 0 {
		return parsed
	}
	slog.Warn("The value is not a number greater than 0, using the default", "name", name, "value", value, "default", fallback)
	return fallback
}
