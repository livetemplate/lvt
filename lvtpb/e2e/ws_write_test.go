package e2e_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	e2etest "github.com/livetemplate/lvt/testing"
)

// asClient makes every request of b, the WebSocket's upgrade too, come
// from ip (through the trusted X-Forwarded-For) with the X-Probe header.
func asClient(t *testing.T, b *browser, ip, probe string) {
	t.Helper()
	if err := chromedp.Run(b.ctx, network.SetExtraHTTPHeaders(network.Headers{
		"X-Forwarded-For": ip, "X-Probe": probe,
	})); err != nil {
		t.Fatal(err)
	}
}

// trustForwardedFor makes the app take the client's address from
// X-Forwarded-For, with rules as its rate limits (none when nil), through
// the settings API as the dashboard does.
func trustForwardedFor(t *testing.T, s *server, rules []map[string]any) {
	t.Helper()
	adminTok, _ := s.signInAPI(t, "_superusers", admin, adminPw)
	settings := map[string]any{"trustedProxy": map[string]any{"headers": []string{"X-Forwarded-For"}}}
	if rules != nil {
		settings["rateLimits"] = map[string]any{"enabled": true, "rules": rules}
	}
	s.api(t, http.MethodPatch, "/api/settings", adminTok, settings)
}

// TestWrite_RateLimitPerClientOverWebSocket: page writes over the
// WebSocket count against each visitor's own rate limit, not one shared
// limit for every page.
func TestWrite_RateLimitPerClientOverWebSocket(t *testing.T) {
	s := startServer(t)
	trustForwardedFor(t, s, []map[string]any{{"label": "tasks:create", "maxRequests": 2, "duration": 60}})
	alloc := startChrome(t)
	ann, ben := newBrowser(t, alloc), newBrowser(t, alloc)
	asClient(t, ann, "203.0.113.1", "ann")
	asClient(t, ben, "203.0.113.2", "ben")
	openTasks(t, ann, s, alice, alicePw)
	openTasks(t, ben, s, bob, bobPw)

	for i := 1; i <= 2; i++ {
		title := fmt.Sprint("alice-", i)
		if err := chromedp.Run(ann.ctx, addTaskInPage(title, "", ""),
			e2etest.WaitForText(`#tasks`, title, 10*time.Second)); err != nil {
			t.Fatalf("%s: %v\n%s", title, err, bodyHTML(t, ann.ctx))
		}
	}
	if err := chromedp.Run(ann.ctx, addTaskInPage("alice-3", "", ""),
		e2etest.WaitForText(`body`, "Too many changes", 10*time.Second)); err != nil {
		t.Fatalf("alice's third create was not limited: %v\n%s", err, bodyHTML(t, ann.ctx))
	}
	if err := chromedp.Run(ben.ctx, addTaskInPage("bob-1", "", ""),
		e2etest.WaitForText(`#tasks`, "bob-1", 10*time.Second)); err != nil {
		t.Fatalf("bob was limited by alice's creates: %v\n%s", err, bodyHTML(t, ben.ctx))
	}
}

// TestWrite_RequestHooksSeeVisitorOverWebSocket: a request hook sees the
// visitor's address and headers for a page write over the WebSocket.
func TestWrite_RequestHooksSeeVisitorOverWebSocket(t *testing.T) {
	s := startServer(t, "PB_WRITE_HOOK=true")
	trustForwardedFor(t, s, nil)
	b := newBrowser(t, startChrome(t))
	asClient(t, b, "203.0.113.9", "probe-9")
	openTasks(t, b, s, alice, alicePw)
	if err := chromedp.Run(b.ctx, addTaskInPage("hooked", "", ""),
		e2etest.WaitForText(`#tasks`, "hooked", 10*time.Second)); err != nil {
		t.Fatal(err)
	}
	want := "WRITE_HOOK ip=203.0.113.9 probe=probe-9"
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.log.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the server log:\n%s", want, s.log.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}
