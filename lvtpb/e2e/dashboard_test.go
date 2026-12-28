package e2e_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

// signInStatus signs in to collection through PocketBase's REST API and
// returns the status and the body.
func signInStatus(t *testing.T, s *server, collection, email, password string) (int, string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"identity": email, "password": password})
	resp, err := http.Post(s.url("/api/collections/"+collection+"/auth-with-password"), "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// TestDashboard_ClosedOutsideDevelopment: the test app is not in
// development mode, so without PB_DASHBOARD it is what a server in
// production is. The superuser's right password is not found, by the
// collection's name in any case, and a user still signs in.
func TestDashboard_ClosedOutsideDevelopment(t *testing.T) {
	s := startServer(t, "PB_DASHBOARD=false")
	for _, collection := range []string{"_superusers", "_SUPERUSERS"} {
		if code, body := signInStatus(t, s, collection, admin, adminPw); code != http.StatusNotFound {
			t.Errorf("superuser sign-in as %s: %d %s, want 404", collection, code, body)
		}
	}
	if code, body := signInStatus(t, s, "users", alice, alicePw); code != http.StatusOK {
		t.Errorf("user sign-in: %d %s, want 200", code, body)
	}
	for _, path := range []string{"/_/", "/_/images/favicon.png", "/api/collections/_superusers/auth-methods"} {
		if got := httpStatus(t, s, path); got != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, got)
		}
	}
	// A redirect from /_ to /_/ would say that the dashboard is there.
	direct := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := direct.Get(s.url("/_"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("/_ = %d, want 404", resp.StatusCode)
	}
	if got := httpStatus(t, s, "/api/health"); got != http.StatusOK {
		t.Errorf("/api/health = %d, want 200", got)
	}
}

// TestDashboard_ClosedOutsideDevelopment_Browser: a browser that opens the
// dashboard's address gets the app's not-found page, and the pages still
// work. A server with no superuser makes none: its log has no link that
// sets one up.
func TestDashboard_ClosedOutsideDevelopment_Browser(t *testing.T) {
	s := startServer(t, "PB_DASHBOARD=false", "SEED_SUPERUSER=")
	b := newBrowser(t, startChrome(t))
	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/_/")),
		chromedp.WaitVisible(`[data-testid="not-found"]`, chromedp.ByQuery),
	); err != nil {
		t.Fatalf("%v\n%s", err, bodyHTML(t, b.ctx))
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, "pocketbase") || strings.Contains(html, "Superuser") {
		t.Errorf("the dashboard's address shows PocketBase's page:\n%s", html)
	}
	if err := signIn(b.ctx, s, alice, alicePw); err != nil {
		t.Fatalf("a user cannot sign in: %v\n%s", err, bodyHTML(t, b.ctx))
	}

	// PocketBase sets up the first superuser right after it starts to
	// listen, and prints a link to the dashboard for it. The page loads
	// above took far longer than that.
	if log := s.log.String(); strings.Contains(log, "pbinstall") {
		t.Errorf("the server made a first superuser and logged its link:\n%s", log)
	}
}

// TestDashboard_DevelopmentModeWarns: development mode serves the
// dashboard. A server in it that listens beyond its own machine says so
// in its log, with the flag that closes the dashboard.
func TestDashboard_DevelopmentModeWarns(t *testing.T) {
	s := startServer(t, "PB_DASHBOARD=false", "PB_DEV=true")
	b := newBrowser(t, startChrome(t))

	if err := chromedp.Run(b.ctx,
		chromedp.Navigate(chromeURL(s, "/_/")),
		chromedp.WaitReady(`body`, chromedp.ByQuery),
	); err != nil {
		t.Fatal(err)
	}
	if html := bodyHTML(t, b.ctx); strings.Contains(html, `data-testid="not-found"`) {
		t.Errorf("development mode does not serve the dashboard:\n%s", html)
	}
	if got := httpStatus(t, s, "/_/"); got != http.StatusOK {
		t.Errorf("/_/ = %d, want 200", got)
	}
	if log := s.log.String(); !strings.Contains(log, "--dev=false") {
		t.Errorf("the server log has no warning that the dashboard is open:\n%s", log)
	}
}
