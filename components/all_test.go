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
			if m := event.Find(data); m != nil {
				t.Errorf("%s/%s sends a message for %s", set.Namespace, name, m)
			}
		}
	}
}
