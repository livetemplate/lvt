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
