package generator

import (
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/livetemplate/lvt/internal/parser"
)

var (
	comment     = regexp.MustCompile(`(?s)\{\{/\*.*?\*/\}\}|<!--.*?-->`)
	sentAction  = regexp.MustCompile(`(?s)lvt-on:[\w:-]+="([^"]*)"|lvt-form:action="([^"]*)"|<(?:button|form)\b[^>]*?\sname="([^"]*)"`)
	action      = regexp.MustCompile(`(?m)^func \(\w+ \*\w+\) ([A-Z]\w*)\(\w+ \w+State, \w+ \*livetemplate\.Context\) \(\w+State, error\)`)
	wordInName  = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	postsFields = []parser.Field{
		{Name: "title", Type: "string", GoType: "string", SQLType: "TEXT"},
		{Name: "photo", Type: "file", GoType: "string", SQLType: "TEXT", IsFile: true},
	}
	commentsFields = []parser.Field{
		{Name: "post_id", Type: "references:posts", GoType: "string", SQLType: "TEXT", IsReference: true, ReferencedTable: "posts"},
		{Name: "text", Type: "string", GoType: "string", SQLType: "TEXT"},
	}
)

func readText(t *testing.T, file string) string {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sentActions(html string) []string {
	html = comment.ReplaceAllString(html, "")
	var sent []string
	if strings.Contains(html, "lvt-scroll-sentinel") {
		sent = append(sent, "load_more")
	}
	for _, m := range sentAction.FindAllStringSubmatch(html, -1) {
		sent = append(sent, m[1]+m[2]+m[3])
	}
	return sent
}

// missingActions gives the actions that the page sends and the controller does not have.
// The page shows "This action does not exist." for each of them.
func missingActions(t *testing.T, code string, html ...string) []string {
	t.Helper()
	has := map[string]bool{}
	for _, m := range action.FindAllStringSubmatch(code, -1) {
		name := m[1]
		snake := strings.ToLower(wordInName.ReplaceAllString(name, "${1}_$2"))
		for _, n := range []string{name, strings.ToLower(name[:1]) + name[1:], snake, strings.ReplaceAll(snake, "_", "-")} {
			has[n] = true
		}
	}
	sent := sentActions(strings.Join(html, "\n"))
	if len(sent) == 0 {
		t.Fatal("the page sends no action")
	}
	var missing []string
	for _, name := range sent {
		if !has[name] && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	return missing
}

// noFlash is the .lvt of a page without a message.
type noFlash struct{ DevMode bool }

func (noFlash) HasFlash(string) bool { return false }
func (noFlash) Flash(string) string  { return "" }

// authPages renders each page that a user can reach from the login.
func authPages(t *testing.T, code, tmpl string) []string {
	t.Helper()
	page := template.Must(template.New("auth").Funcs(template.FuncMap{"lvtClientScriptURL": func() string { return "" }}).Parse(tmpl))
	state := map[string]any{"lvt": noFlash{}}
	for _, m := range regexp.MustCompile(`(Show\w+):\s+(true|false),`).FindAllStringSubmatch(code, -1) {
		state[m[1]] = m[2] == "true"
	}
	var pages []string
	views := []string{"login"}
	for i := 0; i < len(views); i++ {
		state["View"] = views[i]
		var html strings.Builder
		if err := page.Execute(&html, state); err != nil {
			t.Fatal(err)
		}
		pages = append(pages, html.String())
		for _, name := range sentActions(html.String()) {
			if view, ok := strings.CutPrefix(name, "SwitchTo"); ok && !slices.Contains(views, strings.ToLower(view)) {
				views = append(views, strings.ToLower(view))
			}
		}
	}
	return pages
}

// TestTemplatesSendOnlyActionsOfTheirApp: each action of a generated template has a method.
func TestTemplatesSendOnlyActionsOfTheirApp(t *testing.T) {
	for _, kit := range []string{"multi", "single"} {
		for _, pagination := range []string{"infinite", "load-more", "prev-next", "numbers"} {
			for _, editMode := range []string{"modal", "page"} {
				t.Run(kit+"/"+pagination+"/"+editMode, func(t *testing.T) {
					dir := t.TempDir()
					setupMinimalProject(t, dir)
					file := func(resource, ending string) string {
						t.Helper()
						return readText(t, filepath.Join(dir, "app", resource, resource+ending))
					}
					generate := func(resource, parent string, fields []parser.Field) {
						t.Helper()
						if err := GenerateResource(dir, "testapp", resource, fields, kit, "tailwind", "tailwind", pagination, 20, editMode, parent, false, true); err != nil {
							t.Fatal(err)
						}
					}
					generate("posts", "", postsFields)
					if missing := missingActions(t, file("posts", ".go"), file("posts", ".tmpl")); missing != nil {
						t.Errorf("the controller has no method for %q", missing)
					}
					if kit != "multi" || editMode != "page" { // only this parent has a page for one item, where a child goes
						return
					}
					generate("comments", "posts", commentsFields)
					if missing := missingActions(t, file("posts", ".go"), file("posts", ".tmpl"), file("comments", ".tmpl")); missing != nil {
						t.Errorf("with a child, the controller has no method for %q", missing)
					}
				})
			}
		}
	}

	for _, with := range []AuthConfig{
		{EnablePassword: true},
		{EnablePassword: true, EnablePasswordReset: true},
		{EnableMagicLink: true},
		{EnablePassword: true, EnableMagicLink: true, EnableEmailConfirm: true, EnablePasswordReset: true, EnableSessionsUI: true, EnableCSRF: true},
	} {
		t.Run(fmt.Sprintf("auth/password=%v,reset=%v,link=%v", with.EnablePassword, with.EnablePasswordReset, with.EnableMagicLink), func(t *testing.T) {
			dir := t.TempDir()
			with.ModuleName = "testapp"
			if err := GenerateAuth(dir, &with); err != nil {
				t.Fatal(err)
			}
			code := readText(t, filepath.Join(dir, "app", "auth", "auth.go"))
			pages := authPages(t, code, readText(t, filepath.Join(dir, "app", "auth", "auth.tmpl")))
			if missing := missingActions(t, code, pages...); missing != nil {
				t.Errorf("the controller has no method for %q", missing)
			}
		})
	}
}
