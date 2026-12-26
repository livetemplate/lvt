//go:build http

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	e2etest "github.com/livetemplate/lvt/testing"
)

const tooMany = "Too many requests"

// visitor is a browser at its own address, and it sends all actions over HTTP. The server sees
// a private peer, so it reads the address from the header, as behind a proxy.
type visitor struct {
	client  *http.Client
	base    string
	address string
	origin  string
}

func newVisitor(t *testing.T, base, address string) *visitor {
	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	return &visitor{client: &http.Client{Jar: jar, Timeout: 20 * time.Second}, base: base, address: address}
}

// do sends a request, follows its redirects, and returns the path of the last
// page and its body.
func (v *visitor) do(t *testing.T, method, path string, form url.Values) (string, string) {
	t.Helper()
	resp, body := v.send(t, method, path, form)
	if resp == nil {
		return "", ""
	}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("%s %s: status %d", method, path, resp.StatusCode)
	}
	return resp.Request.URL.Path, body
}

// firstAnswer sends a request and returns the address of the first redirect, or
// nothing when the answer is a page. Redirects count for the limit of the whole
// app, so a test with many requests does not follow them.
func (v *visitor) firstAnswer(t *testing.T, method, path string, form url.Values) string {
	t.Helper()
	v.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	defer func() { v.client.CheckRedirect = nil }()
	resp, _ := v.send(t, method, path, form)
	require.NotNil(t, resp)
	return resp.Header.Get("Location")
}

func (v *visitor) send(t *testing.T, method, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, v.base+path, strings.NewReader(form.Encode()))
	require.NoError(t, err)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if form.Has("lvt-action") {
		// As the client sends it. The answer is then the changed page as JSON.
		req.Header.Set("Accept", "application/json")
	}
	req.Header.Set("X-Forwarded-For", v.address)
	if v.origin != "" {
		req.Header.Set("Origin", v.origin)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
		return nil, ""
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
	}
	// A magic link sets a Secure cookie. A browser takes it from localhost too,
	// and the cookie jar of Go does not.
	for _, c := range resp.Cookies() {
		if c.Name == "users_token" && c.Secure {
			c.Secure = false
			v.client.Jar.SetCookies(req.URL, []*http.Cookie{c})
		}
	}
	return resp, string(body)
}

func (v *visitor) action(t *testing.T, name, email, password string) string {
	t.Helper()
	_, body := v.do(t, "POST", "/auth", url.Values{"lvt-action": {name}, "email": {email}, "password": {password}})
	return body
}

func (v *visitor) login(t *testing.T, email, password string) (string, string) {
	t.Helper()
	return v.do(t, "POST", "/auth/login", url.Values{"email": {email}, "password": {password}})
}

// session returns the token of the login cookie.
func (v *visitor) session(t *testing.T) string {
	t.Helper()
	home, err := url.Parse(v.base)
	require.NoError(t, err)
	for _, c := range v.client.Jar.Cookies(home) {
		if c.Name == "users_token" {
			return c.Value
		}
	}
	t.Fatal("no login cookie")
	return ""
}

// TestLoginLimitOverHTTP checks the limit of a generated app with forms only:
// which requests count, for whom, and what an attacker can do to a person whose
// email they know.
func TestLoginLimitOverHTTP(t *testing.T) {
	server := startAuthApp(t, "limitapp", [][]string{{"gen", "auth", "--no-email-confirm"}})

	mails := func(email string) int { return strings.Count(server.Logs.String(), "To: "+email+"\n") }
	const secret, wrong, wrongPassword = "right-password", "wrong-password", "Invalid email or password"

	t.Run("a page load does not count", func(t *testing.T) {
		v := newVisitor(t, server.URL, "198.51.100.1")
		for i := range 60 {
			path, page := v.do(t, "GET", "/auth", nil)
			require.Equal(t, "/auth", path)
			require.NotContains(t, page, tooMany, "load %d", i+1)
			require.Contains(t, page, "Sign in to your account")
		}
	})

	t.Run("one mailbox gets at most 5 magic links at once", func(t *testing.T) {
		require.Contains(t, newVisitor(t, server.URL, "198.51.101.98").action(t, "Register", "box@example.com", secret), "Account created")
		refused := 0
		for i := range 14 {
			v := newVisitor(t, server.URL, fmt.Sprintf("198.51.101.%d", i))
			refused += strings.Count(v.action(t, "MagicLink", "box@example.com", ""), tooMany)
		}
		n := mails("box@example.com")
		t.Logf("14 requests sent %d mails", n)
		require.LessOrEqual(t, n, 6, "5 at once, and one more after 10 seconds")
		require.Equal(t, 14, n+refused, "each refused request says so once")

		v := newVisitor(t, server.URL, "198.51.101.99")
		require.Contains(t, v.action(t, "MagicLink", "BOX@Example.COM", ""), tooMany, "capital letters are the same mailbox")
		require.NotContains(t, v.action(t, "MagicLink", "other@example.com", ""), tooMany, "a different mailbox is not affected")
	})

	t.Run("different spellings of one mailbox get at most 5 mails at once", func(t *testing.T) {
		floodOneMailbox(t, server, "198.51.114", "MagicLink", "ForgotPassword")
	})

	t.Run("a refusal does not tell if the account exists", func(t *testing.T) {
		require.Contains(t, newVisitor(t, server.URL, "198.51.102.1").action(t, "Register", "known@example.com", secret), "Account created")
		for _, action := range []string{"ForgotPassword", "login"} {
			var answers [2][]string
			for i, email := range []string{"known@example.com", "unknown@example.com"} {
				v := newVisitor(t, server.URL, fmt.Sprintf("198.51.102.%d", 10+i))
				for range 7 {
					page := ""
					if action == "login" {
						_, page = v.login(t, email, wrong)
					} else {
						page = v.action(t, action, email, "")
					}
					answers[i] = append(answers[i], flashOf(page))
				}
				require.NotEmpty(t, answers[i][0], "%s for %s", action, email)
				require.Contains(t, answers[i][6], tooMany, "%s for %s", action, email)
			}
			require.Equal(t, answers[0], answers[1], action)
		}
	})

	t.Run("30 people behind one address log in", func(t *testing.T) {
		email := func(i int) string { return fmt.Sprintf("office%d@example.com", i) }
		for i := range 30 {
			page := newVisitor(t, server.URL, fmt.Sprintf("198.51.103.%d", i)).action(t, "Register", email(i), secret)
			require.Contains(t, page, "Account created")
		}
		for i := range 30 {
			v := newVisitor(t, server.URL, "198.51.104.1")
			if path, page := v.login(t, email(i), secret); path != "/" || !strings.Contains(page, email(i)) {
				t.Errorf("person %d is at %s: %s", i, path, flashOf(page))
			}
		}
	})

	t.Run("an attacker cannot lock a person out", func(t *testing.T) {
		const email = "victim@example.com"
		require.Contains(t, newVisitor(t, server.URL, "198.51.105.1").action(t, "Register", email, secret), "Account created")
		attacker := newVisitor(t, server.URL, "198.51.105.2")
		tried := 0
		for i := range 40 {
			guess := email
			if i%2 == 1 {
				guess = " Victim@Example.com "
			}
			if _, page := attacker.login(t, guess, wrong); strings.Contains(page, wrongPassword) {
				tried++
			}
		}
		require.LessOrEqual(t, tried, 6, "guesses of one address")
		path, page := newVisitor(t, server.URL, "198.51.105.3").login(t, email, secret)
		require.Equal(t, "/", path, flashOf(page))
	})

	t.Run("a new password signs the person in while the password form is closed", func(t *testing.T) {
		const email = "target@example.com"
		v := newVisitor(t, server.URL, "198.51.106.1")
		require.Contains(t, v.action(t, "Register", email, secret), "Account created")
		closed := false
		for i := 0; i < 100 && !closed; i++ { // many addresses, 5 guesses each
			_, page := newVisitor(t, server.URL, fmt.Sprintf("198.51.107.%d", i/5)).login(t, email, wrong)
			closed = strings.Contains(page, tooMany)
		}
		require.True(t, closed, "many addresses together have a limit too")
		require.Contains(t, v.action(t, "ForgotPassword", email, ""), "password reset link")
		form := url.Values{"token": {lastToken(t, server.Logs.String(), "/auth/reset")}, "password": {"new-" + secret}}
		path, page := v.do(t, "POST", "/auth/reset", form)
		require.Equal(t, "/", path, flashOf(page))
		require.Contains(t, page, email)
	})

	// Behind a proxy that changes the Host header, the form of this site looks the same.
	t.Run("a form of a different site sets the password and signs nobody in", func(t *testing.T) {
		const email = "origin@example.com"
		require.Contains(t, newVisitor(t, server.URL, "198.51.110.1").action(t, "Register", email, secret), "Account created")
		for i, origin := range []string{"https://other.example", "null"} {
			v := newVisitor(t, server.URL, fmt.Sprintf("198.51.110.%d", 2+i))
			v.action(t, "ForgotPassword", email, "")
			password := fmt.Sprintf("new-%d-%s", i, secret)
			v.origin = origin
			to := v.firstAnswer(t, "POST", "/auth/reset", url.Values{"token": {lastToken(t, server.Logs.String(), "/auth/reset")}, "password": {password}})
			require.Equal(t, "/auth?success=password_reset", to)
			v.origin = ""
			_, page := v.do(t, "GET", "/", nil)
			require.NotContains(t, page, email, "signed in")
			path, page := v.login(t, email, password)
			require.Equal(t, "/", path, flashOf(page))
		}
	})

	t.Run("wrong tokens count, and a link from a mail always works", func(t *testing.T) {
		const email = "links@example.com"
		require.Contains(t, newVisitor(t, server.URL, "198.51.108.9").action(t, "Register", email, secret), "Account created")
		for i, tt := range []struct{ path, action string }{{"/auth/magic", "MagicLink"}, {"/auth/reset", "ForgotPassword"}} {
			v := newVisitor(t, server.URL, fmt.Sprintf("198.51.108.%d", i))
			for range 60 {
				require.Equal(t, "/auth?error=invalid_token", v.firstAnswer(t, "GET", tt.path, nil))
			}
			refused := false
			for tries := 0; tries < 70 && !refused; tries++ {
				refused = v.firstAnswer(t, "GET", tt.path+"?token=wrong", nil) == "/auth?error=rate_limited"
			}
			require.True(t, refused, tt.path)
			require.Contains(t, v.action(t, "MagicLink", "x@example.com", ""), tooMany, "the count is for the whole address")

			newVisitor(t, server.URL, fmt.Sprintf("198.51.109.%d", i)).action(t, tt.action, email, "")
			token := lastToken(t, server.Logs.String(), tt.path)
			for _, other := range []string{"/auth/magic", "/auth/reset"} {
				if other != tt.path {
					require.Contains(t, v.firstAnswer(t, "GET", other+"?token="+token, nil), "/auth?error=", "%s takes the token of %s", other, tt.path)
				}
			}
			if tt.path == "/auth/magic" {
				require.Equal(t, "/", v.firstAnswer(t, "GET", "/auth/magic?token="+token, nil))
			} else {
				require.Empty(t, v.firstAnswer(t, "GET", "/auth/reset?token="+token, nil), "the form for a new password")
				require.Equal(t, "/", v.firstAnswer(t, "POST", "/auth/reset", url.Values{"token": {token}, "password": {"new-" + secret}}))
			}
			_, page := v.do(t, "GET", "/", nil)
			require.Contains(t, page, email, "signed in")

			token = v.session(t)
			for _, path := range []string{"/auth/magic", "/auth/reset"} {
				require.Contains(t, v.firstAnswer(t, "GET", path+"?token="+token, nil), "/auth?error=", "%s takes the token of a session", path)
			}
			require.Contains(t, v.firstAnswer(t, "POST", "/auth/reset", url.Values{"token": {token}, "password": {"stolen-" + secret}}), "/auth?error=")
		}
	})
}

// TestTokenWorksForItsKindOnly: the token of a link in a mail is no login, and
// the token of a login confirms no email.
func TestTokenWorksForItsKindOnly(t *testing.T) {
	server := startAuthApp(t, "tokenkinds", [][]string{
		{"gen", "auth"},
		{"gen", "authz"},
		{"gen", "resource", "posts", "title:string", "--with-authz", "--skip-validation"},
	})
	const email, secret = "kinds@example.com", "right-password"
	addPost := func(v *visitor, title string) bool {
		v.send(t, "POST", "/posts", url.Values{"lvt-action": {"add"}, "title": {title}})
		_, page := v.do(t, "GET", "/posts", nil)
		return strings.Contains(page, title)
	}

	floodOneMailbox(t, server, "198.51.115", "Register")

	v := newVisitor(t, server.URL, "198.51.111.1")
	require.Contains(t, v.action(t, "Register", email, secret), "Account created")
	v.action(t, "MagicLink", email, "")
	v.action(t, "ForgotPassword", email, "")
	for i, path := range []string{"/auth/confirm", "/auth/magic", "/auth/reset"} {
		thief := newVisitor(t, server.URL, fmt.Sprintf("198.51.112.%d", i))
		home, err := url.Parse(server.URL)
		require.NoError(t, err)
		thief.client.Jar.SetCookies(home, []*http.Cookie{{Name: "users_token", Value: lastToken(t, server.Logs.String(), path), Path: "/"}})
		if _, page := thief.do(t, "GET", "/", nil); strings.Contains(page, email) {
			t.Errorf("the token for %s in the login cookie signs the user in", path)
		}
		if addPost(thief, fmt.Sprintf("stolen-%d", i)) {
			t.Errorf("the token for %s in the login cookie adds a post", path)
		}
	}

	require.Equal(t, "/", v.firstAnswer(t, "GET", "/auth/magic?token="+lastToken(t, server.Logs.String(), "/auth/magic"), nil))
	if to := v.firstAnswer(t, "GET", "/auth/confirm?token="+v.session(t), nil); to != "/auth?error=invalid_token" {
		t.Errorf("/auth/confirm with the token of a login goes to %s", to)
	}
	if _, page := v.do(t, "GET", "/", nil); !strings.Contains(page, email) {
		t.Error("/auth/confirm ends the login")
	}
	if !addPost(v, "own-post") {
		t.Error("a signed-in user cannot add a post")
	}
	_, page := newVisitor(t, server.URL, "198.51.113.1").login(t, email, secret)
	require.Contains(t, page, "Please confirm your email")

	other := newVisitor(t, server.URL, "198.51.113.2")
	for range 60 {
		require.Equal(t, "/auth?error=invalid_token", other.firstAnswer(t, "GET", "/auth/confirm", nil))
	}
	refused := false
	for tries := 0; tries < 70 && !refused; tries++ {
		refused = other.firstAnswer(t, "GET", "/auth/confirm?token=wrong", nil) == "/auth?error=rate_limited"
	}
	require.True(t, refused, "wrong tokens on /auth/confirm have no limit")
	link := "/auth/confirm?token=" + lastToken(t, server.Logs.String(), "/auth/confirm")
	require.Equal(t, "/auth?success=email_confirmed", other.firstAnswer(t, "GET", link, nil))
	path, page := newVisitor(t, server.URL, "198.51.113.3").login(t, email, secret)
	require.Equal(t, "/", path, flashOf(page))
}

// floodOneMailbox runs each action for 40 spellings of one email, each from its
// own address. A mail server sends all of them to the same mailbox.
func floodOneMailbox(t *testing.T, server *e2etest.Server, network string, actions ...string) {
	t.Helper()
	mails := func() int {
		return len(regexp.MustCompile(`To: "[\\flood]+"@example\.com\n`).FindAllString(server.Logs.String(), -1))
	}
	for _, action := range actions {
		before, refused := mails(), 0
		for i := range 40 {
			email := ""
			for bit, letter := range "floood" {
				if i>>bit&1 == 1 {
					email += `\`
				}
				email += string(letter)
			}
			page := newVisitor(t, server.URL, fmt.Sprintf("%s.%d", network, i)).action(t, action, `"`+email+`"@example.com`, "right-password")
			refused += strings.Count(page, tooMany)
		}
		sent := mails() - before
		t.Logf("%s: 40 spellings sent %d mails", action, sent)
		require.LessOrEqual(t, sent, 6, "%s: 5 at once, and one more after 10 seconds", action)
		require.Greater(t, refused, 30, action)
		require.Positive(t, sent, action)
	}
}

func startAuthApp(t *testing.T, name string, commands [][]string) *e2etest.Server {
	appDir := createTestApp(t, t.TempDir(), name, nil)
	for _, args := range append(commands, []string{"migration", "up"}) {
		require.NoError(t, runLvtCommand(t, appDir, args...))
	}
	injectComponentsForTest(t, appDir)
	runSqlc(t, appDir)
	binary := filepath.Join(appDir, "server")
	build := exec.Command("go", "build", "-o", binary, "./cmd/...")
	build.Dir, build.Env = appDir, append(os.Environ(), "GOWORK=off")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "%s", out)

	// The app reads its templates from the working directory
	chdirMutex.Lock()
	defer chdirMutex.Unlock()
	origDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(appDir))
	defer func() { _ = os.Chdir(origDir) }()
	return e2etest.StartServer(t, e2etest.ServerOptions{BinaryPath: binary, ReadyPath: "/health/live"})
}

// lastToken returns the token of the last link to path in the mails of the log.
func lastToken(t *testing.T, log, path string) string {
	t.Helper()
	all := regexp.MustCompile(path+`\?token=(\S+)`).FindAllStringSubmatch(log, -1)
	require.NotEmpty(t, all, "no mail with a link to %s", path)
	return all[len(all)-1][1]
}

// flashOf returns the messages of the login page, from HTML or JSON.
func flashOf(page string) string {
	return strings.Join(regexp.MustCompile(tooMany+`|Invalid email or password|If that email is registered|Failed to \w+`).FindAllString(page, -1), "; ")
}
