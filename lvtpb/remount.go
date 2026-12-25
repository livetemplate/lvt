package lvtpb

import (
	"encoding/hex"
	"net/http"
	"strings"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// storeKey is where Register keeps its server in app.Store, so Remount can
// find it.
const storeKey = "lvtpb.server"

// remountPrefix starts the topic that each open page subscribes to. The
// rest is the page's name in hex, as a topic allows only letters, digits,
// "-" and "_".
const remountPrefix = "lvtpb-remount/"

func remountTopic(page string) string {
	return remountPrefix + hex.EncodeToString([]byte(page))
}

// Remount runs Mount again on every open copy of the named page, such as
// "admin" or "{team}/board", and sends each its changes. Use it when data
// that the page's Mount reads changed outside PocketBase's records, which
// the live lists already follow. It does nothing before the app serves,
// when nobody has opened the page since the app started, or when no page
// has that name: a test of the page shows a wrong name.
func Remount(app core.App, page string) error {
	s, ok := app.Store().Get(storeKey).(*server)
	if !ok {
		return nil
	}
	s.mu.Lock()
	h, ok := s.handlers[page]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	return h.Remount(remountTopic(page))
}

// allowOwnTopic is the pages' topic rule: a connection may subscribe to
// lvtpb's own topics, for a remount and for a sign-in collection, and to
// no other topic.
func allowOwnTopic(topic, _ string, _ *http.Request) (bool, error) {
	return strings.HasPrefix(topic, remountPrefix) || strings.HasPrefix(topic, signInPrefix), nil
}
