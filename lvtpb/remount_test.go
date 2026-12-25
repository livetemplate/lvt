package lvtpb

import (
	"regexp"
	"testing"
)

// TestRemountTopic: each page's topic is one that core takes, whatever the
// page's name holds, and the pages' topic rule allows it and no other.
func TestRemountTopic(t *testing.T) {
	segment := regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)
	for _, page := range []string{"admin", "{team}/board", "collection:tasks", "a/{b}/c"} {
		topic := remountTopic(page)
		for i, seg := range regexp.MustCompile("/").Split(topic, -1) {
			if !segment.MatchString(seg) {
				t.Errorf("%q: segment %d of %q is not a topic segment", page, i, topic)
			}
		}
		if ok, _ := allowOwnTopic(topic, "", nil); !ok {
			t.Errorf("%q: the topic rule refuses %q", page, topic)
		}
	}
	if remountTopic("a/b") == remountTopic("a_b") {
		t.Error("two page names share a topic")
	}
	if ok, _ := allowOwnTopic("room/1", "", nil); ok {
		t.Error("the topic rule allows another topic")
	}
	signIn := signInTopic("_pb_users_auth_")
	for i, seg := range regexp.MustCompile("/").Split(signIn, -1) {
		if !segment.MatchString(seg) {
			t.Errorf("segment %d of %q is not a topic segment", i, signIn)
		}
	}
	if ok, _ := allowOwnTopic(signIn, "", nil); !ok {
		t.Errorf("the topic rule refuses %q", signIn)
	}
	if signInTopic("a") == signInTopic("b") {
		t.Error("two collections share a sign-in topic")
	}
}
