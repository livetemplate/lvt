package generator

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

// TestCheckLibraries: lvt gen auth stops only in an app whose go.mod has an older lvt.
func TestCheckLibraries(t *testing.T) {
	const module, require = "module testapp\n", "require github.com/livetemplate/lvt "
	for name, tt := range map[string]struct {
		mod   string
		stops bool
	}{
		"no lvt":           {mod: module + "require github.com/livetemplate/livetemplate v0.39.10\n"},
		"the last older":   {mod: module + require + "v0.18.1\n", stops: true},
		"much older":       {mod: module + require + "v0.9.0\n", stops: true},
		"a newer one":      {mod: module + require + "v0.18.2\n"},
		"a newer commit":   {mod: module + require + "v0.18.2-0.20270105101500-76f43d9abcde\n"},
		"a local lvt":      {mod: module + require + "v0.18.1\nreplace github.com/livetemplate/lvt => ../lvt\n"},
		"local components": {mod: module + require + "v0.18.1\nreplace github.com/livetemplate/lvt/components => ../components\n", stops: true},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "go.mod", tt.mod)
			err := checkLibraries(root)
			if (err != nil) != tt.stops {
				t.Fatalf("the error is %v", err)
			}
			if tt.stops && !strings.Contains(err.Error(), "github.com/livetemplate/lvt#apps-from-an-older-lvt") {
				t.Errorf("the error does not say what to change: %v", err)
			}
		})
	}
	if err := checkLibraries(t.TempDir()); err != nil {
		t.Errorf("without go.mod: %v", err)
	}
}
