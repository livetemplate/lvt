package lvtpb

import (
	"reflect"
	"testing"

	"ganigeorgiev.com/pocketbase/pocketbase/core"
)

// TestOAuth2Providers: the sign-in page offers the providers turned on in
// the dashboard, by their display names, and leaves out Apple and a
// provider that PocketBase cannot set up.
func TestOAuth2Providers(t *testing.T) {
	col := core.NewAuthCollection("people")
	col.OAuth2.Providers = []core.OAuth2ProviderConfig{
		{Name: "google", ClientId: "id", ClientSecret: "secret"},
		{Name: "apple", ClientId: "id", ClientSecret: "secret"},
		{Name: "oidc", ClientId: "id", ClientSecret: "secret", DisplayName: "Company ID"},
		{Name: "no-such-provider", ClientId: "id", ClientSecret: "secret"},
	}
	if got := oauth2Providers(col); got != nil {
		t.Errorf("OAuth2 off: %v, want none", got)
	}
	col.OAuth2.Enabled = true
	want := []OAuth2Provider{{"google", "Google"}, {"oidc", "Company ID"}}
	if got := oauth2Providers(col); !reflect.DeepEqual(got, want) {
		t.Errorf("providers: %v, want %v", got, want)
	}
}
