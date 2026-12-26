package components

import (
	"io/fs"
	"regexp"
	"testing"
)

// TestNoMessageOnHoverOrFocus: the pointer and the focus move all the time, so
// a component reacts to them in the browser and sends no message.
func TestNoMessageOnHoverOrFocus(t *testing.T) {
	event := regexp.MustCompile(`lvt-on:(mouse|focus|blur)\w*`)
	eachTemplate(t, func(name string, data []byte) {
		if m := event.Find(data); m != nil {
			t.Errorf("%s sends a message for %s", name, m)
		}
	})
}

// TestKeyMessageNamesOneKey: without lvt-key, a component sends a message for each key
// that the user types. lvt-key takes one key, and a list of keys fits none.
func TestKeyMessageNamesOneKey(t *testing.T) {
	binding := regexp.MustCompile(`lvt-on:(?:window:)?key\w+="[^"]*"(?:\s+lvt-key="([^"]*)")?`)
	key := regexp.MustCompile(`^\w+$`)
	found := 0
	eachTemplate(t, func(name string, data []byte) {
		for _, m := range binding.FindAllSubmatch(data, -1) {
			found++
			if !key.Match(m[1]) {
				t.Errorf("%s: %s has no key, or more than one", name, m[0])
			}
		}
	})
	if found == 0 {
		t.Error("no template sends a message for a key")
	}
}

func eachTemplate(t *testing.T, check func(name string, data []byte)) {
	t.Helper()
	for _, set := range All() {
		files, err := fs.Glob(set.FS, set.Pattern)
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no templates: %v", set.Namespace, err)
		}
		for _, name := range files {
			data, err := fs.ReadFile(set.FS, name)
			if err != nil {
				t.Fatal(err)
			}
			check(set.Namespace+"/"+name, data)
		}
	}
}
