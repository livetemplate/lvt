package pocketbase

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestWrite(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := Write("todos", "example.com/todos"); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{
		"go.mod":           "module example.com/todos",
		".gitignore":       "pb_data",
		"main.go":          "lvtpb.Register",
		"pages/index.tmpl": "{{define",
		// Not a template: copied as it is, page examples and all.
		"AGENTS.md": `{{.lvt.ErrorTag "title"}}`,
	} {
		raw, err := os.ReadFile(filepath.Join("todos", file))
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s does not contain %q:\n%s", file, want, raw)
		}
	}
	// AGENTS.md names the Go version that go.mod asks for.
	mod, err := os.ReadFile(filepath.Join("todos", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	guide, err := os.ReadFile(filepath.Join("todos", "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?m)^go (\S+)$`).FindSubmatch(mod); m == nil || !strings.Contains(string(guide), "needs Go "+string(m[1])) {
		t.Errorf("AGENTS.md does not say the app needs the Go version of go.mod:\n%s", mod)
	}
	if err := Write("todos", "example.com/todos"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Errorf("second Write: got %v, want an already-exists error", err)
	}
}
