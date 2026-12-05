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

func TestCheckPocketBaseNames(t *testing.T) {
	for _, name := range []string{"../x", "a/b", ".", "{{x}}", "a b", "x<y", "-x"} {
		if err := checkPocketBaseNames(name, "todos"); err == nil || !strings.Contains(err.Error(), "may use only") {
			t.Errorf("app name %q: got %v, want a name error", name, err)
		}
	}
	if err := checkPocketBaseNames("todos", "example.com/todos\nreplace x => y"); err == nil || !strings.Contains(err.Error(), "module path") {
		t.Errorf("module with a newline: got %v, want a module path error", err)
	}
	for _, mod := range []string{"todos", "example.com/me/todos"} {
		if err := checkPocketBaseNames("todos", mod); err != nil {
			t.Errorf("module %q: got %v, want it accepted", mod, err)
		}
	}
}

// TestNew_PocketBaseRefusesKitFlags: the flags of the default kit fail
// before anything is written.
func TestNew_PocketBaseRefusesKitFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, flag := range [][]string{{"--kit", "single"}, {"--dev"}, {"--styles", "unstyled"}} {
		args := append([]string{"todos", "--pocketbase"}, flag...)
		if err := New(args); err == nil || !strings.Contains(err.Error(), "--pocketbase does not take "+flag[0]) {
			t.Errorf("New(%v): got %v, want a flag conflict error", args, err)
		}
	}
}
