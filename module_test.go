package main

import (
	"os"
	"regexp"
	"testing"
)

// TestGoModHasNoReplace: `go install github.com/livetemplate/lvt@vX` refuses
// a go.mod with a replace line, and a module that imports lvt ignores it.
func TestGoModHasNoReplace(t *testing.T) {
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if line := regexp.MustCompile(`(?m)^\s*replace\b.*$`).Find(mod); line != nil {
		t.Errorf("go.mod has %q, which breaks go install; require a published version instead", line)
	}
}
