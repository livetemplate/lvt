package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"text/template/parse"

	"github.com/livetemplate/lvt/internal/generator"
	"github.com/livetemplate/lvt/internal/parser"
)

// TestRecordKeys reads each template that lvt writes or brings. A form or a row that
// shows a record must have a data-key with a value of the record. Without it, the text
// that the user typed for one record can stay in the form when a different one opens.
func TestRecordKeys(t *testing.T) {
	check := func(t *testing.T, name, text string, want int) {
		t.Helper()
		records, faults := recordKeys(t, name, text)
		for _, fault := range faults {
			t.Errorf("%s: %s", name, fault)
		}
		if records < want {
			t.Errorf("%s: the test found %d forms and rows with a record, want %d or more", name, records, want)
		}
	}
	read := func(t *testing.T, path string) string {
		t.Helper()
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}

	field := func(name, typ, goType string) parser.Field {
		return parser.Field{Name: name, Type: typ, GoType: goType, SQLType: "TEXT", Metadata: parser.GetFieldMetadata(typ)}
	}
	photo := field("photo", "image", "string")
	photo.IsFile, photo.IsImage = true, true
	fields := []parser.Field{field("title", "string", "string"), field("price", "float", "float64"), field("done", "bool", "bool"), photo}
	comment := []parser.Field{{Name: "post_id", Type: "references:posts", GoType: "string", SQLType: "TEXT", IsReference: true, ReferencedTable: "posts"}, field("text", "string", "string")}

	for _, kit := range []string{"multi", "single"} {
		for _, mode := range []string{"modal", "page"} {
			for _, css := range []string{"tailwind", "none"} {
				t.Run(kit+" "+mode+" "+css, func(t *testing.T) {
					dir := t.TempDir()
					if err := os.MkdirAll(filepath.Join(dir, "database"), 0o755); err != nil {
						t.Fatal(err)
					}
					resource := func(name string, fields []parser.Field, parent string) {
						t.Helper()
						if err := generator.GenerateResource(dir, "app", name, fields, kit, css, "tailwind", "numbers", 20, mode, parent, false, true); err != nil {
							t.Fatal(err)
						}
					}
					resource("posts", fields, "")
					// The form for a record. A row of the edit mode "page" is only a link.
					check(t, "posts", read(t, filepath.Join(dir, "app/posts/posts.tmpl")), map[string]int{"modal": 2, "page": 1}[mode])
					if kit == "multi" && mode == "page" { // only this one has a page for a parent
						resource("comments", comment, "posts")
						text := read(t, filepath.Join(dir, "app/comments/comments.tmpl"))
						check(t, "comments", text, 1)
						// The form for a new comment shows no record, but it belongs to one post.
						if !strings.Contains(text, `<form name="comment_add" data-key="comment_add-{{.ParentID}}">`) {
							t.Error("the form for a new comment has no key of its post")
						}
					}
				})
			}
		}
	}

	t.Run("kit files", func(t *testing.T) {
		// lvt does not write each of these in the cases above, but a user can copy them into a kit.
		paths, err := filepath.Glob("internal/kits/system/*/components/*.tmpl")
		if err == nil {
			var pages []string
			pages, err = filepath.Glob("internal/kits/system/*/templates/resource/*template.tmpl.tmpl")
			paths = append(paths, pages...)
		}
		if err != nil || len(paths) < 12 {
			t.Fatalf("%v %v", paths, err)
		}
		live, kit := regexp.MustCompile(`\{\{[^}]*\}\}`), regexp.MustCompile(`\[\[.*?\]\]`)
		for _, path := range paths {
			text := live.ReplaceAllStringFunc(read(t, path), func(action string) string { return kit.ReplaceAllString(action, "X") })
			check(t, path, kit.ReplaceAllString(text, ""), map[string]int{"form.tmpl": 1, "template.tmpl.tmpl": 2, "embedded_template.tmpl.tmpl": 1}[filepath.Base(path)])
			if strings.HasSuffix(path, "embedded_template.tmpl.tmpl") && !strings.Contains(text, `_add-{{.ParentID}}">`) {
				t.Errorf("%s: the form for a new child has no key of its parent", path)
			}
		}
	})

	t.Run("app, view and auth", func(t *testing.T) {
		t.Chdir(t.TempDir())
		for _, kit := range []string{"multi", "single", "simple"} {
			if err := generator.GenerateApp(kit, kit, kit, "tailwind", true); err != nil {
				t.Fatal(err)
			}
		}
		if err := generator.GenerateView("multi", "multi", "Counter", "multi", "tailwind"); err != nil {
			t.Fatal(err)
		}
		if err := generator.GenerateAuth("multi", &generator.AuthConfig{ModuleName: "multi", EnablePassword: true, EnableMagicLink: true, EnablePasswordReset: true}); err != nil {
			t.Fatal(err)
		}
		files := 0
		err := filepath.WalkDir(".", func(path string, _ fs.DirEntry, err error) error {
			if err == nil && strings.HasSuffix(path, ".tmpl") {
				files++
				check(t, path, read(t, path), 0)
			}
			return err
		})
		if err != nil || files < 5 {
			t.Fatalf("%d templates, error %v", files, err)
		}
	})

	for name, c := range map[string]struct {
		glob    string
		records int
	}{
		"components":       {"components/*/templates/*.tmpl", 0},
		"lvtpb":            {"lvtpb/templates/*.tmpl", 0},
		"lvtpb page":       {"lvtpb/testdata/page_all_fields.tmpl", 1}, // what "page" writes
		"lvtpb analytics":  {"lvtpb/analytics/page/*.tmpl", 0},
		"lvtpb example":    {"lvtpb/e2e/testapp/pages/tasks.tmpl", 1},
		"starter":          {"internal/starters/*/files/pages/*.tmpl", 0},
		"table component":  {"components/datatable/templates/default.tmpl", 1},
		"guide of an app":  {"internal/starters/pocketbase/files/AGENTS.md", 0},
		"guides of agents": {"commands/claude_resources/skills/*/SKILL.md", 0},
	} {
		t.Run(name, func(t *testing.T) {
			paths, err := filepath.Glob(c.glob)
			if err != nil || len(paths) == 0 {
				t.Fatalf("no files: %v", err)
			}
			for _, path := range paths {
				text := read(t, path)
				if strings.HasSuffix(path, ".md") {
					for _, m := range regexp.MustCompile("(?s)```html\n(.*?)```").FindAllStringSubmatch(text, -1) {
						check(t, path, m[1], 0)
					}
					continue
				}
				check(t, path, text, c.records)
			}
		})
	}
}

var (
	dynamicKey = regexp.MustCompile(`^\s*<[a-z][^>]*\sdata-key="[^">]*\{\{`)
	formTag    = regexp.MustCompile(`(?s)<form\b.*?(</form>|$)`)
	recordID   = regexp.MustCompile(`<input[^>]*\sname="id"[^>]*\svalue="\{\{|\sdata-id="\{\{`)
	// A row that is only a choice, such as a day or an option, has none of these.
	usesRow = regexp.MustCompile(`<(form|input|select|textarea)\b|\sdata-(id|row)="\{\{`)
)

// noRecords are lists whose rows are no records.
var noRecords = map[string]bool{
	".Live.analytics_report":       true, // always one row
	"$col := dtVisibleColumns $dt": true, // the cells of a row
}

// recordKeys counts the forms and rows of a template that show a record, and names those
// without a data-key. A form in a row with a key needs none.
func recordKeys(t *testing.T, name, text string) (records int, faults []string) {
	t.Helper()
	trees := map[string]*parse.Tree{}
	tree := parse.New(name)
	tree.Mode = parse.SkipFuncCheck
	if _, err := tree.Parse(text, "", "", trees); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	trees[name] = tree

	forms := func(html string) {
		for _, form := range formTag.FindAllString(html, -1) {
			if !recordID.MatchString(form) {
				continue
			}
			records++
			if !dynamicKey.MatchString(form) {
				faults = append(faults, "a form shows a record and has no data-key: "+firstTag(form))
			}
		}
	}
	// html returns the text of a list, where {{.}} stands for each action. It leaves out
	// the rows with a key, which are checked on their own.
	var html func(list *parse.ListNode) string
	html = func(list *parse.ListNode) string {
		var out bytes.Buffer
		if list == nil {
			return ""
		}
		for _, n := range list.Nodes {
			switch n := n.(type) {
			case *parse.TextNode:
				out.Write(n.Text)
			case *parse.IfNode:
				out.WriteString(html(n.List) + html(n.ElseList))
			case *parse.WithNode:
				out.WriteString(html(n.List) + html(n.ElseList))
			case *parse.RangeNode:
				row := html(n.List)
				if usesRow.MatchString(row) && !noRecords[n.Pipe.String()] {
					records++
					if !dynamicKey.MatchString(row) {
						faults = append(faults, "a row has a form, a field or the id of a record, and no data-key: "+n.Pipe.String()+": "+firstTag(row))
					}
				}
				if !dynamicKey.MatchString(row) {
					out.WriteString(row)
				}
				out.WriteString(html(n.ElseList))
			default:
				out.WriteString("{{.}}")
			}
		}
		return out.String()
	}
	for _, tree := range trees {
		if tree != nil && tree.Root != nil {
			forms(html(tree.Root))
		}
	}
	return records, faults
}

func firstTag(html string) string {
	tag, _, _ := strings.Cut(strings.TrimSpace(html), ">")
	return tag + ">"
}
