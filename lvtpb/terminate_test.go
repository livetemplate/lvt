package lvtpb

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// TestShutdownPages closes an open page. A collection page that nobody opened
// before still loads then, but it gets no WebSocket that the end would cut.
func TestShutdownPages(t *testing.T) {
	b := newBoardServer(t, "members")
	_, token := b.user(t)
	page := b.open(t, token)
	frameWith(t, page.frames, "members-only", "the first load")

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	b.s.shutdownPages(ctx)
	select {
	case err := <-page.closed:
		if !websocket.IsCloseError(err, websocket.CloseGoingAway) {
			t.Errorf("the page ended with %v, want the code 1001", err)
		}
	case <-ctx.Done():
		t.Fatal("the page is still open")
	}

	const late = "race_tasks"
	header := http.Header{"Cookie": {"pb_auth=" + token}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.Replace(b.url, "ws", "http", 1)+late, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = header
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("the page load answers %d, want 200", resp.StatusCode)
	}
	c, resp, err := websocket.DefaultDialer.DialContext(ctx, b.url+late, header)
	if err == nil {
		c.Close()
		t.Fatal("a page can connect after shutdownPages")
	}
	if resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("the WebSocket got %v (%v), want the status 503", resp, err)
	}
}
