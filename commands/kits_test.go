package commands

import (
	"os"
	"path/filepath"
	"testing"
)

// TestCustomizeKitWithoutComponents: the kit simple has no components, so
// lvt makes no empty folder for them, and --components-only is an error.
func TestCustomizeKitWithoutComponents(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	kit := filepath.Join(dir, ".lvt", "kits", "simple")

	if err := Kits([]string{"customize", "simple", "--components-only"}); err == nil {
		t.Error("--components-only copied nothing and gave no error")
	}
	if _, err := os.Stat(kit); !os.IsNotExist(err) {
		t.Errorf("--components-only left a folder: %v", err)
	}
	if err := Kits([]string{"customize", "simple"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(kit, "templates", "app", "main.go.tmpl")); err != nil {
		t.Errorf("the templates were not copied: %v", err)
	}
	if _, err := os.Stat(filepath.Join(kit, "components")); !os.IsNotExist(err) {
		t.Errorf("an empty folder for components: %v", err)
	}
	if err := Kits([]string{"validate", kit}); err != nil {
		t.Errorf("the copy of the kit: %v", err)
	}
}
