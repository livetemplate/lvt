// Package pocketbase writes the starter app of `lvt new --pocketbase`.
package pocketbase

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"text/template"
)

//go:embed files
var files embed.FS

// Write creates the starter app in the directory name, which must not
// exist yet.
func Write(name, module string) error {
	dir := name
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists", dir)
	}
	data := struct{ Name, Module string }{name, module}
	return fs.WalkDir(files, "files", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := files.ReadFile(path)
		if err != nil {
			return err
		}
		// Only *.tmpl files are templates; others, such as AGENTS.md with
		// its page examples, are copied as they are.
		rel, isTmpl := strings.CutSuffix(strings.TrimPrefix(path, "files/"), ".tmpl")
		if isTmpl {
			tmpl, err := template.New(path).Parse(string(raw))
			if err != nil {
				return err
			}
			var out bytes.Buffer
			if err := tmpl.Execute(&out, data); err != nil {
				return err
			}
			raw = out.Bytes()
		}
		if rel == "gitignore" {
			rel = ".gitignore"
		}
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, raw, 0o644)
	})
}
