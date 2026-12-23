package kits

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

const livetemplateModule = "github.com/livetemplate/livetemplate"

// A go.mod template is not valid go.mod syntax (the module line is a template
// action), so the requirement is matched as text.
var livetemplateRequire = regexp.MustCompile(`(?m)^\s*(?:require\s+)?` + regexp.QuoteMeta(livetemplateModule) + `\s+(\S+)`)

// TestGoModTemplatesMatchLivetemplateVersion fails when a go.mod written for a
// generated app names an older livetemplate than lvt itself builds against.
// `go mod tidy` keeps the version a go.mod names unless another dependency
// needs a newer one, so a stale template leaves a new app on a stale library:
// the multi kit sat on v0.7.7 while lvt required v0.25.15. A template may name
// "latest" instead, which `go mod tidy` resolves when the app is created.
func TestGoModTemplatesMatchLivetemplateVersion(t *testing.T) {
	root := filepath.Join("..", "..")
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatalf("read lvt go.mod: %v", err)
	}
	mod, err := modfile.Parse("go.mod", data, nil)
	if err != nil {
		t.Fatalf("parse lvt go.mod: %v", err)
	}
	var want string
	for _, r := range mod.Require {
		if r.Mod.Path == livetemplateModule {
			want = r.Mod.Version
		}
	}
	if want == "" {
		t.Fatalf("lvt go.mod does not require %s", livetemplateModule)
	}

	files := map[string][]byte{}
	err = fs.WalkDir(systemKits, "system", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "go.mod.tmpl") {
			return err
		}
		content, err := systemKits.ReadFile(path)
		files[path] = content
		return err
	})
	if err != nil {
		t.Fatalf("walk system kits: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("no go.mod.tmpl found in the system kits")
	}
	// The go.mod of the Docker base image the e2e tests build apps on.
	const baseImageGoMod = "e2e/template-go.mod"
	if files[baseImageGoMod], err = os.ReadFile(filepath.Join(root, baseImageGoMod)); err != nil {
		t.Fatalf("read %s: %v", baseImageGoMod, err)
	}

	for path, content := range files {
		m := livetemplateRequire.FindSubmatch(content)
		if m == nil {
			t.Errorf("%s does not require %s", path, livetemplateModule)
			continue
		}
		if got := string(m[1]); got != want && got != "latest" {
			t.Errorf("%s requires %s %s, want %s (the version in lvt's go.mod) or latest", path, livetemplateModule, got, want)
		}
	}
}

var toolBlock = regexp.MustCompile(`(?s)\ntool \(\n(.*?)\n\)`)

// TestGoModTemplatesNameToolVersions fails when a go.mod template has a tool
// without a version. `go mod tidy` then takes the latest release, which can need a
// newer Go than the Dockerfiles have, and the Docker build of a new app stops.
func TestGoModTemplatesNameToolVersions(t *testing.T) {
	tools := 0
	err := fs.WalkDir(systemKits, "system", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, "go.mod.tmpl") {
			return err
		}
		content, err := systemKits.ReadFile(path)
		if err != nil {
			return err
		}
		block := toolBlock.FindSubmatch(content)
		if block == nil {
			return nil
		}
		for _, tool := range strings.Fields(string(block[1])) {
			tools++
			module, _, _ := strings.Cut(tool, "/cmd/")
			if !regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(module) + ` v\d`).Match(content) {
				t.Errorf("%s has the tool %s, and no version for %s", path, tool, module)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if tools == 0 {
		t.Fatal("no go.mod.tmpl has a tool")
	}
}
