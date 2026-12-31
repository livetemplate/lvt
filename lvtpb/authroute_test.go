package lvtpb

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestSetVisitor_LeavesOutHandshake: a write over the WebSocket copies the
// visitor's address and headers from the upgrade request, but not its
// handshake headers, its cookies or its authorization.
func TestSetVisitor_LeavesOutHandshake(t *testing.T) {
	upgrade := httptest.NewRequest(http.MethodGet, "/tasks", nil)
	upgrade.RemoteAddr = "203.0.113.5:4000"
	for name, v := range map[string]string{
		"Upgrade": "websocket", "Connection": "Upgrade", "Sec-WebSocket-Key": "k",
		"Sec-WebSocket-Version": "13", "Cookie": "pb_auth=t", "Authorization": "a",
		"User-Agent": "visitor", "X-Forwarded-For": "198.51.100.1",
	} {
		upgrade.Header.Set(name, v)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/collections/tasks/records", nil)
	setVisitor(req, upgrade)
	if req.RemoteAddr != upgrade.RemoteAddr || req.UserAgent() != "visitor" || req.Header.Get("X-Forwarded-For") != "198.51.100.1" {
		t.Errorf("the visitor was not copied: %s %v", req.RemoteAddr, req.Header)
	}
	for _, name := range []string{"Upgrade", "Connection", "Sec-WebSocket-Key", "Sec-WebSocket-Version", "Cookie", "Authorization"} {
		if v := req.Header.Get(name); v != "" {
			t.Errorf("%s was copied: %q", name, v)
		}
	}
}

// TestServeRoute_Language: a route called from a page gets the page's
// language as Accept-Language: the switch's cookie, then the browser's
// header, then the default (also with no request). With one language the
// visitor's own header is passed on.
func TestServeRoute_Language(t *testing.T) {
	from := func(accept, cookie string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/signin", nil)
		r.Header.Set("Accept-Language", accept)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: langCookie, Value: cookie})
		}
		return r
	}
	a := newAuditApp(t, "")
	for _, c := range []struct {
		name  string
		langs []string
		from  *http.Request
		want  string
	}{
		{"cookie wins", []string{"de", "en"}, from("de-DE,de;q=0.9", "en"), "en"},
		{"header", []string{"de", "en"}, from("en-GB,en;q=0.9", ""), "en"},
		{"unknown cookie", []string{"de", "en"}, from("en-GB", "fr"), "en"},
		{"no request", []string{"de", "en"}, nil, "de"},
		{"one language", []string{"en"}, from("de-DE,de;q=0.9", "en"), "de-DE,de;q=0.9"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got string
			s := &server{app: a, cfg: Config{Languages: c.langs}, srv: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("Accept-Language")
			})}}
			if _, _, err := s.serveRoute(c.from, nil, http.MethodPost, "/api/collections/users/request-otp", nil, "application/json"); err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("Accept-Language %q, want %q", got, c.want)
			}
		})
	}
}
