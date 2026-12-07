package main

import (
	"os"
	"os/exec"
	"regexp"
	"testing"
)

// TestGoModHasNoReplace: `go install github.com/livetemplate/lvt@vX` refuses
// a go.mod with a replace line, and a module that imports lvt ignores it.
//
// It reads the go.mod in git's index, which is what gets committed.
// livetemplate's CI adds a replace to the working copy, to run these tests
// against a core change.
func TestGoModHasNoReplace(t *testing.T) {
	mod, err := exec.Command("git", "show", ":go.mod").Output()
	if err != nil {
		// Not a git checkout, such as a module download.
		if mod, err = os.ReadFile("go.mod"); err != nil {
			t.Fatal(err)
		}
	}
	if line := regexp.MustCompile(`(?m)^\s*replace\b.*$`).Find(mod); line != nil {
		t.Errorf("go.mod has %q, which breaks go install; require a published version instead", line)
	}
}
