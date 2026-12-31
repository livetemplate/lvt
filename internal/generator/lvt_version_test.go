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

// TestCheckLibraries: lvt stops in an app from an older lvt, if the command needs newer
// libraries or if go would load them.
func TestCheckLibraries(t *testing.T) {
	const module, require = "module testapp\n", "require github.com/livetemplate/lvt "
	for name, tt := range map[string]struct {
		mod, handler        string
		auth, resourceStops bool // what stops
	}{
		"no lvt":                    {mod: module, handler: "return tmpl.Handle(c, s)"},
		"no lvt, an older handler":  {mod: module, handler: "tmpl, err := baseTmpl.Clone()", auth: true, resourceStops: true},
		"the last older":            {mod: module + require + "v0.18.1\n", handler: "tmpl, err := baseTmpl.Clone()", auth: true},
		"much older":                {mod: module + require + "v0.9.0\n", auth: true},
		"a newer one":               {mod: module + require + "v0.18.2\n"},
		"a newer commit":            {mod: module + require + "v0.18.2-0.20270105101500-76f43d9abcde\n"},
		"a local lvt":               {mod: module + require + "v0.18.1\nreplace github.com/livetemplate/lvt => ../lvt\n"},
		"local components":          {mod: module + require + "v0.18.1\nreplace github.com/livetemplate/lvt/components => ../components\n", auth: true},
		"local lvt without require": {mod: module + "replace github.com/livetemplate/lvt => ../lvt\n", handler: "tmpl, err := baseTmpl.Clone()"},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, root, "go.mod", tt.mod)
			writeFile(t, root, "app/board/board.go", "package board\n// "+tt.handler)
			for needsNewer, stops := range map[bool]bool{true: tt.auth, false: tt.resourceStops} {
				err := checkLibraries(root, needsNewer)
				if (err != nil) != stops {
					t.Errorf("needs newer libraries: %v: the error is %v", needsNewer, err)
				}
				if stops && err != nil && !strings.Contains(err.Error(), "github.com/livetemplate/lvt#apps-from-an-older-lvt") {
					t.Errorf("the error does not say what to change: %v", err)
				}
			}
		})
	}
	if err := checkLibraries(t.TempDir(), true); err != nil {
		t.Errorf("without go.mod: %v", err)
	}
}
