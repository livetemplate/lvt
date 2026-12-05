package commands

import (
	"strings"
	"testing"
)

func TestReleaseOrLatest(t *testing.T) {
	for v, want := range map[string]string{
		"v0.3.6":                              "v0.3.6",
		"(devel)":                             "latest",
		"":                                    "latest",
		"v0.3.6-0.20261205101500-76f43d9abcd": "latest",
		"v0.0.0-20261205101500-76f43d9abcd":   "latest",
		"v0.3.6+dirty":                        "latest",
		"v0.4.0-rc.1":                         "latest",
	} {
		if got := releaseOrLatest(v); got != want {
			t.Errorf("releaseOrLatest(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestNewPocketBase_RefusesUnsafeNames(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, name := range []string{"../x", "a/b", ".", "{{x}}", "a b", "x<y"} {
		if err := newPocketBase(name, name); err == nil || !strings.Contains(err.Error(), "may use only") {
			t.Errorf("newPocketBase(%q): got %v, want a name error", name, err)
		}
	}
}
