package lvtpb

import (
	"strings"
	"testing"
)

// TestFirstRead_RefusesRequestRules: a list rule that reads the request
// fails closed on a live page, which has no request to give it.
func TestFirstRead_RefusesRequestRules(t *testing.T) {
	for rule, refused := range map[string]bool{
		"tenant = @request.headers.x_tenant": true,
		"tenant = @request.query.tenant":     true,
		"tenant = @request.body.tenant":      true,
		"owner = @request.auth.id":           false,
	} {
		a := newAuditApp(t, rule)
		s, err := newServer(a, Config{}.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		col, err := a.FindCollectionByNameOrId("audit_tasks")
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.firstRead(col, a.alice)
		if got := err != nil && strings.Contains(err.Error(), "live pages cannot see"); got != refused {
			t.Errorf("rule %q: refused=%v, want %v (err %v)", rule, got, refused, err)
		}
	}
}
