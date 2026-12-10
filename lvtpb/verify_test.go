package lvtpb

import (
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

// TestPassesOnceVerified: the auth rule itself decides whether verifying
// the email would let an account sign in, and the check leaves the account
// unverified.
func TestPassesOnceVerified(t *testing.T) {
	a := newAuditApp(t, "")
	s := &server{app: a, cfg: Config{}.withDefaults()}
	for _, tc := range []struct {
		rule string
		want bool
	}{
		{"verified = true", true},
		{"verified = true && email = 'bob@audit.test'", false}, // alice is not bob
		{"email = 'bob@audit.test'", false},                     // verifying would not help
	} {
		users, _ := a.FindCollectionByNameOrId("users")
		users.AuthRule = types.Pointer(tc.rule)
		if err := a.Save(users); err != nil {
			t.Fatal(err)
		}
		alice, _ := a.FindRecordById("users", a.alice.Id)
		if got := s.passesOnceVerified(alice); got != tc.want {
			t.Errorf("%q: %v, want %v", tc.rule, got, tc.want)
		}
		if again, _ := a.FindRecordById("users", a.alice.Id); again.Verified() {
			t.Fatalf("%q: the check left alice verified", tc.rule)
		}
	}
}
