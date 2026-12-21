package lvtpb

import (
	"net/http/httptest"
	"testing"
)

func TestCrossSite(t *testing.T) {
	s := &server{origins: []string{"http://proxy.example:9000"}}
	cases := []struct {
		name, origin, fetchSite string
		want                    bool
	}{
		{"no headers", "", "", false},
		{"same origin, no Sec-Fetch-Site", "http://app.example", "", false},
		{"other origin, no Sec-Fetch-Site", "http://evil.example", "", true},
		{"other port, no Sec-Fetch-Site", "http://app.example:9001", "", true},
		{"allowed origin, no Sec-Fetch-Site", "http://proxy.example:9000", "", false},
		{"allowed origin, cross-site", "http://proxy.example:9000", "cross-site", false},
		{"cross-site", "http://evil.example", "cross-site", true},
		{"same-origin header", "http://evil.example", "same-origin", false},
		{"same-site sibling", "http://other.app.example", "same-site", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", "http://app.example/lang", nil)
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
			if c.fetchSite != "" {
				r.Header.Set("Sec-Fetch-Site", c.fetchSite)
			}
			if got := s.crossSite(r); got != c.want {
				t.Errorf("crossSite = %v, want %v", got, c.want)
			}
		})
	}
}

func TestNewServer_ReadsAllowedOrigins(t *testing.T) {
	t.Setenv("LVT_ALLOWED_ORIGINS", "http://proxy.example:9000, http://other.example")
	s, err := newServer(nil, Config{}.withDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.origins) != 2 || s.origins[0] != "http://proxy.example:9000" || s.origins[1] != "http://other.example" {
		t.Fatalf("origins = %q", s.origins)
	}
}
