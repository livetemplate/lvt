package generator

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/livetemplate/lvt/internal/kits"
)

// undo remembers what one run of lvt writes. If the run fails, the app is again as it was,
// and the same command works after the repair.
type undo struct {
	made    []string          // files and folders that did not exist, in the order of the run
	changed map[string][]byte // what the other files had
}

// before remembers a file that lvt is about to write.
func (u *undo) before(path string) error {
	if _, ok := u.changed[path]; ok || slices.Contains(u.made, path) {
		return nil
	}
	src, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Lstat(path); err != nil { // not a link to a file that has gone
			u.made = append(u.made, path)
		}
	case err != nil:
		return err
	default:
		if u.changed == nil {
			u.changed = map[string][]byte{}
		}
		u.changed[path] = src
	}
	return nil
}

func (u *undo) mkdir(dir string) error {
	var missing []string
	for at := dir; ; at = filepath.Dir(at) {
		if _, err := os.Lstat(at); !errors.Is(err, fs.ErrNotExist) || at == filepath.Dir(at) {
			break
		}
		missing = append(missing, at)
	}
	slices.Reverse(missing)
	u.made = append(u.made, missing...)
	return os.MkdirAll(dir, 0o755)
}

func (u *undo) generate(tmpl string, data any, path string, kit *kits.KitInfo) error {
	if err := u.before(path); err != nil {
		return err
	}
	return generateFile(tmpl, data, path, kit)
}

func (u *undo) appendTo(tmpl string, data any, path string, kit *kits.KitInfo) error {
	if err := u.before(path); err != nil {
		return err
	}
	return appendToFile(tmpl, data, path, "\n", kit)
}

// onError takes the run back if it failed.
func (u *undo) onError(failed *error) {
	if *failed == nil {
		return
	}
	for path, src := range u.changed {
		now, err := os.ReadFile(path)
		if err == nil && !bytes.Equal(now, src) {
			if bytes.HasPrefix(now, src) {
				err = os.Truncate(path, int64(len(src))) // works on a full disk too
			} else {
				err = os.WriteFile(path, src, 0o644)
			}
		}
		if err != nil {
			fmt.Printf("⚠️  Could not put back %s: %v\n", path, err)
		}
	}
	for _, path := range slices.Backward(u.made) {
		// A folder with a file of a different program stays: Remove takes only an empty one.
		_ = os.Remove(path)
	}
}
