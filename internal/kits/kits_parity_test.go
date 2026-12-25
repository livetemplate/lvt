package kits

import (
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestKitFeatureParity is a smoke test that ensures the multi and single kit
// monolithic templates all include a shared set of critical UI features. This
// catches regressions where a kit template loses a required feature.
func TestKitFeatureParity(t *testing.T) {
	kits := []string{"multi", "single"}

	// Features that both CRUD kits must have in their monolithic template.
	requiredFeatures := []struct {
		name    string
		pattern string
	}{
		{"delete button in edit modal", `data-id="{{.EditingID}}"`},
		{"cancel edit button", `name="cancel_edit"`},
		{"update form submission", `name="update"`},
		{"add form submission", `name="add"`},
		{"add modal open button", `command="show-modal" commandfor="add-modal"`},
		{"edit button in table", `name="edit"`},
	}

	for _, kit := range kits {
		t.Run(kit, func(t *testing.T) {
			path := fmt.Sprintf("system/%s/templates/resource/template.tmpl.tmpl", kit)
			data, err := systemKits.ReadFile(path)
			if err != nil {
				t.Fatalf("Failed to read template for kit %q: %v", kit, err)
			}
			content := string(data)

			for _, feat := range requiredFeatures {
				if !strings.Contains(content, feat.pattern) {
					t.Errorf("Kit %q missing feature %q (pattern: %s)", kit, feat.name, feat.pattern)
				}
			}
		})
	}
}

// TestKitManifestNamesComponents: kit.yaml names each component file of a kit,
// and no other file.
func TestKitManifestNamesComponents(t *testing.T) {
	loader := DefaultLoader()
	kits, err := loader.List(nil)
	if err != nil || len(kits) == 0 {
		t.Fatalf("no kits: %v", err)
	}
	for _, kit := range kits {
		if kit.Source != SourceSystem {
			continue
		}
		files := []string{}
		if entries, err := systemKits.ReadDir(kit.Path + "/components"); err == nil {
			for _, e := range entries {
				files = append(files, e.Name())
			}
		}
		named := slices.Sorted(slices.Values(kit.Manifest.Components))
		if !slices.Equal(files, named) {
			t.Errorf("kit %s: kit.yaml names %q, and the files are %q", kit.Name(), named, files)
		}
	}
}

// TestKitStateTags: LiveTemplate knows two values of the tag lvt, and logs a
// warning for each other one when the app starts.
func TestKitStateTags(t *testing.T) {
	tag := regexp.MustCompile(`\blvt:"([^"]*)"`)
	err := fs.WalkDir(systemKits, "system", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go.tmpl") {
			return err
		}
		data, err := systemKits.ReadFile(path)
		for _, m := range tag.FindAllStringSubmatch(string(data), -1) {
			if m[1] != "persist" && m[1] != "persist,sync" {
				t.Errorf("%s has the unknown tag %s", path, m[0])
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
